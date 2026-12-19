use codex_config::CONFIG_TOML_FILE;
use codex_core::config::ConfigBuilder;
use codex_core::config::LoaderOverrides;
use codex_model_provider_info::WireApi;
use pretty_assertions::assert_eq;
use tempfile::tempdir;
use toml::Value as TomlValue;

#[tokio::test]
async fn slim_cdx_defaults_and_provider_overrides() -> anyhow::Result<()> {
    let tmp = tempdir()?;
    let config = ConfigBuilder::default()
        .codex_home(tmp.path().to_path_buf())
        .fallback_cwd(Some(tmp.path().to_path_buf()))
        .loader_overrides(LoaderOverrides::without_managed_config_for_tests())
        .build()
        .await?;
    assert_eq!(config.model_context_window, Some(500_000));
    assert_eq!(config.max_output_tokens, 131_072);
    assert_eq!(config.max_turns, None);
    assert_eq!(config.model_provider.wire_api, WireApi::Chat);
    assert!(!config.model_provider.requires_openai_auth);

    std::fs::write(
        tmp.path().join(CONFIG_TOML_FILE),
        r#"
model_provider = "anthropic"
model = "claude-opus-4-20250514"
max_tokens = 65536
context_window = 300000
max_turns = 120
"#,
    )?;
    let custom = ConfigBuilder::default()
        .codex_home(tmp.path().to_path_buf())
        .fallback_cwd(Some(tmp.path().to_path_buf()))
        .loader_overrides(LoaderOverrides::without_managed_config_for_tests())
        .build()
        .await?;
    assert_eq!(custom.model_provider_id, "anthropic");
    assert_eq!(custom.model_provider.wire_api, WireApi::Anthropic);
    assert_eq!(custom.model.as_deref(), Some("claude-opus-4-20250514"));
    assert_eq!(custom.max_output_tokens, 65_536);
    assert_eq!(custom.model_context_window, Some(300_000));
    assert_eq!(custom.max_turns, Some(120));

    let cli_overridden = ConfigBuilder::default()
        .codex_home(tmp.path().to_path_buf())
        .fallback_cwd(Some(tmp.path().to_path_buf()))
        .loader_overrides(LoaderOverrides::without_managed_config_for_tests())
        .cli_overrides(vec![
            (
                "model_provider".to_string(),
                TomlValue::String("responses".to_string()),
            ),
            ("max_tokens".to_string(), TomlValue::Integer(16_384)),
            (
                "model_context_window".to_string(),
                TomlValue::Integer(250_000),
            ),
        ])
        .build()
        .await?;
    assert_eq!(cli_overridden.model_provider_id, "responses");
    assert_eq!(cli_overridden.model_provider.wire_api, WireApi::Responses);
    assert_eq!(cli_overridden.max_output_tokens, 16_384);
    assert_eq!(cli_overridden.model_context_window, Some(250_000));
    Ok(())
}
