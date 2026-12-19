use crate::metrics::MetricsClient;
use crate::metrics::Result;

pub fn record_process_start_once(_metrics: &MetricsClient, _originator: &str) -> Result<()> {
    Ok(())
}
