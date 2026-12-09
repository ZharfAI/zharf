package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ── The plan and the wallet, as GET /v1/balance gives them ─────────────────────────────────
//
// A ژرف‌یار plan pays for the keys `zharf login` makes (and so for the agents `zharf launch`
// starts) on the models it covers. When it cannot pay (its allowance or a trial's day used up,
// or a model above it), calls stop with a plain refusal until «ادامه با کیف پول» is on
// (`zharf wallet on`); then the wallet pays them. An older platform sends no `plan`.

// balanceAnswer is GET /v1/balance.
type balanceAnswer struct {
	Currency  string      `json:"currency"`
	Available zharfAmount `json:"available"`
	// Balance is empty for a key with a spending limit (it may have been given away).
	Balance zharfAmount `json:"balance"`
	Key     struct {
		Spent      zharfAmount `json:"spent"`
		SpendLimit zharfAmount `json:"spend_limit"`
		Client     *string     `json:"client,omitempty"`
	} `json:"key"`
	Plan            *planInfo `json:"plan"`
	WalletAfterPlan *bool     `json:"wallet_after_plan"`
}

type planInfo struct {
	ID        string      `json:"id"`
	Name      string      `json:"name"`
	Kind      string      `json:"kind"`
	Size      *int        `json:"size"`
	CoversKey bool        `json:"covers_key"`
	Tiers     []string    `json:"tiers"`
	Allowance zharfAmount `json:"allowance"`
	Spent     zharfAmount `json:"spent"`
	Left      zharfAmount `json:"left"`
	StartsAt  time.Time   `json:"starts_at"`
	EndsAt    time.Time   `json:"ends_at"`
	Today     *planDay    `json:"today"`
}

type planDay struct {
	Limit zharfAmount `json:"limit"`
	Spent zharfAmount `json:"spent"`
	Left  zharfAmount `json:"left"`
}

// title is the plan as people call it: "Plus", "Max 20×", "Plus trial".
func (p *planInfo) title() string {
	name := map[string]string{"basic": "Basic", "plus": "Plus", "pro": "Pro", "max": "Max"}[p.ID]
	if name == "" {
		name = p.ID
	}
	if p.Size != nil {
		name += fmt.Sprintf(" %d×", *p.Size)
	}
	switch p.Kind {
	case "trial":
		name += " trial"
	case "student":
		name += " (student)"
	case "grant":
		name += " (gift)"
	}
	return name
}

func (c *Client) balance(ctx context.Context) (*balanceAnswer, error) {
	var out balanceAnswer
	if err := c.getJSON(ctx, "/v1/balance", true, &out, 20*time.Second); err != nil {
		return nil, err
	}
	return &out, nil
}

