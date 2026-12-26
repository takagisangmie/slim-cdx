use anyhow::Context;
use clap::Parser;
use codex_app_server_client::InProcessAppServerClient;
use codex_app_server_client::InProcessServerEvent;
use codex_app_server_protocol::AskForApproval;
use codex_app_server_protocol::ClientRequest;
use codex_app_server_protocol::CommandExecutionApprovalDecision;
use codex_app_server_protocol::CommandExecutionRequestApprovalResponse;
use codex_app_server_protocol::ExperimentalFeatureListParams;
use codex_app_server_protocol::ExperimentalFeatureListResponse;
use codex_app_server_protocol::FileChangeApprovalDecision;
use codex_app_server_protocol::FileChangeRequestApprovalResponse;
use codex_app_server_protocol::GrantedPermissionProfile;
use codex_app_server_protocol::ListMcpServerStatusParams;
use codex_app_server_protocol::ListMcpServerStatusResponse;
use codex_app_server_protocol::McpServerElicitationAction;
use codex_app_server_protocol::McpServerElicitationRequestResponse;
use codex_app_server_protocol::ModelListParams;
use codex_app_server_protocol::ModelListResponse;
use codex_app_server_protocol::PermissionGrantScope;
use codex_app_server_protocol::PermissionsRequestApprovalResponse;
use codex_app_server_protocol::RequestId;
use codex_app_server_protocol::ReviewDelivery;
use codex_app_server_protocol::ReviewStartParams;
use codex_app_server_protocol::ReviewTarget;
use codex_app_server_protocol::SandboxMode;
use codex_app_server_protocol::ServerNotification;
use codex_app_server_protocol::ServerRequest;
use codex_app_server_protocol::SkillsListParams;
use codex_app_server_protocol::SkillsListResponse;
use codex_app_server_protocol::ThreadCompactStartParams;
use codex_app_server_protocol::ThreadCompactStartResponse;
use codex_app_server_protocol::ThreadForkParams;
use codex_app_server_protocol::ThreadForkResponse;
use codex_app_server_protocol::ThreadItemPayload;
use codex_app_server_protocol::ThreadListParams;
use codex_app_server_protocol::ThreadListResponse;
use codex_app_server_protocol::ThreadResumeParams;
use codex_app_server_protocol::ThreadResumeResponse;
use codex_app_server_protocol::ThreadRevertParams;
use codex_app_server_protocol::ThreadStartParams;
use codex_app_server_protocol::ThreadStartResponse;
use codex_app_server_protocol::ToolRequestUserInputAnswer;
use codex_app_server_protocol::ToolRequestUserInputResponse;
use codex_app_server_protocol::TurnInterruptParams;
use codex_app_server_protocol::TurnStartParams;
use codex_app_server_protocol::TurnStartResponse;
use codex_app_server_protocol::TurnStatus;
use codex_app_server_protocol::UserInput;
use codex_arg0::Arg0DispatchPaths;
use codex_core::config::Config;
use codex_core::config::LoaderOverrides;
use codex_core::config::edit::ConfigEditsBuilder;
use codex_protocol::config_types::CollaborationMode;
use codex_protocol::config_types::ModeKind;
use codex_protocol::config_types::Settings;
use codex_protocol::protocol::SessionSource;
use codex_utils_cli::CliConfigOverrides;
use codex_utils_cli::SandboxModeCliArg;
use codex_utils_cli::SharedCliOptions;
use std::collections::HashMap;
use std::io::IsTerminal;
use std::io::Write;
use std::path::Path;
use std::path::PathBuf;

#[derive(Debug, Parser, Default)]
pub struct InteractiveLaunchOptions {
    /// Approval policy when executing commands.
    #[arg(short = 'a', long = "ask-for-approval", value_enum)]
    pub ask_for_approval: Option<ApprovalCliArg>,

    /// Enable live web search tool for the session.
    #[arg(long = "search", default_value_t = false)]
    pub search: bool,

    /// Run without persisting rollout files to disk.
    #[arg(long = "ephemeral", default_value_t = false)]
    pub ephemeral: bool,
}

#[derive(Debug, Clone, Copy, clap::ValueEnum)]
pub enum ApprovalCliArg {
    Untrusted,
    OnRequest,
    Never,
}

impl From<ApprovalCliArg> for AskForApproval {
    fn from(value: ApprovalCliArg) -> Self {
        match value {
            ApprovalCliArg::Untrusted => AskForApproval::UnlessTrusted,
            ApprovalCliArg::OnRequest => AskForApproval::OnRequest,
            ApprovalCliArg::Never => AskForApproval::Never,
        }
    }
}

#[derive(Debug, Parser)]
#[command(mut_arg("worktree", |arg| arg.hide(true)))]
pub struct ResumeCommand {
    /// Session id (UUID) or session name.
    pub session_id: Option<String>,
    /// Optional initial prompt to send after resuming.
    pub prompt: Option<String>,
    /// Continue the most recent session without showing a picker.
    #[arg(long, default_value_t = false)]
    pub last: bool,
    /// Show sessions from all directories.
    #[arg(long, default_value_t = false)]
    pub all: bool,
    /// Include non-interactive (`exec`) sessions in picker and `--last`.
    #[arg(long = "include-non-interactive", default_value_t = false)]
    pub include_non_interactive: bool,
    /// Strict config validation.
    #[arg(long = "strict-config", default_value_t = false)]
    pub strict_config: bool,
    #[command(flatten)]
    pub launch: InteractiveLaunchOptions,
    #[command(flatten)]
    pub shared: SharedCliOptions,
}

#[derive(Debug, Parser)]
pub struct ForkCommand {
    /// Conversation/session id (UUID) or name to fork.
    pub session_id: Option<String>,
    /// Optional initial prompt to send in the forked session.
    pub prompt: Option<String>,
    /// Fork the most recent session without showing a picker.
    #[arg(long, default_value_t = false)]
    pub last: bool,
    /// Show sessions from all directories.
    #[arg(long, default_value_t = false)]
    pub all: bool,
    /// Strict config validation.
    #[arg(long = "strict-config", default_value_t = false)]
    pub strict_config: bool,
    #[command(flatten)]
    pub launch: InteractiveLaunchOptions,
    #[command(flatten)]
    pub shared: SharedCliOptions,
}

#[derive(Debug, Parser)]
pub struct AgentsCommand {
    /// Strict config validation.
    #[arg(long = "strict-config", default_value_t = false)]
    pub strict_config: bool,
    #[command(flatten)]
    pub launch: InteractiveLaunchOptions,
    #[command(flatten)]
    pub shared: SharedCliOptions,
}

