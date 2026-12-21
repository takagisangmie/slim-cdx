use clap::Parser;
use codex_arg0::Arg0DispatchPaths;
use codex_core::config::Config;
use codex_core::config::ConfigBuilder;
use codex_core::config::LoaderOverrides;
use codex_core::config::find_codex_home;
use codex_core::init_state_db;
use codex_utils_cli::CliConfigOverrides;
use owo_colors::OwoColorize;
use std::io::IsTerminal;
use std::time::Duration;

#[derive(Debug, Parser)]
pub struct DoctorCommand {
    /// Emit diagnostic summary as JSON.
    #[arg(long = "json", default_value_t = false)]
    pub json: bool,

    /// Fail when config files contain strict validation errors.
    #[arg(long = "strict-config", default_value_t = false)]
    pub strict_config: bool,

    /// Run config, network environment, and provider HTTP endpoint reachability checks.
    #[arg(long = "network-only", default_value_t = false)]
    pub network_only: bool,

    /// Only show grouped check rows and the final count summary.
    #[arg(long = "summary", default_value_t = false)]
    pub summary: bool,

    /// Expand long lists in detailed human output.
    #[arg(long = "all", default_value_t = false)]
    pub all: bool,

    /// Disable ANSI color in human output.
    #[arg(long = "no-color", default_value_t = false)]
    pub no_color: bool,

    /// Use ASCII status labels and separators in human output.
    #[arg(long = "ascii", default_value_t = false)]
    pub ascii: bool,
}

#[derive(Clone, Copy, PartialEq, Eq, serde::Serialize)]
#[serde(rename_all = "lowercase")]
enum CheckStatus {
    Pass,
    Warn,
    Fail,
}

#[derive(serde::Serialize)]
struct DoctorCheck {
    group: &'static str,
    name: &'static str,
    status: CheckStatus,
    detail: String,
}

pub async fn run_doctor(
    cmd: DoctorCommand,
    root_config_overrides: CliConfigOverrides,
    loader_overrides: LoaderOverrides,
    arg0_paths: &Arg0DispatchPaths,
) -> anyhow::Result<()> {
    let codex_home = find_codex_home()?;
    let cli_overrides = root_config_overrides
        .parse_overrides()
        .map_err(anyhow::Error::msg)?;
    let config = ConfigBuilder::default()
        .codex_home(codex_home.clone().to_path_buf())
        .cli_overrides(cli_overrides)
        .loader_overrides(loader_overrides)
        .strict_config(cmd.strict_config)
        .build()
        .await?;

    let mut checks = Vec::new();
    collect_config_checks(&config, &mut checks);
    collect_network_checks(&config, &mut checks).await;

    let rg_available = which::which("rg").is_ok();
    let anthropic_key_set = env_non_empty("ANTHROPIC_API_KEY");
    let openai_key_set = env_non_empty("OPENAI_API_KEY");

    if !cmd.network_only {
        collect_local_runtime_checks(&config, arg0_paths, rg_available, &mut checks).await;
    }

    let pass_count = checks.iter().filter(|c| c.status == CheckStatus::Pass).count();
    let warn_count = checks.iter().filter(|c| c.status == CheckStatus::Warn).count();
    let fail_count = checks.iter().filter(|c| c.status == CheckStatus::Fail).count();

    let report = serde_json::json!({
        "version": crate::SLIM_CDX_VERSION,
        "codex_home": codex_home,
        "provider_id": config.model_provider_id,
        "wire_api": config.model_provider.wire_api.to_string(),
        "model": config.model,
        "context_window": config.model_context_window,
        "max_tokens": config.max_output_tokens,
        "rg_on_path": rg_available,
        "anthropic_api_key_set": anthropic_key_set,
        "openai_api_key_set": openai_key_set,
        "telemetry": "disabled",
        "network_only": cmd.network_only,
        "summary": {
            "pass": pass_count,
            "warn": warn_count,
            "fail": fail_count,
        },
        "checks": checks,
    });

    if cmd.json {
        println!("{}", serde_json::to_string_pretty(&report)?);
        return Ok(());
    }

    let use_color = !cmd.no_color && std::io::stdout().is_terminal();
    println!("slim-cdx doctor ({})", crate::SLIM_CDX_VERSION);
    println!("  codex_home:     {}", codex_home.display());
    println!(
        "  provider:       {} ({})",
        config.model_provider_id, config.model_provider.wire_api
    );
    println!(
        "  model:          {}",
        config.model.as_deref().unwrap_or("<default>")
    );
    println!("  context_window: {:?}", config.model_context_window);
    println!("  max_tokens:     {}", config.max_output_tokens);
    println!("  telemetry:      disabled (zero OTLP/Statsig/analytics)");
    println!();

    for check in &checks {
        let badge = format_badge(check.status, use_color, cmd.ascii);
        if cmd.summary {
            println!("  {badge} [{}] {}", check.group, check.name);
        } else {
            let detail = if cmd.all || check.detail.len() <= 140 {
                check.detail.as_str()
            } else {
                &check.detail[..140]
            };
            println!("  {badge} [{}] {}: {}", check.group, check.name, detail);
        }
    }
    println!();
    println!("Summary: {pass_count} passed, {warn_count} warnings, {fail_count} failed");
    Ok(())
}