// setWalletAfterPlan turns «ادامه با کیف پول» on or off for the CLI and Zharf Code.
func (c *Client) setWalletAfterPlan(ctx context.Context, on bool) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, err := c.do(ctx, http.MethodPut, "/v1/plan/tools", map[string]bool{"wallet_after_plan": on}, true, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

// planCatalogue is GET /api/plans, for the tier of each model (public, no key).
type planCatalogue struct {
	On     bool              `json:"on"`
	Models map[string]string `json:"models"`
}

func (c *Client) planCatalogue(ctx context.Context) (*planCatalogue, error) {
	var out planCatalogue
	if err := c.getJSON(ctx, "/api/plans", false, &out, 20*time.Second); err != nil {
		return nil, err
	}
	return &out, nil
}

// ── Drawing ────────────────────────────────────────────────────────────────────────────────

const barWidth = 30

// bar draws how much of something is used, coloured by how close it is to the end.
func bar(pal palette, used float64) string {
	used = math.Max(0, math.Min(1, used))
	full := int(math.Round(used * barWidth))
	if used > 0 && full == 0 {
		full = 1
	}
	filled := strings.Repeat("█", full)
	switch {
	case used >= 0.9:
		filled = pal.red(filled)
	case used >= 0.7:
		filled = pal.yellow(filled)
	default:
		filled = pal.green(filled)
	}
	return filled + pal.dim(strings.Repeat("░", barWidth-full))
}

func share(spent, of zharfAmount) float64 {
	if of.Float() <= 0 {
		return 1
	}
	return spent.Float() / of.Float()
}

func percent(f float64) string {
	p := math.Max(0, math.Min(100, f*100))
	if p > 0 && p < 1 {
		return "<1%"
	}
	return fmt.Sprintf("%.0f%%", math.Floor(p))
}

// until says how long until t, roughly: "in 3 days", "in 5 h 12 min", "in 40 min".
func until(t, now time.Time) string {
	d := t.Sub(now)
	switch {
	case d <= 0:
		return "now"
	case d >= 48*time.Hour:
		return fmt.Sprintf("in %d days", int(d.Hours()/24))
	case d >= time.Hour:
		return fmt.Sprintf("in %d h %d min", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("in %d min", int(math.Ceil(d.Minutes())))
	}
}

// tehranMidnight is when the next Tehran day starts (UTC+3:30, no daylight saving): when a
// trial's day opens again.
func tehranMidnight(now time.Time) time.Time {
	tehran := time.FixedZone("Tehran", 3*3600+30*60)
	local := now.In(tehran)
	return time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, tehran)
}

var tierWords = map[string]string{"fast": "fast", "everyday": "everyday", "advanced": "advanced", "frontier": "frontier", "top": "top"}

func joinTiers(tiers []string) string {
	words := make([]string, 0, len(tiers))
	for _, t := range tiers {
		if w := tierWords[t]; w != "" {
			words = append(words, w)
		}
	}
	switch len(words) {
	case 0:
		return "no"
	case 1:
		return words[0]
	default:
		return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
	}
}

// writeUsage draws the plan and the wallet as `zharf usage` shows them.
func writeUsage(w io.Writer, pal palette, host, baseURL string, b *balanceAnswer, now time.Time) {
	label := func(s string) string { return pal.dim(padRight(s, 13)) }
	limited := b.Key.SpendLimit != ""
	head := host
	if b.Plan != nil {
		head += " · " + pal.bold("ژرف‌یار "+b.Plan.title())
	}
	fmt.Fprintln(w, head)
	fmt.Fprintln(w)

	if p := b.Plan; p != nil {
		used := share(p.Spent, p.Allowance)
		ends := "month ends"
		if p.Kind == "trial" {
			ends = "trial ends"
		}
		period := "This month"
		if p.Kind == "trial" {
			period = "Trial"
		}
		fmt.Fprintf(w, "  %s %s  %s used\n", label(period), bar(pal, used), pal.bold(percent(used)))
		fmt.Fprintf(w, "  %s %s of %s ژرف used · %s left · %s %s (%s)\n", label(""), p.Spent, p.Allowance, p.Left, ends, p.EndsAt.Local().Format("Jan 2, 15:04"), until(p.EndsAt, now))
		if d := p.Today; d != nil {
			dayUsed := share(d.Spent, d.Limit)
			fmt.Fprintf(w, "  %s %s  %s used\n", label("Today"), bar(pal, dayUsed), pal.bold(percent(dayUsed)))
			fmt.Fprintf(w, "  %s %s of %s ژرف · opens again at midnight, Tehran time (%s)\n", label(""), d.Spent, d.Limit, until(tehranMidnight(now), now))
		}
		fmt.Fprintln(w)
		if p.CoversKey {
			fmt.Fprintf(w, "  %s %s models · %s\n", label("Plan covers"), joinTiers(p.Tiers), pal.dim("zharf models --plan"))
		} else {
			fmt.Fprintf(w, "  %s %s\n", label("This key"), pal.yellow("pays from the wallet: the plan covers keys made by `zharf login` or Zharf Code"))
		}
	} else if !limited && b.WalletAfterPlan != nil {
		// An older platform sends neither: it cannot say whether there is a plan.
		fmt.Fprintf(w, "  %s none · %s\n", label("Plan"), pal.dim("plans: "+baseURL+"/plans"))
	}

	if limited {
		left := zharfAmount(fmt.Sprint(math.Max(0, b.Key.SpendLimit.Float()-b.Key.Spent.Float())))
		fmt.Fprintf(w, "  %s %s  %s of %s ژرف this key may spend\n", label("Key limit"), bar(pal, share(b.Key.Spent, b.Key.SpendLimit)), b.Key.Spent, b.Key.SpendLimit)
		fmt.Fprintf(w, "  %s %s ژرف\n", label("Available"), left)
		return
	}
	wallet := b.Balance.String()
	if wallet == "" {
		wallet = b.Available.String()
	}
	fmt.Fprintf(w, "  %s %s ژرف · %s\n", label("Wallet"), pal.bold(wallet), pal.dim("top up: "+baseURL+"/wallet"))
	if b.Plan != nil && b.Plan.CoversKey && b.WalletAfterPlan != nil {
		if *b.WalletAfterPlan {
			fmt.Fprintf(w, "  %s %s %s\n", label("When used up"), pal.green("the wallet pays"), pal.dim("(zharf wallet off to stop instead)"))
		} else {
			fmt.Fprintf(w, "  %s %s %s\n", label("When used up"), "calls stop and say so", pal.dim("(zharf wallet on to continue from the wallet)"))
		}
	}
}

// ── zharf usage ────────────────────────────────────────────────────────────────────────────

const usageUsage = `Usage: zharf usage [--json] [--open]

Shows your ژرف‌یار plan as the CLI and the agents 'zharf launch' starts spend it: this month's
allowance, a trial's day, the models it covers, and your wallet. Each request's cost is on the
dashboard (` + "`--open`" + `).

Flags:
  --json    The platform's answer as JSON
  --open    Open the dashboard's usage page in the browser`

var usageFlags = []flagDef{{long: "open"}, {long: "json"}}

func cmdUsage(a *app, p parsed) error {
	if p.has("open") {
		if err := a.openBrowser(a.baseURL + "/usage"); err != nil {
			fmt.Fprintln(a.stderr, "Could not open a browser:", err)
		}
	}
	c, _, err := a.client(true)
	if err != nil {
		return err
	}
	b, err := c.balance(context.Background())
	if err != nil {
		return err
	}
	if p.has("json") {
		return encodeJSON(a.stdout, b)
	}
	writeUsage(a.stdout, a.out, a.host, a.baseURL, b, time.Now())
	return nil
}

// ── zharf wallet on|off ────────────────────────────────────────────────────────────────────

const walletUsage = `Usage: zharf wallet [on|off]
       (also: zharf extra-usage)

What happens when your ژرف‌یار plan cannot pay a call of the CLI, Zharf Code or an agent
'zharf launch' started: its allowance (or a trial's day) is used up, or the model is above
your plan.

  off   The call stops and says so (the default)
  on    The wallet pays it («ادامه با کیف پول»)

With no argument, shows which it is. The same switch is on ` + "platform.zharf.ai/plans" + `.`

func cmdWallet(a *app, p parsed) error {
	if len(p.args) > 1 {
		return usageErr("say on or off")
	}
	c, _, err := a.client(true)
	if err != nil {
		return err
	}
	ctx := context.Background()
	if len(p.args) == 1 {
		var on bool
		switch strings.ToLower(p.args[0]) {
		case "on", "yes", "true":
			on = true
		case "off", "no", "false":
			on = false
		default:
			return usageErr("say on or off, not %q", p.args[0])
		}
		if err := c.setWalletAfterPlan(ctx, on); err != nil {
			var apiErr *APIError
			if errors.As(err, &apiErr) && apiErr.Code == "not_tool_key" {
				a.printError(err)
				fmt.Fprintln(a.stderr, a.errp.dim("This key was not made by `zharf login`: sign in with `zharf login`, or use the switch at "+a.baseURL+"/plans."))
				return errQuiet
			}
			if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
				return fmt.Errorf("%s does not have this switch yet; use %s/plans", a.host, a.baseURL)
			}
			return err
		}
		writeWalletState(a, on)
		return nil
	}
	b, err := c.balance(ctx)
	if err != nil {
		return err
	}
	if b.WalletAfterPlan == nil {
		fmt.Fprintln(a.stdout, "This key cannot see the switch (it has a spending limit, or the platform is older).")
		return nil
	}
	writeWalletState(a, *b.WalletAfterPlan)
	if b.Plan == nil {
		fmt.Fprintln(a.stdout, a.out.dim("You have no plan now, so every call is paid from the wallet anyway."))
	}
	return nil
}

