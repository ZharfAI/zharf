package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"
)

const topupUsage = `Usage: zharf topup [amount] [--no-browser]

Adds ژرف to your wallet. The amount is in ژرف (1 ژرف is 1,000 Toman, plus tax). zharf opens the
bank's own page in your browser; you pay there with your bank card, and zharf says when the
ژرف is in your wallet. Without an amount it shows the prices and asks.

  zharf topup
  zharf topup 500

Flags:
  --no-browser   Print the bank page's link without opening a browser

It needs a sign-in made with 'zharf login'. With an API key made by hand, top up on the
platform's wallet page instead.`

var topupFlags = []flagDef{{long: "no-browser"}}

// ── GET /v1/topup, POST /v1/topup, GET /v1/topup/:id ────────────────────────────────────────

type topupAmount struct {
	Zharf      zharfAmount `json:"zharf"`
	TotalToman int64       `json:"total_toman"`
	BonusZharf zharfAmount `json:"bonus_zharf"`
}

type topupOffer struct {
	Open      bool            `json:"open"`
	MinZharf  zharfAmount     `json:"min_zharf"`
	MaxZharf  zharfAmount     `json:"max_zharf"`
	Bonus     json.RawMessage `json:"bonus"`
	Amounts   []topupAmount   `json:"amounts"`
	WalletURL string          `json:"wallet_url"`
}

func (o *topupOffer) hasBonus() bool { return len(o.Bonus) > 0 && string(o.Bonus) != "null" }

type topupPayment struct {
	ID         string      `json:"id"`
	Zharf      zharfAmount `json:"zharf"`
	BonusZharf zharfAmount `json:"bonus_zharf"`
	TotalToman int64       `json:"total_toman"`
	Status     string      `json:"status"`
	MessageFa  string      `json:"message_fa"`
}

type topupStarted struct {
	Payment     topupPayment `json:"payment"`
	RedirectURL string       `json:"redirect_url"`
}

func (c *Client) topupOffer(ctx context.Context) (*topupOffer, error) {
	var out topupOffer
	if err := c.getJSON(ctx, "/v1/topup", true, &out, 20*time.Second); err != nil {
		return nil, err
	}
	return &out, nil
}

// startTopup is sent once: every call that arrives makes a payment.
func (c *Client) startTopup(ctx context.Context, zharf int, bonus bool) (*topupStarted, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	resp, err := c.do(ctx, http.MethodPost, "/v1/topup", map[string]any{"zharf": zharf, "bonus": bonus}, true, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out topupStarted
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Payment.ID == "" {
		return nil, fmt.Errorf("unexpected answer from %s/v1/topup", c.BaseURL)
	}
	if page, err := url.Parse(out.RedirectURL); err != nil || page.Host == "" || (page.Scheme != "https" && page.Scheme != "http") {
		return nil, fmt.Errorf("unexpected answer from %s/v1/topup: no bank page", c.BaseURL)
	}
	return &out, nil
}

func (c *Client) topupPayment(ctx context.Context, id string) (*topupPayment, error) {
	var out struct {
		Payment topupPayment `json:"payment"`
	}
	if err := c.getJSON(ctx, "/v1/topup/"+url.PathEscape(id), true, &out, 20*time.Second); err != nil {
		return nil, err
	}
	return &out.Payment, nil
}

// ── The command ─────────────────────────────────────────────────────────────────────────────

const (
	topupCheckEvery = 4 * time.Second
	// The bank page is open for 30 minutes; the platform settles a late answer a little after.
	topupWait = 35 * time.Minute
)

// latinDigits turns Persian and Arabic digits into 0-9 and drops thousands separators, so an
// amount can be typed the way people write it.
func latinDigits(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= '۰' && r <= '۹':
			return '0' + r - '۰'
		case r >= '٠' && r <= '٩':
			return '0' + r - '٠'
		case r == ',' || r == '٬' || r == '،' || r == ' ':
			return -1
		}
		return r
	}, s)
}

