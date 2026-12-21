use clap::Parser;
use clap::Subcommand;
use codex_app_server_client::AppServerClient;
use codex_arg0::Arg0DispatchPaths;
use codex_core::build_prompt_input;
use codex_core::config::LoaderOverrides;
use codex_core::init_state_db;
use codex_home::CodexHomeUserInstructionsProvider;
use codex_login::AuthManager;
use codex_models_manager::bundled_models_response;
use codex_models_manager::manager::ModelCatalogSettings;
use codex_protocol::protocol::SessionSource;
use codex_protocol::user_input::UserInput;
use codex_utils_cli::CliConfigOverrides;
use std::path::PathBuf;
use std::sync::Arc;

#[derive(Debug, Parser)]
pub struct DebugCommand {
    #[command(subcommand)]
    pub subcommand: DebugSubcommand,
}

#[derive(Debug, Subcommand)]
pub enum DebugSubcommand {
    /// Render the raw model catalog as JSON.
    Models {
        /// Skip refresh and dump only the bundled catalog shipped with this binary.
        #[arg(long, default_value_t = false)]
        bundled: bool,
    },
    /// Tooling: helps debug the app server.
    AppServer {
        /// Transport endpoint URL (`stdio` or `ws://IP:PORT`).
        #[arg(long, default_value = "stdio")]
        listen: String,
    },
    /// Render the model-visible prompt input list as JSON.
    PromptInput {
        /// Optional image(s) to attach to the user prompt.
        #[arg(short = 'i', long = "image", value_name = "FILE")]
        images: Vec<PathBuf>,
        /// Optional user prompt to append after session context.
        prompt: Option<String>,
    },
}

pub async fn run_debug(
    cmd: DebugCommand,
    arg0_paths: &Arg0DispatchPaths,
    config_overrides: CliConfigOverrides,
    loader_overrides: LoaderOverrides,
) -> anyhow::Result<()> {
    match cmd.subcommand {
        DebugSubcommand::Models { bundled } => {
            if bundled {
                let catalog = bundled_models_response()?;
                println!("{}", serde_json::to_string_pretty(&catalog)?);
                return Ok(());
            }
            let config =
                crate::session_cmd::build_cli_config(&config_overrides, loader_overrides, false)
                    .await?;
            let auth_manager = AuthManager::shared_from_config(&config, false).await?;
            let installation_id =
                codex_core::resolve_installation_id(&config.codex_home).await?;
            let startup = codex_core::build_startup_models(
                &config,
                auth_manager,
                installation_id,
                Arc::new(ModelCatalogSettings::disk(config.codex_home.to_path_buf())),
            );
            let models = startup
                .models_manager()
                .list_models(
                    codex_models_manager::manager::RefreshStrategy::OnlineIfUncached,
                    config.http_client_factory(),
                )
                .await;
            println!("{}", serde_json::to_string_pretty(&models)?);
            Ok(())
        }
        DebugSubcommand::PromptInput { images, prompt } => {
            let mut config =
                crate::session_cmd::build_cli_config(&config_overrides, loader_overrides, false)
                    .await?;
            config.codex_self_exe = arg0_paths
                .codex_self_exe
                .clone()
                .or_else(|| std::env::current_exe().ok());
            config.codex_linux_sandbox_exe = arg0_paths.codex_linux_sandbox_exe.clone();
            let state_db = init_state_db(&config).await;
            let mut input = Vec::new();
            for path in images {
                input.push(UserInput::LocalImage { path, detail: None });
            }
            if let Some(text) = prompt {
                input.push(UserInput::Text {
                    text,
                    text_elements: Vec::new(),
                });
            }
            let user_instructions_provider = Arc::new(CodexHomeUserInstructionsProvider::new(
                config.codex_home.clone(),
            ));
            let items = build_prompt_input(
                config,
                input,
                state_db,
                codex_extension_api::empty_extension_registry(),
                user_instructions_provider,
            )
            .await?;
            println!("{}", serde_json::to_string_pretty(&items)?);
            Ok(())
        }
        DebugSubcommand::AppServer { listen } => {
            if listen == "stdio" {
                let transport = codex_app_server::AppServerTransport::Stdio;
                codex_app_server::run_main_with_transport_options(
                    arg0_paths.clone(),
                    config_overrides,
                    loader_overrides,
                    false,
                    false,
                    transport,
                    SessionSource::VSCode,
                    Default::default(),
                    Default::default(),
                )
                .await?;
                return Ok(());
            }
            let (_config, client) = crate::session_cmd::start_in_process_client(
                arg0_paths,
                &config_overrides,
                loader_overrides,
                false,
                SessionSource::Cli,
                false,
            )
            .await?;
            let app_client = AppServerClient::InProcess(client);
            let status = app_client
                .request_typed::<codex_app_server_protocol::ListMcpServerStatusResponse>(
                    codex_app_server_protocol::ClientRequest::McpServerStatusList {
                        request_id: codex_app_server_protocol::RequestId::Integer(1),
                        params: codex_app_server_protocol::ListMcpServerStatusParams {
                            cursor: None,
                            limit: None,
                            detail: None,
                            thread_id: None,
                            server_name: None,
                            connector_id: None,
                            environment_id: None,
                        },
                    },
                )
                .await?;
            println!(
                "{}",
                serde_json::to_string_pretty(&serde_json::json!({
                    "listen": listen,
                    "in_process_ready": true,
                    "mcp_servers": status.data.len(),
                }))?
            );
            let _ = app_client.shutdown().await;
            Ok(())
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use clap::Parser;

    #[test]
    fn parses_debug_subcommands() {
        let m = DebugCommand::try_parse_from(["debug", "models", "--bundled"]).expect("debug models");
        assert!(matches!(m.subcommand, DebugSubcommand::Models { bundled: true }));

        let p = DebugCommand::try_parse_from(["debug", "prompt-input", "hello"]).expect("debug prompt-input");
        assert!(matches!(p.subcommand, DebugSubcommand::PromptInput { prompt: Some(_), .. }));
    }
}
