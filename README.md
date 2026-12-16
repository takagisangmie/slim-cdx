# slim-cdx

**A single-file coding CLI for Windows, macOS and Linux.** Version `0.177.4-slim.2` tracks the `0.177.4` interface. The Go implementation uses the standard library and talks directly to API-key providers.

Windows x64 includes a verified ripgrep payload and weighs about 11.2 MiB. Linux and macOS use `rg` from PATH when available and include a Go search fallback. No Go installation is needed to run any release binary.

> Part of the `slim-*` clean-room coding agent family:
> - **[`takagisangmie/slim-cc`](https://github.com/takagisangmie/slim-cc)** (`2.1.348-slim.1`, 88.3 MiB — Node 24 SEA · Skills · Custom Subagents · Hooks · Worktree)
> - **[`takagisangmie/slim-agy`](https://github.com/takagisangmie/slim-agy)** (`1.5.31-slim.1`, 23.6 MiB — Go PE Overlay + Python 3.13.3 + `rg` · Cascade · Swarm · `update_steps` · ACP)
> - **[`takagisangmie/slim-cdx`](https://github.com/takagisangmie/slim-cdx)** (`0.177.4-slim.2`, 11.2 MiB — Go PE Overlay + `rg` · 42× smaller · Responses/Chat/Messages · `apply_patch`)

---

## Highlights / 核心特性

- **Triple-Protocol Direct API Key Access (三协议直连)**
  - **OpenAI Responses API** (`/v1/responses`, `Authorization: Bearer`)
  - **OpenAI Chat Completions API** (`/v1/chat/completions`, `Authorization: Bearer`, works with OpenAI, DeepSeek, OpenRouter, Ollama, vLLM)
  - **Anthropic Messages API** (`/v1/messages`, `x-api-key`)
  - Persisted credentials with a Windows per-user DACL or Unix `0600` file in a `0700` directory (`auth login [--global]`, `auth status`, `auth logout`) + dynamic secret redaction and stripped subprocess env.
- **Native execution and file search / 平台适配**
  - Windows uses `pwsh`, Windows PowerShell 5.1 (UTF-8), then `cmd.exe`. A Job Object closes the process tree. The standalone PE carries `rg.exe` in a SHA-256-verified `CDXOVL01` overlay.
  - Linux and macOS use `bash`, then `sh`. Shell sessions run in separate process groups. Closing or cancelling a session kills the group, including background jobs that retained the group ID. Unix patches preserve executable permissions on updates and moves.
  - `doctor` reports the search backend and cache directory. Windows uses `%LOCALAPPDATA%`, Linux uses `$XDG_CACHE_HOME` or `~/.cache`, and macOS uses `~/Library/Caches`. Unix never extracts a Windows executable. Set `CODEX_DISABLE_EMBEDDED_RG=1` to force Go search.
  - Tool-assisted review and isolated child workspaces use Git when available. Without Git they use workspace text excerpts and filtered directory copies.
- **Core Coding Agent Engine (`0.177.4` architecture)**
  - **Thread / Turn / Item** persistence (`exec`, `review`, `resume --last`, `fork`, `threads list`, `--json`, `-o`, `--output-schema`, `--ephemeral`, `--worktree`/`-w`).
  - **`apply_patch`** Freeform patch engine (`Add` / `Delete` / `Update` / `Move` / `@@` context hunks), **`exec_command` + `write_stdin`** persistent sessions with output spill, **`update_plan`**, **`request_user_input`**, **`spawn_agent`** (`default`/`explorer`/`worker`/`awaiter`), **`AGENTS.override.md` → `AGENTS.md`** hierarchy (32 KB budget), **90%/95%** context checkpoint compaction, **strictest-wins** policy rules (`allow < prompt < prompt-user < forbidden`), **Agent Skills (`SKILL.md`)**, **Hooks** (Command + HTTP), and **HTTP MCP**.

---

## Quick Start / 快速开始

Choose your [release artifact](https://github.com/takagisangmie/slim-cdx/releases) and compare its SHA-256 with `SHA256SUMS.txt` before use.

| Platform / 系统 | CPU | File / 文件 |
| --- | --- | --- |
| Windows | x64 | `slim-cdx-windows-amd64.exe` |
| macOS | Apple Silicon | `slim-cdx-darwin-arm64` |
| macOS | Intel | `slim-cdx-darwin-amd64` |
| Linux | x86-64 | `slim-cdx-linux-amd64` |
| Linux | ARM64 | `slim-cdx-linux-arm64` |

### Linux and macOS

```sh
# Example for Apple Silicon. Substitute the matching filename from the table.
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

Check the download with `Get-FileHash .\slim-cdx-windows-amd64.exe` and rename it to `slim-cdx.exe` for the examples below.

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

Use the Go version in [go.mod](go.mod) (1.27.4). A source-only checkout supports native tests without a prebuilt binary or external search asset.

```sh
# Linux or macOS
export CGO_ENABLED=0 GOFLAGS=-buildvcs=false
go vet ./...
go test -count=1 ./...
go build -trimpath -ldflags="-s -w" -o slim-cdx ./cmd/codex-clone
./slim-cdx doctor
```

For a Windows standalone build, use PowerShell 7 and either supply the pinned `rg.exe` yourself or run the download helper. The helper checks both the ZIP and the extracted file. The build script writes `bin/slim-cdx.exe` and `bin/SHA256SUMS.txt`.

```powershell
$env:GOFLAGS = '-buildvcs=false'
$env:CGO_ENABLED = '0'
.\scripts\fetch-rg.ps1 -Destination .build\assets
$env:CODEX_ASSETS_DIR = (Resolve-Path .build\assets).Path
.\scripts\build-standalone.ps1 -Assets $env:CODEX_ASSETS_DIR
$env:CODEX_CLONE_BIN = (Resolve-Path bin\slim-cdx.exe).Path
go vet ./...
go test -count=1 ./...
```

### CI and release / 自动测试与发布

[GitHub Actions](.github/workflows/ci-release.yml) runs `go vet ./...` and `go test -count=1 ./...` natively on Ubuntu, macOS and Windows for pushes and pull requests. A `v*` tag starts publication only after all three jobs pass. The release job builds all five binaries with `CGO_ENABLED=0`, packs the Windows overlay, verifies the checksums and publishes the files with `SHA256SUMS.txt`.

测试覆盖三种 API 的本地模拟服务、工具往返、凭据写入、Shell 会话、进程树回收和搜索回退。Windows 测试检查 DACL、Job Object 和内嵌 rg 缓存恢复。Linux 与 macOS 测试检查 0600/0700 权限、管道输入、进程组清理、sh 回退及脚本可执行权限。交叉编译测试包只验证构建，原生运行结果以各平台 CI 日志为准。

### Credentials and execution boundaries / 凭据与执行边界

`auth login` uses `.codex-clone/auth.json` in the workspace by default. `--global` selects the user's home directory. Keys are stored in plaintext with OS access controls and atomic replacement. Interactive key entry disables terminal echo. Prefer prompts or protected environment variables to command-line secrets.

默认工作区模式仅直接解析少量只读命令。批准其他 Shell 命令后，进程具有当前用户权限。进程组和 Job Object 负责生命周期管理，不能限制文件系统访问。只在可信目录使用完整权限模式或命令 Hook。

## Versioning & Disclaimer / 版本规范与免责声明

- **Versioning** follows `<upstream-version>-slim.<patch>` (e.g., `0.177.4-slim.2` tracks upstream `0.177.4`).
- This is an independent clean-room implementation created for research and local API-key usage. It is **not affiliated with, endorsed by, or sponsored by OpenAI**. No proprietary binaries, source code, or prompts from any commercial product are included. Licensed under [MIT](LICENSE); see [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
