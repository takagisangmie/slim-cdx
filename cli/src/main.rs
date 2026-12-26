use clap::CommandFactory;
use clap::Parser;
use clap_complete::Shell;
use clap_complete::generate;
use codex_arg0::Arg0DispatchPaths;
use codex_arg0::arg0_dispatch_or_else;
use codex_config::LoaderOverrides;
use codex_core::config::find_codex_home;
use codex_core::config::resolve_profile_v2_config_path;
use codex_app_server_protocol::GenerateTsOptions;
use codex_app_server_protocol::generate_json_with_experimental;
use codex_app_server_protocol::generate_ts_with_options;
use codex_exec::Cli as ExecCli;
use codex_exec::Command as ExecCommand;
use codex_exec::ReviewArgs;
use codex_exec_server_cli::ExecServerCommand;
use codex_execpolicy::ExecPolicyCheckCommand;
use codex_responses_api_proxy::Args as ResponsesApiProxyArgs;
use codex_utils_cli::CliConfigOverrides;
use codex_utils_cli::ProfileV2Name;
use codex_utils_cli::SharedCliOptions;
use codex_websocket_auth::WebsocketAuthArgs;
use std::collections::BTreeMap;
use std::io::IsTerminal;
use std::io::Write;
use std::path::PathBuf;

#[cfg(all(
    target_os = "linux",
    target_env = "musl",
    any(target_arch = "x86_64", target_arch = "aarch64")
))]
#[global_allocator]
static ALLOCATOR: tikv_jemallocator::Jemalloc = tikv_jemallocator::Jemalloc;

mod cloud_config;
mod debug_cmd;
mod doctor;
mod features_cmd;
mod interactive;
#[cfg(windows)]
mod windows_console;
mod mcp_cmd;
mod mcp_login;
mod migrate_cmd;
mod plugin_cmd;
#[cfg(target_os = "windows")]
mod sandbox_setup;
mod sandbox_uninstall;
mod session_cmd;

use debug_cmd::DebugCommand;
use doctor::DoctorCommand;
use features_cmd::FeaturesCli;
use interactive::AgentsCommand;
use interactive::ForkCommand;
use interactive::InteractiveLaunchOptions;
use interactive::ResumeCommand;
use mcp_cmd::McpCli;
use migrate_cmd::MigrateNfsDbCommand;
use migrate_cmd::MigrateRolloutsCommand;
use plugin_cmd::PluginCommand;
use session_cmd::ArchiveCommand;
use session_cmd::DeleteCommand;
use session_cmd::QueueCommand;
use session_cmd::UnarchiveCommand;

pub const SLIM_CDX_VERSION: &str = "0.180.0-slim.1";

#[derive(Debug, Parser)]
#[command(
    name = "slim-cdx",
    bin_name = "slim-cdx",
    version = SLIM_CDX_VERSION,
    subcommand_negates_reqs = true,
    override_usage = "slim-cdx [OPTIONS] [PROMPT]\n       slim-cdx [OPTIONS] <COMMAND> [ARGS]"
)]
struct MultitoolCli {
    #[clap(flatten)]
    pub config_overrides: CliConfigOverrides,

    #[clap(flatten)]
    pub shared: SharedCliOptions,

    #[clap(flatten)]
    pub launch: InteractiveLaunchOptions,

    /// Prompt when invoking `slim-cdx` without a subcommand.
    #[arg(value_name = "PROMPT")]
    pub prompt: Option<String>,

    #[clap(subcommand)]
    subcommand: Option<Subcommand>,
}

#[derive(Debug, clap::Subcommand)]
enum Subcommand {
    /// Run Codex non-interactively.
    #[clap(visible_alias = "e")]
    Exec(ExecCli),

    /// Run a code review non-interactively.
    Review(ReviewCommand),

    /// Open the agent session browser and switcher.
    Agents(AgentsCommand),

    /// Resume a previous interactive session.
    Resume(ResumeCommand),

    /// Fork a previous interactive session into a new thread.
    Fork(ForkCommand),

    /// Manage external MCP servers.
    Mcp(McpCli),

