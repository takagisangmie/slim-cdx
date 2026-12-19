use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;

use codex_model_provider_info::GatewayOAuthDelivery;

pub trait GatewayTokenProvider: std::fmt::Debug + Send + Sync {
    fn access_token<'a>(
        &'a self,
        rejected: Option<&'a str>,
    ) -> Pin<Box<dyn Future<Output = std::io::Result<String>> + Send + 'a>>;
}

#[derive(Clone, Debug)]
pub struct GatewayAuth {
    pub endpoint: String,
    pub delivery: GatewayOAuthDelivery,
    pub session: Arc<dyn GatewayTokenProvider>,
}
