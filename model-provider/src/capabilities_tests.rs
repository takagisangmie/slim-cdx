use super::*;
use crate::create_model_provider;
use codex_model_provider_info::ModelProviderCapabilities;
use pretty_assertions::assert_eq;

#[test]
fn capability_overrides_preserve_unspecified_provider_defaults() {
    for info in [
        ModelProviderInfo::default(),
        ModelProviderInfo::create_openai_provider(/*base_url*/ None),
        ModelProviderInfo {
            name: "Azure".to_string(),
            ..Default::default()
        },
    ] {
        let defaults = create_model_provider(info.clone(), /*auth_manager*/ None).capabilities();
        let provider = create_model_provider(
            ModelProviderInfo {
                capabilities: Some(ModelProviderCapabilities {
                    external_web_access: Some(false),
                    ..Default::default()
                }),
                ..info
            },
            /*auth_manager*/ None,
        );
        assert_eq!(
            provider.capabilities(),
            ProviderCapabilities {
                external_web_access: false,
                ..defaults
            },
        );
    }
}

#[test]
fn non_responses_providers_disable_responses_only_capabilities_by_default() {
    use codex_model_provider_info::WireApi;

    for wire_api in [WireApi::Chat, WireApi::Anthropic] {
        let info = ModelProviderInfo {
            name: "OpenAI".to_string(),
            wire_api,
            ..ModelProviderInfo::create_openai_provider(/*base_url*/ None)
        };
        let caps = create_model_provider(info, /*auth_manager*/ None).capabilities();
        assert_eq!(
            caps,
            ProviderCapabilities {
                reasoning_summaries: false,
                image_generation: false,
                web_search: false,
                external_web_access: true,
                remote_compaction: RemoteCompactionSupport::Unsupported,
            }
        );
    }
}