    /// Manage Codex plugins and marketplaces.
    Plugin(PluginCommand),

    /// Run the app server or generate protocol schemas.
    AppServer(AppServerCommand),

    /// Run the standalone exec-server service.
    ExecServer(ExecServerCommand),

    /// Run commands within a Codex-provided sandbox.
    Sandbox(SandboxCommand),

    /// Execpolicy tooling.
    Execpolicy(ExecpolicyCommand),

    /// Internal: run the responses API proxy.
    #[clap(hide = true)]
    ResponsesApiProxy(ResponsesApiProxyArgs),

    /// Debugging tools (model catalog, prompt-input, app-server).
    Debug(DebugCommand),

    /// Diagnose local slim-cdx installation, config, and provider readiness.
    Doctor(DoctorCommand),

    /// Inspect and toggle feature flags.
    Features(FeaturesCli),

    /// Archive a local session by UUID or name.
    Archive(ArchiveCommand),

    /// Unarchive a local session by UUID or name.
    Unarchive(UnarchiveCommand),

    /// Permanently delete a local session by UUID or name.
    Delete(DeleteCommand),

    /// Inspect or mutate queued submissions for a local thread.
    Queue(QueueCommand),

    /// Inspect or migrate legacy local sessions to paginated thread history.
    MigrateRollouts(MigrateRolloutsCommand),

    /// Inspect or migrate WAL SQLite databases to DELETE mode for NFS.
    MigrateNfsDb(MigrateNfsDbCommand),

    /// Generate shell completion scripts.
    Completion(CompletionCommand),
}

#[derive(Debug, Parser)]
struct ReviewCommand {
    #[clap(flatten)]
    conversation: codex_exec::ConversationOptions,

    #[arg(long = "strict-config", default_value_t = false)]
    strict_config: bool,

    #[arg(long)]
    trust: bool,

    #[clap(flatten)]
    args: ReviewArgs,
}

#[derive(Debug, Parser)]
struct AppServerCommand {
    #[arg(long = "listen", value_name = "URL", default_value = codex_app_server::AppServerTransport::DEFAULT_LISTEN_URL)]
    listen: codex_app_server::AppServerTransport,

    #[arg(long = "stdio", conflicts_with = "listen")]
    stdio: bool,

    #[arg(long = "strict-config", default_value_t = false)]
    strict_config: bool,

    /// Print the effective startup config JSON and exit.
    #[arg(long = "print-startup-config", default_value_t = false)]
    print_startup_config: bool,

    /// Optional frozen cloud skill snapshot file.
    #[arg(long = "cloud-skills-snapshot", value_name = "PATH")]
    cloud_skills_snapshot: Option<PathBuf>,

    #[command(flatten)]
    ws_auth: WebsocketAuthArgs,

    #[command(subcommand)]
    subcommand: Option<AppServerSubcommand>,
}

#[derive(Debug, clap::Subcommand)]
enum AppServerSubcommand {
    /// Generate TypeScript bindings for app-server protocol types.
    GenerateTs {
        /// Output directory where generated TypeScript files will be written.
        #[arg(short = 'o', long = "out", value_name = "DIR")]
        out: PathBuf,
        /// Optional Prettier binary path to format generated TypeScript files.
        #[arg(short = 'p', long = "prettier", value_name = "PRETTIER")]
        prettier: Option<PathBuf>,
        /// Include experimental methods and fields in generated bindings.
        #[arg(long, default_value_t = false)]
        experimental: bool,
    },
    /// Generate JSON Schema bundle for the app-server protocol.
    GenerateJsonSchema {
        /// Output directory where the schema bundle will be written.
        #[arg(short = 'o', long = "out", value_name = "DIR")]
        out: PathBuf,
        /// Include experimental methods and fields in generated schemas.
        #[arg(long, default_value_t = false)]
        experimental: bool,
    },
    /// Manage the shared local app-server daemon.
    Daemon {
        #[command(subcommand)]
        subcommand: AppServerDaemonSubcommand,
    },
}

