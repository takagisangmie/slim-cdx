# slim-cdx

[English](README.md) | [Simplified Chinese](README.zh-CN.md)

**`slim-cdx` (`0.178.0-slim.2`)** is a zero-telemetry, single-file coding assistant for Windows x64, macOS and Linux. It tracks the `0.178.0` CLI interface, uses the Go standard library, sends zero telemetry/OTLP traffic, and connects directly to your configured model provider with an API key.

The Windows build is **11.22 MiB** including a SHA-256-verified `rg.exe`. Linux and macOS builds are **6.56–7.24 MiB** and use either system ripgrep or the built-in search.

> Related projects in the `slim-*` family
> - **[`takagisangmie/slim-cc`](https://github.com/takagisangmie/slim-cc)** (`2.1.351-slim.3`, 87–121 MiB — Node 24 SEA · Zero Telemetry · Skills · Custom Subagents · Hooks · Worktree)
> - **[`takagisangmie/slim-agy`](https://github.com/takagisangmie/slim-agy)** (`1.5.32-slim.3`, 8.3–23.6 MiB — Go + Windows Python 3.13.3/`rg` · Zero Telemetry · Cascade · Swarm · `update_steps` · ACP)
> - **[`takagisangmie/slim-cdx`](https://github.com/takagisangmie/slim-cdx)** (`0.178.0-slim.2`, 6.6–11.2 MiB — Go + Windows `rg` · Zero Telemetry · 42× smaller · Responses/Chat/Messages · `apply_patch`)

---

## Highlights

- **Triple-Protocol Direct API Key Access**
  - **OpenAI Responses API** (`/v1/responses`, `Authorization: Bearer`)
  - **OpenAI Chat Completions API** (`/v1/chat/completions`, `Authorization: Bearer` — works with OpenAI, DeepSeek, OpenRouter, Ollama, and vLLM)
  - **Anthropic Messages API** (`/v1/messages`, `x-api-key`)
  - Persisted credentials with a Windows per-user DACL or Unix `0600` file inside a `0700` directory (`auth login [--global]`, `auth status`, `auth logout`), dynamic secret redaction, and stripped subprocess environment.
- **Native Execution & Search**
  - **Windows** uses `pwsh` → Windows PowerShell 5.1 (UTF-8) → `cmd.exe`, Win32 Job Object (`0x2000`) process-tree cleanup, and SHA-256-verified `rg.exe` bundled in a `CDXOVL01` PE Overlay.
  - **Linux & macOS** use `bash` → `sh` in dedicated process groups (`-pid` SIGKILL cleanup), system `rg` when available with pure-Go search fallback, and preserved executable bits on `apply_patch` updates and moves.
  - `doctor` reports the search backend and cache directory (`%LOCALAPPDATA%` on Windows, `$XDG_CACHE_HOME` / `~/.cache` on Linux, `~/Library/Caches` on macOS). Set `CODEX_DISABLE_EMBEDDED_RG=1` to force pure-Go search.
- **Core Coding Agent Engine (`0.178.0` architecture)**
  - **Thread / Turn / Item** persistence (`exec`, `review`, `resume --last`, `fork`, `threads list`, `--json`, `-o`, `--output-schema`, `--ephemeral`, `--worktree`/`-w`).
  - **`apply_patch`** Freeform patch engine (`Add` / `Delete` / `Update` / `Move` / `@@` context hunks), **`exec_command` + `write_stdin`** persistent sessions with output spill, **`update_plan`**, **`request_user_input`**, **`spawn_agent`** (`default`/`explorer`/`worker`/`awaiter`), **`AGENTS.override.md` → `AGENTS.md`** hierarchy (32 KB budget), **90%/95%** context checkpoint compaction, **strictest-wins** policy rules (`allow < prompt < prompt-user < forbidden`), **Agent Skills (`SKILL.md`)**, **Hooks** (Command + HTTP), and **HTTP MCP**.

---

## Output limits and interrupted calls

The default output budget is **32,768 tokens per model request**. The default HTTP timeout is **10 minutes (600 seconds)** per attempt, including the time spent reading a streamed response.

Set a positive integer with `--max-tokens N` or `CODEX_MAX_TOKENS` to change the output budget. The CLI flag takes precedence. Anthropic Messages and OpenAI Chat receive `max_tokens`, while Responses receives `max_output_tokens`. Choose a limit supported by your model.

```sh
CODEX_MAX_TOKENS=20480 slim-cdx exec 'Inspect the failing tests'
slim-cdx exec --max-tokens 24576 --json 'Fix the parser and test it'
```

If the model exhausts its budget without a tool call, the CLI requests continuation at most twice per user input, including automatic goal turns. Each attempt emits a `max_tokens_continuation` warning. A third interruption returns `max_tokens_truncated` and a nonzero exit status. A partial answer cannot complete a goal or replace the final output file.

Incomplete tool arguments never reach the tool. The assistant receives an error result linked to the original call ID and guidance to retry in batches of one or two files. Anthropic error results carry `is_error: true`. Complete calls in the same response still run. Use `list_directory` and `read_file` for inspection, `apply_patch` for focused edits, and `write_file` for a complete file. File tools honor workspace protections and edit policies.

For Anthropic requests, the client sets up to three ephemeral `cache_control` breakpoints on the nonempty system text, the last tool definition and the last eligible block of the newest user message. Thinking blocks are excluded. The moving marker is added to the outgoing request only. Actual cache reuse depends on the provider.

## Goals and automatic follow-up

In the interactive shell, set a goal and send a first prompt. Setting a goal saves the objective without starting a request.

```text
/goal Fix the failing parser cases and verify the changes
/persistent
Start with the smallest failing case.
/goal status
/status
```

An active goal cannot be overwritten. Use `/goal clear` to discard it. A completed goal can be replaced. `/persistent` toggles automatic follow-up for interactive turns and is saved with the thread. In `exec`, an active goal allows automatic follow-up without this toggle.

```sh
slim-cdx exec --goal "Fix the parser tests" --max-turns 5 --json
printf 'case 17 failed' | slim-cdx exec resume --last 'Investigate this result'
printf 'new constraint' | slim-cdx exec fork --last 'Try another approach'
```

The model can put `[GOAL_CONTINUE]` or `[GOAL_COMPLETE]` on a separate final line. Structured answers can use `{"goal_status":"continue"}`, `{"needs_continuation":true}` or `{"goal_status":"completed"}`. Without a signal, the CLI stops and leaves the objective active. The default is eight turns including the initial request. `--max-turns` overrides `max_goal_turns`. Reaching the cap emits a `goal_turn_limit` warning.

Snapshots retain the model, provider, effort, sandbox, approval policy and additional directories. `resume` and `fork` restore those settings before applying explicit CLI overrides. Passing `--add-dir` replaces the saved list. Credentials are resolved separately. With both a prompt and piped input, `exec resume` and `exec fork` append the input in `<stdin>...</stdin>`. Dynamic context precedes the project instructions. Adding an overlapping directory cannot make `.git` or `.codex-clone` writable through file tools.

## Spending and JSON events

Example workspace settings in `.codex-clone/config.json`

```json
{
  "monthly_spending_limit_usd": 30,
  "session_spending_limit_usd": 5,
  "input_usd_per_million": 1,
  "output_usd_per_million": 3,
  "max_goal_turns": 8
}
```

`CODEX_SPENDING_LIMIT_USD` overrides the monthly limit. Zero or missing limits disable that cap. The example rates are the default estimates in USD per million tokens. Adjust them for your provider. If usage is unavailable the estimate uses roughly four bytes per token. `/status` shows estimated spend, limits and percentages. In-flight calls can exceed a cap. Once a cap is reached the CLI blocks subsequent model calls.

The workspace ledger at `.codex-clone/spending.json` tracks UTC calendar months and sessions. Resuming keeps the session total. A fork starts a new session without duplicating previous costs. Child agents share the initiating session. Ephemeral sessions keep their own totals in memory and update the shared monthly ledger only when a monthly cap is enabled.

`exec --json` emits one JSON object per line. Each budget emits one `warning` per threshold at 70% and 85%, with `scope`, `threshold_percent`, `spent_usd` and `limit_usd`. Scripts can distinguish these from `turn.failed`. Other events include `subagent.started`, `subagent.completed`, `hook.triggered`, `tool.call` and `tool.result`. Match tool events by `call_id` and child events by `agent_id`.

## Quick Start

Download the matching asset and `SHA256SUMS.txt` from [GitHub Releases](https://github.com/takagisangmie/slim-cdx/releases).

| Platform | CPU | Release Asset | Local build size (`0.178.0-slim.2`) |
|---|---|---|---:|
| Windows | x64 | `slim-cdx-windows-amd64.exe` | 11.22 MiB |
| macOS | Apple Silicon | `slim-cdx-darwin-arm64` | 6.70 MiB |
| macOS | Intel | `slim-cdx-darwin-amd64` | 7.24 MiB |
| Linux | x86-64 | `slim-cdx-linux-amd64` | 7.10 MiB |
| Linux | ARM64 | `slim-cdx-linux-arm64` | 6.56 MiB |

### macOS and Linux

```sh
file=slim-cdx-darwin-arm64
shasum -a 256 "$file"    # Linux also supports sha256sum "$file"
chmod +x "$file"
./"$file" --version
./"$file" auth login --provider responses --model gpt-5
./"$file" auth status
./"$file" exec -p 'Explain how this project is organized'
./"$file" review --sandbox read-only 'Check edge cases'
```

### Windows PowerShell

```powershell
Get-FileHash -Algorithm SHA256 .\slim-cdx-windows-amd64.exe
Copy-Item .\slim-cdx-windows-amd64.exe .\slim-cdx.exe
.\slim-cdx.exe auth login --provider openai --base-url https://api.deepseek.com --model deepseek-chat
.\slim-cdx.exe auth status
.\slim-cdx.exe skills
.\slim-cdx.exe exec -p "Inspect the repo and run tests"
.\slim-cdx.exe
```

---

## Build & Verify from Source

Use Go 1.27.4 as specified in [go.mod](go.mod). No external modules are required.

```sh
# macOS / Linux
export CGO_ENABLED=0 GOFLAGS=-buildvcs=false
go vet ./...
go test -count=1 ./...
go build -trimpath -ldflags="-s -w" -o slim-cdx ./cmd/codex-clone
./slim-cdx doctor
```

```powershell
# Windows (with verified ripgrep overlay)
$env:GOFLAGS = '-buildvcs=false'
$env:CGO_ENABLED = '0'
.\scripts\fetch-rg.ps1 -Destination .build\assets
$env:CODEX_ASSETS_DIR = (Resolve-Path .build\assets).Path
.\scripts\build-standalone.ps1 -Assets $env:CODEX_ASSETS_DIR
$env:CODEX_CLONE_BIN = (Resolve-Path bin\slim-cdx.exe).Path
go vet ./...
go test -count=1 ./...
```

[GitHub Actions](.github/workflows/ci-release.yml) runs `go vet ./...` and `go test -count=1 ./...` natively on Ubuntu, macOS, and Windows and publishes all five binaries with `SHA256SUMS.txt` on `v*` tags.

---

## Security & Execution Boundaries

- `auth login` writes `.codex-clone/auth.json` (workspace) or `~/.codex-clone/auth.json` (`--global`) atomically with terminal echo disabled and OS access controls.
- Default workspace mode parses only a small set of literal read-only shell commands directly. Approved shell commands run with the current user's privileges. Process groups and Job Objects manage process lifetimes and do not replace an OS filesystem sandbox.

---

## Versioning & Disclaimer

- **Versioning** follows `<upstream-version>-slim.<patch>` (e.g., `0.178.0-slim.2` tracks upstream `0.178.0`).
- This independent clean-room implementation is intended for research and local API-key usage. **Not affiliated with, endorsed by, or sponsored by OpenAI.** Licensed under [MIT](LICENSE). See [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
