use std::collections::BTreeMap;
use std::future::Future;
use std::pin::Pin;
use std::task::Poll;

use codex_protocol::protocol::W3cTraceContext;
use tracing::Span;

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct TraceId(u128);

impl std::fmt::Display for TraceId {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "{:032x}", self.0)
    }
}

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct SpanId(u64);

impl std::fmt::Display for SpanId {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "{:016x}", self.0)
    }
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct SpanContext {
    trace_id: TraceId,
    span_id: SpanId,
    valid: bool,
}

impl SpanContext {
    pub fn empty_context() -> Self {
        Self::default()
    }

    pub fn trace_id(&self) -> TraceId {
        self.trace_id
    }

    pub fn span_id(&self) -> SpanId {
        self.span_id
    }

    pub fn is_valid(&self) -> bool {
        self.valid
    }
}

#[derive(Clone, Debug, Default)]
pub struct Context(SpanContext);

impl Context {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn with_remote_span_context(self, span_context: SpanContext) -> Self {
        Self(span_context)
    }

    pub fn span(&self) -> ContextSpanRef<'_> {
        ContextSpanRef(&self.0)
    }
}

pub struct ContextSpanRef<'a>(&'a SpanContext);

impl<'a> ContextSpanRef<'a> {
    pub fn span_context(&self) -> &'a SpanContext {
        self.0
    }
}

pub trait FutureExt: Future + Sized {
    fn with_context(self, _cx: Context) -> WithContext<Self> {
        WithContext(self)
    }
}

impl<T: Future> FutureExt for T {}

pub struct WithContext<F>(F);

impl<F: Future> Future for WithContext<F> {
    type Output = F::Output;

    fn poll(
        self: Pin<&mut Self>,
        cx: &mut std::task::Context<'_>,
    ) -> Poll<Self::Output> {
        // SAFETY: structural pin projection to inner future.
        unsafe { self.map_unchecked_mut(|s| &mut s.0) }.poll(cx)
    }
}

#[derive(Clone)]
pub struct SpanLink(SpanContext);

impl SpanLink {
    pub fn verified_callback_parent(&self, _traceparent: &str) -> Option<Context> {
        None
    }

    pub fn capture(_span: &Span) -> Option<Self> {
        None
    }

    pub fn add_to(self, _span: &Span) {}
}

pub fn current_span_w3c_trace_context() -> Option<W3cTraceContext> {
    None
}

pub fn span_w3c_trace_context(_span: &Span) -> Option<W3cTraceContext> {
    None
}

pub fn w3c_trace_context_from_context(_context: &Context) -> Option<W3cTraceContext> {
    None
}

pub fn inject_span_w3c_trace_headers(_span: &Span, _headers: &mut http::HeaderMap) -> bool {
    false
}

pub fn current_span_trace_id() -> Option<String> {
    None
}

pub fn context_from_w3c_trace_context(_trace: &W3cTraceContext) -> Option<Context> {
    None
}

pub fn set_parent_from_w3c_trace_context(_span: &Span, _trace: &W3cTraceContext) -> bool {
    false
}

pub fn set_parent_from_context(_span: &Span, _context: Context) {}

pub fn traceparent_context_from_env() -> Option<Context> {
    None
}

pub fn validate_tracestate_entries(
    entries: &BTreeMap<String, BTreeMap<String, String>>,
) -> std::io::Result<()> {
    for (member_key, fields) in entries {
        validate_tracestate_member(member_key, fields)?;
    }
    Ok(())
}

pub fn validate_tracestate_member(
    member_key: &str,
    _fields: &BTreeMap<String, String>,
) -> std::io::Result<()> {
    if member_key.is_empty() {
        return Err(std::io::Error::new(
            std::io::ErrorKind::InvalidInput,
            "tracestate member key must not be empty",
        ));
    }
    Ok(())
}
