# slim-cdx

[English](README.md) | [简体中文](README.zh-CN.md)

**`slim-cdx` (`0.179.0-slim.5`)** is a trimmed, standalone native Rust coding CLI built directly from the upstream [OpenAI Codex](https://github.com/openai/codex) `codex-rs` workspace (`rust-v0.179.0`, Apache-2.0).

It keeps the core agent runtime, interactive REPL + slash commands, headless `exec` runner, native `apply_patch` engine, multi-agent teamwork (`spawn_agent` / `multi_agent_v2`), plugins/skills/hooks, shell/sandbox containment, and MCP client, while removing OTLP/Statsig/analytics telemetry, ChatGPT OAuth login walls, ratatui/voice/V8 runtime bloat, and commercial boilerplate.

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

## Building & Testing

```bash
cargo check --bin slim-cdx
cargo test -p codex-apply-patch --lib
cargo test -p codex-api --lib
cargo build --release --bin slim-cdx
# Probe bin/slim-cdx.exe or set SLIM_CDX_BIN to the freshly built executable.
python scripts/test_max_tokens.py
```

## License

Licensed under the Apache License, Version 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
