use crate::config::OtelSettings;
use crate::metrics::MetricsClient;
use std::error::Error;
use std::io;
use std::time::Duration;
use tracing_subscriber::Layer;
use tracing_subscriber::layer::Identity;
use tracing_subscriber::registry::LookupSpan;

pub struct BlockingHttpService<'a> {
    pub environment: &'a str,
    pub name: &'a str,
    pub version: &'a str,
}

pub enum BlockingMetricsDestination<'a> {
    Statsig,
    OtlpJson(&'a str),
}

impl BlockingHttpService<'_> {
    pub fn traces(&self, _endpoint: &str) -> Result<OtelProvider, Box<dyn Error>> {
        Err("OTEL trace export is disabled in slim-cdx".into())
    }

    pub fn metrics(
        &self,
        _destination: BlockingMetricsDestination<'_>,
    ) -> Result<Option<OtelProvider>, Box<dyn Error>> {
        Ok(None)
    }
}

pub struct OtelProvider {
    pub metrics: Option<MetricsClient>,
}

impl OtelProvider {
    pub fn shutdown(&self) {}

    pub async fn shutdown_with_timeout(self, _timeout: Duration) -> io::Result<()> {
        Ok(())
    }

    pub fn try_new(_settings: &OtelSettings) -> Result<Option<Self>, Box<dyn Error>> {
        Ok(None)
    }

    pub fn try_new_for_process(_settings: &OtelSettings) -> Result<Option<Self>, Box<dyn Error>> {
        Ok(None)
    }

    pub fn try_new_http_traces(_settings: &OtelSettings) -> Result<Option<Self>, Box<dyn Error>> {
        Ok(None)
    }

    pub fn try_new_http_metrics(_settings: &OtelSettings) -> Result<Option<Self>, Box<dyn Error>> {
        Ok(None)
    }

    pub fn logger_layer<S>(&self) -> Option<impl Layer<S> + Send + Sync>
    where
        S: tracing::Subscriber + for<'span> LookupSpan<'span>,
    {
        None::<Identity>
    }

    pub fn logger_export_layer<S>(&self) -> Option<impl Layer<S> + Send + Sync>
    where
        S: tracing::Subscriber + for<'span> LookupSpan<'span>,
    {
        None::<Identity>
    }

    pub fn tracing_layer<S>(&self) -> Option<impl Layer<S> + Send + Sync>
    where
        S: tracing::Subscriber + for<'span> LookupSpan<'span>,
    {
        None::<Identity>
    }

    pub fn reloadable_tracing_layer<S>(_service_name: &'static str) -> impl Layer<S> + Send + Sync
    where
        S: tracing::Subscriber + for<'span> LookupSpan<'span>,
    {
        Identity::new()
    }

    pub fn codex_export_filter(_meta: &tracing::Metadata<'_>) -> bool {
        false
    }

    pub fn log_export_filter(_meta: &tracing::Metadata<'_>) -> bool {
        false
    }

    pub fn trace_export_filter(_meta: &tracing::Metadata<'_>) -> bool {
        false
    }

    pub fn metrics(&self) -> Option<&MetricsClient> {
        self.metrics.as_ref()
    }
}