enum SessionStartMode {
    New {
        prompt: Option<String>,
    },
    Resume {
        session_id: Option<String>,
        last: bool,
        all: bool,
        include_non_interactive: bool,
        prompt: Option<String>,
    },
    Fork {
        session_id: Option<String>,
        last: bool,
        all: bool,
        prompt: Option<String>,
    },
    AgentsBrowser,
}

struct InteractiveState {
    thread_id: String,
    model: String,
    provider: String,
    cwd: String,
    plan_mode: bool,
    approval_policy: AskForApproval,
    sandbox_mode: SandboxMode,
    pending_images: Vec<PathBuf>,
    pending_mentions: Vec<(String, String)>,
    turn_ids: Vec<String>,
    next_req_id: i64,
    last_token_summary: Option<String>,
}

impl InteractiveState {
    fn next_id(&mut self) -> RequestId {
        let id = self.next_req_id;
        self.next_req_id += 1;
        RequestId::Integer(id)
    }
}

pub async fn run_interactive_new(
    prompt: Option<String>,
    launch: InteractiveLaunchOptions,
    shared: &SharedCliOptions,
    arg0_paths: &Arg0DispatchPaths,
    config_overrides: CliConfigOverrides,
    loader_overrides: LoaderOverrides,
) -> anyhow::Result<()> {
    run_interactive_loop(
        SessionStartMode::New { prompt },
        launch,
        shared,
        false,
        arg0_paths,
        config_overrides,
        loader_overrides,
    )
    .await
}

fn split_session_and_prompt(
    session_id: Option<String>,
    prompt: Option<String>,
    last: bool,
) -> (Option<String>, Option<String>) {
    if last && prompt.is_none() {
        if let Some(candidate) = session_id {
            if codex_protocol::ThreadId::from_string(&candidate).is_err() {
                return (None, Some(candidate));
            }
            return (Some(candidate), None);
        }
    }
    (session_id, prompt)
}

pub async fn run_resume(
    mut cmd: ResumeCommand,
    root_shared: &SharedCliOptions,
    arg0_paths: &Arg0DispatchPaths,
    config_overrides: CliConfigOverrides,
    loader_overrides: LoaderOverrides,
) -> anyhow::Result<()> {
    cmd.shared.inherit_exec_root_options(root_shared);
    let loader_overrides = if cmd.shared.config_profile_v2.is_some() {
        crate::loader_overrides_for_profile(cmd.shared.config_profile_v2.as_ref())?
    } else {
        loader_overrides
    };
    let (session_id, prompt) = split_session_and_prompt(cmd.session_id, cmd.prompt, cmd.last);
    run_interactive_loop(
        SessionStartMode::Resume {
            session_id,
            last: cmd.last,
            all: cmd.all,
            include_non_interactive: cmd.include_non_interactive,
            prompt,
        },
        cmd.launch,
        &cmd.shared,
        cmd.strict_config,
        arg0_paths,
        config_overrides,
        loader_overrides,
    )
    .await
}

pub async fn run_fork(
    mut cmd: ForkCommand,
    root_shared: &SharedCliOptions,
    arg0_paths: &Arg0DispatchPaths,
    config_overrides: CliConfigOverrides,
    loader_overrides: LoaderOverrides,
) -> anyhow::Result<()> {
    cmd.shared.inherit_exec_root_options(root_shared);
    let loader_overrides = if cmd.shared.config_profile_v2.is_some() {
        crate::loader_overrides_for_profile(cmd.shared.config_profile_v2.as_ref())?
    } else {
        loader_overrides
    };
    let (session_id, prompt) = split_session_and_prompt(cmd.session_id, cmd.prompt, cmd.last);
    run_interactive_loop(
        SessionStartMode::Fork {
            session_id,
            last: cmd.last,
            all: cmd.all,
            prompt,
        },
        cmd.launch,
        &cmd.shared,
        cmd.strict_config,
        arg0_paths,
        config_overrides,
        loader_overrides,
    )
    .await
}

pub async fn run_agents(
    mut cmd: AgentsCommand,
    root_shared: &SharedCliOptions,
    arg0_paths: &Arg0DispatchPaths,
    config_overrides: CliConfigOverrides,
    loader_overrides: LoaderOverrides,
) -> anyhow::Result<()> {
    cmd.shared.inherit_exec_root_options(root_shared);
    let loader_overrides = if cmd.shared.config_profile_v2.is_some() {
        crate::loader_overrides_for_profile(cmd.shared.config_profile_v2.as_ref())?
    } else {
        loader_overrides
    };
    run_interactive_loop(
        SessionStartMode::AgentsBrowser,
        cmd.launch,
        &cmd.shared,
        cmd.strict_config,
        arg0_paths,
        config_overrides,
        loader_overrides,
    )
    .await
}

fn apply_launch_overrides(
    launch: &InteractiveLaunchOptions,
    shared: &SharedCliOptions,
    overrides: &mut CliConfigOverrides,
) {
    crate::apply_shared_to_overrides(shared, overrides);
    if let Some(cwd) = &shared.cwd {
        overrides
            .raw_overrides
            .push(format!("cd={}", toml::Value::String(cwd.display().to_string())));
    }
    if launch.search {
        overrides
            .raw_overrides
            .push("web_search=\"live\"".to_string());
    }
}

fn resolve_approval_and_sandbox(
    launch: &InteractiveLaunchOptions,
    shared: &SharedCliOptions,
) -> (AskForApproval, SandboxMode) {
    if shared.dangerously_bypass_approvals_and_sandbox {
        return (AskForApproval::Never, SandboxMode::DangerFullAccess);
    }
    let approval = if shared.auto_review {
        AskForApproval::OnRequest
    } else {
        launch
            .ask_for_approval
            .map(Into::into)
            .unwrap_or(AskForApproval::OnRequest)
    };
    let sandbox = match shared.sandbox_mode {
        Some(SandboxModeCliArg::ReadOnly) => SandboxMode::ReadOnly,
        Some(SandboxModeCliArg::WorkspaceWrite) => SandboxMode::WorkspaceWrite,
        Some(SandboxModeCliArg::DangerFullAccess) => SandboxMode::DangerFullAccess,
        None => SandboxMode::WorkspaceWrite,
    };
    (approval, sandbox)
}

pub(super) fn cooked_line(prompt: &str) -> std::io::Result<Option<String>> {
    print!("{prompt}");
    std::io::stdout().flush()?;
    let mut input = String::new();
    let n = std::io::stdin().read_line(&mut input)?;
    Ok((n > 0).then_some(input))
}

#[cfg(windows)]
use crate::windows_console::read_line;
#[cfg(not(windows))]
use cooked_line as read_line;

