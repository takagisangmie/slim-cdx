# slim-cdx 0.180.0-slim.1 本地验证

2026-12-26，Windows x64，Rust / Cargo 1.97.0，`x86_64-pc-windows-gnu`。上游范围为 [rust-v0.179.0 至 rust-v0.180.0](https://github.com/openai/codex/compare/rust-v0.179.0...rust-v0.180.0) 的 168 个提交。本次仅移植适用于精简版的代码。

## 产物

- `cargo check --locked --offline --bin slim-cdx -j 6 --message-format short` 和 `cargo build --bin slim-cdx --release --offline --locked -j 7` 成功。编译器仍报告部分弃用和未使用代码警告。
- `bin/slim-cdx.exe --version` 输出 `slim-cdx 0.180.0-slim.1`。文件大小为 259,376,128 字节，SHA-256 为 `5c65d655d55d435ff28f6a28f856f14abb03ca879ee89400961486cc4e4fdd9b`，与 `bin/SHA256SUMS.txt` 一致。

## 重点变化

- `exec` 与 `review` 均接受 `--effort`、`--verbosity`、`--reasoning-summary`。Responses 使用原生参数，Chat 通过系统文本传达摘要偏好，Messages 使用支持的 `output_config.effort` 档位并通过系统文本传达详细程度和摘要偏好。保留自定义网关、稳定会话头、三处缓存断点、500,000 上下文、131,072 输出及无限轮次。
- 本地新会话增加服务分层选择。按命令类型支持审批复核、网页搜索和记忆读取开关。预压缩计入待提交文本，缩短历史时保留本轮输入。
- 支持 MCP 长任务、取消、进度合并和混合结果，改进项目配置查找、历史读取、根代理延迟回复唤醒、命令进程标识管理、Windows 配置目录访问与 Linux 挂载清理。
- 沿用精简版零遥测和直接 API 密钥路径。未引入 OTLP、Statsig 网络客户端、云线程、登录门槛或桌面界面。上游 #68976、#68425、#68642 对应的 TUI 导出、切换目录和外部编辑器路径在本仓中不存在。

## 无界面回归

所有进程测试均使用临时工作目录和隔离的 `CODEX_HOME`。以 `SLIM_CDX_BIN` 指向打包后的程序，运行下列 Python 标准库测试，共 25 项通过。

| 命令 | 通过 | 覆盖 |
|---|---:|---|
| `python -B scripts/test_180.py` | 2 | 三协议分别实跑 exec 和 review，覆盖配置优先级和 HTTP 请求体。模拟 MCP 服务只收到一次 tools/call、三次 tasks/get。重复进度只显示一次，文本和结构化数据均进入下轮请求 |
| `python -B scripts/test_session_headers.py` | 6 | 52 次 HTTP POST。内置和自定义网关验证重试、续写、工具循环、恢复、新会话、压缩和请求头隔离 |
| `python -B scripts/test_max_tokens.py` | 8 | D2 恢复、最多两次续写、耗尽后退出 1、丢弃截断工具批次、Responses incomplete 保持终止 |
| `python -B scripts/test_windows_console.py` | 9 | 无界面 ConPTY 下实跑 cmd 和 pwsh、有无配置、中文多行编辑、工具审批及 Ctrl+C。代码页 936 → 65001 → 936，前后控制台状态一致，退出码 0，残留进程为空 |

## Cargo 回归

选定套件去重后共 **790 项通过，0 失败、0 忽略**。表中列出 `cargo test --offline --locked` 后的参数，均以 `--test-threads=1` 串行运行测试。仅统计最终成功运行，每个测试只计一次。

| 测试目标及筛选条件 | 通过 |
|---|---:|
| `-p codex-cli --bin slim-cdx --config 'profile.test.package.codex-cli.strip="symbols"'` | 26 |
| `-p codex-core --test slim_180 --test slim_defaults --test slim_max_tokens --test slim_session_headers` | 10 |
| `-p codex-exec --lib` | 76 |
| `-p codex-api --lib --test clients --test sse_end_to_end` | 283 |
| `-p codex-utils-json-equality -p codex-utils-path-uri -p codex-model-provider-info -p codex-models-manager -p codex-apply-patch --lib` | 274 |
| `-p codex-config --lib -- project_layers managed_project_discovery memory_preference` | 12 |
| `-p codex-mcp --lib -- client_tool_catalog` | 3 |
| `-p codex-mcp --lib -- startup_wait_tests` | 3 |
| `-p codex-rmcp-client --test mcp_2026_mrtr -- tasks::` | 22 |
| `-p codex-rmcp-client --lib -- tool_task` | 3 |
| `-p codex-rmcp-client --lib -- telemetry_tests aggregate_store_readers_share_access_while_writers_remain_exclusive` | 6 |
| `-p codex-app-server-client --lib -- progress_tests` | 2 |
| `-p codex-protocol --lib -- mcp_content mcp_output` | 6 |
| `-p codex-sandboxing --lib -- windows` | 5 |
| `-p codex-message-history --lib` | 12 |
| `-p codex-rollout --lib -- full_history_load_preserves_records_and_errors_across_representations` | 1 |
| `-p codex-login --test slim_default_headers` | 12 |
| `-p codex-windows-sandbox --lib -- acl::tests acl_tests no_reparse_dir::tests profile_access runtime_ownership::tests` | 34 |

测试夹具按精简版适配了本地认证、顶层 `-c` 参数传递和远程配置模拟协议。MCP 验证实际启动、取消和存储结果，并检查无全局指标导出器。工作区显式登记了历史组件，便于独立测试，不增加 CLI 运行时依赖。

只在本机执行 Windows 测试。Linux 和 macOS 目标留给仓库现有 CI，未触发远程任务。未使用真实付费服务，未创建提交、标签或发布。

## 选择性移植的 58 个上游 PR

#68367、#68370、#68372、#68374、#68378、#68384、#68392、#68439、#68448、#68499、#68501、#68510、#68515、#68521、#68557、#68559、#68567、#68585、#68595、#68597、#68618、#68630、#68636、#68662、#68663、#68671、#68680、#68687、#68728、#68771、#68802、#68805、#68815、#68816、#68822、#68825、#68826、#68858、#68887、#68890、#68907、#68914、#68933、#68935、#68943、#68944、#68947、#68961、#68969、#68970、#68972、#68975、#68979、#68988、#69001、#69012、#69017、#70003。