fn env_non_empty(key: &str) -> bool {
    std::env::var(key)
        .map(|v| !v.trim().is_empty())
        .unwrap_or(false)
}

fn collect_config_checks(config: &Config, checks: &mut Vec<DoctorCheck>) {
    let warning_count = config.startup_warnings.len();
    checks.push(DoctorCheck {
        group: "config",
        name: "startup_warnings",
        status: if warning_count == 0 {
            CheckStatus::Pass
        } else {
            CheckStatus::Warn
        },
        detail: if warning_count == 0 {
            "no config warnings".to_string()
        } else {
            config.startup_warnings.join("; ")
        },
    });

    let env_key_name = config.model_provider.env_key.as_deref();
    let has_provider_key = config.model_provider.experimental_bearer_token.is_some()
        || env_key_name.is_some_and(env_non_empty)
        || env_non_empty("OPENAI_API_KEY")
        || env_non_empty("ANTHROPIC_API_KEY");
    checks.push(DoctorCheck {
        group: "auth",
        name: "provider_credentials",
        status: if has_provider_key {
            CheckStatus::Pass
        } else {
            CheckStatus::Warn
        },
        detail: format!(
            "provider={} env_key={} anthropic_set={} openai_set={}",
            config.model_provider_id,
            env_key_name.unwrap_or("<none>"),
            env_non_empty("ANTHROPIC_API_KEY"),
            env_non_empty("OPENAI_API_KEY")
        ),
    });
}

async fn collect_network_checks(config: &Config, checks: &mut Vec<DoctorCheck>) {
    let proxy_vars = ["HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY"]
        .into_iter()
        .filter(|k| env_non_empty(k))
        .collect::<Vec<_>>();
    checks.push(DoctorCheck {
        group: "network",
        name: "proxy_environment",
        status: CheckStatus::Pass,
        detail: if proxy_vars.is_empty() {
            "direct (no HTTP/HTTPS/ALL proxy env vars)".to_string()
        } else {
            format!("active proxy env vars: {}", proxy_vars.join(", "))
        },
    });

    if let Some(base_url) = config.model_provider.base_url.as_deref() {
        let probe = match url::Url::parse(base_url) {
            Ok(parsed) => match config
                .http_client_factory()
                .build_client(base_url, codex_http_client::ClientRouteClass::Api)
            {
                Ok(client) => match client
                    .head(parsed)
                    .timeout(Duration::from_secs(3))
                    .send()
                    .await
                {
                    Ok(resp) => DoctorCheck {
                        group: "network",
                        name: "provider_endpoint",
                        status: CheckStatus::Pass,
                        detail: format!("{base_url} reachable (HTTP {})", resp.status()),
                    },
                    Err(err) => DoctorCheck {
                        group: "network",
                        name: "provider_endpoint",
                        status: CheckStatus::Warn,
                        detail: format!("{base_url} probe did not complete: {err}"),
                    },
                },
                Err(err) => DoctorCheck {
                    group: "network",
                    name: "provider_endpoint",
                    status: CheckStatus::Warn,
                    detail: format!("{base_url} client build failed: {err}"),
                },
            },
            Err(err) => DoctorCheck {
                group: "network",
                name: "provider_endpoint",
                status: CheckStatus::Fail,
                detail: format!("invalid base_url `{base_url}`: {err}"),
            },
        };
        checks.push(probe);
    }
}

