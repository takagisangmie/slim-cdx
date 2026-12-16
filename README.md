# slim-cdx

[English](README.md) | [简体中文](README.zh-CN.md)

**`slim-cdx` (`0.177.4-slim.2`)** is an ultra-slim, zero-dependency, API-key-native single-file Go coding CLI for **Windows x64**, **macOS (Apple Silicon & Intel)**, and **Linux (x64 & ARM64)** tracking upstream `0.177.4`.

> **42× smaller** than the 469.3 MiB upstream multi-binary distribution: **6.5–7.2 MiB** on Linux/macOS and **11.16 MiB** on Windows x64 (including a SHA-256-verified `rg.exe` overlay) — stripping 458+ MiB of GStreamer/26 voice DLLs, V8 Code Mode host, 204-RPC cloud daemon, and OAuth bloat.
>
> Part of the `slim-*` clean-room coding agent family:
> - **[`takagisangmie/slim-cc`](https://github.com/takagisangmie/slim-cc)** (`2.1.348-slim.2`, 87–121 MiB — Node 24 SEA · Skills · Custom Subagents · Hooks · Worktree)
> - **[`takagisangmie/slim-agy`](https://github.com/takagisangmie/slim-agy)** (`1.5.31-slim.2`, 8.3–23.6 MiB — Go + Windows Python 3.13.3/`rg` · Cascade · Swarm · `update_steps` · ACP)
> - **[`takagisangmie/slim-cdx`](https://github.com/takagisangmie/slim-cdx)** (`0.177.4-slim.2`, 6.5–11.2 MiB — Go + Windows `rg` · 42× smaller · Responses/Chat/Messages · `apply_patch`)

---

## Highlights

- **Triple-Protocol Direct API Key Access**
  - **OpenAI Responses API** (`/v1/responses`, `Authorization: Bearer`)
  - **OpenAI Chat Completions API** (`/v1/chat/completions`, `Authorization: Bearer` — works with OpenAI, DeepSeek, OpenRouter, Ollama, and vLLM)
  - **Anthropic Messages API** (`/v1/messages`, `x-api-key`)
  - Persisted credentials with a Windows per-user DACL or Unix `0600` file inside a `0700` directory (`auth login [--global]`, `auth status`, `auth logout`), dynamic secret redaction, and stripped subprocess environment.
- **Native Execution & Search**
  - **Windows**: `pwsh` → Windows PowerShell 5.1 (UTF-8) → `cmd.exe`, Win32 Job Object (`0x2000`) process-tree cleanup, and SHA-256-verified `rg.exe` bundled in a `CDXOVL01` PE Overlay.
  - **Linux & macOS**: `bash` → `sh` in dedicated process groups (`-pid` SIGKILL cleanup), system `rg` when available with pure-Go search fallback, and preserved executable bits on `apply_patch` updates and moves.
  - `doctor` reports the search backend and cache directory (`%LOCALAPPDATA%` on Windows, `$XDG_CACHE_HOME` / `~/.cache` on Linux, `~/Library/Caches` on macOS). Set `CODEX_DISABLE_EMBEDDED_RG=1` to force pure-Go search.
- **Core Coding Agent Engine (`0.177.4` architecture)**
  - **Thread / Turn / Item** persistence (`exec`, `review`, `resume --last`, `fork`, `threads list`, `--json`, `-o`, `--output-schema`, `--ephemeral`, `--worktree`/`-w`).
  - **`apply_patch`** Freeform patch engine (`Add` / `Delete` / `Update` / `Move` / `@@` context hunks), **`exec_command` + `write_stdin`** persistent sessions with output spill, **`update_plan`**, **`request_user_input`**, **`spawn_agent`** (`default`/`explorer`/`worker`/`awaiter`), **`AGENTS.override.md` → `AGENTS.md`** hierarchy (32 KB budget), **90%/95%** context checkpoint compaction, **strictest-wins** policy rules (`allow < prompt < prompt-user < forbidden`), **Agent Skills (`SKILL.md`)**, **Hooks** (Command + HTTP), and **HTTP MCP**.

---

## Quick Start

Download the matching asset and `SHA256SUMS.txt` from [GitHub Releases](https://github.com/takagisangmie/slim-cdx/releases).

| Platform | CPU | Release Asset | Size (`v0.177.4-slim.2`) |
|---|---|---|---:|
| Windows | x64 | `slim-cdx-windows-amd64.exe` | 11.16 MiB |
| macOS | Apple Silicon | `slim-cdx-darwin-arm64` | 6.64 MiB |
| macOS | Intel | `slim-cdx-darwin-amd64` | 7.18 MiB |
| Linux | x86-64 | `slim-cdx-linux-amd64` | 7.04 MiB |
| Linux | ARM64 | `slim-cdx-linux-arm64` | 6.50 MiB |

### macOS and Linux

```sh
file=slim-cdx-darwin-arm64
shasum -a 256 "$file"    # On Linux: sha256sum "$file"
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

Requires Go 1.27+ (see [go.mod](go.mod), zero external modules):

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
- Default workspace mode parses only a small set of literal read-only shell commands directly; approved shell commands run with the current user's privileges. Process groups and Job Objects manage process lifetimes and do not replace an OS filesystem sandbox.

---

## Versioning & Disclaimer

- **Versioning**: `<upstream-version>-slim.<patch>` (e.g., `0.177.4-slim.2` tracks upstream `0.177.4`).
- **Disclaimer**: Independent clean-room implementation for research and local API-key usage. **Not affiliated with, endorsed by, or sponsored by OpenAI.** Licensed under [MIT](LICENSE); see [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
