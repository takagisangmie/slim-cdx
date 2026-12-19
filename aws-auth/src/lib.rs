use std::sync::Arc;

use bytes::Bytes;
use http::HeaderMap;
use http::Method;
use thiserror::Error;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AwsProfile {
    pub name: String,
    pub region: Option<String>,
}

pub async fn discover_aws_profiles() -> Result<Vec<AwsProfile>, AwsAuthError> {
    Ok(Vec::new())
}

pub async fn validate_aws_profile(
    _profile: &str,
    _region: &str,
    _factory: codex_http_client::HttpClientFactory,
) -> Result<(), AwsAuthError> {
    Err(AwsAuthError::Unsupported)
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AwsAuthConfig {
    pub profile: Option<String>,
    pub region: Option<String>,
    pub service: String,
}

#[derive(Clone, PartialEq, Eq)]
pub struct AwsAccessKeys {
    pub access_key_id: String,
    pub secret_access_key: String,
    pub session_token: Option<String>,
}

impl std::fmt::Debug for AwsAccessKeys {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("AwsAccessKeys")
            .field("access_key_id", &"<redacted>")
            .field("secret_access_key", &"<redacted>")
            .field(
                "session_token",
                &self.session_token.as_ref().map(|_| "<redacted>"),
            )
            .finish()
    }
}

pub trait AwsCredentialsProvider: std::fmt::Debug + Send + Sync {
    fn credentials(
        &self,
    ) -> impl std::future::Future<Output = std::io::Result<AwsAccessKeys>> + Send;
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AwsRequestToSign {
    pub method: Method,
    pub url: String,
    pub headers: HeaderMap,
    pub body: Bytes,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AwsSignedRequest {
    pub url: String,
    pub headers: HeaderMap,
}

#[derive(Debug, Error)]
pub enum AwsAuthError {
    #[error(transparent)]
    Policy(#[from] codex_http_client::NetworkPolicyDenied),
    #[error("AWS SigV4 auth is not enabled in slim-cdx")]
    Unsupported,
}

impl AwsAuthError {
    pub fn credentials_provider_error(&self) -> Option<&std::io::Error> {
        None
    }

    pub fn is_retryable(&self) -> bool {
        false
    }
}

#[derive(Clone, Debug)]
pub struct AwsAuthContext;

impl AwsAuthContext {
    pub async fn load(
        _config: AwsAuthConfig,
        _factory: codex_http_client::HttpClientFactory,
    ) -> Result<Self, AwsAuthError> {
        Err(AwsAuthError::Unsupported)
    }

    pub async fn load_with_access_keys(
        _config: AwsAuthConfig,
        _access_keys: AwsAccessKeys,
        _factory: codex_http_client::HttpClientFactory,
    ) -> Result<Self, AwsAuthError> {
        Err(AwsAuthError::Unsupported)
    }

    pub async fn load_with_credentials_provider(
        _config: AwsAuthConfig,
        _provider: Arc<impl AwsCredentialsProvider + 'static>,
        _factory: codex_http_client::HttpClientFactory,
    ) -> Result<Self, AwsAuthError> {
        Err(AwsAuthError::Unsupported)
    }

    pub async fn load_profile(
        _config: AwsAuthConfig,
        _factory: codex_http_client::HttpClientFactory,
    ) -> Result<Self, AwsAuthError> {
        Err(AwsAuthError::Unsupported)
    }

    pub fn region(&self) -> &str {
        ""
    }

    pub fn service(&self) -> &str {
        ""
    }

    pub async fn sign(&self, _request: AwsRequestToSign) -> Result<AwsSignedRequest, AwsAuthError> {
        Err(AwsAuthError::Unsupported)
    }
}
