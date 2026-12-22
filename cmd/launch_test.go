package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// launchTest signs in to a fake platform and launches an app; nothing is executed.
func launchTest(t *testing.T, args ...string) (*testIO, string, error) {
	t.Helper()
	f := newFakePlatform(t)
	a, tio := testApp(t, f.URL, "")
	tio.store.Set(hostOf(f.URL), savedKey)
	p, err := parseArgs(args, append(append([]flagDef{}, globalFlags...), launchFlags...))
	if err != nil {
		t.Fatal(err)
	}
	return tio, f.URL, cmdLaunch(a, p)
}

// claudeTools is the --mcp-config of a launch: the key is a variable, never the key itself.
func claudeTools(base string) string {
	return `{"mcpServers":{"zharf":{"headers":{"Authorization":"Bearer ${ZHARF_API_KEY}"},"type":"http","url":"` + base + `/mcp"}}}`
}

// --no-tools: the agent starts without the platform's tools. No launch ever puts the key in the
// arguments, which every program on the computer can read.
func TestLaunchTools(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	for _, name := range []string{"claude", "codex", "opencode", "qwen"} {
		for _, off := range []bool{false, true} {
			args := []string{name, "--model", "qwen3.5-9b"}
			if off {
				args = append(args, "--no-tools")
			}
			tio, base, err := launchTest(t, args...)
			if err != nil {
				t.Fatal(err)
			}
			given := strings.Join(tio.execArgs, " ")
			if strings.Contains(given, savedKey) {
				t.Fatalf("%s: the key is in the arguments", name)
			}
			has := strings.Contains(given+tio.execEnv["OPENCODE_CONFIG_CONTENT"], base+"/mcp")
			if has != (!off && name != "qwen") {
				t.Fatalf("%s off=%v: tools given: %v", name, off, has)
			}
			if said := strings.Contains(tio.stderr.String(), "from your wallet"); said == off {
				t.Fatalf("%s off=%v: %s", name, off, tio.stderr)
			}
		}
	}
}

func TestLaunchClaude(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "unrelated-key")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "unrelated-token")
	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "1")
	// Their own status line: the launch adds none (TestLaunchClaudeAddsTheStatusLineOnlyWithoutTheirOwn).
	claudeDir := t.TempDir()
	os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(`{"statusLine":{"type":"command","command":"mine"}}`), 0o600)
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	for _, name := range []string{"claude", "claude-code"} {
		tio, base, err := launchTest(t, name, "--model", "qwen3.5-9b", "--", "--resume")
		if err != nil {
			t.Fatal(err)
		}
		if tio.execPath != "/opt/test/bin/claude" || !reflect.DeepEqual(tio.execArgs, []string{"--mcp-config", claudeTools(base), "--model", "qwen3.5-9b", "--resume"}) {
			t.Fatalf("unexpected launch: %s %q", tio.execPath, tio.execArgs)
		}
		if tio.execEnv["ANTHROPIC_BASE_URL"] != base+"/anthropic" || tio.execEnv["ANTHROPIC_AUTH_TOKEN"] != savedKey ||
			tio.execEnv["ZHARF_API_KEY"] != savedKey || tio.execEnv["ANTHROPIC_API_KEY"] != "" || tio.execEnv["CLAUDE_CODE_USE_BEDROCK"] != "" {
			t.Fatal("incorrect Claude gateway environment")
		}
		if strings.Contains(tio.stderr.String()+tio.stdout.String(), savedKey) {
			t.Fatal("launcher printed the credential")
		}
	}
}

