use clap::CommandFactory;
use clap::Parser;
use clap_complete::Shell;
use clap_complete::generate;
use codex_arg0::Arg0DispatchPaths;
use codex_arg0::arg0_dispatch_or_else;
use codex_config::LoaderOverrides;
use codex_core::config::find_codex_home;
use codex_core::config::resolve_profile_v2_config_path;
use codex_exec::Cli as ExecCli;
use codex_exec::Command as ExecCommand;
use codex_exec::ReviewArgs;
use codex_exec_server_cli::ExecServerCommand;
use codex_execpolicy::ExecPolicyCheckCommand;
use codex_features::FEATURES;
use codex_features::Stage;
use codex_responses_api_proxy::Args as ResponsesApiProxyArgs;
use codex_utils_cli::CliConfigOverrides;
use codex_utils_cli::ProfileV2Name;
use codex_utils_cli::SharedCliOptions;
use std::io::Write;

#[cfg(all(
    target_os = "linux",
    target_env = "musl",
    any(target_arch = "x86_64", target_arch = "aarch64")
))]
#[global_allocator]
static ALLOCATOR: tikv_jemallocator::Jemalloc = tikv_jemallocator::Jemalloc;

mod cloud_config;
mod doctor;
mod mcp_cmd;
mod mcp_login;
#[cfg(target_os = "windows")]
mod sandbox_setup;
mod sandbox_uninstall;

use doctor::DoctorCommand;
use mcp_cmd::McpCli;

pub const SLIM_CDX_VERSION: &str = "0.179.0-slim.1";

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

    /// Prompt when invoking `slim-cdx` without a subcommand (forwarded to `exec`).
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

    /// Manage external MCP servers.
    Mcp(McpCli),

    /// Run the app server.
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

    /// Diagnose local slim-cdx installation, config, and provider readiness.
    Doctor(DoctorCommand),

    /// Inspect feature flags.
    Features(FeaturesCli),

    /// Generate shell completion scripts.
    Completion(CompletionCommand),
}

#[derive(Debug, Parser)]
struct ReviewCommand {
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
struct FeaturesCli {
    #[command(subcommand)]
    sub: FeaturesSubcommand,
}

#[derive(Debug, clap::Subcommand)]
enum FeaturesSubcommand {
    List,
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
        prompt,
        subcommand,
    } = cli;

    shared.take_auto_review_config_overrides(&mut config_overrides);

    match subcommand {
        None => {
            if prompt.is_none() && std::io::IsTerminal::is_terminal(&std::io::stdin()) {
                let mut cmd = MultitoolCli::command();
                cmd.print_help()?;
                println!();
                return Ok(());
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
            strict_config,
            trust,
            args: review_args,
        })) => {
            let mut exec_cli = ExecCli::try_parse_from(["slim-cdx", "exec"])?;
            exec_cli.shared.inherit_exec_root_options(&shared);
            exec_cli.command = Some(ExecCommand::Review(review_args));
            exec_cli.trust = trust;
            exec_cli.strict_config = strict_config;
            exec_cli
                .config_overrides
                .prepend_root_overrides(config_overrides);
            Box::pin(codex_exec::run_main(exec_cli, arg0_paths)).await
        }
        Some(Subcommand::Mcp(mut mcp_cli)) => {
            mcp_cli
                .config_overrides
                .prepend_root_overrides(config_overrides);
            let loader_overrides = loader_overrides_for_profile(shared.config_profile_v2.as_ref())?;
            mcp_cli.run(loader_overrides).await
        }
        Some(Subcommand::AppServer(cmd)) => {
            let transport = if cmd.stdio {
                codex_app_server::AppServerTransport::Stdio
            } else {
                cmd.listen
            };
            codex_app_server::run_main_with_transport_options(
                arg0_paths,
                config_overrides,
                LoaderOverrides::default(),
                cmd.strict_config,
                /*analytics_default_enabled*/ false,
                transport,
                codex_protocol::protocol::SessionSource::VSCode,
                Default::default(),
                Default::default(),
            )
            .await?;
            Ok(())
        }
        Some(Subcommand::ExecServer(cmd)) => cmd.run(&arg0_paths, &config_overrides).await,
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
        Some(Subcommand::Doctor(doctor_cli)) => {
            doctor::run_doctor(doctor_cli, config_overrides, &arg0_paths).await
        }
        Some(Subcommand::Features(FeaturesCli { sub })) => match sub {
            FeaturesSubcommand::List => {
                println!("Feature flags (slim-cdx {SLIM_CDX_VERSION}):");
                for spec in FEATURES {
                    let stage = match spec.stage {
                        Stage::Experimental { .. } => "experimental",
                        Stage::Stable => "stable",
                        Stage::Deprecated => "deprecated",
                        Stage::Removed => "removed",
                        Stage::UnderDevelopment => "under_development",
                    };
                    println!("  {:<36} {:<18} default={}", spec.key, stage, spec.default_enabled);
                }
                Ok(())
            }
        },
        Some(Subcommand::Completion(cmd)) => {
            let mut command = MultitoolCli::command();
            generate(cmd.shell, &mut command, "slim-cdx", &mut std::io::stdout());
            Ok(())
        }
    }
}

fn loader_overrides_for_profile(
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

#[cfg(target_os = "windows")]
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

#[cfg(not(target_os = "windows"))]
fn loader_overrides_for_profile_at_codex_home(
    codex_home: &std::path::Path,
    profile: Option<&ProfileV2Name>,
) -> LoaderOverrides {
    let mut loader_overrides = LoaderOverrides::default();
    if let Some(profile) = profile {
        loader_overrides.user_config_path =
            Some(resolve_profile_v2_config_path(codex_home, profile));
        loader_overrides.user_config_profile = Some(profile.clone());
    }
    loader_overrides
}
