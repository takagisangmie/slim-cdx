use anyhow::Context;
use clap::Parser;
use clap::Subcommand;
use codex_app_server_client::DEFAULT_IN_PROCESS_CHANNEL_CAPACITY;
use codex_app_server_client::EmbeddedNetworkPolicy;
use codex_app_server_client::EnvironmentManager;
use codex_app_server_client::ExecServerRuntimeOptions;
use codex_app_server_client::InProcessAppServerClient;
use codex_app_server_client::InProcessClientStartArgs;
use codex_app_server_protocol::ConfigWarningNotification;
use codex_arg0::Arg0DispatchPaths;
use codex_config::CloudConfigBundleLoader;
use codex_core::ThreadStoreBuilder;
use codex_core::config::Config;
use codex_core::config::ConfigBuilder;
use codex_core::config::LoaderOverrides;
use codex_core::config::find_codex_home;
use codex_core::find_thread_meta_by_name_str;
use codex_core::init_state_db;
use codex_feedback::CodexFeedback;
use codex_protocol::ThreadId;
use codex_protocol::protocol::SessionSource;
use codex_thread_store::ArchiveThreadParams;
use codex_thread_store::DeleteThreadParams;
use codex_thread_store::ListThreadsParams;
use codex_thread_store::LocalQueueStore;
use codex_thread_store::QueueStore;
use codex_thread_store::SortDirection;
use codex_thread_store::StoredThread;
use codex_thread_store::ThreadSortKey;
use codex_utils_cli::CliConfigOverrides;
use std::io::Write;
use std::path::PathBuf;
use std::sync::Arc;

#[derive(Debug, Parser)]
pub struct ArchiveCommand {
    /// Session id (UUID) or thread name. Omit with --last to archive the most recent session.
    pub session_id: Option<String>,
    /// Archive the most recent session.
    #[arg(long, default_value_t = false)]
    pub last: bool,
}

#[derive(Debug, Parser)]
pub struct UnarchiveCommand {
    /// Session id (UUID) or thread name. Omit with --last to unarchive the most recent archived session.
    pub session_id: Option<String>,
    /// Unarchive the most recent archived session.
    #[arg(long, default_value_t = false)]
    pub last: bool,
}

#[derive(Debug, Parser)]
pub struct DeleteCommand {
    /// Session id (UUID) or thread name.
    pub session_id: String,
    /// Include archived threads when resolving by name or listing.
    #[arg(long, default_value_t = false)]
    pub archived: bool,
    /// Skip confirmation prompt.
    #[arg(short = 'y', long = "yes", default_value_t = false)]
    pub yes: bool,
}

#[derive(Debug, Parser)]
pub struct QueueCommand {
    /// Session id (UUID) or thread name. Defaults to the most recent session when omitted.
    pub session_id: Option<String>,

    #[command(subcommand)]
    pub subcommand: Option<QueueSubcommand>,
}

#[derive(Debug, Subcommand)]
pub enum QueueSubcommand {
    /// List queued submissions for a thread (default).
    List {
        /// Emit queued items as JSON.
        #[arg(long)]
        json: bool,
    },
    /// Enqueue a user submission payload onto a thread's queue.
    Add {
        /// Prompt text or JSON payload to enqueue.
        payload: String,
    },
    /// Remove a queued item by id.
    Delete {
        /// Queue item id.
        item_id: String,
    },
    /// Remove all queued items for the thread.
    Clear,
}

pub(crate) async fn build_cli_config(
    config_overrides: &CliConfigOverrides,
    loader_overrides: LoaderOverrides,
    strict_config: bool,
) -> anyhow::Result<Config> {
    let codex_home = find_codex_home()?;
    let cli_kv_overrides = config_overrides
        .parse_overrides()
        .map_err(anyhow::Error::msg)?;
    Ok(ConfigBuilder::default()
        .codex_home(codex_home.to_path_buf())
        .cli_overrides(cli_kv_overrides)
        .loader_overrides(loader_overrides)
        .strict_config(strict_config)
        .build()
        .await?)
}

