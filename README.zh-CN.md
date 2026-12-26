# slim-cdx

[English](README.md) | [简体中文](README.zh-CN.md)

**`slim-cdx`（`0.180.0-slim.1`）** 是基于上游 [OpenAI Codex](https://github.com/openai/codex) `codex-rs` 工作区（`rust-v0.180.0`，Apache-2.0 协议）裁剪改造的独立原生 Rust 命令行编程助手。

本项目保留了上游核心代理运行时、交互式 REPL 与斜杠命令、无头执行模式（`exec`）、原生 Rust `apply_patch` 补丁引擎、多代理协作（`spawn_agent` / `multi_agent_v2`）、插件/技能/钩子体系、Shell 与沙箱隔离机制以及 MCP 客户端；同时彻底移除了 OTLP/Statsig/Analytics 遥测上报、ChatGPT OAuth 登录强制限制、ratatui/语音/V8 等冗余依赖以及商业策略样板内容。

## 0.180.0-slim.1 更新

例如，运行 `slim-cdx exec --effort high --verbosity low --reasoning-summary concise "检查失败的测试"` 可单独设置本次请求的推理强度、回答详略和摘要样式。`slim-cdx review` 也支持这三个参数。Responses 使用原生推理和文本选项，Chat 使用原生强度和详略字段，Messages 对支持的强度使用 `output_config.effort`。Chat 和 Messages 通过系统文本传递摘要偏好，Messages 的回答详略也采用这种方式。指定强度和服务等级前，请确认所用模型支持这些选项。

新会话可指定 `--service-tier`，新任务或审查可使用 `--read-memories`、`--no-read-memories`，本地执行任务可使用 `--approvals-reviewer`、`--web-search`。自动压缩会预先计入待发送的提示文本。设置 `features.mcp_2026_07_28 = true` 后，兼容的 MCP 服务可返回任务，并在终端或 JSONL 中报告进度。设置 `features.mcp_direct_call_mixed_output = true` 可以在结构化结果之外保留内容不同的文本。

## 核心特性

- **零遥测与免登录直连**
  - 移除所有 OTLP 上报、Statsig 网络评估与埋点逻辑，无后台遥测请求。
  - 无需 ChatGPT 账号登录，直接通过 API 密钥（`ANTHROPIC_API_KEY`、`OPENAI_API_KEY`、`CODEX_API_KEY` 或自定义 `env_key`）连接官方或兼容网关。
- **多协议原生适配（`--provider anthropic|openai|responses`）**
  - `anthropic`：Anthropic Messages API（`/v1/messages`，`x-api-key` + `anthropic-version: 2023-06-01`），自动在静态系统提示词、最后一个工具定义以及最新非 thinking 用户轮次注入 3 个 `cache_control: {"type": "ephemeral"}` 缓存断点。
  - `openai`：OpenAI Chat Completions API（`/v1/chat/completions`，`Authorization: Bearer`）。
  - `responses`：OpenAI Responses API（`/v1/responses`，`Authorization: Bearer`）。
- **大上下文与高输出默认值**
  - 默认上下文窗口：**`500000`** tokens（支持 `--context-window`、`CODEX_CONTEXT_WINDOW` 以及 `~/.codex/config.toml` 中的 `context_window` / `model_context_window` 覆盖）。
  - 默认最大输出：**`131072`** tokens（128 KiB，支持 `--max-tokens`、`CODEX_MAX_TOKENS` 以及 `~/.codex/config.toml` 中的 `max_tokens` / `max_output_tokens` 覆盖）。
  - 支持配置 `max_turns`（默认无限制，无 64 步硬上限）。
- **工程安全与流式容错**
  - 原生 `apply_patch` 严格保留原始文件的 CRLF（`\r\n`）换行符与末尾缺失换行符状态。
  - 工具输出使用内存首尾截断（head+tail），不在项目根目录残留未跟踪的临时输出目录。
  - Anthropic 返回 `max_tokens` 或 Chat 返回 `length` 时，每个用户轮次最多自动续写两次。客户端保留已完成的文本，丢弃该次截断的整批工具调用，并要求模型分批提交。第三次仍截断时，`exec` 报告 `max_tokens_truncated` 并以非零状态退出。原生 Responses 可能在中断前已执行完整的工具调用，因此其 `max_output_tokens` 仍按未完成响应报错退出。
  - 对 SSE `unexpected EOF`、未完成流提前断开、HTTP `429` 与 `5xx`/`502` 响应自动指数退避重连。
  - 保留上游工作区路径限制、密钥脱敏、权限审批与进程树清理机制。

## 使用示例

Windows 用户在当前终端中设置服务商的环境变量后即可运行 `slim-cdx`，无需先创建配置文件或手动切换代码页。仅有 Anthropic 凭据时自动使用 Anthropic Messages。提供 OpenAI 凭据时默认使用 Chat Completions，包括同时设置两组凭据的情况。显式指定的服务商和模型优先。

交互期间临时使用 UTF-8，退出时还原控制台设置。使用退格键和左右方向键编辑，按 Ctrl+J 换行，也可在行尾输入反斜杠后按回车。生成过程中按 Ctrl+C 中断当前回复，空闲时按 Ctrl+C 退出。审批时输入 `y` 批准一次、`s` 批准本次会话或 `n` 拒绝。

```bash
# 交互式会话与斜杠命令（/plan、/compact、/review、/diff、/model、/skills、/mcp、/agents、/rewind、/exit）
slim-cdx
slim-cdx resume --last
slim-cdx fork --last
slim-cdx agents

# 使用 Anthropic Messages 协议无头执行
slim-cdx exec \
  --provider anthropic \
  --dangerously-bypass-approvals-and-sandbox \
  --max-tokens 131072 \
  --context-window 500000 \
  --json "检查 Cargo.toml 并总结主要依赖"

# 使用 OpenAI Chat Completions 协议无头执行
slim-cdx exec --provider openai --json "解释 src/main.rs 的结构"

# 诊断、特性开关、插件、调试、会话管理、迁移与 Schema 导出
slim-cdx doctor --json
slim-cdx features list
slim-cdx plugin list
slim-cdx debug models --bundled
slim-cdx migrate-rollouts --json
slim-cdx app-server generate-json-schema --out ./schemas

# 查看版本
slim-cdx --version
```

## 配置（`~/.codex/config.toml`）

```toml
model_provider = "anthropic"
model = "claude-sonnet-4-20250514"
max_tokens = 131072
context_window = 500000

[model_providers.anthropic]
base_url = "https://api.anthropic.com"
env_key = "ANTHROPIC_API_KEY"

[model_providers.openai]
base_url = "https://api.openai.com/v1"
env_key = "OPENAI_API_KEY"
```

支持的环境变量：

- `ANTHROPIC_BASE_URL`、`ANTHROPIC_API_KEY`（或 `ANTHROPIC_AUTH_TOKEN`）、`ANTHROPIC_MODEL`
- `OPENAI_BASE_URL`、`OPENAI_API_KEY`（或 `CODEX_API_KEY`）、`OPENAI_MODEL`
- `CODEX_MAX_TOKENS`、`CODEX_CONTEXT_WINDOW`

接入 Command Code 等网关时，Messages、Chat Completions 和 Responses 三种协议都会自动发送 `session-id` 请求头。多轮对话、工具调用、重试、续写、上下文压缩和 `exec resume` 恢复会话时沿用同一标识，新会话自动分配新标识，无需手动配置固定值。Messages 和 Chat 保留用户配置的请求头，并省略程序自动生成的 Codex 专属元数据。

## 构建与测试

```bash
cargo check --bin slim-cdx
cargo test -p codex-apply-patch --lib
cargo test -p codex-api --lib
cargo test -p codex-core --test slim_session_headers --test slim_max_tokens
cargo build --release --bin slim-cdx
# 默认测试 bin/slim-cdx.exe，也可将 SLIM_CDX_BIN 设为刚构建的可执行文件路径。
python scripts/test_max_tokens.py
python scripts/test_session_headers.py
python scripts/test_180.py
# Windows x64、Python 3 和 PowerShell 7，使用本地模拟服务
python scripts/test_windows_console.py
```

## 开源协议

基于 Apache License 2.0 协议发布，详见 [LICENSE](LICENSE) 与 [NOTICE](NOTICE)。