#[derive(Debug, clap::Subcommand)]
enum AppServerDaemonSubcommand {
    /// Start the managed app-server daemon.
    Start,
    /// Restart the managed app-server daemon.
    Restart,
    /// Stop the managed app-server daemon.
    Stop,
    /// Print the running daemon version.
    Version,
}

#[derive(Debug, Parser)]
struct SandboxCommand {
    #[command(flatten)]
    host: HostSandboxArgs,

    #[command(subcommand)]
    subcommand: Option<SandboxSubcommand>,
}

#[derive(Debug, clap::Subcommand)]
enum SandboxSubcommand {
    Uninstall(sandbox_uninstall::SandboxUninstallCommand),
}

#[cfg(target_os = "macos")]
type HostSandboxArgs = codex_cli::SeatbeltCommand;
#[cfg(target_os = "linux")]
type HostSandboxArgs = codex_cli::LinuxSandboxCommand;
#[cfg(target_os = "windows")]
type HostSandboxArgs = codex_cli::WindowsCommand;
#[cfg(not(any(target_os = "macos", target_os = "linux", target_os = "windows")))]
type HostSandboxArgs = UnsupportedSandboxArgs;

#[cfg(not(any(target_os = "macos", target_os = "linux", target_os = "windows")))]
#[derive(Debug, Parser)]
struct UnsupportedSandboxArgs {
    #[arg(long = "profile", short = 'p')]
    pub config_profile: Option<ProfileV2Name>,
    #[clap(skip)]
    pub config_overrides: CliConfigOverrides,
    #[arg(trailing_var_arg = true)]
    pub command: Vec<String>,
}

#[derive(Debug, Parser)]
struct ExecpolicyCommand {
    #[command(subcommand)]
    sub: ExecpolicySubcommand,
}

#[derive(Debug, clap::Subcommand)]
enum ExecpolicySubcommand {
    #[clap(name = "check")]
    Check(ExecPolicyCheckCommand),
}

#[derive(Debug, Parser)]
struct CompletionCommand {
    #[clap(value_enum, default_value_t = Shell::Bash)]
    shell: Shell,
}

fn main() -> anyhow::Result<()> {
    arg0_dispatch_or_else(|arg0_paths: Arg0DispatchPaths| async move {
        let cli = MultitoolCli::parse();
        dispatch(cli, arg0_paths).await
    })
}

