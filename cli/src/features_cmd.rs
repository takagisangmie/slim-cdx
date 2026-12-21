use clap::Parser;
use clap::Subcommand;
use codex_core::config::ConfigBuilder;
use codex_core::config::LoaderOverrides;
use codex_core::config::edit::ConfigEditsBuilder;
use codex_core::config::find_codex_home;
use codex_features::FEATURES;
use codex_features::Stage;
use codex_utils_cli::CliConfigOverrides;

#[derive(Debug, Parser)]
pub struct FeaturesCli {
    #[command(subcommand)]
    pub sub: FeaturesSubcommand,
}

#[derive(Debug, Subcommand)]
pub enum FeaturesSubcommand {
    /// List known features with their stage, default, and effective state.
    List {
        /// Output feature flags as JSON.
        #[arg(long)]
        json: bool,
    },
    /// Enable a feature in config.toml.
    Enable(FeatureToggleArgs),
    /// Disable a feature in config.toml.
    Disable(FeatureToggleArgs),
}

#[derive(Debug, Parser)]
pub struct FeatureToggleArgs {
    /// Feature key name (see `features list`).
    pub feature: String,
}

pub async fn run_features(
    cli: FeaturesCli,
    config_overrides: CliConfigOverrides,
    loader_overrides: LoaderOverrides,
) -> anyhow::Result<()> {
    let codex_home = find_codex_home()?;
    match cli.sub {
        FeaturesSubcommand::List { json } => {
            let cli_kv_overrides = config_overrides
                .parse_overrides()
                .map_err(anyhow::Error::msg)?;
            let config = ConfigBuilder::default()
                .codex_home(codex_home.to_path_buf())
                .cli_overrides(cli_kv_overrides)
                .loader_overrides(loader_overrides)
                .build()
                .await?;

            if json {
                let items: Vec<serde_json::Value> = FEATURES
                    .iter()
                    .map(|spec| {
                        serde_json::json!({
                            "key": spec.key,
                            "stage": stage_label(spec.stage),
                            "default_enabled": spec.default_enabled,
                            "enabled": config.features.enabled(spec.id),
                        })
                    })
                    .collect();
                println!("{}", serde_json::to_string_pretty(&items)?);
                return Ok(());
            }

            println!("Feature flags (slim-cdx {}):", crate::SLIM_CDX_VERSION);
            for spec in FEATURES {
                let effective = config.features.enabled(spec.id);
                println!(
                    "  {:<38} {:<18} effective={:<5} default={}",
                    spec.key,
                    stage_label(spec.stage),
                    effective,
                    spec.default_enabled,
                );
            }
            Ok(())
        }
        FeaturesSubcommand::Enable(args) => toggle_feature(&codex_home, &args.feature, true).await,
        FeaturesSubcommand::Disable(args) => {
            toggle_feature(&codex_home, &args.feature, false).await
        }
    }
}

fn validate_feature_key(key: &str) -> anyhow::Result<&'static str> {
    FEATURES
        .iter()
        .find(|spec| spec.key == key)
        .map(|spec| spec.key)
        .ok_or_else(|| {
            anyhow::anyhow!(
                "unknown feature `{key}`; run `slim-cdx features list` to see available keys"
            )
        })
}

async fn toggle_feature(
    codex_home: &std::path::Path,
    feature: &str,
    enabled: bool,
) -> anyhow::Result<()> {
    let key = validate_feature_key(feature)?;
    let changed = ConfigEditsBuilder::new(codex_home)
        .set_feature_enabled(key, enabled)
        .apply_and_report_change()
        .await?;
    let action = if enabled { "Enabled" } else { "Disabled" };
    if changed {
        println!(
            "{action} feature `{key}` in {}",
            codex_home.join("config.toml").display()
        );
    } else {
        println!("Feature `{key}` already matches requested state ({enabled}).");
    }
    Ok(())
}

fn stage_label(stage: Stage) -> &'static str {
    match stage {
        Stage::Experimental { .. } => "experimental",
        Stage::Stable => "stable",
        Stage::Deprecated => "deprecated",
        Stage::Removed => "removed",
        Stage::UnderDevelopment => "under_development",
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use clap::Parser;
    use tempfile::TempDir;

    #[test]
    fn parses_features_enable_and_disable() {
        let enable = FeaturesCli::try_parse_from(["features", "enable", "multi_agent_v2"])
            .expect("parse enable");
        assert!(matches!(enable.sub, FeaturesSubcommand::Enable(a) if a.feature == "multi_agent_v2"));

        let disable = FeaturesCli::try_parse_from(["features", "disable", "multi_agent_v2"])
            .expect("parse disable");
        assert!(matches!(disable.sub, FeaturesSubcommand::Disable(a) if a.feature == "multi_agent_v2"));
    }

    #[tokio::test]
    async fn toggle_feature_persists_to_config_toml() -> anyhow::Result<()> {
        let dir = TempDir::new()?;
        toggle_feature(dir.path(), "multi_agent_v2", true).await?;
        let text = std::fs::read_to_string(dir.path().join("config.toml"))?;
        assert!(text.contains("multi_agent_v2"));
        assert!(toggle_feature(dir.path(), "nonexistent_flag_xyz", true).await.is_err());
        Ok(())
    }
}
