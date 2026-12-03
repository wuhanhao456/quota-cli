# quota-cli setup

All steps run on the machine where `quota` runs (the Hermes host). Credentials stay in each
tool's own files; `quota` only reads them.

## Binary

Linux / macOS / Git Bash, into `~/.local/bin`:

```bash
curl -fsSL https://raw.githubusercontent.com/wuhanhao456/quota-cli/main/skills/quota-usage/scripts/install.sh | bash
# a specific release:
curl -fsSL https://raw.githubusercontent.com/wuhanhao456/quota-cli/main/skills/quota-usage/scripts/install.sh | QUOTA_VERSION=v0.1.0 bash
```

Windows PowerShell, into `%LOCALAPPDATA%\Programs\quota` (added to the user PATH):

```powershell
irm https://raw.githubusercontent.com/wuhanhao456/quota-cli/main/skills/quota-usage/scripts/install.ps1 | iex
```

The same scripts ship inside the skill under `scripts/`.

Without a release (or on an unsupported platform), build from source with Go 1.24+:

```bash
go install github.com/wuhanhao456/quota-cli/cmd/quota@latest   # binary lands in ~/go/bin
```

Make sure the install directory is on `PATH` for the Hermes process, not just your shell
(for a systemd service, add `Environment=PATH=...` or use an absolute path).

## Claude (Pro / Max subscription)

1. Install Claude Code: `npm install -g @anthropic-ai/claude-code`.
2. Run `claude`, then `/login` and choose the Claude subscription account. On a headless server
   it prints a URL; open it in any browser and paste the code back.
3. Check: `~/.claude/.credentials.json` exists. `CLAUDE_CONFIG_DIR` moves it if you set one.

Notes:
- The access token expires every few hours. Claude Code refreshes it when it runs, so on a
  server that rarely uses Claude Code, run `claude -p hi` (e.g. from cron) before checking.
- Tokens from `claude setup-token` usually lack the `user:profile` scope that the usage
  endpoint needs; prefer the interactive login. `CLAUDE_OAUTH_TOKEN` overrides the file if needed.
- macOS keeps the token in Keychain, so there set `CLAUDE_OAUTH_TOKEN` yourself.

## ChatGPT (Plus / Pro / Team via Codex)

1. Install the Codex CLI: `npm install -g @openai/codex`.
2. `codex login` and sign in with ChatGPT (not an API key). On a headless server use
   `codex login --device-auth` and finish in a browser.
3. Check: `~/.codex/auth.json` contains a `tokens` object. `CODEX_HOME` moves it.

If you get HTTP 401, run any `codex` command once so it refreshes the token.

## Command Code

Either log in with the CLI:

```bash
npm install -g command-code   # provides `cmd`
cmd login
```

or create an API key in Command Code settings and expose it to Hermes as
`COMMANDCODE_API_KEY` (in `~/.hermes/.env`). Organization keys are detected automatically.

## Ollama Cloud

1. Create a key at https://ollama.com/settings/keys.
2. Put it in `~/.hermes/.env` as `OLLAMA_API_KEY=...` (or run `hermes setup`). Hermes passes
   it through to the terminal because this skill declares it.

Legacy Pro/Max plans show session and weekly percentages; current plans show the monthly
included allowance. Both come from the same key.

## OpenCode Go

Either log in with opencode on the Hermes machine:

```bash
npm install -g opencode-ai
opencode auth login        # choose "OpenCode Go" and paste the key from https://opencode.ai/auth
```

`quota` reads the key from opencode's data dir (`~/.local/share/opencode/opencode.db`, or
`auth.json` there on older opencode; `$XDG_DATA_HOME/opencode` if set, and `OPENCODE_DB`
is honored). A Go key is preferred over a Zen key when both exist.

Or put the key in `~/.hermes/.env` as `OPENCODE_API_KEY=...`. The usage shows 5-hour, weekly
and monthly percentages; OpenCode Go does not report dollar amounts. Zen pay-as-you-go balance
is not covered.

## Antigravity (反重力)

Google Antigravity has no public usage API. `quota` reads the quota from what is already signed in
on the Hermes machine, in this order:

1. **A running Antigravity app or IDE** (desktop): its local language server answers on 127.0.0.1.
   Nothing to configure; just keep Antigravity open and signed in.
2. **The `agy` CLI** (works on a headless Ubuntu server): install the Antigravity CLI from
   https://antigravity.google, run `agy` once in a terminal as the Hermes user and sign in with
   Google. `quota` then runs `agy -p /usage --output-format json` (agy 1.1.11 or later), which
   does not send a model prompt or use quota. Set `ANTIGRAVITY_CLI_PATH=/path/to/agy` in
   `~/.hermes/.env` if `agy` is not on PATH. This start-up can take 10–60 s.

`ANTIGRAVITY_SOURCE=local` or `ANTIGRAVITY_SOURCE=cli` restricts it to one of the two.
The windows are the two pools shown in Antigravity's Model Quota page: `Gemini` and
`Claude + GPT`, each with a 5-hour and a weekly limit (Starter plans may only have weekly).
The `agy` report has no account email or plan name.

## Troubleshooting

| Error text | Fix |
| --- | --- |
| `no Claude Code login found` | Log in to Claude Code as above, as the same OS user Hermes runs as. |
| `Claude Code token expired` | Run `claude -p hi`, then retry. |
| `no Codex CLI login found` / `has no ChatGPT tokens` | `codex login` with a ChatGPT account. |
| `HTTP 401 (credentials rejected or expired)` | Re-run that tool's CLI or log in again. |
| `set OLLAMA_API_KEY` | Add the key to `~/.hermes/.env`. |
| `no OpenCode Go key found` | `opencode auth login` (OpenCode Go) or set `OPENCODE_API_KEY`. |
| `no OpenCode Go usage in the response` | The key's workspace has no Go subscription; use a key from the subscribed workspace. |
| `Antigravity is not running and the agy CLI was not found` | Install `agy` and sign in once, or set `ANTIGRAVITY_CLI_PATH`. |
| `agy usage report failed` / `timed out` | Run `agy` in a terminal as the Hermes user and sign in again; update agy (needs 1.1.11+). |
| `unexpected response` | The service changed its API; update `quota`. |