async fn dispatch(cli: MultitoolCli, arg0_paths: Arg0DispatchPaths) -> anyhow::Result<()> {
    let MultitoolCli {
        mut config_overrides,
        mut shared,
        launch,
        prompt,
        subcommand,
    } = cli;

    let root_auto_review = shared.auto_review;
    shared.take_auto_review_config_overrides(&mut config_overrides);

    match subcommand {
        None => {
            if std::io::stdin().is_terminal() {
                let loader_overrides = loader_overrides_for_profile(shared.config_profile_v2.as_ref())?;
                return interactive::run_interactive_new(
                    prompt,
                    launch,
                    &shared,
                    &arg0_paths,
                    config_overrides,
                    loader_overrides,
                )
                .await;
            }
            let mut exec_cli = ExecCli::try_parse_from(["slim-cdx", "exec"])?;
            exec_cli.shared.inherit_exec_root_options(&shared);
            exec_cli.prompt = prompt;
            exec_cli
                .config_overrides
                .prepend_root_overrides(config_overrides);
            Box::pin(codex_exec::run_main(exec_cli, arg0_paths)).await
        }
        Some(Subcommand::Exec(mut exec_cli)) => {
            exec_cli.root_auto_review = root_auto_review;
            exec_cli.shared.inherit_exec_root_options(&shared);
            exec_cli
                .config_overrides
                .prepend_root_overrides(config_overrides);
            if let Err(err) = Box::pin(codex_exec::run_main(exec_cli, arg0_paths)).await {
                let _ = writeln!(std::io::stderr(), "Error: {err:?}");
                std::process::exit(1);
            }
            Ok(())
        }
        Some(Subcommand::Review(ReviewCommand {
            conversation,
            strict_config,
            trust,
            args: review_args,
        })) => {
            let mut exec_cli = ExecCli::try_parse_from(["slim-cdx", "exec"])?;
            exec_cli.shared.inherit_exec_root_options(&shared);
            exec_cli.conversation = conversation;
            exec_cli.command = Some(ExecCommand::Review(review_args));
            exec_cli.trust = trust;
            exec_cli.strict_config = strict_config;
            exec_cli
                .config_overrides
                .prepend_root_overrides(config_overrides);
            Box::pin(codex_exec::run_main(exec_cli, arg0_paths)).await
        }
        Some(Subcommand::Agents(cmd)) => {
            let loader_overrides = loader_overrides_for_profile(shared.config_profile_v2.as_ref())?;
            interactive::run_agents(cmd, &shared, &arg0_paths, config_overrides, loader_overrides).await
        }
        Some(Subcommand::Resume(cmd)) => {
            let loader_overrides = loader_overrides_for_profile(shared.config_profile_v2.as_ref())?;
            interactive::run_resume(cmd, &shared, &arg0_paths, config_overrides, loader_overrides).await
        }
        Some(Subcommand::Fork(cmd)) => {
            let loader_overrides = loader_overrides_for_profile(shared.config_profile_v2.as_ref())?;
            interactive::run_fork(cmd, &shared, &arg0_paths, config_overrides, loader_overrides).await
        }
        Some(Subcommand::Mcp(mut mcp_cli)) => {
            apply_shared_to_overrides(&shared, &mut config_overrides);
            mcp_cli
                .config_overrides
                .prepend_root_overrides(config_overrides);
            let loader_overrides = loader_overrides_for_profile(shared.config_profile_v2.as_ref())?;
            mcp_cli.run(loader_overrides).await
        }
        Some(Subcommand::Plugin(cmd)) => {
            apply_shared_to_overrides(&shared, &mut config_overrides);
            let loader_overrides = loader_overrides_for_profile(shared.config_profile_v2.as_ref())?;
            plugin_cmd::run_plugin(cmd, &arg0_paths, config_overrides, loader_overrides).await
        }
        Some(Subcommand::AppServer(cmd)) => {
            apply_shared_to_overrides(&shared, &mut config_overrides);
            let loader_overrides = loader_overrides_for_profile(shared.config_profile_v2.as_ref())?;
            match cmd.subcommand {
                Some(AppServerSubcommand::GenerateTs {
                    out,
                    prettier,
                    experimental,
                }) => {
                    generate_ts_with_options(
                        &out,
                        prettier.as_deref(),
                        GenerateTsOptions {
                            experimental_api: experimental,
                            ..GenerateTsOptions::default()
                        },
                    )?;
                    Ok(())
                }
                Some(AppServerSubcommand::GenerateJsonSchema { out, experimental }) => {
                    generate_json_with_experimental(&out, experimental)?;
                    Ok(())
                }
                Some(AppServerSubcommand::Daemon { subcommand }) => {
                    let lifecycle_cmd = match subcommand {
                        AppServerDaemonSubcommand::Start => {
                            codex_app_server_daemon::LifecycleCommand::Start {
                                feature_overrides: BTreeMap::new(),
                            }
                        }
                        AppServerDaemonSubcommand::Restart => {
                            codex_app_server_daemon::LifecycleCommand::Restart {
                                feature_overrides: BTreeMap::new(),
                            }
                        }
                        AppServerDaemonSubcommand::Stop => {
                            codex_app_server_daemon::LifecycleCommand::Stop
                        }
                        AppServerDaemonSubcommand::Version => {
                            codex_app_server_daemon::LifecycleCommand::Version
                        }
                    };
                    let out = codex_app_server_daemon::run(lifecycle_cmd).await?;
                    println!("{}", serde_json::to_string_pretty(&out)?);
                    Ok(())
                }
                None => {
                    if cmd.print_startup_config {
                        let config = session_cmd::build_cli_config(
                            &config_overrides,
                            loader_overrides,
                            cmd.strict_config,
                        )
                        .await?;
                        println!(
                            "{}",
                            serde_json::to_string_pretty(&serde_json::json!({
                                "model": config.model,
                                "model_provider": config.model_provider_id,
                                "wire_api": config.model_provider.wire_api.to_string(),
                                "model_context_window": config.model_context_window,
                                "max_output_tokens": config.max_output_tokens,
                                "cwd": config.cwd,
                            }))?
                        );
                        return Ok(());
                    }
                    let transport = if cmd.stdio {
                        codex_app_server::AppServerTransport::Stdio
                    } else {
                        cmd.listen
                    };
                    let ws_auth = cmd.ws_auth.try_into_settings()?;
                    let runtime_options = codex_app_server::AppServerRuntimeOptions {
                        cloud_skills_snapshot: cmd.cloud_skills_snapshot,
                        ..Default::default()
                    };
                    codex_app_server::run_main_with_transport_options(
                        arg0_paths,
                        config_overrides,
                        loader_overrides,
                        cmd.strict_config,
                        /*analytics_default_enabled*/ false,
                        transport,
                        codex_protocol::protocol::SessionSource::VSCode,
                        ws_auth,
                        runtime_options,
                    )
                    .await?;
                    Ok(())
                }
            }
        }
        Some(Subcommand::ExecServer(cmd)) => {
            apply_shared_to_overrides(&shared, &mut config_overrides);
            cmd.run(&arg0_paths, &config_overrides).await
        },
        Some(Subcommand::Sandbox(SandboxCommand {
            host: mut sandbox_cli,
            subcommand,
        })) => {
            let config_profile = sandbox_cli
                .config_profile
                .as_ref()
                .or(shared.config_profile_v2.as_ref());
            sandbox_cli
                .config_overrides
                .prepend_root_overrides(config_overrides);
            #[cfg(target_os = "windows")]
            if let Some(setup_cli) = sandbox_setup::parse_setup_command(&sandbox_cli.command)? {
                let cli_overrides = sandbox_cli
                    .config_overrides
                    .parse_overrides()
                    .map_err(anyhow::Error::msg)?;
                sandbox_setup::run(setup_cli, config_profile.cloned(), cli_overrides).await?;
                return Ok(());
            }
            if let Some(SandboxSubcommand::Uninstall(command)) = subcommand {
                command.run()?;
                return Ok(());
            }
            let loader_overrides = loader_overrides_for_profile(config_profile)?;
            #[cfg(target_os = "macos")]
            codex_cli::run_command_under_seatbelt(
                sandbox_cli,
                arg0_paths.codex_linux_sandbox_exe,
                loader_overrides,
            )
            .await?;
            #[cfg(target_os = "linux")]
            codex_cli::run_command_under_linux_sandbox(
                sandbox_cli,
                arg0_paths.codex_linux_sandbox_exe,
                loader_overrides,
            )
            .await?;
            #[cfg(target_os = "windows")]
            codex_cli::run_command_under_windows_sandbox(
                sandbox_cli,
                arg0_paths.codex_linux_sandbox_exe,
                loader_overrides,
            )
            .await?;
            Ok(())
        }
        Some(Subcommand::Execpolicy(ExecpolicyCommand { sub })) => match sub {
            ExecpolicySubcommand::Check(cmd) => cmd.run(),
        },
        Some(Subcommand::ResponsesApiProxy(args)) => {
            tokio::task::spawn_blocking(move || codex_responses_api_proxy::run_main(args)).await?
        }
        Some(Subcommand::Debug(cmd)) => {
            apply_shared_to_overrides(&shared, &mut config_overrides);
            let loader_overrides = loader_overrides_for_profile(shared.config_profile_v2.as_ref())?;
            debug_cmd::run_debug(cmd, &arg0_paths, config_overrides, loader_overrides).await
        }
        Some(Subcommand::Doctor(doctor_cli)) => {
            apply_shared_to_overrides(&shared, &mut config_overrides);
            let loader_overrides = loader_overrides_for_profile(shared.config_profile_v2.as_ref())?;
            doctor::run_doctor(doctor_cli, config_overrides, loader_overrides, &arg0_paths).await
        }
        Some(Subcommand::Features(features_cli)) => {
            apply_shared_to_overrides(&shared, &mut config_overrides);
            let loader_overrides = loader_overrides_for_profile(shared.config_profile_v2.as_ref())?;
            features_cmd::run_features(features_cli, config_overrides, loader_overrides).await
        }
        Some(Subcommand::Archive(cmd)) => {
            apply_shared_to_overrides(&shared, &mut config_overrides);
            let loader_overrides = loader_overrides_for_profile(shared.config_profile_v2.as_ref())?;
            session_cmd::run_archive(cmd, config_overrides, loader_overrides).await
        }
        Some(Subcommand::Unarchive(cmd)) => {
            apply_shared_to_overrides(&shared, &mut config_overrides);
            let loader_overrides = loader_overrides_for_profile(shared.config_profile_v2.as_ref())?;
            session_cmd::run_unarchive(cmd, config_overrides, loader_overrides).await
        }
        Some(Subcommand::Delete(cmd)) => {
            apply_shared_to_overrides(&shared, &mut config_overrides);
            let loader_overrides = loader_overrides_for_profile(shared.config_profile_v2.as_ref())?;
            session_cmd::run_delete(cmd, config_overrides, loader_overrides).await
        }
        Some(Subcommand::Queue(cmd)) => {
            apply_shared_to_overrides(&shared, &mut config_overrides);
            let loader_overrides = loader_overrides_for_profile(shared.config_profile_v2.as_ref())?;
            session_cmd::run_queue(cmd, config_overrides, loader_overrides).await
        }
        Some(Subcommand::MigrateRollouts(cmd)) => {
            apply_shared_to_overrides(&shared, &mut config_overrides);
            let loader_overrides = loader_overrides_for_profile(shared.config_profile_v2.as_ref())?;
            migrate_cmd::run_migrate_rollouts(cmd, config_overrides, loader_overrides).await
        }
        Some(Subcommand::MigrateNfsDb(cmd)) => {
            apply_shared_to_overrides(&shared, &mut config_overrides);
            let loader_overrides = loader_overrides_for_profile(shared.config_profile_v2.as_ref())?;
            migrate_cmd::run_migrate_nfs_db(cmd, config_overrides, loader_overrides).await
        }
        Some(Subcommand::Completion(cmd)) => {
            let mut command = MultitoolCli::command();
            generate(cmd.shell, &mut command, "slim-cdx", &mut std::io::stdout());
            Ok(())
        }
    }
}

