use clap::Parser;
use clap::Subcommand;
use codex_app_server_protocol::ClientRequest;
use codex_app_server_protocol::MarketplaceAddParams;
use codex_app_server_protocol::MarketplaceAddResponse;
use codex_app_server_protocol::MarketplaceRemoveParams;
use codex_app_server_protocol::MarketplaceRemoveResponse;
use codex_app_server_protocol::MarketplaceUpgradeParams;
use codex_app_server_protocol::MarketplaceUpgradeResponse;
use codex_app_server_protocol::PluginInstallParams;
use codex_app_server_protocol::PluginInstallResponse;
use codex_app_server_protocol::PluginListParams;
use codex_app_server_protocol::PluginListResponse;
use codex_app_server_protocol::PluginUninstallParams;
use codex_app_server_protocol::PluginUninstallResponse;
use codex_app_server_protocol::RequestId;
use codex_arg0::Arg0DispatchPaths;
use codex_core::config::LoaderOverrides;
use codex_protocol::protocol::SessionSource;
use codex_utils_absolute_path::AbsolutePathBuf;
use codex_utils_cli::CliConfigOverrides;

#[derive(Debug, Parser)]
pub struct PluginCommand {
    #[command(subcommand)]
    pub subcommand: PluginSubcommand,
}

#[derive(Debug, Subcommand)]
pub enum PluginSubcommand {
    /// Install a plugin from a configured marketplace.
    Add {
        /// Plugin identifier (`plugin` or `plugin@marketplace`).
        plugin: String,
        /// Path to local marketplace root when not encoded in `plugin@marketplace`.
        #[arg(long)]
        marketplace_path: Option<String>,
        /// Emit installation result as JSON.
        #[arg(long)]
        json: bool,
    },
    /// List plugins available from configured marketplaces.
    List {
        /// Emit plugin list as JSON.
        #[arg(long)]
        json: bool,
    },
    /// Add, list, upgrade, or remove configured plugin marketplaces.
    Marketplace {
        #[command(subcommand)]
        subcommand: MarketplaceSubcommand,
    },
    /// Uninstall a plugin (`plugin@marketplace`) and remove its local cache.
    Remove {
        /// Plugin id (`plugin@marketplace`).
        plugin_id: String,
    },
}

#[derive(Debug, Subcommand)]
pub enum MarketplaceSubcommand {
    /// Add a local directory or git repository marketplace.
    Add {
        /// Marketplace path, URL, or `owner/repo`.
        source: String,
        /// Optional git branch, tag, or commit ref.
        #[arg(long = "ref")]
        ref_name: Option<String>,
        /// Sparse checkout paths for git marketplaces.
        #[arg(long = "sparse")]
        sparse: Vec<String>,
        /// Emit result as JSON.
        #[arg(long)]
        json: bool,
    },
    /// List configured marketplaces and their plugin counts.
    List {
        /// Emit result as JSON.
        #[arg(long)]
        json: bool,
    },
    /// Upgrade git-backed configured marketplaces.
    Upgrade {
        /// Specific marketplace name (upgrades all git marketplaces if omitted).
        marketplace_name: Option<String>,
        /// Emit result as JSON.
        #[arg(long)]
        json: bool,
    },
    /// Remove a configured marketplace from user config.toml and local cache.
    Remove {
        /// Marketplace name to remove.
        marketplace_name: String,
    },
}