func TestLaunchCodex(t *testing.T) {
	tio, base, err := launchTest(t, "codex", "--model", "qwen3.5-9b", "--", "exec", "hi")
	if err != nil {
		t.Fatalf("%v\n%s", err, tio.stderr)
	}
	want := []string{
		"-c", `model_provider="zharf"`,
		"-c", `model="qwen3.5-9b"`,
		"-c", `model_providers.zharf.name="Zharf"`,
		"-c", `model_providers.zharf.base_url="` + base + `/v1"`,
		"-c", `model_providers.zharf.env_key="ZHARF_API_KEY"`,
		"-c", `model_providers.zharf.wire_api="responses"`,
		"-c", "model_providers.zharf.stream_max_retries=1",
		"-c", `mcp_servers.zharf.url="` + base + `/mcp"`,
		"-c", `mcp_servers.zharf.bearer_token_env_var="ZHARF_API_KEY"`,
		"-c", "mcp_servers.zharf.tool_timeout_sec=180",
		"exec", "hi",
	}
	if tio.execPath != "/opt/test/bin/codex" || !reflect.DeepEqual(tio.execArgs, want) {
		t.Fatalf("exec %s %q", tio.execPath, tio.execArgs)
	}
	if tio.execEnv["ZHARF_API_KEY"] != savedKey {
		t.Fatal("ZHARF_API_KEY not passed")
	}
	if len(tio.execEnv) <= 1 || len(tio.execEnv) < len(os.Environ())/2 {
		t.Fatal("the rest of the environment should be inherited")
	}
}

func TestLaunchQwen(t *testing.T) {
	tio, base, err := launchTest(t, "qwen", "-m", "gpt-5-mini:latest")
	if err != nil {
		t.Fatal(err)
	}
	if len(tio.execArgs) != 0 || tio.execEnv["OPENAI_API_KEY"] != savedKey || tio.execEnv["OPENAI_BASE_URL"] != base+"/v1" || tio.execEnv["OPENAI_MODEL"] != "gpt-5-mini" {
		t.Fatalf("args %q env %v", tio.execArgs, tio.execEnv)
	}
}

func TestLaunchHermes(t *testing.T) {
	// The fake platform is on 127.0.0.1, and Hermes sends no key to an IP address.
	if _, _, err := launchTest(t, "hermes", "-m", "qwen3.5-9b"); err == nil || !strings.Contains(err.Error(), "named host") {
		t.Fatalf("want a refusal for an IP base URL, got %v", err)
	}
	for base, want := range map[string]string{
		"https://platform.zharf.ai/v1": "ZHARF_API_KEY",
		"https://api.deepseek.com/v1":  "DEEPSEEK_API_KEY",
		"http://localhost:8080/v1":     "",
	} {
		if got := hermesKeyVar(base); got != want {
			t.Errorf("%s: %q, want %q", base, got, want)
		}
	}
	p := &launchPlan{env: map[string]string{}}
	if err := planHermes(nil, p, "deepseek-v4-flash", "https://platform.zharf.ai/v1", "zk-k"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.args, []string{"--provider", "custom", "-m", "deepseek-v4-flash"}) || p.env["CUSTOM_BASE_URL"] != "https://platform.zharf.ai/v1" || p.env["ZHARF_API_KEY"] != "zk-k" {
		t.Fatalf("hermes plan %+v", p)
	}
}

// Hermes 1.0 asks for its setup unless a provider variable is set. The one zharf sets must never be
// the platform's address: Hermes would send the person's own OPENAI_API_KEY there.
func TestLaunchHermesPassesItsFirstRunCheck(t *testing.T) {
	const platform = "https://platform.zharf.ai/v1"
	for _, c := range []struct{ name, base, key, want string }{
		{"nothing set", "", "", "https://api.openai.com/v1"},
		{"their own address", "https://proxy.example/v1", "", ""},
		{"their own OpenAI key", "", "sk-theirs", ""},
	} {
		t.Setenv("OPENAI_BASE_URL", c.base)
		t.Setenv("OPENAI_API_KEY", c.key)
		p := &launchPlan{env: map[string]string{}}
		if err := planHermes(nil, p, "deepseek-v4.1-flash", platform, "zk-k"); err != nil {
			t.Fatal(err)
		}
		if got := p.env["OPENAI_BASE_URL"]; got != c.want {
			t.Errorf("%s: OPENAI_BASE_URL %q, want %q", c.name, got, c.want)
		}
		if _, set := p.env["OPENAI_API_KEY"]; set {
			t.Errorf("%s: OPENAI_API_KEY was changed", c.name)
		}
		if p.env["CUSTOM_BASE_URL"] != platform {
			t.Errorf("%s: CUSTOM_BASE_URL %q", c.name, p.env["CUSTOM_BASE_URL"])
		}
	}
}

