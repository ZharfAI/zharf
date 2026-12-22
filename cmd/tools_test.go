package cmd

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// toolPlatform is a platform with the wallet, the tools and the reports of this file's commands.
type toolPlatform struct {
	*httptest.Server
	offer    string
	payments []string // the statuses GET /v1/topup/:id answers, one after another
	bought   []string // the bodies of POST /v1/topup
	calls    []map[string]any
	answers  []string // the structured content of each POST /mcp, one after another
	reports  []string
	keys     []string // the Authorization of each report
	fetches  []string // the Authorization of each picture fetched
}

const onePixelPNG = "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"

func newToolPlatform(t *testing.T) *toolPlatform {
	t.Helper()
	p := &toolPlatform{offer: `{"open":true,"min_zharf":50,"max_zharf":180000,"bonus":null,"wallet_url":"x","amounts":[
		{"zharf":100,"total_toman":110000,"vat_toman":10000,"bonus_zharf":0},{"zharf":1000,"total_toman":1100000,"vat_toman":100000,"bonus_zharf":50}]}`}
	mux := http.NewServeMux()
	body := func(r *http.Request) string { b, _ := io.ReadAll(r.Body); return string(b) }
	mux.HandleFunc("GET /v1/topup", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, p.offer) })
	mux.HandleFunc("POST /v1/topup", func(w http.ResponseWriter, r *http.Request) {
		p.bought = append(p.bought, body(r))
		w.WriteHeader(201)
		io.WriteString(w, `{"payment":{"id":"pay-1","zharf":500,"bonus_zharf":0,"total_toman":550000,"vat_toman":50000,"status":"redirected","message_fa":null},"redirect_url":"https://bank.test/pay?token=1"}`)
	})
	mux.HandleFunc("GET /v1/topup/pay-1", func(w http.ResponseWriter, r *http.Request) {
		status := p.payments[0]
		p.payments = p.payments[1:]
		if status == "down" {
			w.WriteHeader(502)
			return
		}
		io.WriteString(w, `{"payment":{"id":"pay-1","zharf":500,"bonus_zharf":25,"total_toman":550000,"status":"`+status+`","message_fa":"لغو شد"}}`)
	})
	mux.HandleFunc("GET /v1/balance", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"currency":"ZHARF","available":"537.5","balance":"537.5","key":{"spent":"0","spend_limit":null}}`)
	})
	mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
		var call struct{ Params map[string]any }
		json.Unmarshal([]byte(body(r)), &call)
		p.calls = append(p.calls, call.Params)
		answer := p.answers[0]
		p.answers = p.answers[1:]
		if answer == "refused" {
			io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"isError":true,"content":[{"type":"text","text":"Not enough credit."}]}}`)
			return
		}
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"content":[],"structuredContent":`+strings.ReplaceAll(answer, "HOST", p.URL)+`}}`)
	})
	mux.HandleFunc("GET /made/{name}", func(w http.ResponseWriter, r *http.Request) {
		p.fetches = append(p.fetches, r.Header.Get("Authorization"))
		io.WriteString(w, onePixelPNG)
	})
	mux.HandleFunc("POST /api/app-reports", func(w http.ResponseWriter, r *http.Request) {
		p.reports = append(p.reports, body(r))
		p.keys = append(p.keys, r.Header.Get("Authorization"))
		w.WriteHeader(204)
	})
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

func toolApp(t *testing.T, p *toolPlatform, stdin string) (*app, *testIO) {
	t.Helper()
	a, tio := testApp(t, p.URL, stdin)
	tio.store.Set(hostOf(p.URL), savedKey)
	t.Chdir(t.TempDir())
	return a, tio
}

func parse(t *testing.T, defs []flagDef, args ...string) parsed {
	t.Helper()
	p, err := parseArgs(args, append(append([]flagDef{}, globalFlags...), defs...))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// ── zharf topup ─────────────────────────────────────────────────────────────────────────────

func TestTopupPaysAtTheBankAndWaits(t *testing.T) {
	p := newToolPlatform(t)
	p.payments = []string{"redirected", "down", "verifying", "paid"}
	a, tio := toolApp(t, p, "")
	if err := cmdTopup(a, parse(t, topupFlags, "۵۰۰")); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.bought, []string{`{"bonus":false,"zharf":500}`}) {
		t.Fatalf("bought %q", p.bought)
	}
	if !reflect.DeepEqual(tio.opened, []string{"https://bank.test/pay?token=1"}) {
		t.Fatalf("opened %q", tio.opened)
	}
	said := tio.stderr.String()
	for _, want := range []string{"550,000 Toman", "https://bank.test/pay?token=1", "525 ژرف was added", "now holds 537.5"} {
		if !strings.Contains(said, want) {
			t.Errorf("no %q in:\n%s", want, said)
		}
	}
}

func TestTopupAsksForTheAmount(t *testing.T) {
	p := newToolPlatform(t)
	p.offer = strings.Replace(p.offer, `"bonus":null`, `"bonus":{"tiers":[]}`, 1)
	p.payments = []string{"cancelled"}
	a, tio := toolApp(t, p, "1,000\n")
	a.inTTY = true
	err := cmdTopup(a, parse(t, topupFlags, "--no-browser"))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || !strings.Contains(apiErr.Message, "cancelled at the bank") || a.hintFor(apiErr) != "" {
		t.Fatalf("a cancelled payment: %v", err)
	}
	if !reflect.DeepEqual(p.bought, []string{`{"bonus":true,"zharf":1000}`}) || len(tio.opened) != 0 {
		t.Fatalf("bought %q, opened %q", p.bought, tio.opened)
	}
	if said := tio.stderr.String(); !strings.Contains(said, "1,100,000 Toman") || !strings.Contains(said, "+50 ژرف as a gift") {
		t.Errorf("prices:\n%s", said)
	}
}

func TestTopupBuysNothingUnasked(t *testing.T) {
	var ue *usageError
	for _, args := range [][]string{{"20"}, {"200000"}, {"12.5"}, {"many"}, {}, {"100", "200"}} {
		p := newToolPlatform(t)
		a, _ := toolApp(t, p, "")
		if err := cmdTopup(a, parse(t, topupFlags, args...)); !errors.As(err, &ue) || len(p.bought) != 0 {
			t.Errorf("%q: %v, bought %q", args, err, p.bought)
		}
	}
	p := newToolPlatform(t)
	p.offer = `{"open":false,"min_zharf":50,"max_zharf":180000,"amounts":[]}`
	a, _ := toolApp(t, p, "")
	if err := cmdTopup(a, parse(t, topupFlags, "500")); err == nil || !strings.Contains(err.Error(), "closed right now") || len(p.bought) != 0 {
		t.Errorf("closed: %v", err)
	}
	a, _ = toolApp(t, newToolPlatform(t), "\n")
	a.inTTY = true
	if err := cmdTopup(a, parse(t, topupFlags)); err != nil {
		t.Errorf("an empty line: %v", err)
	}
}

// ── zharf image ─────────────────────────────────────────────────────────────────────────────

func TestImageIsMadeAndSaved(t *testing.T) {
	p := newToolPlatform(t)
	p.answers = []string{`{"images":[{"url":"HOST/made/a.png"},{"url":"HOST/made/b.png"}],"cost_zharf":3.4}`}
	a, tio := toolApp(t, p, "")
	if err := cmdImage(a, parse(t, imageFlags, "a", "cat", "-o", "cat.png", "-n", "2", "--aspect", "16:9")); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"name": "generate_image", "arguments": map[string]any{"prompt": "a cat", "n": 2.0, "aspect_ratio": "16:9"}}
	if len(p.calls) != 1 || !reflect.DeepEqual(p.calls[0], want) {
		t.Fatalf("calls %v", p.calls)
	}
	if tio.stdout.String() != "cat-1.png\ncat-2.png\n" || !strings.Contains(tio.stderr.String(), "3.4 ژرف") {
		t.Fatalf("said %q and %q", tio.stdout, tio.stderr)
	}
	if data, _ := os.ReadFile("cat-2.png"); string(data) != onePixelPNG {
		t.Fatal("the second picture was not saved")
	}
	if strings.Join(p.fetches, "") != "" {
		t.Fatalf("the key was sent to the picture's link: %q", p.fetches)
	}
}

func TestImageWaitsForAJob(t *testing.T) {
	p := newToolPlatform(t)
	p.answers = []string{`{"job_id":"mcp_1","status":"running"}`, `{"status":"running"}`, `{"status":"succeeded","images":[{"url":"HOST/made/a.png"}]}`}
	a, tio := toolApp(t, p, "")
	if err := cmdImage(a, parse(t, imageFlags, "a cat")); err != nil {
		t.Fatal(err)
	}
	made := strings.TrimSpace(tio.stdout.String())
	if !strings.HasPrefix(made, "zharf-image-") || !strings.HasSuffix(made, ".png") || !fileExists(made) {
		t.Fatalf("saved as %q", made)
	}
	if len(p.calls) != 3 || p.calls[2]["name"] != "check_job" {
		t.Fatalf("calls %v", p.calls)
	}
}

func TestImageEditsPhotos(t *testing.T) {
	p := newToolPlatform(t)
	p.answers = []string{`{"images":[{"url":"HOST/made/a.png"}]}`}
	a, _ := toolApp(t, p, "")
	os.WriteFile("one.png", []byte(onePixelPNG), 0o600)
	os.WriteFile("two.png", []byte(onePixelPNG), 0o600)
	if err := cmdImage(a, parse(t, imageFlags, "join them", "--edit", "one.png", "-e", "two.png", "-o", "out.png")); err != nil {
		t.Fatal(err)
	}
	images := p.calls[0]["arguments"].(map[string]any)["images"].([]any)
	first := images[0].(map[string]any)
	if p.calls[0]["name"] != "edit_image" || len(images) != 2 || first["file_id"] != "one.png" || !strings.HasPrefix(first["download_url"].(string), "data:image/png;base64,") {
		t.Fatalf("call %v", p.calls[0])
	}
}

// What would be refused anyway is refused before the call that is charged.
func TestImageRefusesBeforePaying(t *testing.T) {
	p := newToolPlatform(t)
	a, _ := toolApp(t, p, "")
	os.WriteFile("mine.png", []byte("mine"), 0o600)
	os.WriteFile("notes.txt", []byte("not a picture"), 0o600)
	var ue *usageError
	for _, args := range [][]string{
		{}, {"a cat", "-o", "mine.png"}, {"a cat", "-o", filepath.Join("no", "such", "a.png")}, {"a cat", "-n", "9"}, {"x", "--edit", "notes.txt"},
	} {
		if err := cmdImage(a, parse(t, imageFlags, args...)); !errors.As(err, &ue) {
			t.Errorf("%q: %v", args, err)
		}
	}
	if err := cmdImage(a, parse(t, imageFlags, "x", "--edit", "gone.png")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing photo: %v", err)
	}
	if len(p.calls) != 0 {
		t.Fatalf("something was asked for: %v", p.calls)
	}
	p.answers = []string{"refused"}
	if err := cmdImage(a, parse(t, imageFlags, "a cat")); err == nil || !strings.Contains(err.Error(), "Not enough credit.") {
		t.Errorf("a refusal: %v", err)
	}
}

// ── Problem reports ─────────────────────────────────────────────────────────────────────────

func TestReportsHoldOnlyClosedWords(t *testing.T) {
	p := newToolPlatform(t)
	a, _ := toolApp(t, p, "")
	a.reportsOn = true
	a.noteStarted("run")
	a.noteStarted("run") // once a day
	a.noteStarted("statusline")
	a.noteFailure("launch", parsed{args: []string{"claude-code", "secret words"}}, errors.New("could not open /Users/sara/secret"))
	a.noteFailure("login", parsed{}, errDeviceDenied)
	a.noteFailure("update", parsed{}, &APIError{Status: 500, Code: "Weird Code!", Message: "secret"})
	a.noteFailure("run", parsed{}, errors.New("not reported"))
	a.noteFailure("login", parsed{}, usageErr("a typo"))
	a.sendReports()
	a.sendReports() // nothing is left to send
	if len(p.reports) != 1 || p.keys[0] != "" {
		t.Fatalf("reports %q, keys %q", p.reports, p.keys)
	}
	var sent struct {
		App     string
		Reports []report
	}
	json.Unmarshal([]byte(p.reports[0]), &sent)
	want := []report{{Event: "started"}, {Event: "agent_failed", Agent: "claude", Code: "other"}, {Event: "sign_in_failed", Code: "access_denied"}, {Event: "update_failed", Code: "refused"}}
	if sent.App != "cli" || !reflect.DeepEqual(sent.Reports, want) || strings.Contains(p.reports[0], "secret") {
		t.Fatalf("sent %s", p.reports[0])
	}
}

func TestReportsCanBeTurnedOff(t *testing.T) {
	was := version
	version = "0.4.0"
	defer func() { version = was }()
	for _, name := range []string{"CI", "DO_NOT_TRACK", "ZHARF_NO_REPORTS"} {
		t.Setenv(name, "")
	}
	if !reportsAllowed() {
		t.Fatal("reports are on for a released version")
	}
	for _, name := range []string{"CI", "DO_NOT_TRACK", "ZHARF_NO_REPORTS"} {
		t.Setenv(name, "1")
		if reportsAllowed() {
			t.Errorf("%s=1 did not turn them off", name)
		}
		t.Setenv(name, "")
	}
	version = "dev"
	if reportsAllowed() {
		t.Error("a development build reports")
	}
}
