use clap::Parser;
use codex_arg0::Arg0DispatchPaths;
use codex_core::config::ConfigBuilder;
use codex_core::config::LoaderOverrides;
use codex_core::config::find_codex_home;
use codex_utils_cli::CliConfigOverrides;

#[derive(Debug, Parser)]
pub struct DoctorCommand {
    /// Emit diagnostic summary as JSON.
    #[arg(long = "json", default_value_t = false)]
    pub json: bool,
}

pub async fn run_doctor(
    cmd: DoctorCommand,
    root_config_overrides: CliConfigOverrides,
    _arg0_paths: &Arg0DispatchPaths,
) -> anyhow::Result<()> {
    let codex_home = find_codex_home()?;
    let cli_overrides = root_config_overrides
        .parse_overrides()
        .map_err(anyhow::Error::msg)?;
    let config = ConfigBuilder::default()
        .codex_home(codex_home.clone().to_path_buf())
        .cli_overrides(cli_overrides)
        .loader_overrides(LoaderOverrides::default())
        .build()
        .await?;

    let rg_available = which::which("rg").is_ok();
    let anthropic_key_set = std::env::var("ANTHROPIC_API_KEY")
        .map(|v| !v.trim().is_empty())
        .unwrap_or(false);
    let openai_key_set = std::env::var("OPENAI_API_KEY")
        .map(|v| !v.trim().is_empty())
        .unwrap_or(false);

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
    });

    if cmd.json {
        println!("{}", serde_json::to_string_pretty(&report)?);
    } else {
        println!("slim-cdx doctor");
        println!("  version:          {}", crate::SLIM_CDX_VERSION);
        println!("  codex_home:       {}", codex_home.display());
        println!("  provider:         {} ({})", config.model_provider_id, config.model_provider.wire_api);
        println!("  model:            {}", config.model.as_deref().unwrap_or("<default>"));
        println!("  context_window:   {:?}", config.model_context_window);
        println!("  max_tokens:       {}", config.max_output_tokens);
        println!("  rg_on_path:       {rg_available}");
        println!("  ANTHROPIC_API_KEY:{}", if anthropic_key_set { " set" } else { " unset" });
        println!("  OPENAI_API_KEY:   {}", if openai_key_set { " set" } else { " unset" });
        println!("  telemetry:        disabled (zero OTLP/Statsig/analytics)");
    }
    Ok(())
}