pub(crate) async fn start_in_process_client(
    arg0_paths: &Arg0DispatchPaths,
    config_overrides: &CliConfigOverrides,
    loader_overrides: LoaderOverrides,
    strict_config: bool,
    session_source: SessionSource,
    required_human_approval: bool,
) -> anyhow::Result<(Config, InProcessAppServerClient)> {
    let cli_kv_overrides = config_overrides
        .parse_overrides()
        .map_err(anyhow::Error::msg)?;
    let config = build_cli_config(config_overrides, loader_overrides.clone(), strict_config).await?;
    let embedded_network_policy = EmbeddedNetworkPolicy::load(&loader_overrides).await;
    let local_runtime_paths = ExecServerRuntimeOptions::from_optional_paths(
        arg0_paths.codex_self_exe.clone(),
        arg0_paths.codex_linux_sandbox_exe.clone(),
    )?;
    let state_db = init_state_db(&config).await;
    let environment_manager = if loader_overrides.ignore_user_config {
        EnvironmentManager::from_env(
            Some(local_runtime_paths),
            embedded_network_policy.bind(config.http_client_factory()),
        )
        .await?
    } else {
        EnvironmentManager::from_codex_home(
            config.codex_home.clone(),
            Some(local_runtime_paths),
            embedded_network_policy.bind(config.http_client_factory()),
        )
        .await?
    };

    let config_warnings = config
        .startup_warnings
        .iter()
        .map(|summary| ConfigWarningNotification {
            summary: summary.clone(),
            details: None,
            path: None,
            range: None,
        })
        .collect();

    let client = InProcessAppServerClient::start(InProcessClientStartArgs {
        required_human_approval,
        arg0_paths: arg0_paths.clone(),
        config: Arc::new(config.clone()),
        cli_overrides: cli_kv_overrides,
        loader_overrides: LoaderOverrides {
            default_cwd: Some(config.cwd.clone()),
            ..loader_overrides
        },
        strict_config,
        cloud_config_bundle: CloudConfigBundleLoader::default(),
        embedded_network_policy,
        feedback: CodexFeedback::new(),
        log_db: None,
        state_db,
        environment_manager: Arc::new(environment_manager),
        config_warnings,
        session_source,
        enable_codex_api_key_env: true,
        client_name: "slim-cdx".to_string(),
        client_version: crate::SLIM_CDX_VERSION.to_string(),
        experimental_api: true,
        mcp_server_openai_form_elicitation: false,
        opt_out_notification_methods: Vec::new(),
        channel_capacity: DEFAULT_IN_PROCESS_CHANNEL_CAPACITY,
    })
    .await?;

    Ok((config, client))
}

pub(crate) async fn list_stored_threads(
    config: &Config,
    archived: bool,
    cwd_filter: Option<PathBuf>,
    include_non_interactive: bool,
    limit: usize,
) -> anyhow::Result<Vec<StoredThread>> {
    let state_db = init_state_db(config).await;
    let store = ThreadStoreBuilder::from_config(config, state_db).build();
    let allowed_sources = if include_non_interactive {
        Vec::new()
    } else {
        vec![SessionSource::Cli, SessionSource::VSCode]
    };
    let page = store
        .list_threads(ListThreadsParams {
            included_thread_ids: None,
            page_size: limit,
            cursor: None,
            sort_key: ThreadSortKey::UpdatedAt,
            sort_direction: SortDirection::Desc,
            allowed_sources,
            model_providers: Some(Vec::new()),
            cwd_filters: cwd_filter.map(|p| vec![p]),
            section: None,
            project_id: None,
            archived,
            search_term: None,
            relation_filter: None,
            use_state_db_only: false,
        })
        .await?;
    Ok(page.items)
}

pub(crate) async fn resolve_thread_id(
    config: &Config,
    raw: Option<&str>,
    last: bool,
    archived: bool,
) -> anyhow::Result<ThreadId> {
    if let Some(raw) = raw {
        if let Ok(id) = ThreadId::from_string(raw) {
            return Ok(id);
        }
        let state_db = init_state_db(config).await;
        if let Some((_path, meta)) =
            find_thread_meta_by_name_str(config.codex_home.as_path(), raw, state_db.as_deref())
                .await?
        {
            return Ok(meta.meta.id);
        }
        anyhow::bail!("no session found matching `{raw}`");
    }

    if last {
        let items = list_stored_threads(config, archived, None, true, 1).await?;
        let first = items.into_iter().next().with_context(|| {
            if archived {
                "no archived sessions found"
            } else {
                "no active sessions found"
            }
        })?;
        return Ok(first.thread_id);
    }

    anyhow::bail!("provide a SESSION_ID / thread name or pass --last")
}

pub async fn run_archive(
    cmd: ArchiveCommand,
    config_overrides: CliConfigOverrides,
    loader_overrides: LoaderOverrides,
) -> anyhow::Result<()> {
    let config = build_cli_config(&config_overrides, loader_overrides, false).await?;
    let thread_id =
        resolve_thread_id(&config, cmd.session_id.as_deref(), cmd.last, false).await?;
    let state_db = init_state_db(&config).await;
    let store = ThreadStoreBuilder::from_config(&config, state_db).build();
    store
        .archive_thread(ArchiveThreadParams { thread_id })
        .await?;
    println!("Archived session {thread_id}");
    Ok(())
}