async fn run_interactive_loop(
    mode: SessionStartMode,
    launch: InteractiveLaunchOptions,
    shared: &SharedCliOptions,
    strict_config: bool,
    arg0_paths: &Arg0DispatchPaths,
    mut config_overrides: CliConfigOverrides,
    loader_overrides: LoaderOverrides,
) -> anyhow::Result<()> {
    #[cfg(windows)]
    let _console = crate::windows_console::Console::enter();
    apply_launch_overrides(&launch, shared, &mut config_overrides);
    let (config, mut client) = crate::session_cmd::start_in_process_client(
        arg0_paths,
        &config_overrides,
        loader_overrides,
        strict_config,
        SessionSource::Cli,
        false,
    )
    .await?;

    let (approval_policy, sandbox_mode) = resolve_approval_and_sandbox(&launch, shared);
    let effective_cwd = shared
        .cwd
        .clone()
        .unwrap_or_else(|| config.cwd.to_path_buf())
        .display()
        .to_string();

    let mut req_id = 1i64;
    let next_id = |counter: &mut i64| {
        let cur = *counter;
        *counter += 1;
        RequestId::Integer(cur)
    };

    let (thread_id, model, provider, cwd, initial_prompt) = match mode {
        SessionStartMode::New { prompt } => {
            let started = start_new_thread(
                &client,
                next_id(&mut req_id),
                &config,
                &effective_cwd,
                approval_policy,
                sandbox_mode,
                launch.ephemeral,
            )
            .await?;
            (started.thread.id, started.model, started.model_provider, started.cwd.as_str().to_string(), prompt)
        }
        SessionStartMode::Resume {
            session_id,
            last,
            all,
            include_non_interactive,
            prompt,
        } => {
            let target = resolve_or_pick_session(
                &client,
                next_id(&mut req_id),
                &config,
                session_id.as_deref(),
                last,
                all,
                include_non_interactive,
                "Select a session to resume",
            )
            .await?;
            if let Some(id) = target {
                let resumed = resume_thread(
                    &client,
                    next_id(&mut req_id),
                    id,
                    &effective_cwd,
                    approval_policy,
                    sandbox_mode,
                )
                .await?;
                (resumed.thread.id, resumed.model, resumed.model_provider, resumed.cwd.as_str().to_string(), prompt)
            } else {
                let started = start_new_thread(
                    &client,
                    next_id(&mut req_id),
                    &config,
                    &effective_cwd,
                    approval_policy,
                    sandbox_mode,
                    launch.ephemeral,
                )
                .await?;
                (started.thread.id, started.model, started.model_provider, started.cwd.as_str().to_string(), prompt)
            }
        }
        SessionStartMode::Fork {
            session_id,
            last,
            all,
            prompt,
        } => {
            let target = resolve_or_pick_session(
                &client,
                next_id(&mut req_id),
                &config,
                session_id.as_deref(),
                last,
                all,
                true,
                "Select a session to fork",
            )
            .await?
            .context("no session selected to fork")?;
            let forked = fork_thread(
                &client,
                next_id(&mut req_id),
                target,
                &effective_cwd,
                approval_policy,
                sandbox_mode,
            )
            .await?;
            (forked.thread.id, forked.model, forked.model_provider, forked.cwd.as_str().to_string(), prompt)
        }
        SessionStartMode::AgentsBrowser => {
            print_agents_overview(&client, next_id(&mut req_id)).await?;
            let target = resolve_or_pick_session(
                &client,
                next_id(&mut req_id),
                &config,
                None,
                false,
                true,
                true,
                "Select session index to attach (or press Enter for a new session)",
            )
            .await?;
            if let Some(id) = target {
                let resumed = resume_thread(
                    &client,
                    next_id(&mut req_id),
                    id,
                    &effective_cwd,
                    approval_policy,
                    sandbox_mode,
                )
                .await?;
                (resumed.thread.id, resumed.model, resumed.model_provider, resumed.cwd.as_str().to_string(), None)
            } else {
                let started = start_new_thread(
                    &client,
                    next_id(&mut req_id),
                    &config,
                    &effective_cwd,
                    approval_policy,
                    sandbox_mode,
                    launch.ephemeral,
                )
                .await?;
                (started.thread.id, started.model, started.model_provider, started.cwd.as_str().to_string(), None)
            }
        }
    };

    let mut state = InteractiveState {
        thread_id,
        model,
        provider,
        cwd,
        plan_mode: false,
        approval_policy,
        sandbox_mode,
        pending_images: shared.images.clone(),
        pending_mentions: Vec::new(),
        turn_ids: Vec::new(),
        next_req_id: req_id,
        last_token_summary: None,
    };

    println!(
        "slim-cdx {} | session={} | provider={} | model={} | ctx={} | max_tokens={}",
        crate::SLIM_CDX_VERSION,
        state.thread_id,
        state.provider,
        state.model,
        config.model_context_window.map_or_else(|| "auto".to_owned(), |w| w.to_string()),
        config.max_output_tokens
    );
    println!("Type a prompt, or /help for slash commands (/exit to quit).");

    if let Some(prompt_text) = initial_prompt {
        if !prompt_text.trim().is_empty() {
            if prompt_text.starts_with('/') {
                if !handle_slash_command(&prompt_text, &mut client, &mut state, &config).await? {
                    let _ = client.shutdown().await;
                    return Ok(());
                }
            } else {
                run_turn(&mut client, &mut state, &prompt_text).await?;
            }
        }
    }

    loop {
        let mode_tag = if state.plan_mode { "[plan]" } else { "" };
        println!();
        let Some(line) = read_line(&format!("slim-cdx{mode_tag}> "))? else {
            break;
        };
        let trimmed = line.trim();
        if trimmed.is_empty() {
            continue;
        }
        if trimmed.starts_with('/') {
            match handle_slash_command(trimmed, &mut client, &mut state, &config).await {
                Ok(false) => break,
                Ok(true) => {}
                Err(err) => eprintln!("[command error] {err:#}"),
            }
            continue;
        }

        if let Err(err) = run_turn(&mut client, &mut state, trimmed).await {
            eprintln!("[turn error] {err:#}");
        }
    }

    let _ = client.shutdown().await;
    Ok(())
}

async fn start_new_thread(
    client: &InProcessAppServerClient,
    request_id: RequestId,
    config: &Config,
    cwd: &str,
    approval_policy: AskForApproval,
    sandbox: SandboxMode,
    ephemeral: bool,
) -> anyhow::Result<ThreadStartResponse> {
    let params = ThreadStartParams {
        use_search_mcp: None,
        model: config.model.clone(),
        model_provider: Some(config.model_provider_id.clone()),
        allow_provider_model_fallback: true,
        service_tier: None,
        cwd: Some(cwd.to_string()),
        runtime_workspace_roots: None,
        approval_policy: Some(approval_policy),
        approvals_reviewer: None,
        sandbox: Some(sandbox),
        permissions: None,
        config: None,
        service_name: None,
        base_instructions: None,
        developer_instructions: None,
        personality: None,
        multi_agent_mode: None,
        ephemeral: Some(ephemeral),
        history_mode: None,
        session_start_source: None,
        thread_source: None,
        project_id: None,
        daybreak_enabled: None,
        daybreak_program_propagation_enrolled: None,
        environments: None,
        isolated_dynamic_tools: false,
        dynamic_tools: None,
        selected_capability_roots: None,
        mock_experimental_field: None,
        experimental_raw_events: false,
    };
    Ok(client
        .request_typed(ClientRequest::ThreadStart { request_id, params })
        .await?)
}

