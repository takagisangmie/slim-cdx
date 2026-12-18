# slim-cdx

[英文版](README.md) | [简体中文](README.zh-CN.md)

**`slim-cdx`（`0.178.0-slim.5`）** 是用 Go 标准库实现的零遥测单文件编码助手，对齐上游 `0.178.0`。不包含任何遥测/OTLP 上报代码，不会向任何官方服务器发送后台数据，仅通过你配置的密钥直连指定模型服务，支持 Windows、macOS 与 Linux。

Windows 版为 **11.64 MiB**，包含经过 SHA-256 校验的 `rg.exe`。其余四个平台为 **6.94–7.67 MiB**，可使用系统已有的 `rg`，也可直接使用内置搜索。

> 同系列的三个项目
> - **[`takagisangmie/slim-cc`](https://github.com/takagisangmie/slim-cc)**（`2.1.351-slim.6`，87–121 MiB —— Node 24 SEA · 零遥测 · 技能、后台子代理、钩子和独立工作区）
> - **[`takagisangmie/slim-agy`](https://github.com/takagisangmie/slim-agy)**（`1.5.32-slim.6`，8.3–23.6 MiB —— Go + Windows 内嵌 Python 3.13.3/`rg` · 零遥测 · 代理协作、步骤管理与 ACP）
> - **[`takagisangmie/slim-cdx`](https://github.com/takagisangmie/slim-cdx)**（`0.178.0-slim.5`，6.9–11.6 MiB —— 零遥测 · 三种模型协议和多文件补丁）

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
  - **`apply_patch`** 自由格式补丁引擎（增/删/改/移与 `@@` 上下文匹配）、**`exec_command` + `write_stdin`** 持久命令会话与长输出落盘、**`update_plan`**、**`request_user_input`**、**`spawn_agent`**（`default`/`explorer`/`worker`/`awaiter`）、**`AGENTS.override.md` → `AGENTS.md`** 树形优先级（32 KB 预算）、**90%/95%** 上下文检查点压缩、**按最严格的规则执行**（`allow < prompt < prompt-user < forbidden`）、**技能（`SKILL.md`）**、**钩子**（命令 + HTTP）与 **HTTP + stdio MCP**。

---

## 配置与项目指令

工作区的 `.codex-clone/config.json` 继续提供原有配置，包括支出限制与钩子。普通配置项按以下顺序覆盖，后面的值优先。

1. 原有工作区 JSON，然后读取用户目录中的 `~/.codex/config.toml`。
2. 最近的 Git 仓库根目录下的 `.codex/config.toml`。没有 Git 仓库时使用工作区根目录。
3. 指定 `--profile NAME` 后，依次应用用户和项目文件中的 `[profiles.NAME]`。
4. 按顺序应用多次 `-c key=value`，再应用 `--model` 等专用命令行参数。

`CODEX_MAX_TOKENS` 优先于文件默认值，显式的 `-c max_tokens=...` 和 `--max-tokens N` 又优先于该环境变量。内置解析器支持下方所示的 TOML 子集，包括带引号的字符串、整数、注释、点号路径和多行数组。`model_provider` 可选 `responses`、`openai`（聊天补全）或 `anthropic`。MCP 支持 HTTP 和本地标准输入输出传输。请只在可信项目中加载本地配置。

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

# 可选的 HTTP MCP 服务
# [mcp_servers.docs]
# url = "http://localhost:8765/mcp"
```

```powershell
.\slim-cdx.exe --profile inspect -c model=my-model exec '追踪订单校验流程'
.\slim-cdx.exe doctor -c approval_policy=on-failure -c sandbox_mode=workspace-write
.\slim-cdx.exe mcp list -c mcp_servers.docs.url=http://localhost:8765/mcp
```

会话启动时记录当前目录、操作系统、命令解释器、分支和技能目录。从仓库根目录到工作目录，每层优先使用非空的 `AGENTS.override.md`，其次使用 `AGENTS.md`。总字节预算不足时优先保留更深层的指令。读取时拒绝符号链接路径。若要重新加载修改后的指令，请开启新会话。

## 图片、本地 MCP 与公开网页

```powershell
.\slim-cdx.exe exec -i before.png --image after.webp '比较两个界面的布局'
.\slim-cdx.exe mcp add docs https://example.org/mcp
.\slim-cdx.exe mcp add local my-mcp-server --stdio
.\slim-cdx.exe mcp list
.\slim-cdx.exe mcp remove local
```

可重复使用 `-i` 或 `--image` 添加多张本地图片，交互模式下可直接输入 `@screenshots/cart.png`。模型还可在执行过程中通过 `view_image` 查看图片。文件访问受工作区和额外目录规则约束。每个文件须具有 PNG、JPEG、GIF 或 WebP 格式签名，且不超过 5 MiB。请使用具备视觉能力的模型。图片数据会发送给所配置的服务。事件与线程快照不保存图片原始数据，从磁盘恢复会话后需要重新附加。

可在 `config.toml` 中为每个 MCP 服务配置 HTTP 地址 `url` 或本地命令 `command`。命令参数直接传给可执行文件。环境变量既可使用行内表 `env`，也可使用独立的 `[mcp_servers.local.env]` 配置段。

```toml
[mcp_servers.local]
command = "my-mcp-server"
args = ["--stdio"]
env = { LOG_LEVEL = "warn" }
framing = "auto"
```

本地 MCP 服务以当前系统用户的权限运行，请只配置可信的程序和参数。工作区模式会在启动前询问，只读和计划模式会跳过本地服务。非交互客户端无法确认待审批的请求。完整访问模式仍会检查前缀规则。`mcp add` 与 `mcp remove` 修改原有工作区配置，TOML 中定义的条目应在对应文件中修改。

客户端依次发送 `initialize` 和 `notifications/initialized`，通过 `tools/list` 发现工具，再复用同一进程执行 `tools/call`。自动模式先使用换行 JSON，若在初始化期间遇到文件结束或三秒探测超时，则重启服务并尝试 `Content-Length` 帧。启动较慢的换行服务可选 `framing = "jsonl"`，仅支持帧头的服务可选 `"content-length"`。单次调用超时为 30 秒。超时、中断或会话退出时会回收本地进程树。

`/mcp` 显示连接状态，`/mcp resources [服务名]` 列出资源，`/mcp read 服务名 URI` 读取资源。模型可使用 `mcp_call`，将 `name` 设为 `resources/list` 或 `resources/read`，并在 `arguments` 中传入 `server`，读取时还需 `uri`。标准输入输出连接断开后，该服务在本轮保持离线，下轮重新连接并刷新工具。客户端不会自动重放未收到答复的调用，再次发起前应先确认外部操作是否已经生效。

`fetch_url` 默认关闭。可用 `-c allow_fetch_url=true`、同名 TOML 顶层配置或完整访问模式开启，计划模式始终禁用。只支持公开的 HTTP(S) 地址。客户端逐次检查重定向，拒绝私有及特殊地址段，拒绝同时包含公网和私网地址的解析结果，直接连接已验证的地址。读取时间上限为 20 秒，最多读取 1 MiB，移除网页脚本和样式后返回最多 32,000 字节的文本。获取的网页内容会提交给配置的模型。

## 应用服务器与终端

运行 `slim-cdx app-server` 后，可经标准输入和输出逐行交换 JSON-RPC 2.0 对象。请依次发送以下请求，将 `THREAD_ID` 和 `TURN_ID` 替换为启动请求返回的实际编号，仅在任务运行期间发送中断。

```jsonl
{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}
{"jsonrpc":"2.0","id":2,"method":"thread/start","params":{}}
{"jsonrpc":"2.0","id":3,"method":"thread/list","params":{}}
{"jsonrpc":"2.0","id":4,"method":"turn/start","params":{"threadId":"THREAD_ID","input":[{"type":"text","text":"检查测试用例"}]}}
{"jsonrpc":"2.0","id":5,"method":"turn/interrupt","params":{"threadId":"THREAD_ID","turnId":"TURN_ID"}}
{"jsonrpc":"2.0","id":6,"method":"shutdown"}
```

服务器一次处理一个活跃轮次。`initialize` 返回可用方法列表，`model/list` 在本地列出当前配置的模型。给 `thread/resume` 或 `thread/fork` 传入 `{"threadId":"THREAD_ID"}` 可恢复或分叉已保存的线程。请使用原来的模型服务协议。文件访问范围由宿主限制，恢复和分叉都会继承计划模式。改变线程和轮次状态的请求可携带字符串 `params.idempotencyKey`。相同方法和参数重用首次成功响应，参数不同则报错。当前进程仅保留最近 256 条幂等记录。

除 `--ephemeral` 模式外，`thread/list` 还会显示已保存的线程编号。通知包括 `item/started`、`item/completed` 和 `turn/completed`。最终状态为 `completed`、`failed` 或 `interrupted`。中断后可继续发送新请求。服务器沿用命令行指定的工作区、沙箱和审批策略。

交互模式下按 Ctrl+C 可取消当前模型请求或命令并返回提示符。兼容终端内的补丁和 `/diff` 用绿色表示新增、红色表示删除、青色表示修改块标题。计划步骤显示 ✔、▶ 和 ○。重定向输出、设置 `NO_COLOR` 或使用 `--json` 时关闭 ANSI 样式。

使用 `exec --output-schema JSON或路径` 时，若最终答复未通过校验，助手会发起一次针对性的纠错请求。再次失败时返回非零退出码，不写入最终输出文件。使用 `--json` 时可检查 `schema_retry` 告警和轮次结束事件。

## 审批、编辑与交互

`--sandbox read-only|workspace-write|danger-full-access` 可以与 `--ask-for-approval` 的四种策略独立组合。`--add-dir` 可添加文件访问目录。受限模式直接解释字面形式的 `pwd`、`ls`、`cat` 和 `echo`。只读与计划模式禁止编辑和非受限命令。工作区模式需要确认才能启动非受限命令。完整访问模式下仍会检查审批策略和前缀规则。

| 审批策略 | 行为 |
|---|---|
| `untrusted` | 除可信字面命令和规则明确允许的前缀外，执行前询问。 |
| `on-failure` | 先尝试受限解释器。遇到不支持的命令，再询问是否启动非受限命令。 |
| `on-request` | 可用 `sandbox_permissions=require_escalated` 显式请求提升。需要额外权限时询问。 |
| `never` | 不弹出确认，直接拒绝需要审批的操作。 |

用户和项目目录下的 `.codex/rules/*.rules` 支持 `prefix_rule(pattern=["git", ["reset", "clean"]], decision="forbidden")` 等声明。前缀按命令词匹配。多来源规则累积生效，`forbidden` 优先于 `prompt`，`prompt` 优先于 `allow`。允许规则不能扩大沙箱权限。复杂命令会更保守地处理。前缀规则无法检查被调用程序内部的所有行为。

`apply_patch` 会先校验所有文件与修改块，依次尝试精确匹配、忽略行尾空白、忽略两端空白，并保留上下文原有的空白、逐行混用的 LF 和 CRLF 以及文件末尾无换行的状态。失败时报告补丁行与期望上下文，成功时按文件显示 `+新增行数/-删除行数`。单个文件采用原子替换，后续写入失败时尝试回滚已写文件。进程意外中断仍有可能打断多文件操作。

不带参数运行 `slim-cdx` 可查看流式答复和工具进度。用 `@src/cart.js` 附加工作区文本，合计上限 128 KiB。用 `!echo ready` 按当前策略运行命令。耗时工具命令会返回 `session_id`，模型可通过 `write_stdin` 发送输入或拉取增量输出。超长输出会写入可用 `read_file` 回读的文件。

- `/help`、`/history`、`/branches` 和 `/export [路径]` 直接在本地执行。导出会将脱敏后的对话写入新的 Markdown 文件，默认文件名为 `thread-<id>.md`。未知命令会提示相近的命令。如需发送以斜杠开头的普通消息，请写 `//`。
- 交互终端按 Tab 补全命令或路径。带空格的文件可写成 `@"中文 文件.txt"` 或 `@'my shot.png'`。带边界的多行粘贴会统一 CR、LF 和 CRLF，按回车后整段提交。使用 `/statusbar off` 或 `CODEX_NO_STATUS=1` 隐藏提示符详情。
- `--continue` 恢复最近的线程。即使切换到完整访问沙箱，恢复与分叉仍会继承计划模式。需明确输入 `/plan` 退出后才能编辑。`/compact [重点]` 会在本地摘要中保留指定重点和匹配的摘录。
- 工具审批时可输入 `y` 单次允许、`s` 在本次会话允许相同动作和参数、`e` 编辑参数或 `n 理由` 拒绝并反馈。编辑后重新检查策略。切换线程或修改权限时清除会话授权。连续相同调用在第 3、5、8、12 次发出提醒，第 13 次在执行前停止本轮。空输入轮询和等待代理不计入。
- `/status`、`/model`、`/approvals`、`/sandbox`、`/cost`、`/usage`、`/mcp` 和 `/skills` 用于查看或调整设置。
- `/init` 创建初始 `AGENTS.md`，保留已有文件。`/plan` 切换计划模式，`/compact` 压缩上下文，`/diff` 和 `/review` 用于查看差异与审查变更。
- `/resume [ID]`、`/fork [ID]` 与 `/clear` 用于切换线程。`/rewind [N]` 恢复最近 N 步的对话、计划和已跟踪文件，默认一步。非临时线程在 `.codex-clone/threads/<id>/rewind.json` 中私密保存最多 20 个检查点，重启后仍可使用。单个文件的每份快照上限为 4 MiB，序列化历史合计上限为 32 MiB，优先保留最近的步骤。遇到超限或文件内容包含活跃密钥时，该步及更早的记录将舍弃。该目录可能含敏感内容，请妥善保管。检测到后续外部改动时停止恢复。已产生的支出仍会保留。
- 文件工具直接记录修改。命令执行前后会尽量为工作区内可访问的普通文件建立快照，单文件上限 4 MiB，合计上限 32 MiB、10,000 个文件。保护路径、`.build`、`node_modules`、工作区外的影响、异步后台修改与远端服务不在恢复保证范围内。

## 代码审查与结构化输出

```powershell
.\slim-cdx.exe review --uncommitted '检查舍入错误'
.\slim-cdx.exe review --base main --json
.\slim-cdx.exe review --commit ab12cd3
```

默认审查相对 HEAD 的变更和可读的未跟踪文本文件。指定分支时，将工作区与共同祖先比较。指定提交时，检查该次提交。空差异会在本地直接结束。没有 Git 时，默认审查从工作区抽取可访问的文本，指定版本则需要 Git。审查仅使用只读工具，要求按 P0 至 P3 的优先级报告具体问题。符合 `[P1] src/cart.js:42 - 金额计算有误` 格式的发现会进入 `turn.completed` 的 `findings` 数组，包含优先级、路径、行号与说明。

`--json` 输出 `thread.started`、`turn.started`、配对的 `item.started` 与 `item.completed`，以及 `turn.completed` 或 `turn.failed`。单轮 `usage` 包含 `input_tokens`、`cached_input_tokens` 和 `output_tokens`，`total_usage` 记录线程累计值。`plan.updated` 提供计划说明和步骤。默认有 16 个工具。MCP 工具较多或定义较大时，借助 `mcp_call` 按需列出和调用，保证首轮最多 18 个工具，序列化工具定义不超过 4,800 字节。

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

快照保存计划模式、模型、服务协议、推理强度、沙箱、审批策略及附加目录。`resume` 和 `fork` 优先恢复这些设置，仅显式命令行参数可覆盖。指定 `--add-dir` 将替换原目录列表。凭据独立读取。`exec resume` 与 `exec fork` 同时收到命令行提示和管道输入时，会在提示后追加 `<stdin>...</stdin>`。动态上下文排在项目指令之前。即使附加目录相互重叠，文件工具仍禁止写入 `.git` 和 `.codex-clone`。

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

| 系统 | 架构 | 下载文件 | 本地构建体积（`0.178.0-slim.5`） |
|---|---|---|---:|
| Windows | x64 | `slim-cdx-windows-amd64.exe` | 11.64 MiB |
| macOS | Apple Silicon | `slim-cdx-darwin-arm64` | 7.08 MiB |
| macOS | Intel | `slim-cdx-darwin-amd64` | 7.67 MiB |
| Linux | x86-64 | `slim-cdx-linux-amd64` | 7.52 MiB |
| Linux | ARM64 | `slim-cdx-linux-arm64` | 6.94 MiB |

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

- **版本规范**采用 `<官方版本号>-slim.<修订号>`（例如 `0.178.0-slim.5` 对应上游 `0.178.0`）。
- **免责声明**　本项目是供研究与本地使用的独立洁净室实现，**与 OpenAI 无任何关联、背书或赞助关系**。源码采用 [MIT](LICENSE) 协议开源，Windows 随附组件见[第三方声明](THIRD_PARTY_NOTICES.md)。
