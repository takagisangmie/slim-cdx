use crate::metrics::MetricsConfig;
use crate::metrics::Result;
use crate::metrics::config::ResourceMetrics;
use crate::metrics::timer::Timer;
use std::sync::Arc;
use std::time::Duration;

#[derive(Clone, Debug, Default)]
pub struct MetricsClient;

impl MetricsClient {
    pub fn new(_config: MetricsConfig) -> Result<Self> {
        Ok(Self)
    }

    pub fn counter(&self, _name: &str, _inc: i64, _tags: &[(&str, &str)]) -> Result<()> {
        Ok(())
    }

    pub fn counter_with_analytics_consent(
        &self,
        _name: &str,
        _inc: i64,
        _tags: &[(&str, &str)],
    ) -> Result<()> {
        Ok(())
    }

    pub fn counter_with_description(
        &self,
        _name: &str,
        _description: &str,
        _inc: i64,
        _tags: &[(&str, &str)],
    ) -> Result<()> {
        Ok(())
    }

    pub fn histogram(&self, _name: &str, _value: i64, _tags: &[(&str, &str)]) -> Result<()> {
        Ok(())
    }

    pub fn histogram_with_boundaries(
        &self,
        _name: &str,
        _value: i64,
        _boundaries: &[f64],
        _tags: &[(&str, &str)],
    ) -> Result<()> {
        Ok(())
    }

    pub fn gauge(&self, _name: &str, _value: i64, _tags: &[(&str, &str)]) -> Result<()> {
        Ok(())
    }

    pub fn gauge_with_description(
        &self,
        _name: &str,
        _value: i64,
        _tags: &[(&str, &str)],
        _description: &str,
    ) -> Result<()> {
        Ok(())
    }

    pub fn register_observable_gauge_with_description<F>(
        &self,
        _name: &str,
        _description: &str,
        _callback: F,
        _tags: &[(&str, &str)],
    ) -> Result<()>
    where
        F: Fn() -> i64 + Send + Sync + 'static,
    {
        Ok(())
    }

    pub fn record_duration(
        &self,
        _name: &str,
        _duration: Duration,
        _tags: &[(&str, &str)],
    ) -> Result<()> {
        Ok(())
    }

    pub(crate) fn record_duration_ms_f64(
        &self,
        _name: &str,
        _duration_ms: f64,
        _tags: &[(&str, &str)],
    ) -> Result<()> {
        Ok(())
    }

    pub fn record_duration_seconds_with_description(
        &self,
        _name: &str,
        _description: &str,
        _duration: Duration,
        _tags: &[(&str, &str)],
    ) -> Result<()> {
        Ok(())
    }

    pub fn start_timer(&self, name: &str, tags: &[(&str, &str)]) -> Result<Timer> {
        Ok(Timer::new(name, tags, self))
    }

    pub fn snapshot(&self) -> Result<ResourceMetrics> {
        Ok(ResourceMetrics)
    }

    pub fn disable_global_recording(&self) {}

    pub fn shutdown(&self) -> Result<()> {
        Ok(())
    }
}

pub(crate) type ActiveMetrics = Arc<MetricsClient>;