async fn resume_thread(
    client: &InProcessAppServerClient,
    request_id: RequestId,
    thread_id: String,
    cwd: &str,
    approval_policy: AskForApproval,
    sandbox: SandboxMode,
) -> anyhow::Result<ThreadResumeResponse> {
    let params = ThreadResumeParams {
        use_search_mcp: None,
        thread_id,
        history: None,
        path: None,
        model: None,
        model_provider: None,
        service_tier: None,
        cwd: Some(cwd.to_string()),
        runtime_workspace_roots: None,
        approval_policy: Some(approval_policy),
        approvals_reviewer: None,
        sandbox: Some(sandbox),
        permissions: None,
        config: None,
        base_instructions: None,
        developer_instructions: None,
        personality: None,
        exclude_turns: true,
        initial_turns_page: None,
    };
    Ok(client
        .request_typed(ClientRequest::ThreadResume { request_id, params })
        .await?)
}

async fn fork_thread(
    client: &InProcessAppServerClient,
    request_id: RequestId,
    thread_id: String,
    cwd: &str,
    approval_policy: AskForApproval,
    sandbox: SandboxMode,
) -> anyhow::Result<ThreadForkResponse> {
    let params = ThreadForkParams {
        use_search_mcp: None,
        thread_id,
        experimental_prediction_mode: false,
        experimental_disable_prediction_mcp: false,
        last_turn_id: None,
        before_turn_id: None,
        path: None,
        model: None,
        model_provider: None,
        service_tier: None,
        cwd: Some(cwd.to_string()),
        runtime_workspace_roots: None,
        approval_policy: Some(approval_policy),
        approvals_reviewer: None,
        sandbox: Some(sandbox),
        permissions: None,
        config: None,
        base_instructions: None,
        developer_instructions: None,
        ephemeral: false,
        attach_to_source: false,
        thread_source: None,
        exclude_turns: true,
        defer_goal_continuation: false,
    };
    Ok(client
        .request_typed(ClientRequest::ThreadFork { request_id, params })
        .await?)
}

fn default_thread_list_params(
    limit: u32,
    cwd: Option<codex_app_server_protocol::ThreadListCwdFilter>,
    include_attached_threads: bool,
) -> ThreadListParams {
    ThreadListParams {
        include_attached_threads,
        current_account_only: false,
        cursor: None,
        limit: Some(limit),
        included_thread_ids: None,
        excluded_thread_ids: None,
        sort_key: None,
        sort_direction: None,
        model_providers: Some(Vec::new()),
        source_kinds: None,
        originators: None,
        archived: Some(false),
        section_id: None,
        project_id: None,
        cwd,
        use_state_db_only: false,
        search_term: None,
        parent_thread_id: None,
        ancestor_thread_id: None,
        attached_to_thread_id: None,
    }
}

#[allow(clippy::too_many_arguments)]
async fn resolve_or_pick_session(
    client: &InProcessAppServerClient,
    request_id: RequestId,
    config: &Config,
    session_id: Option<&str>,
    last: bool,
    all: bool,
    include_non_interactive: bool,
    prompt_label: &str,
) -> anyhow::Result<Option<String>> {
    if let Some(raw) = session_id {
        let resolved = crate::session_cmd::resolve_thread_id(config, Some(raw), false, false).await?;
        return Ok(Some(resolved.to_string()));
    }

    let cwd_filter = (!all).then(|| {
        codex_app_server_protocol::ThreadListCwdFilter::One(config.cwd.display().to_string())
    });
    let list: ThreadListResponse = client
        .request_typed(ClientRequest::ThreadList {
            request_id,
            params: default_thread_list_params(25, cwd_filter, false),
        })
        .await?;

    let mut threads = list.data;
    if !include_non_interactive {
        // Keep all returned items if filtering removes everything; fallback handles exec sessions gracefully.
        let filtered: Vec<_> = threads
            .iter()
            .filter(|t| !t.ephemeral)
            .cloned()
            .collect();
        if !filtered.is_empty() {
            threads = filtered;
        }
    }

    if threads.is_empty() {
        return Ok(None);
    }
    if last || !std::io::stdin().is_terminal() {
        return Ok(Some(threads[0].id.clone()));
    }

    println!("Available sessions:");
    for (idx, t) in threads.iter().enumerate() {
        let preview = t.preview.replace('\n', " ");
        let short_preview: String = preview.chars().take(60).collect();
        println!(
            "  [{idx}] {} | {} | {}",
            t.id,
            t.model.as_deref().unwrap_or("-"),
            short_preview
        );
    }
    let Some(input) = read_line(&format!("{prompt_label} [0..{}, empty=cancel]: ", threads.len() - 1))? else {
        return Ok(None);
    };
    let trimmed = input.trim();
    if trimmed.is_empty() {
        return Ok(None);
    }
    let idx: usize = trimmed.parse().context("invalid session index")?;
    Ok(threads.get(idx).map(|t| t.id.clone()))
}

async fn print_agents_overview(
    client: &InProcessAppServerClient,
    request_id: RequestId,
) -> anyhow::Result<()> {
    let list: ThreadListResponse = client
        .request_typed(ClientRequest::ThreadList {
            request_id,
            params: default_thread_list_params(25, None, true),
        })
        .await?;
    println!("Agents / Sessions ({} active):", list.data.len());
    for t in &list.data {
        let preview: String = t.preview.replace('\n', " ").chars().take(48).collect();
        println!(
            "  {}  parent={:<10} model={:<22} {}",
            t.id,
            t.parent_thread_id.as_deref().unwrap_or("root"),
            t.model.as_deref().unwrap_or("-"),
            preview
        );
    }
    Ok(())
}

/// Parse `@relative/path` mentions from user input text into `UserInput::Mention` entries.
pub(crate) fn extract_mentions(text: &str, cwd: &Path) -> Vec<(String, String)> {
    let mut mentions = Vec::new();
    for token in text.split_whitespace() {
        let clean = token.trim_matches(|c: char| matches!(c, ',' | ';' | ')' | ']' | '"' | '\''));
        if let Some(rel) = clean.strip_prefix('@') {
            if rel.is_empty() || rel.contains("://") {
                continue;
            }
            let candidate = cwd.join(rel);
            if candidate.exists() {
                mentions.push((rel.to_string(), candidate.display().to_string()));
            }
        }
    }
    mentions
}

