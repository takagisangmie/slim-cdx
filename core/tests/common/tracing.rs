use anyhow::Context;
use tracing::dispatcher::DefaultGuard;
use tracing_subscriber::layer::SubscriberExt;
use tracing_subscriber::util::SubscriberInitExt;

/// Runs this libtest case alone so its process-wide subscriber sees worker spans.
/// Returns true in the parent once the child has passed. The child runs the test body.
pub async fn run_in_trace_subprocess() -> anyhow::Result<bool> {
    const CHILD: &str = "CODEX_TRACE_TEST_CHILD";
    if std::env::var_os(CHILD).is_some() {
        return Ok(false);
    }
    let thread = std::thread::current();
    let name = thread.name().context("libtest case name")?;
    let output = tokio::process::Command::new(std::env::current_exe()?)
        .args(["--exact", name])
        .env(CHILD, "1")
        .output()
        .await?;
    let stdout = String::from_utf8_lossy(&output.stdout);
    anyhow::ensure!(
        output.status.success() && stdout.contains("1 passed"),
        "isolated {name} failed: {stdout}{}",
        String::from_utf8_lossy(&output.stderr)
    );
    Ok(true)
}

/// Receives named trace events on a test's current-thread runtime.
/// Subscribe before creating the fixture and keep the guard until its tasks finish
/// so live spans never cross tracing registries.
pub struct NamedTraceEvents {
    events: tokio::sync::mpsc::UnboundedReceiver<()>,
    _subscriber: DefaultGuard,
    _interest_cache_guard: tracing::Dispatch,
}

impl NamedTraceEvents {
    pub fn subscribe(name: &'static str) -> Self {
        struct EventLayer {
            name: &'static str,
            sender: tokio::sync::mpsc::UnboundedSender<()>,
        }
        impl<S: tracing::Subscriber> tracing_subscriber::Layer<S> for EventLayer {
            fn on_event(
                &self,
                event: &tracing::Event<'_>,
                _: tracing_subscriber::layer::Context<'_, S>,
            ) {
                if event.metadata().name() == self.name {
                    let _ = self.sender.send(());
                }
            }
        }

        let (sender, events) = tokio::sync::mpsc::unbounded_channel();
        // Keep a parallel test without a subscriber from caching this event as disabled.
        let interest_cache_guard =
            tracing::Dispatch::new(tracing::subscriber::NoSubscriber::default());
        let subscriber = tracing_subscriber::registry()
            .with(EventLayer { name, sender })
            .set_default();
        tracing::callsite::rebuild_interest_cache();
        Self {
            events,
            _subscriber: subscriber,
            _interest_cache_guard: interest_cache_guard,
        }
    }

    pub async fn next(&mut self) -> anyhow::Result<()> {
        tokio::time::timeout(std::time::Duration::from_secs(10), self.events.recv())
            .await
            .context("timed out waiting for trace event")?
            .context("trace collector closed")
    }
}

pub struct TestTracingContext {
    _guard: DefaultGuard,
}

pub fn install_test_tracing(_tracer_name: &str) -> TestTracingContext {
    let subscriber = tracing_subscriber::registry();

    TestTracingContext {
        _guard: subscriber.set_default(),
    }
}
