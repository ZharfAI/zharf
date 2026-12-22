package cmd

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const versionUsage = `Usage: zharf version

Prints the version.

Problem reports: once a day in use, and when a sign-in, an update or 'zharf launch' fails, zharf
tells the platform its version, the operating system and processor type, the agent's name and a
short code for the cause, such as "network". Never a prompt, an answer, a file or its name, a path,
a command line or the text of an error. When you are signed in the report carries your key, so
support can see what went wrong. ZHARF_NO_REPORTS=1 turns them off, and so do DO_NOT_TRACK=1 and CI.`

// report is one line of POST /api/app-reports. Its words come from closed lists the platform
// keeps too (src/toolSupport.ts there), so an error's own text can never be sent.
type report struct {
	Event string `json:"event"`
	Agent string `json:"agent,omitempty"`
	Code  string `json:"code,omitempty"`
}

// A report is worth a moment at most: it must never be what a person waits for.
const reportTimeout = 1500 * time.Millisecond

var reportCode = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)

func saysYes(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "", "0", "false", "no", "off":
		return false
	}
	return true
}

func reportsAllowed() bool {
	return version != "dev" && !saysYes("ZHARF_NO_REPORTS") && !saysYes("DO_NOT_TRACK") && !saysYes("CI")
}

func (a *app) report(r report) {
	if !a.reportsOn {
		return
	}
	if r.Code != "" && !reportCode.MatchString(r.Code) {
		r.Code = "other"
	}
	a.reports = append(a.reports, r)
}

// noteStarted reports this version once a day, on the commands a person types. The day is written
// down first, so a platform that cannot be reached is not tried again at every command.
func (a *app) noteStarted(command string) {
	if !a.reportsOn || command == "statusline" || command == "version" {
		return
	}
	dir, err := configDir()
	if err != nil {
		return
	}
	path := filepath.Join(dir, "reported")
	today := version + " " + time.Now().UTC().Format("2006-01-02")
	if data, err := os.ReadFile(path); err == nil && string(data) == today {
		return
	}
	if os.MkdirAll(dir, 0o700) != nil || os.WriteFile(path, []byte(today), 0o600) != nil {
		return
	}
	a.report(report{Event: "started"})
}

// noteFailure reports a failed sign-in, update or launch. A mistake in how a command was typed, a
// stop with Ctrl+C and a missing sign-in are not failures of zharf.
func (a *app) noteFailure(command string, p parsed, err error) {
	event := map[string]string{"login": "sign_in_failed", "update": "update_failed", "launch": "agent_failed"}[command]
	var ue *usageError
	if err == nil || event == "" || errors.As(err, &ue) || errors.Is(err, errQuiet) || errors.Is(err, errCancelled) ||
		errors.Is(err, context.Canceled) || errors.Is(err, errNotSignedIn) {
		return
	}
	r := report{Event: event, Code: failureCode(err)}
	if command == "launch" && len(p.args) > 0 {
		for _, app := range launchApps() {
			if app.name == strings.TrimSuffix(strings.ToLower(p.args[0]), "-code") {
				r.Agent = app.name
			}
		}
	}
	a.report(r)
}

func failureCode(err error) string {
	var apiErr *APIError
	var netErr *NetworkError
	switch {
	case errors.Is(err, errDeviceDenied):
		return "access_denied"
	case errors.Is(err, errDeviceExpired):
		return "expired"
	case errors.As(err, &apiErr):
		if reportCode.MatchString(apiErr.Code) {
			return apiErr.Code
		}
		return "refused"
	case errors.As(err, &netErr), errors.Is(err, context.DeadlineExceeded):
		return "network"
	case errors.Is(err, os.ErrPermission):
		return "permission"
	}
	return "other"
}

// sendReports sends what this run noted, once, and says nothing if it cannot.
func (a *app) sendReports() {
	if len(a.reports) == 0 {
		return
	}
	if a.usedKey == "" {
		// A command that needs no key: the environment's is at hand, the keychain is left alone.
		if src, err := findKey(nil, a.host); err == nil {
			a.usedKey = src.Key
		}
	}
	body := map[string]any{"app": "cli", "version": version, "os": runtime.GOOS, "arch": runtime.GOARCH, "reports": a.reports}
	a.reports = nil
	ctx, cancel := context.WithTimeout(context.Background(), reportTimeout)
	defer cancel()
	c := &Client{BaseURL: a.baseURL, HTTP: a.httpc, Key: a.usedKey}
	if resp, err := c.do(ctx, http.MethodPost, "/api/app-reports", body, c.Key != "", nil); err == nil {
		resp.Body.Close()
	}
}