async fn collect_local_runtime_checks(
    config: &Config,
    arg0_paths: &Arg0DispatchPaths,
    rg_available: bool,
    checks: &mut Vec<DoctorCheck>,
) {
    let state_db = init_state_db(config).await;
    checks.push(DoctorCheck {
        group: "storage",
        name: "sqlite_state_db",
        status: if state_db.is_some() {
            CheckStatus::Pass
        } else {
            CheckStatus::Warn
        },
        detail: format!("sqlite_home={}", config.sqlite_config().home().display()),
    });

    checks.push(DoctorCheck {
        group: "tools",
        name: "ripgrep_on_path",
        status: if rg_available {
            CheckStatus::Pass
        } else {
            CheckStatus::Warn
        },
        detail: if rg_available {
            "rg found on PATH".to_string()
        } else {
            "rg not found on PATH (fallback search still works)".to_string()
        },
    });

    let mcp_count = config.mcp_servers.get().len();
    checks.push(DoctorCheck {
        group: "mcp",
        name: "configured_servers",
        status: CheckStatus::Pass,
        detail: format!("{mcp_count} MCP server(s) configured"),
    });

    let git_ok = which::which("git").is_ok();
    checks.push(DoctorCheck {
        group: "runtime",
        name: "git_and_exec_paths",
        status: if git_ok {
            CheckStatus::Pass
        } else {
            CheckStatus::Warn
        },
        detail: format!(
            "git_on_path={git_ok}, self_exe={}",
            arg0_paths
                .codex_self_exe
                .as_ref()
                .map(|p| p.display().to_string())
                .unwrap_or_else(|| "<current_exe>".to_string())
        ),
    });

    checks.push(DoctorCheck {
        group: "privacy",
        name: "telemetry_isolation",
        status: CheckStatus::Pass,
        detail: "OTLP/Statsig/analytics disabled".to_string(),
    });
}

fn format_badge(status: CheckStatus, use_color: bool, ascii: bool) -> String {
    let label = match (status, ascii) {
        (CheckStatus::Pass, true) => "[OK  ]",
        (CheckStatus::Warn, true) => "[WARN]",
        (CheckStatus::Fail, true) => "[FAIL]",
        (CheckStatus::Pass, false) => "✓ PASS",
        (CheckStatus::Warn, false) => "! WARN",
        (CheckStatus::Fail, false) => "✗ FAIL",
    };
    if !use_color {
        return label.to_string();
    }
    match status {
        CheckStatus::Pass => label.green().to_string(),
        CheckStatus::Warn => label.yellow().to_string(),
        CheckStatus::Fail => label.red().to_string(),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use clap::Parser;

    #[test]
    fn parses_upstream_doctor_flags() {
        let cmd = DoctorCommand::try_parse_from([
            "doctor",
            "--json",
            "--network-only",
            "--summary",
            "--all",
            "--no-color",
            "--ascii",
            "--strict-config",
        ])
        .expect("parse doctor flags");
        assert!(cmd.json);
        assert!(cmd.network_only);
        assert!(cmd.summary);
        assert!(cmd.all);
        assert!(cmd.no_color);
        assert!(cmd.ascii);
        assert!(cmd.strict_config);
    }
}
