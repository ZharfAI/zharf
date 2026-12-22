package cmd

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// planPlatform is a platform with a plan: GET /v1/balance, PUT /v1/plan/tools, GET /api/plans,
// and the model list the other tests use.
type planPlatform struct {
	*httptest.Server
	mu      sync.Mutex
	balance string
	wallet  bool
	reads   int
}

const trialBalance = `{"currency":"ZHARF","available":"0","balance":"0",
 "key":{"spent":"0","spend_limit":null,"client":"cli"},
 "plan":{"id":"plus","name":"پلاس","kind":"trial","size":null,"covers_key":true,"tiers":["fast","everyday","advanced"],
         "allowance":"112","spent":"38.08","left":"73.92","starts_at":"2026-12-09T08:00:00Z","ends_at":"2026-12-16T08:00:00Z",
         "today":{"limit":"16","spent":"6.4","left":"9.6"}},
 "wallet_after_plan":%s}`

func newPlanPlatform(t *testing.T, balance string) *planPlatform {
	t.Helper()
	f := &planPlatform{balance: balance}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, fakeCatalogue)
	})
	mux.HandleFunc("GET /api/plans", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"on":true,"models":{"qwen3.5-9b":"fast","gpt-5-mini":"everyday","poor-model":"frontier"}}`)
	})
	mux.HandleFunc("GET /v1/balance", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+savedKey {
			w.WriteHeader(401)
			io.WriteString(w, `{"error":{"message":"Invalid or revoked API key.","message_fa":"کلید پیدا نشد.","type":"authentication_error","code":"bad_key"}}`)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.reads++
		body := f.balance
		if strings.Contains(body, "%s") {
			body = strings.Replace(body, "%s", map[bool]string{true: "true", false: "false"}[f.wallet], 1)
		}
		io.WriteString(w, body)
	})
	mux.HandleFunc("PUT /v1/plan/tools", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			WalletAfterPlan *bool `json:"wallet_after_plan"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if body.WalletAfterPlan == nil {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"message":"Send wallet_after_plan.","message_fa":"…","type":"invalid_request_error","code":"bad_switch"}}`)
			return
		}
		f.mu.Lock()
		f.wallet = *body.WalletAfterPlan
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]bool{"wallet_after_plan": *body.WalletAfterPlan})
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func planApp(t *testing.T, f *planPlatform, stdin string) (*app, *testIO) {
	t.Helper()
	a, tio := testApp(t, f.URL, stdin)
	tio.store.Set(hostOf(f.URL), savedKey)
	return a, tio
}

func TestUsageDrawsThePlanTheTrialsDayAndTheWallet(t *testing.T) {
	f := newPlanPlatform(t, trialBalance)
	a, tio := planApp(t, f, "")
	if err := cmdUsage(a, parsed{}); err != nil {
		t.Fatalf("%v\n%s", err, tio.stderr)
	}
	out := tio.stdout.String()
	for _, want := range []string{
		"ژرف‌یار Plus trial",
		"Trial", "34% used", "38.08 of 112 ژرف used · 73.92 left",
		"Today", "40% used", "6.4 of 16 ژرف", "midnight, Tehran time",
		"Plan covers", "fast, everyday and advanced models",
		"Wallet", "0 ژرف",
		"calls stop and say so", "zharf wallet on",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("usage lacks %q:\n%s", want, out)
		}
	}
	// 34% of a 30-cell bar is 10 cells.
	if !strings.Contains(out, strings.Repeat("█", 10)+strings.Repeat("░", 20)) {
		t.Errorf("the month's bar is not 10 of 30:\n%s", out)
	}
}

func TestUsageWithoutAPlanAndForALimitedKey(t *testing.T) {
	f := newPlanPlatform(t, `{"currency":"ZHARF","available":"25","balance":"25","key":{"spent":"0","spend_limit":null},"plan":null,"wallet_after_plan":false}`)
	a, tio := planApp(t, f, "")
	if err := cmdUsage(a, parsed{}); err != nil {
		t.Fatal(err)
	}
	if out := tio.stdout.String(); !strings.Contains(out, "Plan") || !strings.Contains(out, "none") || !strings.Contains(out, "25 ژرف") || strings.Contains(out, "zharf wallet on") {
		t.Errorf("no-plan usage:\n%s", out)
	}
	// An older platform sends no plan and no switch: it cannot say there is no plan.
	f.balance = `{"currency":"ZHARF","available":"25","balance":"25","key":{"spent":"0","spend_limit":null}}`
	a, tio = planApp(t, f, "")
	if err := cmdUsage(a, parsed{}); err != nil {
		t.Fatal(err)
	}
	if out := tio.stdout.String(); strings.Contains(out, "none") || !strings.Contains(out, "25 ژرف") {
		t.Errorf("older-platform usage:\n%s", out)
	}
	// A key with a spending limit.
	f.balance = `{"currency":"ZHARF","available":"2.5","balance":null,"key":{"spent":"1.5","spend_limit":"4"}}`
	a, tio = planApp(t, f, "")
	if err := cmdUsage(a, parsed{}); err != nil {
		t.Fatal(err)
	}
	if out := tio.stdout.String(); !strings.Contains(out, "Key limit") || !strings.Contains(out, "1.5 of 4 ژرف") || !strings.Contains(out, "Available") || strings.Contains(out, "Wallet") {
		t.Errorf("limited-key usage:\n%s", out)
	}
}

func TestWalletSwitch(t *testing.T) {
	f := newPlanPlatform(t, trialBalance)
	a, tio := planApp(t, f, "")
	if err := cmdWallet(a, parsed{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tio.stdout.String(), "Continue from wallet: off") {
		t.Errorf("state: %s", tio.stdout)
	}
	a, tio = planApp(t, f, "")
	if err := cmdWallet(a, parsed{args: []string{"on"}}); err != nil {
		t.Fatal(err)
	}
	if !f.wallet || !strings.Contains(tio.stdout.String(), "Continue from wallet: on") {
		t.Errorf("on: %v %s", f.wallet, tio.stdout)
	}
	a, tio = planApp(t, f, "")
	if err := cmdUsage(a, parsed{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tio.stdout.String(), "the wallet pays") {
		t.Errorf("usage after on:\n%s", tio.stdout)
	}
	a, _ = planApp(t, f, "")
	if err := cmdWallet(a, parsed{args: []string{"maybe"}}); err == nil {
		t.Error("a word other than on or off should be refused")
	}
	if c := findCommand("extra-usage"); c == nil || c.name != "wallet" {
		t.Error("extra-usage should be the wallet command")
	}
}

func TestModelsPlanKeepsTheModelsThePlanCovers(t *testing.T) {
	f := newPlanPlatform(t, trialBalance)
	a, tio := planApp(t, f, "")
	if err := cmdModels(a, parsed{flags: map[string]string{"plan": "true", "json": "true"}}); err != nil {
		t.Fatalf("%v\n%s", err, tio.stderr)
	}
	var models []Model
	if err := json.Unmarshal(tio.stdout.Bytes(), &models); err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	// poor-model is frontier (above Plus); the others are on no plan.
	if !reflect.DeepEqual(ids, []string{"gpt-5-mini", "qwen3.5-9b"}) && !reflect.DeepEqual(ids, []string{"qwen3.5-9b", "gpt-5-mini"}) {
		t.Errorf("covered models: %v", ids)
	}
}

func TestStatusShowsKeyPlanAndWallet(t *testing.T) {
	f := newPlanPlatform(t, trialBalance)
	a, tio := planApp(t, f, "")
	if err := cmdStatus(a, parsed{}); err != nil {
		t.Fatal(err)
	}
	out := tio.stdout.String()
	for _, want := range []string{"zharf ", "Platform", f.URL, "Key", "ژرف‌یار Plus trial · 34% used · 73.92 of 112 ژرف left", "Today", "9.6 of 16 ژرف left", "Wallet", "Wallet use", "off"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, savedKey) {
		t.Fatal("status printed the whole key")
	}
}

func TestStatuslineIsOneLineAndReadsThePlatformOnceAMinute(t *testing.T) {
	f := newPlanPlatform(t, trialBalance)
	a, tio := planApp(t, f, "")
	for i := 0; i < 3; i++ {
		a.stdin = strings.NewReader(`{"model":{"id":"claude-sonnet-5.5","display_name":"Sonnet"}}`)
		tio.stdout.Reset()
		if err := cmdStatusline(a, parsed{}); err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(tio.stdout.String()); got != "claude-sonnet-5.5 · Plus trial 34% used · today 40% · wallet 0 ژرف" {
			t.Errorf("status line: %q", got)
		}
	}
	if f.reads != 1 {
		t.Errorf("the platform was read %d times; the cache should answer within a minute", f.reads)
	}
}

func TestLaunchClaudeAddsTheStatusLineOnlyWithoutTheirOwn(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	tio, base, err := launchTest(t, "claude", "--model", "qwen3.5-9b", "--no-tools")
	if err != nil {
		t.Fatal(err)
	}
	if len(tio.execArgs) != 4 || tio.execArgs[2] != "--settings" || !strings.Contains(tio.execArgs[3], `statusline"`) {
		t.Fatalf("args: %q", tio.execArgs)
	}
	if tio.execEnv["ZHARF_BASE_URL"] != base {
		t.Error("the status line must ask the same platform")
	}
	os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"statusLine":{"type":"command","command":"mine"}}`), 0o600)
	tio, _, err = launchTest(t, "claude", "--model", "qwen3.5-9b", "--no-tools")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(tio.execArgs, []string{"--model", "qwen3.5-9b"}) {
		t.Fatalf("their own status line was replaced: %q", tio.execArgs)
	}
}

func TestPlanHints(t *testing.T) {
	a, _ := testApp(t, "https://platform.zharf.ai", "")
	if h := a.hintFor(&APIError{Status: 403, Code: "plan_tier_locked"}); !strings.Contains(h, "zharf models --plan") || !strings.Contains(h, "zharf wallet on") {
		t.Errorf("tier hint: %s", h)
	}
	if h := a.hintFor(&APIError{Status: 402, Code: "trial_daily_used"}); !strings.Contains(h, "zharf wallet on") {
		t.Errorf("trial hint: %s", h)
	}
	if got := tehranMidnight(time.Date(2026, 12, 9, 20, 29, 0, 0, time.UTC)); !got.Equal(time.Date(2026, 12, 9, 20, 30, 0, 0, time.UTC)) {
		t.Errorf("Tehran midnight: %v", got)
	}
}
