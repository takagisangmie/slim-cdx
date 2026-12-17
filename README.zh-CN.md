# slim-cdx

[英文版](README.md) | [简体中文](README.zh-CN.md)

**`slim-cdx`（`0.178.0-slim.2`）** 是用 Go 标准库实现的零遥测单文件编码助手，对齐上游 `0.178.0`。不包含任何遥测/OTLP 上报代码，不会向任何官方服务器发送后台数据，仅通过你配置的密钥直连指定模型服务，支持 Windows、macOS 与 Linux。

Windows 版为 **11.22 MiB**，包含经过 SHA-256 校验的 `rg.exe`。其余四个平台为 **6.56–7.24 MiB**，可使用系统已有的 `rg`，也可直接使用内置搜索。

> 同系列的三个项目
> - **[`takagisangmie/slim-cc`](https://github.com/takagisangmie/slim-cc)**（`2.1.351-slim.3`，87–121 MiB —— Node 24 SEA · 零遥测 · 技能、后台子代理、钩子和独立工作区）
> - **[`takagisangmie/slim-agy`](https://github.com/takagisangmie/slim-agy)**（`1.5.32-slim.3`，8.3–23.6 MiB —— Go + Windows 内嵌 Python 3.13.3/`rg` · 零遥测 · 代理协作、步骤管理与 ACP）
> - **[`takagisangmie/slim-cdx`](https://github.com/takagisangmie/slim-cdx)**（`0.178.0-slim.2`，6.6–11.2 MiB —— 零遥测 · 三种模型协议和多文件补丁）

---

## 核心特性

- **使用接口密钥直连三种协议**
  - **OpenAI Responses API**（`/v1/responses`，`Authorization: Bearer`）
  - **OpenAI Chat Completions API**（`/v1/chat/completions`，`Authorization: Bearer`，开箱兼容 OpenAI、DeepSeek、OpenRouter、Ollama、vLLM）
  - **Anthropic Messages API**（`/v1/messages`，`x-api-key`）
  - 持久化凭据支持 Windows 当前用户专属 DACL 或 Unix `0700`/`0600` 权限（`auth login [--global]`、`auth status`、`auth logout`），并具备动态密钥脱敏与子进程环境剥离。
- **跨平台原生执行与检索**
  - **Windows** 按 `pwsh` → 系统 Windows PowerShell 5.1（UTF-8）→ `cmd.exe` 回退，Win32 Job Object（`0x2000`）清理进程树，并在可执行文件尾部以 `CDXOVL01` 格式内嵌经过 SHA-256 校验的 `rg.exe`。
  - **Linux 与 macOS** 按 `bash` → `sh` 在独立进程组内运行（取消/关闭时通过 `-pid` SIGKILL 回收整棵进程树），优先使用系统 `rg` 并内置纯 Go 搜索回退。`apply_patch` 更新与移动文件时自动保留可执行权限位。
  - `doctor` 显示当前搜索引擎与缓存目录（Windows 为 `%LOCALAPPDATA%`，Linux 为 `$XDG_CACHE_HOME` 或 `~/.cache`，macOS 为 `~/Library/Caches`）。设置 `CODEX_DISABLE_EMBEDDED_RG=1` 可强制使用纯 Go 搜索。
- **核心编码助手（对齐 `0.178.0` 架构）**
  - **线程、轮次与事件项** 持久化（`exec`、`review`、`resume --last`、`fork`、`threads list`、`--json`、`-o`、`--output-schema`、`--ephemeral`、`--worktree`/`-w`）。
  - **`apply_patch`** 自由格式补丁引擎（增/删/改/移与 `@@` 上下文匹配）、**`exec_command` + `write_stdin`** 持久命令会话与长输出落盘、**`update_plan`**、**`request_user_input`**、**`spawn_agent`**（`default`/`explorer`/`worker`/`awaiter`）、**`AGENTS.override.md` → `AGENTS.md`** 树形优先级（32 KB 预算）、**90%/95%** 上下文检查点压缩、**按最严格的规则执行**（`allow < prompt < prompt-user < forbidden`）、**技能（`SKILL.md`）**、**钩子**（命令 + HTTP）与 **HTTP MCP**。

---

## 输出上限与截断恢复

每次模型请求默认最多输出 **32,768 个词元**。每次 HTTP 请求的默认超时为 **10 分钟（600 秒）**，包含读取流式响应的时间。

可通过命令行参数 `--max-tokens N` 或环境变量 `CODEX_MAX_TOKENS` 将输出上限设为正整数，命令行优先。Anthropic Messages 与 OpenAI Chat 使用 `max_tokens`，Responses 使用 `max_output_tokens`。请按模型支持的上限设置。

```powershell
$env:CODEX_MAX_TOKENS = '20480'
.\slim-cdx.exe exec '检查失败的测试'
.\slim-cdx.exe exec --max-tokens 24576 --json '修复解析器并运行测试'
```

如果模型耗尽输出额度且没有调用工具，助手会要求模型继续执行。每次用户输入最多自动续写两次，目标模式的自动续轮也共用这两次机会。每次续写都会发出 `max_tokens_continuation` 告警。第三次仍然截断时，命令返回 `max_tokens_truncated` 和非零退出码。截断的答复不会把目标标记为完成，也不会覆盖最终输出文件。

参数不完整的工具调用不会执行。助手会收到与原调用编号关联的错误结果，提示分批重试，每次写入一到两个文件。Anthropic 的错误结果带有 `is_error: true`。同一批次中的完整调用仍会正常执行。用 `list_directory` 和 `read_file` 检查项目，用 `apply_patch` 精准修改，用 `write_file` 写入完整文件。文件工具遵守工作区边界和编辑权限规则。

Anthropic 请求最多设置三个临时 `cache_control` 缓存断点，分别位于非空系统文本、最后一个工具定义和最新用户消息中最后一个非思考内容块。移动断点仅写入当前请求，不会残留在历史消息中，也不会标记思考块。实际缓存命中取决于服务端。

## 目标与自动续轮

进入交互模式后，可先设置目标，再发送第一条指令。设置目标只保存状态，不会立即请求模型。

```text
/goal 修复解析器的失败用例并验证改动
/persistent
先检查最小的失败用例。
/goal status
/status
```

目标完成前禁止覆盖。可用 `/goal clear` 清除，完成后可直接设置新目标。`/persistent` 切换交互模式下的自动续轮，开关随线程保存。`exec` 在目标仍有效时自动处理续轮标记，无需打开此开关。

```sh
slim-cdx exec --goal "修复解析器测试" --max-turns 5 --json
printf '第十七项失败' | slim-cdx exec resume --last '检查以下结果'
printf '新增约束' | slim-cdx exec fork --last '尝试另一种方案'
```

模型可在末尾单独一行写入 `[GOAL_CONTINUE]` 请求继续，或写入 `[GOAL_COMPLETE]` 标记完成。结构化回答可使用 `{"goal_status":"continue"}`、`{"needs_continuation":true}` 或 `{"goal_status":"completed"}`。没有标记时停止续轮，保留当前目标。默认最多八轮，包含首轮。命令行 `--max-turns` 优先于配置项 `max_goal_turns`。到达上限时产生 `goal_turn_limit` 告警。

快照保存模型、服务协议、推理强度、沙箱、审批策略及附加目录。`resume` 和 `fork` 优先恢复这些设置，仅显式命令行参数可覆盖。指定 `--add-dir` 将替换原目录列表。凭据独立读取。`exec resume` 与 `exec fork` 同时收到命令行提示和管道输入时，会在提示后追加 `<stdin>...</stdin>`。动态上下文排在项目指令之前。即使附加目录相互重叠，文件工具仍禁止写入 `.git` 和 `.codex-clone`。

## 支出限制与事件

可在工作区 `.codex-clone/config.json` 中配置以下选项。

```json
{
  "monthly_spending_limit_usd": 30,
  "session_spending_limit_usd": 5,
  "input_usd_per_million": 1,
  "output_usd_per_million": 3,
  "max_goal_turns": 8
}
```

`CODEX_SPENDING_LIMIT_USD` 可覆盖月度限额。限额为零或未设置时不限制对应范围。示例中的输入和输出价格是默认估值，单位为每百万词元的美元数，可按服务商报价调整。模型未返回用量时，按每四个字节约一个词元估算。`/status` 显示已用金额、限额及百分比。正在执行的请求可能使支出超过限额，达到限额后会阻止下一次模型调用。

工作区账本 `.codex-clone/spending.json` 按协调世界时的自然月及会话分别累计。恢复线程沿用会话支出，分叉新建会话且不重复计算历史费用。子代理的费用计入发起会话。临时会话将本次支出保存在内存中，仅在启用月度限额时更新共享月度账本。

`exec --json` 每行输出一个事件。月度和会话支出达到各自限额的 70% 和 85% 时，每档分别发出一次 `warning`，包含 `scope`、`threshold_percent`、`spent_usd` 和 `limit_usd`。脚本可据此区分告警和 `turn.failed` 硬错误。其他事件包括 `subagent.started`、`subagent.completed`、`hook.triggered`、`tool.call`、`tool.result`。工具事件通过 `call_id` 关联，子代理事件通过 `agent_id` 关联。

## 快速开始

前往 [发布页](https://github.com/takagisangmie/slim-cdx/releases) 下载对应平台单文件及 `SHA256SUMS.txt`。

| 系统 | 架构 | 下载文件 | 本地构建体积（`0.178.0-slim.2`） |
|---|---|---|---:|
| Windows | x64 | `slim-cdx-windows-amd64.exe` | 11.22 MiB |
| macOS | Apple Silicon | `slim-cdx-darwin-arm64` | 6.70 MiB |
| macOS | Intel | `slim-cdx-darwin-amd64` | 7.24 MiB |
| Linux | x86-64 | `slim-cdx-linux-amd64` | 7.10 MiB |
| Linux | ARM64 | `slim-cdx-linux-arm64` | 6.56 MiB |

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

需使用 [go.mod](go.mod) 指定的 Go 1.27.4，无需外部模块。

```sh
# macOS / Linux
export CGO_ENABLED=0 GOFLAGS=-buildvcs=false
go vet ./...
go test -count=1 ./...
go build -trimpath -ldflags="-s -w" -o slim-cdx ./cmd/codex-clone
./slim-cdx doctor
```

```powershell
# Windows（内嵌经过 SHA-256 校验的搜索工具）
$env:GOFLAGS = '-buildvcs=false'
$env:CGO_ENABLED = '0'
.\scripts\fetch-rg.ps1 -Destination .build\assets
$env:CODEX_ASSETS_DIR = (Resolve-Path .build\assets).Path
.\scripts\build-standalone.ps1 -Assets $env:CODEX_ASSETS_DIR
$env:CODEX_CLONE_BIN = (Resolve-Path bin\slim-cdx.exe).Path
go vet ./...
go test -count=1 ./...
```

[GitHub Actions](.github/workflows/ci-release.yml) 会在 Ubuntu、macOS 与 Windows 上原生运行 `go vet ./...` 和 `go test -count=1 ./...`，推送 `v*` 标签且三平台全部通过后自动构建 5 平台单文件并发布新版本。

---

## 凭据与执行边界

- `auth login` 默认写入工作区 `.codex-clone/auth.json`，加 `--global` 写入用户目录，交互输入关闭回显并采用系统权限控制与原子替换。
- 默认工作区模式仅直接解析少量字面只读命令。批准其他 Shell 命令后子进程拥有当前用户权限。进程组与 Job Object 负责生命周期回收，不能替代操作系统级文件系统沙箱。仅在可信目录启用完整权限模式或命令钩子。

---

## 版本规范与免责声明

- **版本规范**采用 `<官方版本号>-slim.<修订号>`（例如 `0.178.0-slim.2` 对应上游 `0.178.0`）。
- **免责声明**　本项目是供研究与本地使用的独立洁净室实现，**与 OpenAI 无任何关联、背书或赞助关系**。源码采用 [MIT](LICENSE) 协议开源，Windows 随附组件见[第三方声明](THIRD_PARTY_NOTICES.md)。
