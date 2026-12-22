# `zharf launch`: coding agents on ژرف models

`zharf launch <app> --model <id>` starts a coding agent with platform.zharf.ai as its model
provider, your saved key, and the model you pick. zharf then replaces itself with the app, so
the app owns the terminal; anything after `--` goes to the app.

```bash
zharf launch                                   # the apps, and which are installed
zharf launch codex --model gpt-5-mini
zharf launch opencode -m qwen3.5-plus
zharf launch qwen -m qwen3.5-plus
zharf launch hermes -m deepseek-v4-flash -- --yolo
```

zharf checks that the model exists and is a text model before it starts anything. If the app
is not installed, it prints the install command and exits with status 1.

## Picture, voice, music and video tools

Claude Code, Codex and OpenCode also get the platform's MCP server (`https://platform.zharf.ai/mcp`)
for the run, under the name `zharf`, so you can ask the agent for an image, a voice-over, a
transcript, music or a video. Each one it makes is paid from your wallet, never your plan. The agent
asks before it uses a tool as your own settings for it say, so with approvals turned off it spends
without asking. `--no-tools` starts the agent without them.

The key is never in the arguments, which every program on the computer can read: each app fills it in
from `ZHARF_API_KEY`. Qwen Code (0.31) sends such a variable as it is written, and Hermes takes MCP
servers from its own `config.yaml` only, so these two get none; ask them to run `zharf image`.

## What each app gets

### Claude Code (`claude`)

Run `zharf login` once, then choose a model:

```bash
zharf launch claude --model glm-5.4
```

Zharf starts the installed `claude` executable with `--model` and `--mcp-config` (the tools above), sets the Messages base URL to
`/anthropic` on your configured platform, and supplies your Zharf key in the child environment.
Additional Claude Code arguments go after `--`.