async fn run_turn(
    client: &mut InProcessAppServerClient,
    state: &mut InteractiveState,
    prompt_text: &str,
) -> anyhow::Result<()> {
    let mut input = Vec::new();
    for path in state.pending_images.drain(..) {
        input.push(UserInput::LocalImage { detail: None, path });
    }
    for (name, path) in state.pending_mentions.drain(..) {
        input.push(UserInput::Mention { name, path });
    }
    for (name, path) in extract_mentions(prompt_text, Path::new(&state.cwd)) {
        input.push(UserInput::Mention { name, path });
    }
    input.push(UserInput::Text {
        text: prompt_text.to_string(),
        text_elements: Vec::new(),
    });

    let collaboration_mode = if state.plan_mode {
        Some(CollaborationMode {
            mode: ModeKind::Plan,
            settings: Settings {
                model: state.model.clone(),
                reasoning_effort: None,
                developer_instructions: None,
            },
        })
    } else {
        None
    };

    let req_id = state.next_id();
    let resp: TurnStartResponse = client
        .request_typed(ClientRequest::TurnStart {
            request_id: req_id,
            params: TurnStartParams {
                thread_id: state.thread_id.clone(),
                disabled_plugin_ids: None,
                client_user_message_id: None,
                input,
                turn_trigger: None,
                parent_turn_id: None,
                root_turn_id: None,
                tool_output: None,
                responsesapi_client_metadata: None,
                responsesapi_client_metadata_patch: None,
                additional_context: None,
                environments: None,
                cwd: None,
                runtime_workspace_roots: None,
                approval_policy: Some(state.approval_policy),
                approvals_reviewer: None,
                sandbox_policy: None,
                permissions: None,
                model: Some(state.model.clone()),
                service_tier: None,
                service_tier_for_turn: None,
                effort: None,
                summary: None,
                personality: None,
                output_schema: None,
                collaboration_mode,
                multi_agent_mode: None,
                cyber_access_program: None,
            },
        })
        .await?;

    let turn_id = resp.turn.id;
    state.turn_ids.push(turn_id.clone());
    follow_turn(client, state, turn_id).await
}

// Manual compaction acknowledges the request before publishing its turn ID.
// Drain it through the same interrupt and error handling as a regular turn.
async fn follow_turn(
    client: &mut InProcessAppServerClient,
    state: &mut InteractiveState,
    mut turn_id: String,
) -> anyhow::Result<()> {
    let compact = turn_id.is_empty();
    let deadline = tokio::time::Instant::now() + std::time::Duration::from_secs(15);
    let mut streamed_any = false;
    let mut streamed_commands = std::collections::HashSet::new();
    #[cfg(windows)]
    let turn_input = crate::windows_console::TurnInput::enter();
    let interrupt = async {
        #[cfg(windows)]
        tokio::select! {
            _ = turn_input.interrupted() => (),
            _ = tokio::signal::ctrl_c() => (),
        }
        #[cfg(not(windows))]
        let _ = tokio::signal::ctrl_c().await;
    };
    tokio::pin!(interrupt);
    let mut interrupt_sent = false;
    loop {
        tokio::select! {
            _ = tokio::time::sleep_until(deadline), if turn_id.is_empty() => {
                anyhow::bail!("Compaction did not start within 15 seconds");
            }
            _ = &mut interrupt, if !interrupt_sent => {
                interrupt_sent = true;
                eprintln!("\n[interrupt requested]");
                let request = ClientRequest::TurnInterrupt {
                    request_id: state.next_id(),
                    params: TurnInterruptParams {
                        thread_id: state.thread_id.clone(),
                        turn_id: turn_id.clone(),
                    },
                };
                // The server acknowledges only after completion. Keep draining
                // events while it cancels the model stream and running tools.
                let handle = client.request_handle();
                tokio::spawn(async move {
                    if let Err(err) = handle.request(request).await {
                        eprintln!("[interrupt error] {err}");
                    }
                });
            }
            ev = client.next_event() => {
                let Some(event) = ev else {
                    break;
                };
                match event {
                    InProcessServerEvent::ServerNotification(notif) => match *notif {
                        ServerNotification::TurnStarted(start) if turn_id.is_empty() && start.thread_id == state.thread_id => {
                            turn_id = start.turn.id;
                        }
                        ServerNotification::AgentMessageDelta(d) if d.turn_id == turn_id => {
                            print!("{}", d.delta);
                            let _ = std::io::stdout().flush();
                            streamed_any = true;
                        }
                        ServerNotification::CommandExecutionOutputDelta(d) if d.turn_id == turn_id => {
                            streamed_commands.insert(d.item_id.clone());
                            eprint!("{}", d.delta);
                        }
                        ServerNotification::TurnPlanUpdated(p) if p.turn_id == turn_id => {
                            eprintln!("\n[plan updated: {} step(s)]", p.plan.len());
                            for step in &p.plan {
                                eprintln!("  - [{:?}] {}", step.status, step.step);
                            }
                        }
                        ServerNotification::TurnDiffUpdated(diff) if diff.turn_id == turn_id => {
                            if !diff.diff.trim().is_empty() {
                                eprintln!("\n[diff updated ({} bytes)]", diff.diff.len());
                            }
                        }
                        ServerNotification::ThreadTokenUsageUpdated(u) => {
                            state.last_token_summary = Some(format!(
                                "total={} in={} cached={} cache_write={} out={} ctx={}",
                                u.token_usage.total.total_tokens,
                                u.token_usage.total.input_tokens,
                                u.token_usage.total.cached_input_tokens,
                                u.token_usage.total.cache_write_input_tokens,
                                u.token_usage.total.output_tokens,
                                u.token_usage.model_context_window.map_or_else(|| "auto".to_string(), |w| w.to_string())
                            ));
                        }
                        ServerNotification::McpToolCallProgress(progress)
                            if progress.turn_id == turn_id && progress.thread_id == state.thread_id => {
                            let message = progress.message.replace(char::is_control, " ");
                            if !message.trim().is_empty() {
                                eprintln!("[mcp] {}", message.trim());
                            }
                        }
                        ServerNotification::ItemStarted(item) if item.turn_id == turn_id => {
                            match &item.item.payload {
                                ThreadItemPayload::CommandExecution { command, .. } => {
                                    eprintln!("\n[exec] {command}");
                                }
                                ThreadItemPayload::FileChange { changes, .. } => {
                                    eprintln!("\n[patch] {} file(s)", changes.len());
                                }
                                ThreadItemPayload::McpToolCall { server, tool, .. } => {
                                    eprintln!("\n[mcp] {server}::{tool}");
                                }
                                ThreadItemPayload::CollabAgentToolCall { tool, receiver_thread_ids, .. } => {
                                    eprintln!("\n[agent] {tool:?} -> {:?}", receiver_thread_ids);
                                }
                                _ => {}
                            }
                        }
                        ServerNotification::ItemCompleted(item) if item.turn_id == turn_id => {
                            if let ThreadItemPayload::CommandExecution { id, aggregated_output: Some(output), .. } = &item.item.payload
                                && !streamed_commands.remove(id) && !output.is_empty()
                            {
                                eprintln!("{}", output.trim_end());
                            }
                            if let ThreadItemPayload::AgentMessage { text, .. } = &item.item.payload {
                                if !streamed_any && !text.is_empty() {
                                    println!("{text}");
                                }
                            }
                        }
                        ServerNotification::Error(err) if err.turn_id == turn_id => {
                            eprintln!("\n[error] {} (will_retry={})", err.error.message, err.will_retry);
                        }
                        ServerNotification::TurnCompleted(done) if done.turn.id == turn_id => {
                            if streamed_any {
                                println!();
                            }
                            if matches!(done.turn.status, TurnStatus::Failed | TurnStatus::Interrupted) {
                                eprintln!("[turn {:?}]", done.turn.status);
                            } else if compact {
                                println!("Compaction complete.");
                            }
                            break;
                        }
                        _ => {}
                    }
                    InProcessServerEvent::ServerRequest(req) => {
                        handle_server_request(client, *req).await?;
                    }
                    InProcessServerEvent::Lagged { skipped } => {
                        eprintln!("[warning: {skipped} notifications skipped]");
                    }
                }
            }
        }
    }

    Ok(())
}

