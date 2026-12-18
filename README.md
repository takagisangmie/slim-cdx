# slim-cdx

[English](README.md) | [Simplified Chinese](README.zh-CN.md)

**`slim-cdx` (`0.178.0-slim.5`)** is a zero-telemetry, single-file coding assistant for Windows x64, macOS and Linux. It tracks the `0.178.0` CLI interface, uses the Go standard library, sends zero telemetry/OTLP traffic, and connects directly to your configured model provider with an API key.

The Windows build is **11.64 MiB** including a SHA-256-verified `rg.exe`. Linux and macOS builds are **6.94–7.67 MiB** and use either system ripgrep or the built-in search.

> Related projects in the `slim-*` family
> - **[`takagisangmie/slim-cc`](https://github.com/takagisangmie/slim-cc)** (`2.1.351-slim.6`, 87–121 MiB — Node 24 SEA · Zero Telemetry · Skills · Custom Subagents · Hooks · Worktree)
> - **[`takagisangmie/slim-agy`](https://github.com/takagisangmie/slim-agy)** (`1.5.32-slim.6`, 8.3–23.6 MiB — Go + Windows Python 3.13.3/`rg` · Zero Telemetry · Cascade · Swarm · `update_steps` · ACP)
> - **[`takagisangmie/slim-cdx`](https://github.com/takagisangmie/slim-cdx)** (`0.178.0-slim.5`, 6.9–11.6 MiB — Go + Windows `rg` · Zero Telemetry · 40× smaller · Responses/Chat/Messages · `apply_patch`)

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
  - **`apply_patch`** Freeform patch engine (`Add` / `Delete` / `Update` / `Move` / `@@` context hunks), **`exec_command` + `write_stdin`** persistent sessions with output spill, **`update_plan`**, **`request_user_input`**, **`spawn_agent`** (`default`/`explorer`/`worker`/`awaiter`), **`AGENTS.override.md` → `AGENTS.md`** hierarchy (32 KB budget), **90%/95%** context checkpoint compaction, **strictest-wins** policy rules (`allow < prompt < prompt-user < forbidden`), **Agent Skills (`SKILL.md`)**, **Hooks** (Command + HTTP), and **HTTP + stdio MCP**.

---

## Configuration and project instructions

The workspace file `.codex-clone/config.json` still supplies legacy settings, including spending limits and hooks. For scalar settings, the last matching source wins in this order.

1. Legacy workspace JSON, then `~/.codex/config.toml`.
2. `.codex/config.toml` at the nearest Git root, or the workspace root outside Git.
3. The selected `[profiles.NAME]` from the user and project files when `--profile NAME` is present.
4. Repeated `-c key=value` arguments in order, then dedicated CLI flags such as `--model`.

`CODEX_MAX_TOKENS` overrides file defaults. An explicit `-c max_tokens=...` or `--max-tokens N` wins over that variable. The built-in reader supports the fields below, quoted strings, integers, comments, dotted settings and multiline arrays. It implements a subset of TOML. Use `responses`, `openai` (Chat) or `anthropic` as `model_provider`. MCP supports HTTP and local stdio servers. Trust the project configuration before running a session.

```toml
model_provider = "openai"
model = "deepseek/deepseek-v4.1-flash"
max_tokens = 32768
project_doc_max_bytes = 32768
sandbox_mode = "workspace-write"
approval_policy = "on-request"

[profiles.inspect]
sandbox_mode = "read-only"
approval_policy = "never"

[exec_policy]
allow = [["git", "status"]]
prompt = ["go test"]
forbidden = [["git", "push"]]

# Optional HTTP MCP endpoint
# [mcp_servers.docs]
# url = "http://localhost:8765/mcp"
```

```sh
slim-cdx --profile inspect -c model=my-model exec 'Trace order validation'
slim-cdx doctor -c approval_policy=on-failure -c sandbox_mode=workspace-write
slim-cdx mcp list -c mcp_servers.docs.url=http://localhost:8765/mcp
```

The session captures the working directory, OS, shell, branch and skill catalog once. It reads one applicable document per directory from the repository root to the working directory. A nonempty `AGENTS.override.md` takes precedence over `AGENTS.md`. More specific directories take priority when the byte budget runs out. Linked paths are rejected. Start a new session to pick up changed guidance.

## Images, local MCP and public pages

```sh
slim-cdx exec -i before.png --image after.webp 'Compare the two layouts'
slim-cdx mcp add docs https://example.org/mcp
slim-cdx mcp add local my-mcp-server --stdio
slim-cdx mcp list
slim-cdx mcp remove local
```

Repeat `-i` or `--image` for local images. In an interactive prompt, use `@screenshots/cart.png`. The `view_image` tool can inspect another image during the turn. File access follows workspace and additional-directory rules. Each file must have a PNG, JPEG, GIF or WebP signature and be at most 5 MiB. Use a vision-capable model. The configured provider receives image data. Events and thread snapshots omit the bytes, so attach the images again after resuming from disk.

A server can use an HTTP `url` or a local `command` in `config.toml`. The CLI passes local arguments directly to the executable. Both an inline `env` table and a separate `[mcp_servers.local.env]` section are supported.

```toml
[mcp_servers.local]
command = "my-mcp-server"
args = ["--stdio"]
env = { LOG_LEVEL = "warn" }
framing = "auto"
```

Local MCP servers run with your OS privileges. Only configure trusted executables and arguments. Workspace mode asks for approval before launch. Read-only and Plan modes skip local servers. A noninteractive client cannot grant a pending approval. Prefix restrictions apply even with full access. `mcp add` and `mcp remove` edit the legacy workspace configuration. Change TOML entries in the file that defines them.

The client sends `initialize` and `notifications/initialized`, discovers tools with `tools/list` and reuses the process for `tools/call`. Automatic framing starts with newline JSON. On EOF during initialization or a three-second probe timeout, it tries a fresh process with `Content-Length` frames. Set `framing = "jsonl"` for slow line-based servers or `"content-length"` for header-only servers. RPC calls time out after 30 seconds. Timeout, interruption and session exit terminate the local process tree.

Use `/mcp` for connection status, `/mcp resources [server]` to list resources and `/mcp read server URI` to read one. The model can use `mcp_call` with `name` set to `resources/list` or `resources/read` and `arguments` containing `server` and, for reads, `uri`. A broken stdio transport stays offline for the rest of the turn. The next turn refreshes its catalog. Verify external effects before requesting another call. A missing reply never triggers automatic replay.

`fetch_url` is off by default. To allow it, use `-c allow_fetch_url=true`, set the same top-level TOML key, or choose full access. Plan mode disables it. Only public HTTP(S) requests are supported. The client checks each redirect, rejects private and special IP ranges, rejects mixed public/private DNS answers and connects to a validated IP directly. It reads up to 1 MiB in 20 seconds, removes script and style blocks from HTML and returns up to 32,000 bytes of text. A fetched page is shared with the configured model.

## App server and terminal

Run `slim-cdx app-server` to exchange one JSON-RPC 2.0 object per line over standard input and output. Send the following requests one at a time. Replace `THREAD_ID` and `TURN_ID` with the actual values returned by the start requests. Send the interrupt only while a turn is active.

```jsonl
{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}
{"jsonrpc":"2.0","id":2,"method":"thread/start","params":{}}
{"jsonrpc":"2.0","id":3,"method":"thread/list","params":{}}
{"jsonrpc":"2.0","id":4,"method":"turn/start","params":{"threadId":"THREAD_ID","input":[{"type":"text","text":"Inspect the tests"}]}}
{"jsonrpc":"2.0","id":5,"method":"turn/interrupt","params":{"threadId":"THREAD_ID","turnId":"TURN_ID"}}
{"jsonrpc":"2.0","id":6,"method":"shutdown"}
```

This server accepts one active turn at a time. `initialize` lists supported methods. `model/list` reports the configured model locally. Send `thread/resume` or `thread/fork` with `{"threadId":"THREAD_ID"}` to reopen or branch a saved conversation. Use the saved provider. The host bounds filesystem access and Plan mode survives both operations. For thread and turn mutations, an optional string `params.idempotencyKey` reuses the first successful reply for the same method and parameters. Reusing that key with different parameters fails. The last 256 keys live only in this server process.

`thread/list` also shows saved IDs unless `--ephemeral` is used. Notifications include `item/started`, `item/completed` and `turn/completed`. The terminal status is `completed`, `failed` or `interrupted`. A canceled turn leaves the server available for another request. The server inherits the CLI workspace, sandbox and approvals.

In the REPL, Ctrl+C cancels active model or shell work and returns to the prompt. Unified patches and `/diff` use green additions, red deletions and cyan hunk headers on compatible terminals. Plan steps show ✔, ▶ and ○. Redirected output, `NO_COLOR` and `--json` disable ANSI styling.

For `exec --output-schema JSON_OR_PATH`, a failed final validation triggers one focused correction request. If the corrected answer still fails, the command returns a nonzero status without writing the final output file. With `--json`, look for the `schema_retry` warning and the terminal turn event.

## Approvals, edits and interactive sessions

Choose `--sandbox read-only|workspace-write|danger-full-access` independently of `--ask-for-approval`. `--add-dir` grants additional file roots. In restricted modes the CLI interprets literal `pwd`, `ls`, `cat` and `echo` directly. Read-only and Plan modes block edits and unrestricted shells. In workspace mode an unrestricted shell requires confirmation. In full access mode shell commands run directly unless an approval or prefix rule intervenes.

| Approval | Behavior |
|---|---|
| `untrusted` | Ask about unfamiliar commands unless a matching rule permits them. |
| `on-failure` | Try the restricted interpreter first. Ask before using a shell if the command is unsupported. |
| `on-request` | Allow explicit escalation requests via `sandbox_permissions=require_escalated`. Ask when an unrestricted command needs permission. |
| `never` | Do not prompt. Deny actions that require approval. |

User and project `.codex/rules/*.rules` files accept declarations such as `prefix_rule(pattern=["git", ["reset", "clean"]], decision="forbidden")`. Prefixes match command words. Restrictions accumulate across sources and overrides. The strongest result wins, with `forbidden` above `prompt` above `allow`. An allow rule cannot expand the sandbox. Shell syntax is handled conservatively. These rules cover command prefixes and cannot inspect everything a program may do.

`apply_patch` validates every file and hunk before writing. It tries exact lines, then ignores trailing whitespace, then trims both ends. Context retains its original whitespace, including mixed LF and CRLF endings. An unterminated final line stays unterminated. Errors identify the patch location and expected context. Successful edits report `+added/-removed` per file. Each file is replaced atomically, with rollback attempted on a later write failure. A process crash can interrupt a multi-file operation.

Run `slim-cdx` without arguments to stream responses and see tool progress. Use `@src/cart.js` to attach workspace text (128 KiB total), or `!echo ready` to run a command under the active policy. Long-running model commands return a `session_id`. The model can send input or poll incremental output with `write_stdin`. Large output spills to a file that `read_file` can open.

- `/help`, `/history`, `/branches` and `/export [path]` run locally. Export writes redacted conversation text to a new Markdown file (default `thread-<id>.md`). Unknown slash commands show a suggestion. Use `//` to send text starting with a slash.
- On an interactive terminal, press Tab to complete a command or path. Use `@"my notes.txt"` and `@'my shot.png'` for spaces. Bracketed paste normalizes CR, LF and CRLF into a single prompt. Press Enter to submit. Use `/statusbar off` or `CODEX_NO_STATUS=1` to hide prompt details.
- `--continue` resumes the last thread. Plan mode survives resume and fork, even with a full-access sandbox. Toggle `/plan` explicitly before editing. `/compact [focus]` includes the focus and matching excerpts in the local summary.
- Interactive tool approval accepts `y` once, `s` for the same action and arguments in this session, `e` to replace arguments and `n reason` to decline with feedback. Edits pass policy checks again. Thread and policy changes clear session grants. Repeated identical calls trigger warnings at 3, 5, 8 and 12. The 13th stops the turn before execution. Empty stdin polls and agent waits are exempt.
- Inspect or change settings with `/status`, `/model`, `/approvals`, `/sandbox`, `/cost`, `/usage`, `/mcp` and `/skills`.
- Use `/init` to create a starter `AGENTS.md` without replacing an existing file. `/plan` toggles planning. `/compact` summarizes context. `/diff` and `/review` inspect changes.
- `/resume [ID]`, `/fork [ID]` and `/clear` switch threads. `/rewind [N]` restores dialogue, plan and tracked files for the last N steps (default one). Non-ephemeral threads keep up to 20 private checkpoints in `.codex-clone/threads/<id>/rewind.json` across restarts. The file limit is 4 MiB per image and the serialized history limit is 32 MiB. Older steps drop first. If a step exceeds the budget or contains an active credential in changed file bytes, the saved chain stops there. Treat this directory as sensitive. A conflicting edit stops restoration. Spending already incurred remains charged.
- File tools record their changes directly. Shell snapshots are best effort, limited to accessible workspace files up to 4 MiB each, 32 MiB total and 10,000 files. Protected paths, `.build`, `node_modules`, external effects, detached work and remote services are outside this guarantee.

## Review and structured output

```sh
slim-cdx review --uncommitted 'Check rounding errors'
slim-cdx review --base main --json
slim-cdx review --commit ab12cd3
```

The default review covers tracked changes against HEAD and readable untracked text. A base review compares the working tree to the merge base. A commit review examines that revision. An empty diff finishes locally. Without Git, default review samples accessible workspace text. Revision selection requires Git. Reviews use a read-only tool set and request concrete findings ordered from P0 to P3. Canonical findings such as `[P1] src/cart.js:42 - Incorrect total` become `findings` entries with priority, path, line and message in `turn.completed`.

`--json` emits `thread.started`, `turn.started`, paired `item.started` and `item.completed` events, then `turn.completed` or `turn.failed`. Per-turn `usage` includes `input_tokens`, `cached_input_tokens` and `output_tokens`. `total_usage` tracks the thread. `plan.updated` carries the explanation and steps. The built-in set uses 16 tool definitions by default. Multiple or oversized MCP schemas use `mcp_call` to list and invoke tools on demand, keeping the initial request within 18 tools and 4,800 bytes of serialized tool definitions.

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

Snapshots retain Plan mode, the model, provider, effort, sandbox, approval policy and additional directories. `resume` and `fork` restore those settings before applying explicit CLI overrides. Passing `--add-dir` replaces the saved list. Credentials are resolved separately. With both a prompt and piped input, `exec resume` and `exec fork` append the input in `<stdin>...</stdin>`. Dynamic context precedes the project instructions. Adding an overlapping directory cannot make `.git` or `.codex-clone` writable through file tools.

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

| Platform | CPU | Release Asset | Local build size (`0.178.0-slim.5`) |
|---|---|---|---:|
| Windows | x64 | `slim-cdx-windows-amd64.exe` | 11.64 MiB |
| macOS | Apple Silicon | `slim-cdx-darwin-arm64` | 7.08 MiB |
| macOS | Intel | `slim-cdx-darwin-amd64` | 7.67 MiB |
| Linux | x86-64 | `slim-cdx-linux-amd64` | 7.52 MiB |
| Linux | ARM64 | `slim-cdx-linux-arm64` | 6.94 MiB |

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

- **Versioning** follows `<upstream-version>-slim.<patch>` (e.g., `0.178.0-slim.5` tracks upstream `0.178.0`).
- This independent clean-room implementation is intended for research and local API-key usage. **Not affiliated with, endorsed by, or sponsored by OpenAI.** Licensed under [MIT](LICENSE). See [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
