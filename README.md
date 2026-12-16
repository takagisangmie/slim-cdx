# slim-cdx

**An ultra-slim, zero-dependency, API-key-native, single-file clean-room Go coding CLI** tracking upstream **`0.177.4`** (`0.177.4-slim.1`).

> **42.07× smaller** than the upstream 469.3 MiB multi-binary distribution (**11.16 MiB** single Windows x64 `.exe` — strips 458+ MiB of GStreamer/26 voice DLLs, V8 Code Mode host, 204-RPC cloud daemon & OAuth bloat while keeping the pure coding agent loop + SHA-256-verified `rg.exe` overlay).
>
> Part of the `slim-*` clean-room coding agent family:
> - **[`takagisangmie/slim-cc`](https://github.com/takagisangmie/slim-cc)** (`2.1.348-slim.1`, 88.3 MiB — Node 24 SEA · Skills · Custom Subagents · Hooks · Worktree)
> - **[`takagisangmie/slim-agy`](https://github.com/takagisangmie/slim-agy)** (`1.5.31-slim.1`, 23.6 MiB — Go PE Overlay + Python 3.13.3 + `rg` · Cascade · Swarm · `update_steps` · ACP)
> - **[`takagisangmie/slim-cdx`](https://github.com/takagisangmie/slim-cdx)** (`0.177.4-slim.1`, 11.2 MiB — Go PE Overlay + `rg` · 42× smaller · Responses/Chat/Messages · `apply_patch`)

---

## Highlights / 核心特性

- **Triple-Protocol Direct API Key Access (三协议直连)**
  - **OpenAI Responses API** (`/v1/responses`, `Authorization: Bearer`)
  - **OpenAI Chat Completions API** (`/v1/chat/completions`, `Authorization: Bearer`, works with OpenAI, DeepSeek, OpenRouter, Ollama, vLLM)
  - **Anthropic Messages API** (`/v1/messages`, `x-api-key`)
  - Persisted credentials with **Windows per-user DACL** (`auth login [--global]`, `auth status`, `auth logout`) + dynamic secret redaction and stripped subprocess env.
- **42× Size Reduction & Zero Host Dependencies (极致精简单文件)**
  - Stripped Go PE (~7.27 MiB, pure stdlib) + SHA-256-verified PE Overlay (`CDXOVL01`) bundling `rg.exe` (3.89 MiB) with automatic pure-Go search fallback.
  - Shell fallback: `pwsh` → Windows PowerShell 5.1 (UTF-8) → `cmd.exe` with **Win32 Job Object (`0x2000`)** process-tree cleanup; isolation fallback: `git worktree` → filtered `dircopy`.
- **Core Coding Agent Engine (`0.177.4` architecture)**
  - **Thread / Turn / Item** persistence (`exec`, `review`, `resume --last`, `fork`, `threads list`, `--json`, `-o`, `--output-schema`, `--ephemeral`, `--worktree`/`-w`).
  - **`apply_patch`** Freeform patch engine (`Add` / `Delete` / `Update` / `Move` / `@@` context hunks), **`exec_command` + `write_stdin`** persistent sessions with output spill, **`update_plan`**, **`request_user_input`**, **`spawn_agent`** (`default`/`explorer`/`worker`/`awaiter`), **`AGENTS.override.md` → `AGENTS.md`** hierarchy (32 KB budget), **90%/95%** context checkpoint compaction, **strictest-wins** policy rules (`allow < prompt < prompt-user < forbidden`), **Agent Skills (`SKILL.md`)**, **Hooks** (Command + HTTP), and **HTTP MCP**.

---

## Quick Start / 快速开始

Download `slim-cdx.exe` from [GitHub Releases](https://github.com/takagisangmie/slim-cdx/releases) and run anywhere on Windows 10/11 x64:

```powershell
# 1) Configure your API key (Responses / OpenAI Chat / DeepSeek / Anthropic)
.\slim-cdx.exe auth login --provider responses --model gpt-5
# Or DeepSeek / OpenAI-compatible:
.\slim-cdx.exe auth login --provider openai --base-url https://api.deepseek.com --model deepseek-chat
# Or Anthropic Messages:
.\slim-cdx.exe auth login --provider anthropic --model claude-sonnet-4-6

# 2) Check status & skills
.\slim-cdx.exe auth status
.\slim-cdx.exe skills

# 3) Run single-shot, review, or interactive REPL
.\slim-cdx.exe exec -p "Inspect the repo and run tests"
.\slim-cdx.exe review --sandbox read-only "Check edge cases"
.\slim-cdx.exe
```

---

## Build & Verify from Source / 从源码构建与验证

Requires Windows amd64 Go 1.24+ (zero external `go.mod` deps). Place `rg.exe` (hash in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)) in an assets directory and pass `-Assets`:

```powershell
$env:GOFLAGS = '-buildvcs=false'
.\scripts\build-standalone.ps1 -Assets path\to\assets
go vet ./...
go test -count=1 -v ./...
```

---

## Versioning & Disclaimer / 版本规范与免责声明

- **Versioning**: `<upstream-version>-slim.<patch>` (e.g., `0.177.4-slim.1` tracks upstream `0.177.4`).
- **Disclaimer**: This is an independent clean-room implementation created for research and local API-key usage. It is **not affiliated with, endorsed by, or sponsored by OpenAI**. No proprietary binaries, source code, or prompts from any commercial product are included. Licensed under [MIT](LICENSE); see [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
