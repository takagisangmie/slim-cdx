//! Stubbed Windows proxy NTLM auth (removed static libcurl dependency in slim-cdx).

mod pipe;

pub(crate) use pipe::ProxyPipe;
pub(crate) use pipe::pipe_for;

use std::io;
use std::sync::Arc;

use reqwest::Url;
use rustls::ClientConfig;
use tokio::io::AsyncRead;
use tokio::io::AsyncWrite;

use crate::OutboundProxyRoute;

pub trait ProxyIo: AsyncRead + AsyncWrite + Unpin + Send {}
impl<T: AsyncRead + AsyncWrite + Unpin + Send> ProxyIo for T {}

#[derive(Clone)]
pub enum WindowsProxyTls {
    Default,
    Custom(Arc<ClientConfig>),
}

pub(crate) fn can_authenticate_route(_target: &str, _route: &OutboundProxyRoute) -> bool {
    false
}

pub async fn connect_windows_proxy(
    _proxy_url: &str,
    _target: &Url,
    _proxy_tls: WindowsProxyTls,
) -> io::Result<Box<dyn ProxyIo>> {
    Err(io::Error::new(
        io::ErrorKind::Unsupported,
        "Windows NTLM proxy auth is disabled in slim-cdx",
    ))
}