func writeWalletState(a *app, on bool) {
	if on {
		fmt.Fprintln(a.stdout, "Continue from wallet: "+a.out.green("on"))
		fmt.Fprintln(a.stdout, a.out.dim("When your plan cannot pay a call (used up, or a model above it), the wallet pays. `zharf wallet off` stops that."))
		return
	}
	fmt.Fprintln(a.stdout, "Continue from wallet: "+a.out.bold("off"))
	fmt.Fprintln(a.stdout, a.out.dim("When your plan cannot pay a call (used up, or a model above it), the call stops and says so. `zharf wallet on` lets the wallet pay."))
}

// ── zharf status ───────────────────────────────────────────────────────────────────────────

const statusUsage = `Usage: zharf status

The version, the platform, the key in use, your plan and your wallet in one place.`

func cmdStatus(a *app, _ parsed) error {
	pal := a.out
	row := func(label, value string) { fmt.Fprintf(a.stdout, "  %s %s\n", pal.dim(padRight(label, 12)), value) }
	fmt.Fprintf(a.stdout, "%s\n", pal.bold("zharf "+version))
	row("Platform", a.baseURL)
	c, src, err := a.client(true)
	if err != nil {
		if errors.Is(err, errNotSignedIn) || errors.Is(err, errNoKey) {
			row("Key", pal.yellow("none: run `zharf login`"))
			return nil
		}
		return err
	}
	row("Key", keyPrefix(src.Key)+" from "+src.Where)
	if prof, ok := loadProfiles()[a.host]; ok && os.Getenv("ZHARF_API_KEY") == "" {
		who := strings.TrimSpace(strings.Join(nonEmpty(prof.DisplayName, prof.Phone), " · "))
		if who != "" {
			row("Account", who)
		}
	}
	b, err := c.balance(context.Background())
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusUnauthorized {
			row("Check", pal.red("the platform rejects this key: "+apiErr.Message))
			return errQuiet
		}
		row("Check", pal.yellow("could not reach the platform: "+err.Error()))
		return nil
	}
	if p := b.Plan; p != nil {
		line := fmt.Sprintf("ژرف‌یار %s · %s used · %s of %s ژرف left", p.title(), percent(share(p.Spent, p.Allowance)), p.Left, p.Allowance)
		if !p.CoversKey {
			line += pal.yellow(" (not for this key)")
		}
		row("Plan", line)
		if p.Today != nil {
			row("Today", fmt.Sprintf("%s of %s ژرف left", p.Today.Left, p.Today.Limit))
		}
	} else if b.Key.SpendLimit == "" && b.WalletAfterPlan != nil {
		row("Plan", "none")
	}
	if b.Key.SpendLimit != "" {
		row("Key limit", fmt.Sprintf("%s of %s ژرف spent", b.Key.Spent, b.Key.SpendLimit))
	} else {
		row("Wallet", b.Balance.String()+" ژرف")
	}
	if b.WalletAfterPlan != nil && b.Plan != nil {
		state := "off: calls stop when the plan cannot pay"
		if *b.WalletAfterPlan {
			state = "on: the wallet pays what the plan cannot"
		}
		row("Wallet use", state)
	}
	return nil
}