Claude Code's `/usage` reads Anthropic's own subscriptions only. So when neither your Claude Code
settings (`~/.claude/settings.json`, or `CLAUDE_CONFIG_DIR`) nor the project's set a status line,
the launch adds one with `--settings`: `zharf statusline`, which shows the model, your ژرف‌یار plan
(the month used, a trial's day) and your wallet, reading the platform at most once a minute.
Your own status line is never replaced.

Install: `npm install -g @anthropic-ai/claude-code`

### Codex CLI (`codex`)

Only command-line overrides; `~/.codex/config.toml` is not touched:

```
codex -c model_provider="zharf" \
      -c model="<id>" \
      -c model_providers.zharf.name="Zharf" \
      -c model_providers.zharf.base_url="https://platform.zharf.ai/v1" \
      -c model_providers.zharf.env_key="ZHARF_API_KEY" \
      -c model_providers.zharf.wire_api="responses" \
      -c model_providers.zharf.stream_max_retries=1 \
      -c mcp_servers.zharf.url="https://platform.zharf.ai/mcp" \
      -c mcp_servers.zharf.bearer_token_env_var="ZHARF_API_KEY" \
      -c mcp_servers.zharf.tool_timeout_sec=180 \
      [your arguments]
```

with `ZHARF_API_KEY` set in its environment. Codex speaks the Responses API, which the
platform serves at `/v1/responses`.

`stream_max_retries=1`: a refusal that trying again cannot change (your plan used up, an empty
wallet) is said after one retry instead of six; the platform already retries the model itself.
Codex's `/status` shows limits only for ChatGPT sign-ins (checked with Codex 0.174.0), so your
ژرف‌یار plan and wallet are in `zharf usage`. The platform does send them in the headers Codex
records as its rate limits, which apps that drive Codex (Zharf Code) can show.

Install: `npm install -g @openai/codex`

### OpenCode (`opencode`)

OpenCode 2 reads one more config source from the `OPENCODE_CONFIG_CONTENT` variable, after
your global and project `opencode.json`. zharf puts the provider and the model there for this
run only:

```json
{
  "providers": {
    "zharf": {
      "name": "Zharf",
      "env": ["ZHARF_API_KEY"],
      "package": "@opencode/ai/providers/openai-compatible",
      "settings": { "baseURL": "https://platform.zharf.ai/v1" },
      "models": { "<id>": { "name": "<id>" } }
    }
  },
  "model": "zharf/<id>",
  "mcp": {
    "servers": {
      "zharf": {
        "type": "remote",
        "url": "https://platform.zharf.ai/mcp",
        "oauth": false,
        "headers": { "Authorization": "Bearer {env:ZHARF_API_KEY}" }
      }
    }
  }
}
```

- No file is changed. Your own providers and settings still load; for this run the model is
  `zharf/<id>`.
- The key is not in the config: OpenCode reads it from `ZHARF_API_KEY`, which zharf sets for
  the run.
- To use the same setup without zharf, add the JSON above to your `opencode.json` and export
  `ZHARF_API_KEY`.
- OpenCode 1 is refused; upgrade with the command below.

`OPENCODE_CONFIG_CONTENT` is read by OpenCode 2.4 but not yet described in its documentation.
If a later OpenCode drops it, the model picker will not list `zharf`; use the JSON above in
`opencode.json` instead.

Install: `curl -fsSL https://opencode.ai/v2/install | bash` (or `npm install -g @opencode/cli`)

### Qwen Code (`qwen`)

Environment only:

```
OPENAI_API_KEY=<your key>
OPENAI_BASE_URL=https://platform.zharf.ai/v1
OPENAI_MODEL=<id>
qwen [your arguments]
```

Install: `npm install -g @qwen-code/qwen-code@latest`

### Hermes Agent (`hermes`)

Hermes's built-in `custom` provider, with no change to `~/.hermes/config.yaml`:

```
CUSTOM_BASE_URL=https://platform.zharf.ai/v1
ZHARF_API_KEY=<your key>
hermes --provider custom -m <id> [your arguments]
```

For a custom endpoint Hermes sends the key it finds in `<VENDOR>_API_KEY`, the vendor being
taken from the host name (`platform.zharf.ai` → `ZHARF_API_KEY`). Hermes loads `~/.hermes/.env`
over the environment, so a `CUSTOM_BASE_URL` or `ZHARF_API_KEY` set there wins.

Hermes 1.0 opens its setup instead of a chat until it finds a provider, and `CUSTOM_BASE_URL` does
not count. So when neither `OPENAI_BASE_URL` nor `OPENAI_API_KEY` is set, zharf also sets
`OPENAI_BASE_URL=https://api.openai.com/v1`, the address Hermes assumes anyway. Requests still go
to `CUSTOM_BASE_URL`. It is never the platform's address: Hermes sends `OPENAI_API_KEY` to the
host `OPENAI_BASE_URL` names, and your OpenAI key must not go anywhere but OpenAI.

Install: `curl -fsSL https://hermes-agent.nousresearch.com/install.sh | bash`

## Apps that are not launched

### OpenClaw

OpenClaw runs its models in a long-lived Gateway service, so a one-off launch cannot point it
at another provider. Add zharf as a provider in `~/.openclaw/openclaw.json`, in the format
OpenClaw documents for OpenAI-compatible endpoints, with `zharf serve` running:

```json5
{
  agents: { defaults: { model: { primary: "zharf/qwen3.5-plus" } } },
  models: {
    mode: "merge",
    providers: {
      zharf: {
        baseUrl: "http://127.0.0.1:11434/v1",
        apiKey: "zharf-serve",          // any value: zharf serve sends your key
        api: "openai-completions",
        models: [{ id: "qwen3.5-plus", name: "Qwen 3.5 Plus" }]
      }
    }
  }
}
```

Then restart the Gateway.

## Adding an app

An app is one entry in `launchApps()` in `cmd/launch.go`: its binary name, an install command,
and a function that fills in the arguments and environment. Add a test in
`cmd/launch_test.go` that pins the exact command line and environment, and a section here.