pub(crate) fn apply_shared_to_overrides(
    shared: &SharedCliOptions,
    overrides: &mut CliConfigOverrides,
) {
    if let Some(model) = shared.model.as_deref() {
        overrides
            .raw_overrides
            .push(format!("model={}", toml::Value::String(model.to_string())));
    }
    if let Some(provider) = shared.provider.as_deref() {
        overrides.raw_overrides.push(format!(
            "model_provider={}",
            toml::Value::String(provider.to_string())
        ));
    }
    if let Some(max_tokens) = shared.max_tokens {
        overrides
            .raw_overrides
            .push(format!("max_tokens={max_tokens}"));
    }
    if let Some(context_window) = shared.context_window {
        overrides
            .raw_overrides
            .push(format!("model_context_window={context_window}"));
    }
}

pub(crate) fn loader_overrides_for_profile(
    profile: Option<&ProfileV2Name>,
) -> anyhow::Result<LoaderOverrides> {
    if profile.is_none() {
        return Ok(LoaderOverrides::default());
    }
    let codex_home = find_codex_home()?;
    Ok(loader_overrides_for_profile_at_codex_home(
        profile,
        &codex_home,
    ))
}

pub(crate) fn loader_overrides_for_profile_at_codex_home(
    profile: Option<&ProfileV2Name>,
    codex_home: &std::path::Path,
) -> LoaderOverrides {
    let mut loader_overrides = LoaderOverrides::default();
    if let Some(profile) = profile {
        loader_overrides.user_config_path =
            Some(resolve_profile_v2_config_path(codex_home, profile));
        loader_overrides.user_config_profile = Some(profile.clone());
    }
    loader_overrides
}