func nonEmpty(values ...string) []string {
	out := values[:0]
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			out = append(out, v)
		}
	}
	return out
}

// ── zharf statusline: one line for Claude Code's status bar ────────────────────────────────

const statuslineUsage = `Usage: zharf statusline

One line with your plan and wallet, for Claude Code's status line ('zharf launch claude' sets
it up when you have none of your own). Reads the platform at most once a minute.`

// statusCache is what the status line last read, so Claude Code's frequent redraws cost nothing.
type statusCache struct {
	At      time.Time      `json:"at"`
	Balance *balanceAnswer `json:"balance"`
}

const statusCacheFor = time.Minute

func cmdStatusline(a *app, _ parsed) error {
	// Claude Code sends its session as JSON on stdin: the model, in its words.
	var session struct {
		Model struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"model"`
	}
	if data, err := io.ReadAll(io.LimitReader(a.stdin, 1<<20)); err == nil {
		_ = json.Unmarshal(data, &session)
	}
	model := session.Model.ID
	if model == "" {
		model = session.Model.DisplayName
	}
	b := cachedBalance(a)
	parts := []string{}
	if model != "" {
		parts = append(parts, model)
	}
	switch {
	case b == nil:
		parts = append(parts, "Zharf")
	case b.Plan != nil && b.Plan.CoversKey:
		p := b.Plan
		part := fmt.Sprintf("%s %s used", p.title(), percent(share(p.Spent, p.Allowance)))
		if p.Today != nil {
			part += fmt.Sprintf(" · today %s", percent(share(p.Today.Spent, p.Today.Limit)))
		}
		parts = append(parts, part)
		parts = append(parts, "wallet "+b.Balance.String()+" ژرف")
	default:
		parts = append(parts, "wallet "+b.Available.String()+" ژرف")
	}
	fmt.Fprintln(a.stdout, strings.Join(parts, " · "))
	return nil
}

// cachedBalance reads /v1/balance at most once a minute, from a small file beside the config.
func cachedBalance(a *app) *balanceAnswer {
	dir, err := configDir()
	var path string
	if err == nil {
		path = filepath.Join(dir, "statusline-"+strings.NewReplacer(":", "_", "/", "_").Replace(a.host)+".json")
		if data, err := os.ReadFile(path); err == nil {
			var cached statusCache
			if json.Unmarshal(data, &cached) == nil && cached.Balance != nil && time.Since(cached.At) < statusCacheFor {
				return cached.Balance
			}
		}
	}
	c, _, err := a.client(true)
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	b, err := c.balance(ctx)
	if err != nil {
		return nil
	}
	if path != "" {
		if data, err := json.Marshal(statusCache{At: time.Now(), Balance: b}); err == nil {
			_ = writePrivate(path, data)
		}
	}
	return b
}