async fn handle_server_request(
    client: &InProcessAppServerClient,
    req: ServerRequest,
) -> anyhow::Result<()> {
    match req {
        ServerRequest::CommandExecutionRequestApproval { request_id, params } => {
            println!(
                "\n[approval needed] Command: {}",
                params.command.as_deref().unwrap_or("<command>")
            );
            let decision = prompt_yes_no_session("Approve command? [y]es / [s]ession / [n]o: ");
            let resp = CommandExecutionRequestApprovalResponse {
                decision: match decision {
                    's' => CommandExecutionApprovalDecision::AcceptForSession,
                    'y' => CommandExecutionApprovalDecision::Accept,
                    _ => CommandExecutionApprovalDecision::Decline,
                },
            };
            client
                .resolve_server_request(request_id, serde_json::to_value(resp)?)
                .await?;
        }
        ServerRequest::FileChangeRequestApproval { request_id, params } => {
            println!(
                "\n[approval needed] File changes{}",
                params
                    .reason
                    .as_deref()
                    .map(|r| format!(": {r}"))
                    .unwrap_or_default()
            );
            let decision = prompt_yes_no_session("Approve file change? [y]es / [s]ession / [n]o: ");
            let resp = FileChangeRequestApprovalResponse {
                decision: match decision {
                    's' => FileChangeApprovalDecision::AcceptForSession,
                    'y' => FileChangeApprovalDecision::Accept,
                    _ => FileChangeApprovalDecision::Decline,
                },
            };
            client
                .resolve_server_request(request_id, serde_json::to_value(resp)?)
                .await?;
        }
        ServerRequest::PermissionsRequestApproval { request_id, params } => {
            println!(
                "\n[permissions approval] {}",
                params.reason.as_deref().unwrap_or("additional permissions requested")
            );
            let approved = matches!(prompt_yes_no_session("Grant permissions? [y]es / [n]o: "), 'y' | 's');
            let resp = PermissionsRequestApprovalResponse {
                permissions: if approved {
                    GrantedPermissionProfile {
                        network: params.permissions.network,
                        file_system: params.permissions.file_system,
                    }
                } else {
                    Default::default()
                },
                scope: PermissionGrantScope::Turn,
                strict_auto_review: None,
            };
            client
                .resolve_server_request(request_id, serde_json::to_value(resp)?)
                .await?;
        }
        ServerRequest::ToolRequestUserInput { request_id, params } => {
            let mut answers = HashMap::new();
            for q in params.questions {
                println!("\n[question] {}: {}", q.header, q.question);
                if let Some(opts) = &q.options {
                    for (idx, o) in opts.iter().enumerate() {
                        println!("  [{}] {} - {}", idx, o.label, o.description);
                    }
                }
                let buf = read_line("Answer: ")?.unwrap_or_default();
                let trimmed = buf.trim();
                let resolved = if let Ok(idx) = trimmed.parse::<usize>() {
                    q.options
                        .as_ref()
                        .and_then(|o| o.get(idx))
                        .map(|o| o.label.clone())
                        .unwrap_or_else(|| trimmed.to_string())
                } else {
                    trimmed.to_string()
                };
                answers.insert(
                    q.id,
                    ToolRequestUserInputAnswer {
                        answers: vec![resolved],
                    },
                );
            }
            let resp = ToolRequestUserInputResponse { answers };
            client
                .resolve_server_request(request_id, serde_json::to_value(resp)?)
                .await?;
        }
        ServerRequest::McpServerElicitationRequest { request_id, params } => {
            println!("\n[mcp elicitation] {}: {:?}", params.server_name, params.request);
            let ok = matches!(prompt_yes_no_session("Accept? [y]es / [n]o: "), 'y' | 's');
            let resp = McpServerElicitationRequestResponse {
                action: if ok {
                    McpServerElicitationAction::Accept
                } else {
                    McpServerElicitationAction::Decline
                },
                content: None,
                meta: None,
            };
            client
                .resolve_server_request(request_id, serde_json::to_value(resp)?)
                .await?;
        }
        other => {
            client
                .reject_server_request(
                    other.id().clone(),
                    codex_app_server_protocol::JSONRPCErrorError {
                        code: -32601,
                        message: "unsupported interactive server request".to_string(),
                        data: None,
                    },
                )
                .await?;
        }
    }
    Ok(())
}

fn prompt_yes_no_session(prompt: &str) -> char {
    let Ok(Some(line)) = read_line(prompt) else {
        return 'n';
    };
    approval_choice(&line)
}

fn approval_choice(line: &str) -> char {
    match line.trim().to_ascii_lowercase().as_str() {
        "y" | "yes" => 'y',
        "s" | "session" | "a" => 's',
        _ => 'n',
    }
}

