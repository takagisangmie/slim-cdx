# slim-cdx

[English](README.md) | [简体中文](README.zh-CN.md)

**`slim-cdx`（`0.177.4-slim.2`）** 是一款极致精简、零外部依赖、原生直连 API Key 的跨平台单文件 Go 编码 CLI，对齐上游 **`0.177.4`**，原生支持 **Windows x64**、**macOS（Apple Silicon / Intel）** 与 **Linux（x64 / ARM64）**。

> 相较原版 `469.3 MiB` 多文件发行包**缩小 42 倍**：Linux / macOS 单文件仅 **6.5–7.2 MiB**，Windows x64 版仅 **11.16 MiB**（含 SHA-256 校验内嵌 `rg.exe`）——彻底移除超过 458 MiB 的 GStreamer/26 个音视频 DLL、V8 Code Mode 进程、204-RPC 云端守护进程与 OAuth 膨胀组件。
>
> 隶属 `slim-*` 洁净室精简编码 Agent 家族：
> - **[`takagisangmie/slim-cc`](https://github.com/takagisangmie/slim-cc)**（`2.1.348-slim.2`，87–121 MiB —— Node 24 SEA · Skills · 自定义后台子代理 · Hooks · Worktree）
> - **[`takagisangmie/slim-agy`](https://github.com/takagisangmie/slim-agy)**（`1.5.31-slim.2`，8.3–23.6 MiB —— Go + Windows 内嵌 Python 3.13.3/`rg` · Cascade · Swarm · `update_steps` · ACP）
> - **[`takagisangmie/slim-cdx`](https://github.com/takagisangmie/slim-cdx)**（`0.177.4-slim.2`，6.5–11.2 MiB —— Go + Windows 内嵌 `rg` · 42× 精简 · Responses/Chat/Messages · `apply_patch`）

---

## 核心特性

- **三协议直接接入 API Key**
  - **OpenAI Responses API**（`/v1/responses`，`Authorization: Bearer`）
  - **OpenAI Chat Completions API**（`/v1/chat/completions`，`Authorization: Bearer`，开箱兼容 OpenAI、DeepSeek、OpenRouter、Ollama、vLLM）
  - **Anthropic Messages API**（`/v1/messages`，`x-api-key`）
  - 持久化凭据支持 Windows 当前用户专属 DACL 或 Unix `0700`/`0600` 权限（`auth login [--global]`、`auth status`、`auth logout`），并具备动态密钥脱敏与子进程环境剥离。
- **跨平台原生执行与检索**
  - **Windows**：按 `pwsh` → 系统 Windows PowerShell 5.1（UTF-8）→ `cmd.exe` 回退，Win32 Job Object（`0x2000`）清理进程树，并通过 `CDXOVL01` PE Overlay 内嵌 SHA-256 校验的 `rg.exe`。
  - **Linux 与 macOS**：按 `bash` → `sh` 在独立进程组内运行（取消/关闭时通过 `-pid` SIGKILL 回收整棵进程树），优先使用系统 `rg` 并内置纯 Go 搜索回退；`apply_patch` 更新与移动文件时自动保留可执行权限位。
  - `doctor` 显示当前搜索引擎与缓存目录（Windows 为 `%LOCALAPPDATA%`，Linux 为 `$XDG_CACHE_HOME` 或 `~/.cache`，macOS 为 `~/Library/Caches`）。设置 `CODEX_DISABLE_EMBEDDED_RG=1` 可强制使用纯 Go 搜索。
- **核心编码 Agent 引擎（对齐 `0.177.4` 架构）**
  - **Thread / Turn / Item** 持久化（`exec`、`review`、`resume --last`、`fork`、`threads list`、`--json`、`-o`、`--output-schema`、`--ephemeral`、`--worktree`/`-w`）。
  - **`apply_patch`** Freeform 补丁引擎（增/删/改/移与 `@@` 上下文匹配）、**`exec_command` + `write_stdin`** 持久命令会话与长输出落盘、**`update_plan`**、**`request_user_input`**、**`spawn_agent`**（`default`/`explorer`/`worker`/`awaiter`）、**`AGENTS.override.md` → `AGENTS.md`** 树形优先级（32 KB 预算）、**90%/95%** 上下文检查点压缩、**规则严格取严**（`allow < prompt < prompt-user < forbidden`）、**Agent Skills（`SKILL.md`）**、**Hooks**（命令 + HTTP）与 **HTTP MCP**。

---

## 快速开始

前往 [GitHub Releases](https://github.com/takagisangmie/slim-cdx/releases) 下载对应平台单文件及 `SHA256SUMS.txt`：

| 系统 | 架构 | 下载文件 | 体积（`v0.177.4-slim.2`） |
|---|---|---|---:|
| Windows | x64 | `slim-cdx-windows-amd64.exe` | 11.16 MiB |
| macOS | Apple Silicon | `slim-cdx-darwin-arm64` | 6.64 MiB |
| macOS | Intel | `slim-cdx-darwin-amd64` | 7.18 MiB |
| Linux | x86-64 | `slim-cdx-linux-amd64` | 7.04 MiB |
| Linux | ARM64 | `slim-cdx-linux-arm64` | 6.50 MiB |

### macOS 与 Linux

```sh
file=slim-cdx-darwin-arm64
shasum -a 256 "$file"    # Linux 可用 sha256sum "$file"
chmod +x "$file"
./"$file" --version
./"$file" auth login --provider responses --model gpt-5
./"$file" auth status
./"$file" exec -p '解释这个项目的目录结构和入口'
./"$file" review --sandbox read-only '重点检查边界条件'
```

### Windows PowerShell

```powershell
Get-FileHash -Algorithm SHA256 .\slim-cdx-windows-amd64.exe
Copy-Item .\slim-cdx-windows-amd64.exe .\slim-cdx.exe
.\slim-cdx.exe auth login --provider openai --base-url https://api.deepseek.com --model deepseek-chat
.\slim-cdx.exe auth status
.\slim-cdx.exe skills
.\slim-cdx.exe exec -p "检查项目并运行测试"
.\slim-cdx.exe
```

---

## 从源码构建与验证

需使用 Go 1.27+（见 [go.mod](go.mod)，零外部依赖）：

```sh
# macOS / Linux
export CGO_ENABLED=0 GOFLAGS=-buildvcs=false
go vet ./...
go test -count=1 ./...
go build -trimpath -ldflags="-s -w" -o slim-cdx ./cmd/codex-clone
./slim-cdx doctor
```

```powershell
# Windows（含 SHA-256 校验的 ripgrep Overlay）
$env:GOFLAGS = '-buildvcs=false'
$env:CGO_ENABLED = '0'
.\scripts\fetch-rg.ps1 -Destination .build\assets
$env:CODEX_ASSETS_DIR = (Resolve-Path .build\assets).Path
.\scripts\build-standalone.ps1 -Assets $env:CODEX_ASSETS_DIR
$env:CODEX_CLONE_BIN = (Resolve-Path bin\slim-cdx.exe).Path
go vet ./...
go test -count=1 ./...
```

[GitHub Actions](.github/workflows/ci-release.yml) 会在 Ubuntu、macOS 与 Windows 上原生运行 `go vet ./...` 和 `go test -count=1 ./...`，推送 `v*` 标签且三平台全部通过后自动构建 5 平台单文件并发布 Release。

---

## 凭据与执行边界

- `auth login` 默认写入工作区 `.codex-clone/auth.json`，加 `--global` 写入用户目录，交互输入关闭回显并采用系统权限控制与原子替换。
- 默认工作区模式仅直接解析少量字面只读命令；批准其他 Shell 命令后子进程拥有当前用户权限。进程组与 Job Object 负责生命周期回收，不能替代操作系统级文件系统沙箱；仅在可信目录启用完整权限模式或命令 Hook。

---

## 版本规范与免责声明

- **版本规范**：采用 `<官方版本号>-slim.<修订号>`（例如 `0.177.4-slim.2` 对应上游 `0.177.4`）。
- **免责声明**：本项目为面向研究与本地 API Key 使用的独立洁净室实现，**与 OpenAI 无任何关联、背书或赞助关系**。源码采用 [MIT](LICENSE) 协议开源，Windows Overlay 第三方组件声明见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。
