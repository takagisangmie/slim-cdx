# slim-cdx

[English](README.md) | [简体中文](README.zh-CN.md)

**`slim-cdx` (`0.180.0-slim.1`)** is a trimmed, standalone native Rust coding CLI built directly from the upstream [OpenAI Codex](https://github.com/openai/codex) `codex-rs` workspace (`rust-v0.180.0`, Apache-2.0).

It keeps the core agent runtime, interactive REPL + slash commands, headless `exec` runner, native `apply_patch` engine, multi-agent teamwork (`spawn_agent` / `multi_agent_v2`), plugins/skills/hooks, shell/sandbox containment, and MCP client, while removing OTLP/Statsig/analytics telemetry, ChatGPT OAuth login walls, ratatui/voice/V8 runtime bloat, and commercial boilerplate.

## Changes in 0.180.0-slim.1

`slim-cdx exec --effort high --verbosity low --reasoning-summary concise "Inspect the failing test"` sets preferences for this run. The same three flags work with `slim-cdx review`. Responses uses native reasoning and text controls. Chat uses native effort and verbosity. Messages uses `output_config.effort` for supported levels. Chat and Messages express summary preferences in system text, as does Messages for verbosity. Check model support before requesting a specific effort or service tier.

Use `--service-tier` for a new conversation, `--read-memories` or `--no-read-memories` for a fresh prompt or review, and `--approvals-reviewer` or `--web-search` with a local exec prompt. Automatic compaction now counts pending prompt text. Enable `features.mcp_2026_07_28 = true` for compatible MCP servers to return tasks and report progress in the terminal or JSONL. Set `features.mcp_direct_call_mixed_output = true` to retain distinct text alongside structured MCP results.

## Key Capabilities

- **Zero Telemetry & Zero Login Lock-In**
  - All OTLP exporters, Statsig network evaluations, and analytics clients are removed or replaced with zero-network no-op stubs.
  - Works offline or against any self-hosted/third-party endpoint using direct API keys (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `CODEX_API_KEY`, or custom `env_key`).
- **Multi-Protocol Direct API Support (`--provider anthropic|openai|responses`)**
  - `anthropic`: Anthropic Messages API (`/v1/messages`, `x-api-key` + `anthropic-version: 2023-06-01`) with three `cache_control: {"type": "ephemeral"}` prompt-cache breakpoints on the static system prompt, last tool definition, and latest non-thinking user turn.
  - `openai`: OpenAI Chat Completions API (`/v1/chat/completions`, `Authorization: Bearer`).
  - `responses`: OpenAI Responses API (`/v1/responses`, `Authorization: Bearer`).
- **Large Context & Output Defaults**
  - Default context window: **`500000`** tokens (`--context-window`, `CODEX_CONTEXT_WINDOW`, or `context_window` / `model_context_window` in `~/.codex/config.toml`).
  - Default max output tokens: **`131072`** tokens (128 KiB, `--max-tokens`, `CODEX_MAX_TOKENS`, or `max_tokens` / `max_output_tokens` in `~/.codex/config.toml`).
  - Configurable `max_turns` (unlimited by default; no 64-step limit).
- **Mechanical Safety & Stream Resilience**
  - Native Rust `apply_patch` preserves strict CRLF (`\r\n`) line endings and missing trailing newlines.
  - Head+tail output truncation stays in memory without writing untracked spill directories into the project root.
  - Anthropic `max_tokens` and Chat `length` trigger up to two continuation steps per user turn. The client retains completed text and discards the truncated tool batch before requesting smaller calls. A third truncation produces `max_tokens_truncated` and a nonzero `exec` exit. Native Responses `max_output_tokens` remains a terminal incomplete response because that protocol can dispatch completed tools before the interruption.
  - Automatic backoff reconnect on SSE `unexpected EOF`, incomplete streams, `429`, and `5xx`/`502` responses.
  - Workspace path containment, secret redaction, sandbox modes, and process-tree cleanup are preserved from upstream `codex-rs`.

## Usage

On Windows, set your provider's environment variables in the current shell and run `slim-cdx`. No configuration file or manual code page change is required. With only Anthropic credentials, the CLI selects Anthropic Messages. OpenAI credentials select Chat Completions, including when both sets are present. Explicit provider and model selections take precedence.

The Windows prompt temporarily uses UTF-8 and restores the console on exit. Use Backspace and the arrow keys to edit. Use Ctrl+J for a line break, or end a line with a backslash and press Enter. Ctrl+C interrupts an active reply and exits at an idle prompt. At approval prompts enter `y` for one action, `s` for the session or `n` to decline.

```bash
# Interactive REPL with slash commands (`/plan`, `/compact`, `/review`, `/diff`, `/model`, `/skills`, `/mcp`, `/agents`, `/rewind`, `/exit`)
slim-cdx
slim-cdx resume --last
slim-cdx fork --last
slim-cdx agents

# Headless execution against Anthropic Messages API
slim-cdx exec \
  --provider anthropic \
  --dangerously-bypass-approvals-and-sandbox \
  --max-tokens 131072 \
  --context-window 500000 \
  --json "Inspect Cargo.toml and summarize dependencies"

# Headless execution against OpenAI Chat Completions API
slim-cdx exec --provider openai --json "Explain src/main.rs"

# Diagnostics, features, plugins, debug, sessions, migrations, schemas
slim-cdx doctor --json
slim-cdx features list
slim-cdx plugin list
slim-cdx debug models --bundled
slim-cdx migrate-rollouts --json
slim-cdx app-server generate-json-schema --out ./schemas

# Check version
slim-cdx --version
```

## Configuration (`~/.codex/config.toml`)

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

Environment variables:

- `ANTHROPIC_BASE_URL`, `ANTHROPIC_API_KEY` (or `ANTHROPIC_AUTH_TOKEN`), `ANTHROPIC_MODEL`
- `OPENAI_BASE_URL`, `OPENAI_API_KEY` (or `CODEX_API_KEY`), `OPENAI_MODEL`
- `CODEX_MAX_TOKENS`, `CODEX_CONTEXT_WINDOW`

For gateways such as Command Code, Messages, Chat Completions and Responses automatically send a `session-id` header. The ID stays the same across turns, tool calls, retries, continuations, compaction and `exec resume`. A new conversation gets a new ID. You don't need to configure a static ID. Messages and Chat retain your provider headers and omit automatically generated Codex-specific metadata.

## Building & Testing

```bash
cargo check --bin slim-cdx
cargo test -p codex-apply-patch --lib
cargo test -p codex-api --lib
cargo test -p codex-core --test slim_session_headers --test slim_max_tokens
cargo build --release --bin slim-cdx
# Probe bin/slim-cdx.exe or set SLIM_CDX_BIN to the freshly built executable.
python scripts/test_max_tokens.py
python scripts/test_session_headers.py
python scripts/test_180.py
# Windows x64, Python 3 and PowerShell 7, with a local mock server
python scripts/test_windows_console.py
```

## License

Licensed under the Apache License, Version 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