/// Returns `Ok(false)` when the REPL should exit.
async fn handle_slash_command(
    input: &str,
    client: &mut InProcessAppServerClient,
    state: &mut InteractiveState,
    config: &Config,
) -> anyhow::Result<bool> {
    let mut parts = input.splitn(2, char::is_whitespace);
    let cmd = parts.next().unwrap_or("");
    let arg = parts.next().map(str::trim).unwrap_or("");

    match cmd {
        "/exit" | "/quit" => return Ok(false),
        "/help" => {
            println!(
                "Slash commands:\n\
                 /help                   Show this help\n\
                 /plan [prompt]          Toggle Plan mode (or run prompt in Plan mode)\n\
                 /default                Switch back to Default collaboration mode\n\
                 /model [name]           Show or switch model\n\
                 /provider [name]        Show active model provider\n\
                 /compact                Compact conversation history\n\
                 /diff                   Show git diff in workspace\n\
                 /review [uncommitted|base <branch>|commit <sha>|instructions]\n\
                 /status                 Show session, model, provider, tokens, sandbox\n\
                 /permissions [policy]   Show or change approval policy (untrusted|on-request|never)\n\
                 /skills                 List discovered skills\n\
                 /mcp                    List MCP server status\n\
                 /agents                 List active threads/agents\n\
                 /experimental           List beta/experimental features\n\
                 /features               List all feature flags\n\
                 /init                   Create AGENTS.md starter in cwd if absent\n\
                 /fork                   Fork current session\n\
                 /resume [id]            Switch/resume another session\n\
                 /rewind [turns]         Revert the last N turns (default 1)\n\
                 /mention <path>         Attach a file path mention to the next turn\n\
                 /exit | /quit           Exit interactive session"
            );
        }
        "/plan" => {
            if arg.is_empty() {
                state.plan_mode = !state.plan_mode;
                println!("Plan mode: {}", if state.plan_mode { "ON" } else { "OFF" });
            } else {
                let prev = state.plan_mode;
                state.plan_mode = true;
                let res = run_turn(client, state, arg).await;
                state.plan_mode = prev;
                res?;
            }
        }
        "/default" => {
            state.plan_mode = false;
            println!("Collaboration mode set to Default.");
        }
        "/model" => {
            if arg.is_empty() {
                println!("Current model: {} (provider: {})", state.model, state.provider);
                if state.provider == "anthropic" {
                    println!("Use /model <name> to select another model on this endpoint.");
                    return Ok(true);
                }
                let id = state.next_id();
                let list: ModelListResponse = client
                    .request_typed(ClientRequest::ModelList {
                        request_id: id,
                        params: ModelListParams {
                            model_provider: Some(state.provider.clone()),
                            cursor: None,
                            limit: Some(50),
                            include_hidden: Some(false),
                        },
                    })
                    .await?;
                for m in list.data.iter().take(15) {
                    println!("  - {} ({})", m.id, m.display_name);
                }
            } else {
                state.model = arg.to_string();
                println!("Model updated for next turns: {}", state.model);
            }
        }
        "/provider" => {
            if arg.is_empty() {
                println!(
                    "Current provider: {} ({})",
                    state.provider, config.model_provider.wire_api
                );
            } else {
                state.provider = arg.to_string();
                ConfigEditsBuilder::new(config.codex_home.as_path())
                    .with_edits([codex_core::config::edit::ConfigEdit::SetPath {
                        segments: vec!["model_provider".to_string()],
                        value: toml_edit::value(arg),
                    }])
                    .apply()
                    .await?;
                println!("Saved default model_provider `{arg}` (active on new/resumed sessions).");
            }
        }
        "/compact" => {
            let id = state.next_id();
            let _: ThreadCompactStartResponse = client
                .request_typed(ClientRequest::ThreadCompactStart {
                    request_id: id,
                    params: ThreadCompactStartParams {
                        thread_id: state.thread_id.clone(),
                    },
                })
                .await?;
            println!("Compacting conversation...");
            follow_turn(client, state, String::new()).await?;
        }
        "/diff" => {
            let out = std::process::Command::new("git")
                .args(["--no-optional-locks", "-c", "core.quotePath=false", "status", "--short"])
                .current_dir(&state.cwd)
                .output();
            match out {
                Ok(res) if !res.status.success() => {
                    println!("Git status unavailable: {}", String::from_utf8_lossy(&res.stderr).trim());
                }
                Ok(res) if res.stdout.is_empty() => println!("No local changes."),
                Ok(res) => {
                    print!("{}", String::from_utf8_lossy(&res.stdout));
                    let diff = std::process::Command::new("git")
                        .args(["-c", "core.quotePath=false", "diff", "--no-ext-diff"])
                        .current_dir(&state.cwd)
                        .output()?;
                    if diff.status.success() {
                        print!("{}", String::from_utf8_lossy(&diff.stdout));
                    } else {
                        println!("Git diff unavailable: {}", String::from_utf8_lossy(&diff.stderr).trim());
                    }
                }
                Err(err) => println!("Unable to run git diff: {err}"),
            }
        }
        "/review" => {
            let target = if arg.is_empty() || arg == "uncommitted" {
                ReviewTarget::UncommittedChanges
            } else if let Some(branch) = arg.strip_prefix("base ") {
                ReviewTarget::BaseBranch {
                    branch: branch.trim().to_string(),
                }
            } else if let Some(sha) = arg.strip_prefix("commit ") {
                ReviewTarget::Commit {
                    sha: sha.trim().to_string(),
                    title: None,
                }
            } else {
                ReviewTarget::Custom {
                    instructions: arg.to_string(),
                }
            };
            let id = state.next_id();
            let _ = client
                .request(ClientRequest::ReviewStart {
                    request_id: id,
                    params: ReviewStartParams {
                        thread_id: state.thread_id.clone(),
                        target,
                        delivery: Some(ReviewDelivery::Inline),
                    },
                })
                .await?;
            println!("Review started on session {}.", state.thread_id);
        }
        "/status" => {
            println!(
                "Session:   {}\nCWD:       {}\nProvider:  {} ({})\nModel:     {}\nMode:      {}\nApproval:  {:?}\nSandbox:   {:?}\nTokens:    {}",
                state.thread_id,
                state.cwd,
                state.provider,
                config.model_provider.wire_api,
                state.model,
                if state.plan_mode { "plan" } else { "default" },
                state.approval_policy,
                state.sandbox_mode,
                state.last_token_summary.as_deref().unwrap_or("n/a")
            );
        }
        "/permissions" => {
            if arg.is_empty() {
                println!(
                    "Approval policy: {:?} | Sandbox: {:?}\nUsage: /permissions <untrusted|on-request|never>",
                    state.approval_policy, state.sandbox_mode
                );
            } else {
                state.approval_policy = match arg {
                    "untrusted" => AskForApproval::UnlessTrusted,
                    "on-request" => AskForApproval::OnRequest,
                    "never" => AskForApproval::Never,
                    other => {
                        println!("Unknown policy `{other}` (expected untrusted, on-request, never).");
                        return Ok(true);
                    }
                };
                println!("Updated approval policy: {:?}", state.approval_policy);
            }
        }
        "/skills" => {
            let id = state.next_id();
            let resp: SkillsListResponse = client
                .request_typed(ClientRequest::SkillsList {
                    request_id: id,
                    params: SkillsListParams {
                        cwds: vec![PathBuf::from(&state.cwd)],
                        force_reload: false,
                    },
                })
                .await?;
            for entry in resp.data {
                println!("Skills under {} ({}):", entry.cwd.display(), entry.skills.len());
                for s in entry.skills {
                    println!("  - {:<24} {}", s.name, s.description);
                }
            }
        }
        "/mcp" => {
            let id = state.next_id();
            let resp: ListMcpServerStatusResponse = client
                .request_typed(ClientRequest::McpServerStatusList {
                    request_id: id,
                    params: ListMcpServerStatusParams {
                        cursor: None,
                        limit: None,
                        detail: None,
                        thread_id: Some(state.thread_id.clone()),
                        server_name: None,
                        connector_id: None,
                        environment_id: None,
                    },
                })
                .await?;
            if resp.data.is_empty() {
                println!("No MCP servers configured.");
            } else {
                for s in resp.data {
                    println!(
                        "  - {:<24} status={:?}",
                        s.name,
                        s.runtime_status
                    );
                }
            }
        }
        "/agents" => {
            let id = state.next_id();
            print_agents_overview(client, id).await?;
        }
        "/experimental" | "/features" => {
            let id = state.next_id();
            let resp: ExperimentalFeatureListResponse = client
                .request_typed(ClientRequest::ExperimentalFeatureList {
                    request_id: id,
                    params: ExperimentalFeatureListParams {
                        cursor: None,
                        limit: Some(200),
                        thread_id: Some(state.thread_id.clone()),
                    },
                })
                .await?;
            for f in resp.data {
                if cmd == "/experimental"
                    && !matches!(
                        f.stage,
                        codex_app_server_protocol::ExperimentalFeatureStage::Beta
                            | codex_app_server_protocol::ExperimentalFeatureStage::UnderDevelopment
                    )
                {
                    continue;
                }
                println!(
                    "  {:<36} {:?} enabled={} default={}",
                    f.name, f.stage, f.enabled, f.default_enabled
                );
            }
        }
        "/init" => {
            let target = Path::new(&state.cwd).join("AGENTS.md");
            if target.exists() {
                println!("AGENTS.md already exists at {}", target.display());
            } else {
                std::fs::write(
                    &target,
                    "# Project Instructions\n\nDescribe repository build, test, and coding conventions here.\n",
                )?;
                println!("Created {}", target.display());
            }
        }
        "/fork" => {
            let id = state.next_id();
            let forked = fork_thread(
                client,
                id,
                state.thread_id.clone(),
                &state.cwd,
                state.approval_policy,
                state.sandbox_mode,
            )
            .await?;
            state.thread_id = forked.thread.id;
            state.turn_ids.clear();
            println!("Forked into new session {}", state.thread_id);
        }
        "/resume" => {
            let id = state.next_id();
            let target = resolve_or_pick_session(
                client,
                id,
                config,
                (!arg.is_empty()).then_some(arg),
                false,
                true,
                true,
                "Select a session to switch to",
            )
            .await?;
            if let Some(tid) = target {
                let r_id = state.next_id();
                let resumed = resume_thread(
                    client,
                    r_id,
                    tid,
                    &state.cwd,
                    state.approval_policy,
                    state.sandbox_mode,
                )
                .await?;
                state.thread_id = resumed.thread.id;
                state.model = resumed.model;
                state.provider = resumed.model_provider;
                state.turn_ids.clear();
                println!("Resumed session {}", state.thread_id);
            }
        }
        "/rewind" => {
            let count: usize = if arg.is_empty() { 1 } else { arg.parse().unwrap_or(1) };
            if state.turn_ids.len() < count || count == 0 {
                println!("Not enough turns in current session to rewind {count}.");
            } else {
                let idx = state.turn_ids.len() - count;
                let before_turn_id = state.turn_ids[idx].clone();
                let id = state.next_id();
                let _ = client
                    .request(ClientRequest::ThreadRevert {
                        request_id: id,
                        params: ThreadRevertParams {
                            thread_id: state.thread_id.clone(),
                            before_turn_id,
                        },
                    })
                    .await?;
                state.turn_ids.truncate(idx);
                println!("Rewound {count} turn(s) in session {}.", state.thread_id);
            }
        }
        "/mention" => {
            if arg.is_empty() {
                println!("Usage: /mention <path>");
            } else {
                let path = Path::new(&state.cwd).join(arg);
                state
                    .pending_mentions
                    .push((arg.to_string(), path.display().to_string()));
                println!("Attached mention `{}` for next turn.", path.display());
            }
        }
        unknown => {
            println!("Unknown slash command `{unknown}`. Type /help for available commands.");
        }
    }
    Ok(true)
}

