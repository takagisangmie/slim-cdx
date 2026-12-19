use crate::metrics::Result;
use std::time::Duration;

pub fn record_global_operation(
    _count_metric: &str,
    _duration_metric: &str,
    _duration: Duration,
    _tags: &[(&str, &str)],
) -> Result<()> {
    Ok(())
}

pub fn record_global_duration(
    _name: &str,
    _duration: Duration,
    _tags: &[(&str, &str)],
) -> Result<()> {
    Ok(())
}