pub async fn run_plugin(
    cmd: PluginCommand,
    arg0_paths: &Arg0DispatchPaths,
    config_overrides: CliConfigOverrides,
    loader_overrides: LoaderOverrides,
) -> anyhow::Result<()> {
    let (_config, client) = crate::session_cmd::start_in_process_client(
        arg0_paths,
        &config_overrides,
        loader_overrides,
        false,
        SessionSource::Cli,
        false,
    )
    .await?;

    let mut next_id = 1i64;
    let mut id = || {
        let cur = next_id;
        next_id += 1;
        RequestId::Integer(cur)
    };

    let result = match cmd.subcommand {
        PluginSubcommand::List { json } => {
            let resp: PluginListResponse = client
                .request_typed(ClientRequest::PluginList {
                    request_id: id(),
                    params: PluginListParams {
                        cwds: None,
                        marketplace_kinds: None,
                        force_refetch: false,
                    },
                })
                .await?;
            if json {
                println!("{}", serde_json::to_string_pretty(&resp)?);
            } else if resp.marketplaces.is_empty() {
                println!("No configured marketplaces or plugins found.");
            } else {
                for m in &resp.marketplaces {
                    println!(
                        "Marketplace: {} ({})",
                        m.name,
                        m.path
                            .as_ref()
                            .map(|p| p.as_path().display().to_string())
                            .unwrap_or_else(|| "remote".to_string())
                    );
                    for p in &m.plugins {
                        println!(
                            "  {:<30} installed={:<5} enabled={:<5} version={}",
                            p.id,
                            p.installed,
                            p.enabled,
                            p.local_version
                                .as_deref()
                                .or(p.version.as_deref())
                                .unwrap_or("-")
                        );
                    }
                }
            }
            Ok(())
        }
        PluginSubcommand::Add {
            plugin,
            marketplace_path,
            json,
        } => {
            let (plugin_name, resolved_path) = if let Some(path) = marketplace_path {
                (
                    plugin,
                    Some(AbsolutePathBuf::relative_to_current_dir(path)?),
                )
            } else if let Some((name, mp_name)) = plugin.split_once('@') {
                let list: PluginListResponse = client
                    .request_typed(ClientRequest::PluginList {
                        request_id: id(),
                        params: PluginListParams {
                            cwds: None,
                            marketplace_kinds: None,
                            force_refetch: false,
                        },
                    })
                    .await?;
                let found = list
                    .marketplaces
                    .into_iter()
                    .find(|m| m.name == mp_name)
                    .and_then(|m| m.path)
                    .ok_or_else(|| {
                        anyhow::anyhow!(
                            "marketplace `{mp_name}` not found locally; pass `--marketplace-path <DIR>`"
                        )
                    })?;
                (name.to_string(), Some(found))
            } else {
                anyhow::bail!(
                    "specify `<plugin>@<marketplace>` or pass `--marketplace-path <PATH>`"
                );
            };

            let resp: PluginInstallResponse = client
                .request_typed(ClientRequest::PluginInstall {
                    request_id: id(),
                    params: PluginInstallParams {
                        marketplace_path: resolved_path,
                        remote_marketplace_name: None,
                        install_attempt_id: None,
                        plugin_name: plugin_name.clone(),
                    },
                })
                .await?;
            if json {
                println!("{}", serde_json::to_string_pretty(&resp)?);
            } else {
                println!("Installed plugin `{plugin_name}`.");
            }
            Ok(())
        }
        PluginSubcommand::Remove { plugin_id } => {
            let _resp: PluginUninstallResponse = client
                .request_typed(ClientRequest::PluginUninstall {
                    request_id: id(),
                    params: PluginUninstallParams {
                        plugin_id: plugin_id.clone(),
                    },
                })
                .await?;
            println!("Removed plugin `{plugin_id}`.");
            Ok(())
        }
        PluginSubcommand::Marketplace { subcommand } => match subcommand {
            MarketplaceSubcommand::Add {
                source,
                ref_name,
                sparse,
                json,
            } => {
                let resp: MarketplaceAddResponse = client
                    .request_typed(ClientRequest::MarketplaceAdd {
                        request_id: id(),
                        params: MarketplaceAddParams {
                            source,
                            ref_name,
                            sparse_paths: (!sparse.is_empty()).then_some(sparse),
                        },
                    })
                    .await?;
                if json {
                    println!("{}", serde_json::to_string_pretty(&resp)?);
                } else {
                    println!(
                        "Marketplace `{}` ready at {} (already_added={})",
                        resp.marketplace_name,
                        resp.installed_root.as_path().display(),
                        resp.already_added
                    );
                }
                Ok(())
            }
            MarketplaceSubcommand::List { json } => {
                let resp: PluginListResponse = client
                    .request_typed(ClientRequest::PluginList {
                        request_id: id(),
                        params: PluginListParams {
                            cwds: None,
                            marketplace_kinds: None,
                            force_refetch: false,
                        },
                    })
                    .await?;
                if json {
                    println!("{}", serde_json::to_string_pretty(&resp.marketplaces)?);
                } else if resp.marketplaces.is_empty() {
                    println!("No marketplaces configured.");
                } else {
                    for m in &resp.marketplaces {
                        println!(
                            "  {:<24} plugins={} path={}",
                            m.name,
                            m.plugins.len(),
                            m.path
                                .as_ref()
                                .map(|p| p.as_path().display().to_string())
                                .unwrap_or_else(|| "remote".to_string())
                        );
                    }
                }
                Ok(())
            }
            MarketplaceSubcommand::Upgrade {
                marketplace_name,
                json,
            } => {
                let resp: MarketplaceUpgradeResponse = client
                    .request_typed(ClientRequest::MarketplaceUpgrade {
                        request_id: id(),
                        params: MarketplaceUpgradeParams { marketplace_name },
                    })
                    .await?;
                if json {
                    println!("{}", serde_json::to_string_pretty(&resp)?);
                } else {
                    println!(
                        "Upgraded marketplaces: {:?} (errors: {})",
                        resp.selected_marketplaces,
                        resp.errors.len()
                    );
                    for err in &resp.errors {
                        eprintln!("  {}: {}", err.marketplace_name, err.message);
                    }
                }
                Ok(())
            }
            MarketplaceSubcommand::Remove { marketplace_name } => {
                let resp: MarketplaceRemoveResponse = client
                    .request_typed(ClientRequest::MarketplaceRemove {
                        request_id: id(),
                        params: MarketplaceRemoveParams { marketplace_name },
                    })
                    .await?;
                println!("Removed marketplace `{}`.", resp.marketplace_name);
                Ok(())
            }
        },
    };

    let _ = client.shutdown().await;
    result
}

#[cfg(test)]
mod tests {
    use super::*;
    use clap::Parser;

    #[test]
    fn parses_plugin_subcommands() {
        let cmd = PluginCommand::try_parse_from(["plugin", "marketplace", "list", "--json"])
            .expect("parse plugin marketplace list");
        assert!(matches!(
            cmd.subcommand,
            PluginSubcommand::Marketplace {
                subcommand: MarketplaceSubcommand::List { json: true }
            }
        ));
    }
}