#[cfg(test)]
mod tests {
    use super::*;
    use clap::Parser;
    use tempfile::TempDir;

    #[test]
    fn approvals_require_an_explicit_answer() {
        for answer in ["", "no", "not now", "y\ns", "yesterday", "session testing", "some command"] {
            assert_eq!(approval_choice(answer), 'n');
        }
        assert_eq!(approval_choice(" Y\r\n"), 'y');
        assert_eq!(approval_choice("yes"), 'y');
        assert_eq!(approval_choice("S"), 's');
        assert_eq!(approval_choice("session"), 's');
    }

    #[test]
    fn parses_resume_fork_and_agents() {
        let r = ResumeCommand::try_parse_from(["resume", "--last", "--all", "--include-non-interactive"])
            .expect("resume");
        assert!(r.last);
        assert!(r.all);
        assert!(r.include_non_interactive);

        let f = ForkCommand::try_parse_from(["fork", "--last", "explain"])
            .expect("fork");
        assert!(f.last);
        let (sid, prompt) = split_session_and_prompt(f.session_id, f.prompt, f.last);
        assert_eq!(sid, None);
        assert_eq!(prompt.as_deref(), Some("explain"));

        let a = AgentsCommand::try_parse_from(["agents", "--strict-config"]).expect("agents");
        assert!(a.strict_config);
    }

    #[test]
    fn extract_mentions_finds_existing_files() -> anyhow::Result<()> {
        let dir = TempDir::new()?;
        std::fs::write(dir.path().join("Cargo.toml"), "[package]")?;
        let mentions = extract_mentions("Check @Cargo.toml and @missing.rs", dir.path());
        assert_eq!(mentions.len(), 1);
        assert_eq!(mentions[0].0, "Cargo.toml");
        Ok(())
    }
}