pub async fn run_unarchive(
    cmd: UnarchiveCommand,
    config_overrides: CliConfigOverrides,
    loader_overrides: LoaderOverrides,
) -> anyhow::Result<()> {
    let config = build_cli_config(&config_overrides, loader_overrides, false).await?;
    let thread_id =
        resolve_thread_id(&config, cmd.session_id.as_deref(), cmd.last, true).await?;
    let state_db = init_state_db(&config).await;
    let store = ThreadStoreBuilder::from_config(&config, state_db).build();
    let stored = store
        .unarchive_thread(ArchiveThreadParams { thread_id })
        .await?;
    println!(
        "Unarchived session {} ({})",
        stored.thread_id,
        stored.name.as_deref().unwrap_or("unnamed")
    );
    Ok(())
}

pub async fn run_delete(
    cmd: DeleteCommand,
    config_overrides: CliConfigOverrides,
    loader_overrides: LoaderOverrides,
) -> anyhow::Result<()> {
    let config = build_cli_config(&config_overrides, loader_overrides, false).await?;
    let thread_id =
        resolve_thread_id(&config, Some(&cmd.session_id), false, cmd.archived).await?;
    if !cmd.yes {
        print!("Permanently delete session {thread_id}? [y/N]: ");
        std::io::stdout().flush()?;
        let mut answer = String::new();
        std::io::stdin().read_line(&mut answer)?;
        if !matches!(answer.trim().to_ascii_lowercase().as_str(), "y" | "yes") {
            println!("Aborted.");
            return Ok(());
        }
    }
    let state_db = init_state_db(&config).await;
    let store = ThreadStoreBuilder::from_config(&config, state_db).build();
    store
        .delete_thread(DeleteThreadParams { thread_id })
        .await?;
    println!("Deleted session {thread_id}");
    Ok(())
}

pub async fn run_queue(
    cmd: QueueCommand,
    config_overrides: CliConfigOverrides,
    loader_overrides: LoaderOverrides,
) -> anyhow::Result<()> {
    let config = build_cli_config(&config_overrides, loader_overrides, false).await?;
    let thread_id = resolve_thread_id(
        &config,
        cmd.session_id.as_deref(),
        cmd.session_id.is_none(),
        false,
    )
    .await?;
    let state_db = init_state_db(&config)
        .await
        .context("local SQLite state DB is unavailable; cannot access thread queue")?;
    let queue = LocalQueueStore::new(state_db);

    match cmd.subcommand.unwrap_or(QueueSubcommand::List { json: false }) {
        QueueSubcommand::List { json } => {
            let items = queue.list_page(thread_id, 0, 100).await?;
            if json {
                let json_items: Vec<serde_json::Value> = items
                    .iter()
                    .map(|item| {
                        serde_json::json!({
                            "id": item.id,
                            "thread_id": item.thread_id.to_string(),
                            "payload": item.payload,
                        })
                    })
                    .collect();
                println!("{}", serde_json::to_string_pretty(&json_items)?);
            } else if items.is_empty() {
                println!("Queue for session {thread_id} is empty.");
            } else {
                println!("Queued submissions for session {thread_id}:");
                for item in items {
                    println!("  [{}] {}", item.id, item.payload);
                }
            }
        }
        QueueSubcommand::Add { payload } => {
            let item = queue.enqueue(thread_id, payload).await?;
            println!("Enqueued item {} on session {thread_id}", item.id);
        }
        QueueSubcommand::Delete { item_id } => {
            let removed = queue.delete(thread_id, item_id.clone()).await?;
            if removed {
                println!("Deleted queued item {item_id} from session {thread_id}");
            } else {
                anyhow::bail!("queued item `{item_id}` not found in session {thread_id}");
            }
        }
        QueueSubcommand::Clear => {
            let items = queue.list_page(thread_id, 0, 1000).await?;
            let count = items.len();
            for item in items {
                let _ = queue.delete(thread_id, item.id).await?;
            }
            println!("Cleared {count} queued item(s) from session {thread_id}");
        }
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use clap::Parser;

    #[test]
    fn parses_session_subcommands() {
        let arch = ArchiveCommand::try_parse_from(["archive", "--last"]).expect("archive");
        assert!(arch.last);
        let unarch = UnarchiveCommand::try_parse_from(["unarchive", "my-session"]).expect("unarchive");
        assert_eq!(unarch.session_id.as_deref(), Some("my-session"));
        let del = DeleteCommand::try_parse_from(["delete", "abc", "--yes"]).expect("delete");
        assert!(del.yes);
        let q = QueueCommand::try_parse_from(["queue", "abc", "add", "hello"]).expect("queue");
        assert!(matches!(q.subcommand, Some(QueueSubcommand::Add { .. })));
    }
}