func TestLaunchOpenCode(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	tio, base, err := launchTest(t, "opencode", "--model", "qwen3.5-9b", "--", "run", "hi")
	if err != nil {
		t.Fatalf("%v\n%s", err, tio.stderr)
	}
	if tio.execPath != "/opt/test/bin/opencode" || !reflect.DeepEqual(tio.execArgs, []string{"run", "hi"}) {
		t.Fatalf("exec %s %q", tio.execPath, tio.execArgs)
	}
	if tio.execEnv["ZHARF_API_KEY"] != savedKey {
		t.Fatal("ZHARF_API_KEY not passed")
	}
	want := `{"$schema":"https://opencode.ai/config.json","mcp":{"servers":{"zharf":{"headers":{"Authorization":"Bearer {env:ZHARF_API_KEY}"},"oauth":false,"type":"remote","url":"` + base + `/mcp"}}},"model":"zharf/qwen3.5-9b","providers":{"zharf":{"env":["ZHARF_API_KEY"],"models":{"qwen3.5-9b":{"name":"qwen3.5-9b"}},"name":"Zharf","package":"@opencode/ai/providers/openai-compatible","settings":{"baseURL":"` + base + `/v1"}}}}`
	if got := tio.execEnv["OPENCODE_CONFIG_CONTENT"]; got != want {
		t.Fatalf("OPENCODE_CONFIG_CONTENT:\n got %s\nwant %s", got, want)
	}
	if strings.Contains(tio.execEnv["OPENCODE_CONFIG_CONTENT"], savedKey) {
		t.Fatal("the key must not be in the config")
	}
	// Nothing is written to OpenCode's own config.
	entries, _ := os.ReadDir(xdg)
	if len(entries) != 0 {
		t.Fatalf("wrote into the config folder: %v", entries)
	}
}

func TestLaunchOpenCodeOneIsRefused(t *testing.T) {
	f := newFakePlatform(t)
	a, tio := testApp(t, f.URL, "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	tio.store.Set(hostOf(f.URL), savedKey)
	tio.version = "1.19.6"
	err := cmdLaunch(a, parsed{flags: map[string]string{"model": "qwen3.5-9b"}, args: []string{"opencode"}})
	if err == nil || !strings.Contains(err.Error(), "OpenCode 2") || tio.execPath != "" {
		t.Fatalf("OpenCode 1: %v", err)
	}
}

func TestLaunchRefusals(t *testing.T) {
	var ue *usageError
	if _, _, err := launchTest(t, "codex"); !errors.As(err, &ue) {
		t.Fatalf("no model: %v", err)
	}
	if _, _, err := launchTest(t, "openclaw", "-m", "qwen3.5-9b"); err == nil || !strings.Contains(err.Error(), "zharf serve") {
		t.Fatalf("openclaw: %v", err)
	}
	if _, _, err := launchTest(t, "codex", "-m", "flux-image"); err == nil || !strings.Contains(err.Error(), "type image") {
		t.Fatalf("image model: %v", err)
	}
	if tio, _, err := launchTest(t, "codex", "-m", "no-such"); !errors.Is(err, errQuiet) || tio.execPath != "" {
		t.Fatalf("unknown model: %v", err)
	}

	// Not installed: print the install command, exit 1, run nothing.
	f := newFakePlatform(t)
	a, tio := testApp(t, f.URL, "")
	tio.store.Set(hostOf(f.URL), savedKey)
	tio.installed["qwen"] = false
	err := cmdLaunch(a, parsed{flags: map[string]string{"model": "qwen3.5-9b"}, args: []string{"qwen"}})
	if !errors.Is(err, errQuiet) || tio.execPath != "" || !strings.Contains(tio.stderr.String(), "npm install -g @qwen-code/qwen-code@latest") {
		t.Fatalf("not installed: %v\n%s", err, tio.stderr)
	}

	// No app: the list, with what is installed.
	if err := cmdLaunch(a, parsed{flags: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	out := tio.stdout.String()
	if !strings.Contains(out, "codex") || !strings.Contains(out, "/opt/test/bin/codex") || !strings.Contains(out, "not installed") {
		t.Fatalf("list:\n%s", out)
	}
}