func grouped(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func topupAmountOf(text string, offer *topupOffer) (int, error) {
	n, err := strconv.Atoi(latinDigits(strings.TrimSpace(text)))
	if err != nil {
		return 0, usageErr("the amount is a whole number of ژرف, e.g. zharf topup 500")
	}
	if float64(n) < offer.MinZharf.Float() || float64(n) > offer.MaxZharf.Float() {
		return 0, usageErr("one top-up is between %s and %s ژرف", offer.MinZharf, offer.MaxZharf)
	}
	return n, nil
}

func cmdTopup(a *app, p parsed) error {
	if len(p.args) > 1 {
		return usageErr("one amount, in ژرف, e.g. zharf topup 500")
	}
	c, _, err := a.client(true)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	offer, err := c.topupOffer(ctx)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && (apiErr.Status == http.StatusNotFound || apiErr.Status == http.StatusForbidden) {
			a.printError(err)
			fmt.Fprintf(a.stderr, "Top up on the site: %s/wallet\n", a.baseURL)
			return errQuiet
		}
		return err
	}
	if !offer.Open {
		return fmt.Errorf("paying at the bank is closed right now; try again later, or see %s/wallet", a.baseURL)
	}

	w, pal := a.stderr, a.errp
	var typed string
	if len(p.args) == 1 {
		typed = p.args[0]
	} else {
		for _, amount := range offer.Amounts {
			gift := ""
			if amount.BonusZharf.Float() > 0 {
				gift = pal.green("  +" + amount.BonusZharf.String() + " ژرف as a gift")
			}
			fmt.Fprintf(w, "  %s ژرف   %s Toman%s\n", padLeft(grouped(int64(amount.Zharf.Float())), 7), padLeft(grouped(amount.TotalToman), 11), gift)
		}
		fmt.Fprintln(w, pal.dim(fmt.Sprintf("  Tax included. Any amount from %s to %s ژرف works.", offer.MinZharf, offer.MaxZharf)))
		if !a.inTTY {
			return usageErr("which amount? e.g. zharf topup 500")
		}
		fmt.Fprint(w, "How many ژرف? ")
		line, err := bufio.NewReader(a.stdin).ReadString('\n')
		if err != nil && line == "" {
			return errCancelled
		}
		if strings.TrimSpace(line) == "" {
			fmt.Fprintln(w, "Nothing was bought.")
			return nil
		}
		typed = line
	}
	zharf, err := topupAmountOf(typed, offer)
	if err != nil {
		return err
	}

	started, err := c.startTopup(ctx, zharf, offer.hasBonus())
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "\n  %s ژرف for %s Toman, tax included.\n  Pay on the bank's page:\n\n      %s\n\n", grouped(int64(zharf)), pal.bold(grouped(started.Payment.TotalToman)), pal.bold(started.RedirectURL))
	if !p.has("no-browser") && os.Getenv("ZHARF_NO_BROWSER") == "" {
		if err := a.openBrowser(started.RedirectURL); err == nil {
			fmt.Fprintln(w, pal.dim("  Opened your browser."))
		}
	}
	fmt.Fprintln(w, pal.dim("  Waiting for the bank… (Ctrl+C stops the waiting, not a payment you made)"))

	return a.followTopup(ctx, c, started.Payment.ID)
}

// followTopup asks how the payment stands until it ends. Asking is free, so a lost connection is
// simply asked again.
func (a *app) followTopup(ctx context.Context, c *Client, id string) error {
	deadline := time.Now().Add(topupWait)
	for time.Now().Before(deadline) {
		if a.sleep(ctx, topupCheckEvery) != nil {
			fmt.Fprintln(a.stderr, "\nStopped waiting. A payment you made still reaches your wallet: zharf usage")
			return errCancelled
		}
		payment, err := c.topupPayment(ctx, id)
		if err != nil {
			var apiErr *APIError
			if errors.As(err, &apiErr) && apiErr.Status < 500 && apiErr.Status != http.StatusTooManyRequests {
				return err
			}
			continue
		}
		switch payment.Status {
		case "paid":
			added := payment.Zharf.Float() + payment.BonusZharf.Float()
			fmt.Fprintf(a.stderr, "\n%s %s ژرف was added to your wallet.", a.errp.green("Paid."), strconv.FormatFloat(added, 'f', -1, 64))
			if b, err := c.balance(ctx); err == nil {
				fmt.Fprintf(a.stderr, " It now holds %s ژرف.", b.Available)
			}
			fmt.Fprintln(a.stderr)
			return nil
		case "cancelled", "expired", "failed":
			said := map[string]string{
				"cancelled": "The payment was cancelled at the bank.",
				"expired":   "The time to pay ran out. Nothing was charged.",
				"failed":    "The bank did not confirm the payment. Money taken from your card goes back to it within 72 hours.",
			}[payment.Status]
			return &APIError{Code: "topup_" + payment.Status, Message: said, MessageFa: payment.MessageFa}
		}
	}
	return fmt.Errorf("the bank has not answered yet; if you paid, the ژرف reaches your wallet by itself (zharf usage)")
}
