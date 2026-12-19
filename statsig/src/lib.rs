//! Zero-telemetry no-op stub replacing Statsig remote evaluations.

use std::sync::Arc;

pub use codex_backend_client::StatsigBootstrapContext;
use codex_http_client::HttpClientFactory;
use codex_model_provider::ProviderAuthContext;
use serde_json::Map;
use serde_json::Value;

#[derive(Clone, Copy)]
pub struct Gate(&'static str);

impl Gate {
    pub const fn new(name: &'static str) -> Self {
        Self(name)
    }

    pub fn name(self) -> &'static str {
        self.0
    }

    pub fn is_enabled(self) -> bool {
        false
    }
}

#[derive(Clone, Copy)]
pub struct DynamicConfig(&'static str);

impl DynamicConfig {
    pub const fn new(name: &'static str) -> Self {
        Self(name)
    }

    pub fn name(self) -> &'static str {
        self.0
    }

    pub fn value(self) -> Map<String, Value> {
        Map::new()
    }
}

pub enum StatsigIdentity {
    Account(ProviderAuthContext),
    Installation(HttpClientFactory),
}

pub struct StatsigRuntime;

impl StatsigRuntime {
    pub fn current() -> Option<Arc<Self>> {
        None
    }

    pub fn start_process(
        _identity: StatsigIdentity,
        _chatgpt_base_url: String,
        _sdk_key: String,
        _context: StatsigBootstrapContext,
        _exposure_logging_enabled: bool,
    ) -> Arc<Self> {
        Arc::new(Self)
    }

    pub async fn finish(_runtime: Option<Arc<Self>>) {}
}
