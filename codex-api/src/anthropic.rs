//! Anthropic `/v1/messages` request adapter and SSE stream translator.

use crate::ApiError;
use crate::AuthProvider;
use crate::Provider;
use crate::ResponseEvent;
use crate::ResponseStream;
use crate::ResponsesApiRequest;
use codex_client::ByteStream;
use codex_client::HttpTransport;
use codex_client::Request;
use codex_client::RequestCompression;
use codex_client::RetryOn;
use codex_client::RetryPolicy;
use codex_client::StreamResponse;
use codex_client::TransportError;
use codex_client::run_with_retry;
use codex_protocol::models::ContentItem;
use codex_protocol::models::FunctionCallOutputBody;
use codex_protocol::models::FunctionCallOutputContentItem;
use codex_protocol::models::FunctionCallOutputPayload;
use codex_protocol::models::ImageReference;
use codex_protocol::models::ReasoningItemContent;
use codex_protocol::models::ResponseItem;
use codex_protocol::protocol::TokenUsage;
use eventsource_stream::Eventsource;
use futures::StreamExt;
use http::HeaderMap;
use http::HeaderValue;
use http::Method;
use http::StatusCode;
use serde::Deserialize;
use serde::Serialize;
use serde_json::Value;
use serde_json::json;
use std::collections::HashSet;
use std::sync::Arc;
use std::time::Duration;
use tokio::sync::mpsc;
use tokio::time::timeout;

const ANTHROPIC_VERSION: &str = "2023-06-01";
const ANTHROPIC_VERSION_HEADER: &str = "anthropic-version";
const ANTHROPIC_API_KEY_HEADER: &str = "x-api-key";

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct CacheControl {
    #[serde(rename = "type")]
    pub kind: &'static str,
}

impl CacheControl {
    pub const fn ephemeral() -> Self {
        Self { kind: "ephemeral" }
    }
}

#[derive(Debug, Clone, Serialize, PartialEq)]
pub struct AnthropicSystemBlock {
    #[serde(rename = "type")]
    pub kind: &'static str,
    pub text: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cache_control: Option<CacheControl>,
}

#[derive(Debug, Clone, Serialize, PartialEq)]
pub struct AnthropicTool {
    pub name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub description: String,
    pub input_schema: Value,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub cache_control: Option<CacheControl>,
}

#[derive(Debug, Clone, Serialize, PartialEq)]
pub struct AnthropicMessage {
    pub role: &'static str,
    pub content: Vec<Value>,
}

#[derive(Debug, Clone, Serialize, PartialEq)]
pub struct AnthropicMessagesRequest {
    pub model: String,
    pub max_tokens: i64,
    pub stream: bool,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub system: Vec<AnthropicSystemBlock>,
    pub messages: Vec<AnthropicMessage>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    pub tools: Vec<AnthropicTool>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub tool_choice: Option<Value>,
}

pub struct BuiltAnthropicRequest {
    pub body: AnthropicMessagesRequest,
    pub custom_tool_names: HashSet<String>,
}

pub fn build_anthropic_request(
    request: &ResponsesApiRequest,
    max_tokens: i64,
) -> BuiltAnthropicRequest {
    let mut system_blocks: Vec<AnthropicSystemBlock> = Vec::new();
    let mut messages: Vec<AnthropicMessage> = Vec::new();
    let mut seen_non_system = false;

    for item in &request.input {
        match item {
            ResponseItem::Message { role, content, .. }
                if !seen_non_system && (role == "system" || role == "developer") =>
            {
                let text = collect_message_text(content);
                if !text.trim().is_empty() {
                    system_blocks.push(AnthropicSystemBlock {
                        kind: "text",
                        text,
                        cache_control: None,
                    });
                }
            }
            ResponseItem::Message { role, content, .. } => {
                seen_non_system = true;
                let mapped_role = if role == "assistant" {
                    "assistant"
                } else {
                    "user"
                };
                let mut blocks = Vec::new();
                for entry in content {
                    match entry {
                        ContentItem::InputText { text } | ContentItem::OutputText { text, .. } => {
                            if !text.is_empty() {
                                let text = if role == "developer" || role == "system" {
                                    format!("[{role}]\n{text}")
                                } else {
                                    text.clone()
                                };
                                blocks.push(json!({ "type": "text", "text": text }));
                            }
                        }
                        ContentItem::InputImage { image, .. } => {
                            if let Some(block) = image_reference_to_anthropic_block(image) {
                                blocks.push(block);
                            }
                        }
                        ContentItem::InputAudio { .. } => {}
                    }
                }
                if !blocks.is_empty() {
                    push_message(&mut messages, mapped_role, blocks);
                }
            }
            ResponseItem::Reasoning {
                content,
                encrypted_content,
                ..
            } => {
                seen_non_system = true;
                if let Some(signature) = encrypted_content
                    && !signature.is_empty()
                    && let Some(items) = content
                {
                    let thinking: String = items
                        .iter()
                        .map(|c| match c {
                            ReasoningItemContent::ReasoningText { text }
                            | ReasoningItemContent::Text { text } => text.as_str(),
                        })
                        .collect::<Vec<_>>()
                        .join("");
                    if !thinking.is_empty() {
                        push_message(
                            &mut messages,
                            "assistant",
                            vec![json!({
                                "type": "thinking",
                                "thinking": thinking,
                                "signature": signature,
                            })],
                        );
                    }
                }
            }
            ResponseItem::FunctionCall {
                name,
                arguments,
                call_id,
                ..
            } => {
                seen_non_system = true;
                let input = serde_json::from_str::<Value>(arguments).unwrap_or_else(|_| json!({}));
                let input = if input.is_object() {
                    input
                } else {
                    json!({ "raw": arguments })
                };
                push_message(
                    &mut messages,
                    "assistant",
                    vec![json!({
                        "type": "tool_use",
                        "id": call_id,
                        "name": name,
                        "input": input,
                    })],
                );
            }
            ResponseItem::CustomToolCall {
                call_id,
                name,
                input,
                ..
            } => {
                seen_non_system = true;
                push_message(
                    &mut messages,
                    "assistant",
                    vec![json!({
                        "type": "tool_use",
                        "id": call_id,
                        "name": name,
                        "input": { "input": input },
                    })],
                );
            }
            ResponseItem::FunctionCallOutput {
                call_id, output, ..
            } => {
                seen_non_system = true;
                let tool_use_id = call_id.clone().unwrap_or_default();
                push_message(
                    &mut messages,
                    "user",
                    vec![tool_output_to_anthropic_block(&tool_use_id, output)],
                );
            }
            ResponseItem::CustomToolCallOutput {
                call_id, output, ..
            } => {
                seen_non_system = true;
                push_message(
                    &mut messages,
                    "user",
                    vec![tool_output_to_anthropic_block(call_id, output)],
                );
            }
            _ => {}
        }
    }

    // Anthropic requires at least one message and strictly starting with "user".
    if messages.is_empty() || messages.first().is_some_and(|m| m.role != "user") {
        messages.insert(
            0,
            AnthropicMessage {
                role: "user",
                content: vec![json!({ "type": "text", "text": "Continue." })],
            },
        );
    }

    // Breakpoint 1: static system prompt.
    if let Some(last_system) = system_blocks.last_mut() {
        last_system.cache_control = Some(CacheControl::ephemeral());
    }

    // Tools conversion + Breakpoint 2: last tool definition.
    let (mut tools, custom_tool_names) = convert_tools(request.tools.as_ref());
    if let Some(last_tool) = tools.last_mut() {
        last_tool.cache_control = Some(CacheControl::ephemeral());
    }
    let tool_choice = (!tools.is_empty()).then(|| {
        if request.parallel_tool_calls {
            json!({ "type": "auto" })
        } else {
            json!({ "type": "auto", "disable_parallel_tool_use": true })
        }
    });

    // Breakpoint 3: latest user turn (excluding thinking blocks).
    if let Some(last_user) = messages.iter_mut().rev().find(|m| m.role == "user")
        && let Some(block) = last_user.content.iter_mut().rev().find(|block| {
            block.get("type").and_then(Value::as_str) != Some("thinking")
                && block.is_object()
        })
        && let Some(obj) = block.as_object_mut()
    {
        obj.insert("cache_control".to_string(), json!({ "type": "ephemeral" }));
    }

    BuiltAnthropicRequest {
        body: AnthropicMessagesRequest {
            model: request.model.clone(),
            max_tokens: max_tokens.max(1),
            stream: true,
            system: system_blocks,
            messages,
            tools,
            tool_choice,
        },
        custom_tool_names,
    }
}

fn collect_message_text(content: &[ContentItem]) -> String {
    content
        .iter()
        .filter_map(|item| match item {
            ContentItem::InputText { text } | ContentItem::OutputText { text, .. } => {
                (!text.is_empty()).then_some(text.as_str())
            }
            ContentItem::InputImage { .. } | ContentItem::InputAudio { .. } => None,
        })
        .collect::<Vec<_>>()
        .join("\n")
}

fn image_reference_to_anthropic_block(image: &ImageReference) -> Option<Value> {
    let ImageReference::Inline { image_url } = image else {
        return None;
    };
    if let Some(rest) = image_url.strip_prefix("data:")
        && let Some((meta, data)) = rest.split_once(',')
        && let Some(media_type) = meta.strip_suffix(";base64")
    {
        return Some(json!({
            "type": "image",
            "source": {
                "type": "base64",
                "media_type": media_type,
                "data": data,
            }
        }));
    }
    Some(json!({
        "type": "image",
        "source": {
            "type": "url",
            "url": image_url,
        }
    }))
}

fn tool_output_to_anthropic_block(tool_use_id: &str, output: &FunctionCallOutputPayload) -> Value {
    let content = match &output.body {
        FunctionCallOutputBody::Text(text) => Value::String(text.clone()),
        FunctionCallOutputBody::ContentItems(items) => {
            let parts: Vec<Value> = items
                .iter()
                .filter_map(|item| match item {
                    FunctionCallOutputContentItem::InputText { text } => {
                        Some(json!({ "type": "text", "text": text }))
                    }
                    FunctionCallOutputContentItem::InputImage { image, .. } => {
                        image_reference_to_anthropic_block(image)
                    }
                    FunctionCallOutputContentItem::InputAudio { .. }
                    | FunctionCallOutputContentItem::EncryptedContent { .. } => None,
                })
                .collect();
            if parts.is_empty() {
                Value::String(String::new())
            } else {
                Value::Array(parts)
            }
        }
    };
    let mut block = json!({
        "type": "tool_result",
        "tool_use_id": tool_use_id,
        "content": content,
    });
    if output.success == Some(false)
        && let Some(obj) = block.as_object_mut()
    {
        obj.insert("is_error".to_string(), Value::Bool(true));
    }
    block
}

fn push_message(messages: &mut Vec<AnthropicMessage>, role: &'static str, blocks: Vec<Value>) {
    if let Some(last) = messages.last_mut()
        && last.role == role
    {
        last.content.extend(blocks);
    } else {
        messages.push(AnthropicMessage {
            role,
            content: blocks,
        });
    }
}

fn convert_tools(
    tools: Option<&crate::ResponsesApiTools>,
) -> (Vec<AnthropicTool>, HashSet<String>) {
    let Some(raw) = tools else {
        return (Vec::new(), HashSet::new());
    };
    let Ok(values) = serde_json::from_str::<Vec<Value>>(raw.as_raw_value().get()) else {
        return (Vec::new(), HashSet::new());
    };
    let mut out = Vec::new();
    let mut custom_tool_names = HashSet::new();
    for tool in values {
        let kind = tool.get("type").and_then(Value::as_str).unwrap_or("");
        match kind {
            "function" => {
                let Some(name) = tool.get("name").and_then(Value::as_str) else {
                    continue;
                };
                let description = tool
                    .get("description")
                    .and_then(Value::as_str)
                    .unwrap_or("")
                    .to_string();
                let input_schema = tool
                    .get("parameters")
                    .cloned()
                    .unwrap_or_else(|| json!({ "type": "object", "properties": {} }));
                out.push(AnthropicTool {
                    name: name.to_string(),
                    description,
                    input_schema,
                    cache_control: None,
                });
            }
            "custom" => {
                let Some(name) = tool.get("name").and_then(Value::as_str) else {
                    continue;
                };
                custom_tool_names.insert(name.to_string());
                let description = tool
                    .get("description")
                    .and_then(Value::as_str)
                    .unwrap_or("")
                    .to_string();
                out.push(AnthropicTool {
                    name: name.to_string(),
                    description,
                    input_schema: json!({
                        "type": "object",
                        "properties": {
                            "input": {
                                "type": "string",
                                "description": "Raw patch or tool input text"
                            }
                        },
                        "required": ["input"]
                    }),
                    cache_control: None,
                });
            }
            _ => {}
        }
    }
    (out, custom_tool_names)
}

pub fn anthropic_messages_url(provider: &Provider) -> String {
    let base = provider.base_url.trim_end_matches('/');
    if base.ends_with("/v1/messages") {
        provider.url_for_path("")
    } else if base.ends_with("/v1") {
        provider.url_for_path("messages")
    } else {
        provider.url_for_path("v1/messages")
    }
}

pub struct AnthropicClient<T: HttpTransport> {
    transport: T,
    provider: Provider,
    auth: Arc<dyn AuthProvider>,
}

impl<T: HttpTransport> AnthropicClient<T> {
    pub fn new(transport: T, provider: Provider, auth: Arc<dyn AuthProvider>) -> Self {
        Self {
            transport,
            provider,
            auth,
        }
    }

    pub async fn stream_request(
        &self,
        request: &ResponsesApiRequest,
        max_tokens: i64,
        extra_headers: HeaderMap,
    ) -> Result<ResponseStream, ApiError> {
        let built = build_anthropic_request(request, max_tokens);
        let body = serde_json::to_value(&built.body)
            .map_err(|err| ApiError::Stream(format!("failed to serialize Anthropic request: {err}")))?;
        let url = anthropic_messages_url(&self.provider);

        let mut base_headers = self.provider.headers.clone();
        base_headers.extend(extra_headers);
        base_headers.insert(
            http::header::CONTENT_TYPE,
            HeaderValue::from_static("application/json"),
        );
        if !base_headers.contains_key(ANTHROPIC_VERSION_HEADER) {
            base_headers.insert(
                ANTHROPIC_VERSION_HEADER,
                HeaderValue::from_static(ANTHROPIC_VERSION),
            );
        }

        let policy = RetryPolicy {
            max_attempts: self.provider.retry.max_attempts,
            base_delay: self.provider.retry.base_delay,
            retry_on: RetryOn {
                retry_429: true,
                retry_5xx: true,
                retry_transport: self.provider.retry.retry_transport,
            },
        };

        let make_req = || Request {
            method: Method::POST,
            url: url.clone(),
            headers: base_headers.clone(),
            body: Some(codex_client::RequestBody::Json(body.clone())),
            compression: RequestCompression::None,
            timeout: None,
            response_body_limit_bytes: None,
        };

        let stream_response: StreamResponse = run_with_retry(policy, make_req, |mut req, _| async {
            let mut authed = self.auth.apply_auth(req).await.map_err(TransportError::from)?;
            if !authed.headers.contains_key(ANTHROPIC_API_KEY_HEADER)
                && let Some(auth_val) = authed.headers.get(http::header::AUTHORIZATION).cloned()
                && let Ok(auth_str) = auth_val.to_str()
                && let Some(token) = auth_str.strip_prefix("Bearer ").map(str::trim)
                && let Ok(key_header) = HeaderValue::from_str(token)
            {
                authed.headers.insert(ANTHROPIC_API_KEY_HEADER, key_header);
                authed.headers.remove(http::header::AUTHORIZATION);
            }
            req = authed;
            self.transport.stream(req).await
        })
        .await
        .map_err(ApiError::Transport)?;

        Ok(spawn_anthropic_stream(
            stream_response,
            self.provider.stream_idle_timeout,
            built.custom_tool_names,
        ))
    }
}

pub fn spawn_anthropic_stream(
    stream_response: StreamResponse,
    idle_timeout: Duration,
    custom_tool_names: HashSet<String>,
) -> ResponseStream {
    let (tx_event, rx_event) = mpsc::channel::<Result<ResponseEvent, ApiError>>(1600);
    tokio::spawn(async move {
        process_anthropic_sse(
            stream_response.bytes,
            tx_event,
            idle_timeout,
            custom_tool_names,
        )
        .await;
    });
    ResponseStream {
        routing_affinity: None,
        rx_event,
        upstream_request_id: None,
        interrupt: None,
    }
}

#[derive(Debug, Default)]
enum ActiveBlock {
    #[default]
    Other,
    Text {
        text: String,
    },
    Thinking {
        text: String,
        signature: String,
    },
    ToolUse {
        id: String,
        name: String,
        partial_json: String,
    },
}

#[derive(Debug, Deserialize)]
struct AnthropicSseEnvelope {
    #[serde(rename = "type")]
    kind: String,
    #[serde(default)]
    message: Option<Value>,
    #[serde(default)]
    index: Option<usize>,
    #[serde(default)]
    content_block: Option<Value>,
    #[serde(default)]
    delta: Option<Value>,
    #[serde(default)]
    usage: Option<Value>,
    #[serde(default)]
    error: Option<Value>,
}

pub async fn process_anthropic_sse(
    mut body: ByteStream,
    tx_event: mpsc::Sender<Result<ResponseEvent, ApiError>>,
    idle_timeout: Duration,
    custom_tool_names: HashSet<String>,
) {
    let mut stream = (&mut body).eventsource();
    let mut response_id = String::new();
    let mut input_tokens: i64 = 0;
    let mut cache_read_tokens: i64 = 0;
    let mut cache_write_tokens: i64 = 0;
    let mut output_tokens: i64 = 0;
    let mut stop_reason: Option<String> = None;
    let mut blocks: std::collections::HashMap<usize, ActiveBlock> = std::collections::HashMap::new();

    loop {
        let next = tokio::select! {
            biased;
            _ = tx_event.closed() => return,
            res = timeout(idle_timeout, stream.next()) => res,
        };
        let sse = match next {
            Ok(Some(Ok(sse))) => sse,
            Ok(Some(Err(err))) => {
                let _ = tx_event
                    .send(Err(ApiError::Stream(format!("Anthropic SSE error: {err}"))))
                    .await;
                return;
            }
            Ok(None) => {
                let _ = tx_event
                    .send(Err(ApiError::Stream(
                        "unexpected EOF: stream closed before message_stop".into(),
                    )))
                    .await;
                return;
            }
            Err(_) => {
                let _ = tx_event
                    .send(Err(ApiError::Stream(
                        "idle timeout waiting for Anthropic SSE".into(),
                    )))
                    .await;
                return;
            }
        };

        if sse.data.trim().is_empty() {
            continue;
        }
        let Ok(evt) = serde_json::from_str::<AnthropicSseEnvelope>(&sse.data) else {
            continue;
        };

        match evt.kind.as_str() {
            "ping" => {}
            "error" => {
                let err_type = evt
                    .error
                    .as_ref()
                    .and_then(|e| e.get("type"))
                    .and_then(Value::as_str)
                    .unwrap_or("api_error");
                let message = evt
                    .error
                    .as_ref()
                    .and_then(|e| e.get("message"))
                    .and_then(Value::as_str)
                    .unwrap_or("Anthropic stream error")
                    .to_string();
                let api_err = match err_type {
                    "rate_limit_error" => ApiError::RateLimitExceeded {
                        message,
                        retry_after: None,
                    },
                    "overloaded_error" | "api_error" => ApiError::Retryable {
                        message,
                        retry_after: None,
                    },
                    "invalid_request_error" if message.contains("prompt is too long") => {
                        ApiError::ContextWindowExceeded
                    }
                    "invalid_request_error" => ApiError::InvalidRequest { message },
                    _ => ApiError::Api {
                        status: StatusCode::BAD_GATEWAY,
                        message,
                    },
                };
                let _ = tx_event.send(Err(api_err)).await;
                return;
            }
            "message_start" => {
                if let Some(msg) = evt.message {
                    if let Some(id) = msg.get("id").and_then(Value::as_str) {
                        response_id = id.to_string();
                    }
                    if let Some(usage) = msg.get("usage") {
                        input_tokens = usage
                            .get("input_tokens")
                            .and_then(Value::as_i64)
                            .unwrap_or(0);
                        cache_read_tokens = usage
                            .get("cache_read_input_tokens")
                            .and_then(Value::as_i64)
                            .unwrap_or(0);
                        cache_write_tokens = usage
                            .get("cache_creation_input_tokens")
                            .and_then(Value::as_i64)
                            .unwrap_or(0);
                        output_tokens = usage
                            .get("output_tokens")
                            .and_then(Value::as_i64)
                            .unwrap_or(0);
                    }
                }
                if tx_event
                    .send(Ok(ResponseEvent::Created {
                        response_id: (!response_id.is_empty()).then(|| response_id.clone()),
                    }))
                    .await
                    .is_err()
                {
                    return;
                }
            }
            "content_block_start" => {
                let idx = evt.index.unwrap_or(0);
                if let Some(block) = evt.content_block {
                    let block_type = block.get("type").and_then(Value::as_str).unwrap_or("");
                    let state = match block_type {
                        "text" => ActiveBlock::Text {
                            text: block
                                .get("text")
                                .and_then(Value::as_str)
                                .unwrap_or("")
                                .to_string(),
                        },
                        "thinking" => ActiveBlock::Thinking {
                            text: block
                                .get("thinking")
                                .and_then(Value::as_str)
                                .unwrap_or("")
                                .to_string(),
                            signature: block
                                .get("signature")
                                .and_then(Value::as_str)
                                .unwrap_or("")
                                .to_string(),
                        },
                        "tool_use" => ActiveBlock::ToolUse {
                            id: block
                                .get("id")
                                .and_then(Value::as_str)
                                .unwrap_or("")
                                .to_string(),
                            name: block
                                .get("name")
                                .and_then(Value::as_str)
                                .unwrap_or("")
                                .to_string(),
                            partial_json: String::new(),
                        },
                        _ => ActiveBlock::Other,
                    };
                    blocks.insert(idx, state);
                }
            }
            "content_block_delta" => {
                let idx = evt.index.unwrap_or(0);
                let Some(delta) = evt.delta else {
                    continue;
                };
                let delta_type = delta.get("type").and_then(Value::as_str).unwrap_or("");
                match (blocks.get_mut(&idx), delta_type) {
                    (Some(ActiveBlock::Text { text }), "text_delta") => {
                        if let Some(chunk) = delta.get("text").and_then(Value::as_str) {
                            text.push_str(chunk);
                            if tx_event
                                .send(Ok(ResponseEvent::OutputTextDelta(chunk.to_string())))
                                .await
                                .is_err()
                            {
                                return;
                            }
                        }
                    }
                    (Some(ActiveBlock::Thinking { text, .. }), "thinking_delta") => {
                        if let Some(chunk) = delta.get("thinking").and_then(Value::as_str) {
                            text.push_str(chunk);
                            if tx_event
                                .send(Ok(ResponseEvent::ReasoningContentDelta {
                                    delta: chunk.to_string(),
                                    content_index: idx as i64,
                                }))
                                .await
                                .is_err()
                            {
                                return;
                            }
                        }
                    }
                    (Some(ActiveBlock::Thinking { signature, .. }), "signature_delta") => {
                        if let Some(sig) = delta.get("signature").and_then(Value::as_str) {
                            signature.push_str(sig);
                        }
                    }
                    (Some(ActiveBlock::ToolUse { id, partial_json, .. }), "input_json_delta") => {
                        if let Some(chunk) = delta.get("partial_json").and_then(Value::as_str) {
                            partial_json.push_str(chunk);
                            if tx_event
                                .send(Ok(ResponseEvent::ToolCallInputDelta {
                                    item_id: id.clone(),
                                    call_id: Some(id.clone()),
                                    delta: chunk.to_string(),
                                }))
                                .await
                                .is_err()
                            {
                                return;
                            }
                        }
                    }
                    _ => {}
                }
            }
            "content_block_stop" => {
                let idx = evt.index.unwrap_or(0);
                if let Some(block) = blocks.remove(&idx) {
                    let item = match block {
                        ActiveBlock::Text { text } => Some(ResponseItem::Message {
                            id: None,
                            role: "assistant".to_string(),
                            content: vec![ContentItem::OutputText {
                                text,
                                annotations: None,
                                logprobs: None,
                            }],
                            phase: None,
                            encrypted_content: None,
                            status: None,
                            internal_chat_message_metadata_passthrough: None,
                        }),
                        ActiveBlock::Thinking { text, signature } => {
                            Some(ResponseItem::Reasoning {
                                id: None,
                                summary: Vec::new(),
                                content: Some(vec![ReasoningItemContent::ReasoningText { text }]),
                                encrypted_content: (!signature.is_empty()).then_some(signature),
                                internal_chat_message_metadata_passthrough: None,
                            })
                        }
                        ActiveBlock::ToolUse {
                            id,
                            name,
                            partial_json,
                        } => {
                            let args = if partial_json.trim().is_empty() {
                                "{}".to_string()
                            } else {
                                partial_json
                            };
                            if custom_tool_names.contains(&name) {
                                let input = serde_json::from_str::<Value>(&args)
                                    .ok()
                                    .and_then(|v| v.get("input").and_then(Value::as_str).map(str::to_string))
                                    .unwrap_or(args);
                                Some(ResponseItem::CustomToolCall {
                                    encrypted_content: None,
                                    id: None,
                                    status: None,
                                    call_id: id,
                                    name,
                                    namespace: None,
                                    input,
                                    internal_chat_message_metadata_passthrough: None,
                                })
                            } else {
                                Some(ResponseItem::FunctionCall {
                                    encrypted_content: None,
                                    status: None,
                                    id: None,
                                    name,
                                    namespace: None,
                                    arguments: args,
                                    encrypted_function_args: None,
                                    call_id: id,
                                    internal_chat_message_metadata_passthrough: None,
                                })
                            }
                        }
                        ActiveBlock::Other => None,
                    };
                    if let Some(item) = item
                        && tx_event
                            .send(Ok(ResponseEvent::OutputItemDone(item)))
                            .await
                            .is_err()
                    {
                        return;
                    }
                }
            }
            "message_delta" => {
                if let Some(delta) = evt.delta
                    && let Some(sr) = delta.get("stop_reason").and_then(Value::as_str)
                {
                    stop_reason = Some(sr.to_string());
                }
                if let Some(usage) = evt.usage
                    && let Some(out) = usage.get("output_tokens").and_then(Value::as_i64)
                {
                    output_tokens = out;
                }
            }
            "message_stop" => {
                let total_input = input_tokens + cache_read_tokens + cache_write_tokens;
                let token_usage = TokenUsage {
                    input_tokens: total_input,
                    cached_input_tokens: cache_read_tokens,
                    cache_write_input_tokens: cache_write_tokens,
                    output_tokens,
                    reasoning_output_tokens: 0,
                    total_tokens: total_input + output_tokens,
                    codex_rollout_budget_units: None,
                };
                let end_turn = Some(stop_reason.as_deref() != Some("tool_use"));
                let _ = tx_event
                    .send(Ok(ResponseEvent::Completed {
                        response_id: response_id.clone(),
                        engine_timing: None,
                        token_usage: Some(token_usage),
                        usage_metadata: None,
                        reasoning_removals: None,
                        end_turn,
                    }))
                    .await;
                return;
            }
            _ => {}
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use bytes::Bytes;
    use futures::stream;
    use pretty_assertions::assert_eq;
    use serde_json::value::RawValue;

    fn sample_request() -> ResponsesApiRequest {
        let tools_raw: Arc<RawValue> = serde_json::value::RawValue::from_string(
            serde_json::to_string(&vec![
                json!({
                    "type": "function",
                    "name": "read_file",
                    "description": "Read a file",
                    "parameters": {
                        "type": "object",
                        "properties": { "path": { "type": "string" } },
                        "required": ["path"]
                    }
                }),
                json!({
                    "type": "custom",
                    "name": "apply_patch",
                    "description": "Apply patch"
                }),
            ])
            .unwrap(),
        )
        .unwrap()
        .into();

        ResponsesApiRequest {
            model: "claude-sonnet-4-20250514".to_string(),
            stream: true,
            service_tier: None,
            input: vec![
                ResponseItem::Message {
                    id: None,
                    role: "developer".to_string(),
                    content: vec![ContentItem::InputText {
                        text: "You are Codex.".to_string(),
                    }],
                    phase: None,
                    encrypted_content: None,
                    status: None,
                    internal_chat_message_metadata_passthrough: None,
                },
                ResponseItem::Message {
                    id: None,
                    role: "user".to_string(),
                    content: vec![ContentItem::InputText {
                        text: "Hello".to_string(),
                    }],
                    phase: None,
                    encrypted_content: None,
                    status: None,
                    internal_chat_message_metadata_passthrough: None,
                },
            ],
            tools: Some(tools_raw.into()),
            tool_choice: "auto".to_string(),
            parallel_tool_calls: true,
            reasoning: None,
            store: false,
            stream_options: None,
            include: Vec::new(),
            prompt_cache_key: None,
            prompt_cache_options: None,
            text: None,
            client_metadata: None,
            access_programs: None,
            request_country: Default::default(),
        }
    }

    #[test]
    fn anthropic_request_sets_three_ephemeral_cache_breakpoints_and_max_tokens() {
        let req = sample_request();
        let built = build_anthropic_request(&req, 131_072);
        assert_eq!(built.body.max_tokens, 131_072);
        assert_eq!(built.body.system.len(), 1);
        assert_eq!(
            built.body.system[0].cache_control,
            Some(CacheControl::ephemeral())
        );
        assert_eq!(built.body.tools.len(), 2);
        assert_eq!(built.body.tools[0].cache_control, None);
        assert_eq!(
            built.body.tools[1].cache_control,
            Some(CacheControl::ephemeral())
        );
        assert!(built.custom_tool_names.contains("apply_patch"));
        let last_user_block = &built.body.messages.last().unwrap().content[0];
        assert_eq!(last_user_block["cache_control"], json!({ "type": "ephemeral" }));
    }

    #[tokio::test]
    async fn anthropic_sse_streams_text_tool_use_and_cached_usage() {
        let sse_payload = concat!(
            "event: message_start\n",
            "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"usage\":{\"input_tokens\":10,\"cache_read_input_tokens\":100,\"cache_creation_input_tokens\":20,\"output_tokens\":0}}}\n\n",
            "event: content_block_start\n",
            "data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
            "event: content_block_delta\n",
            "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hi\"}}\n\n",
            "event: content_block_stop\n",
            "data: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
            "event: content_block_start\n",
            "data: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"read_file\"}}\n\n",
            "event: content_block_delta\n",
            "data: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"path\\\":\\\"a.txt\\\"}\"}}\n\n",
            "event: content_block_stop\n",
            "data: {\"type\":\"content_block_stop\",\"index\":1}\n\n",
            "event: message_delta\n",
            "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":15}}\n\n",
            "event: message_stop\n",
            "data: {\"type\":\"message_stop\"}\n\n"
        );
        let body: ByteStream = Box::pin(stream::iter(vec![Ok(Bytes::from_static(sse_payload.as_bytes()))]));
        let (tx, mut rx) = mpsc::channel(32);
        process_anthropic_sse(body, tx, Duration::from_secs(5), HashSet::new()).await;

        let mut saw_completed = false;
        let mut saw_tool_call = false;
        while let Some(evt) = rx.recv().await {
            match evt.unwrap() {
                ResponseEvent::OutputItemDone(ResponseItem::FunctionCall { name, arguments, call_id, .. }) => {
                    assert_eq!(name, "read_file");
                    assert_eq!(call_id, "toolu_1");
                    assert_eq!(arguments, "{\"path\":\"a.txt\"}");
                    saw_tool_call = true;
                }
                ResponseEvent::Completed { token_usage: Some(usage), end_turn, .. } => {
                    assert_eq!(usage.input_tokens, 130);
                    assert_eq!(usage.cached_input_tokens, 100);
                    assert_eq!(usage.cache_write_input_tokens, 20);
                    assert_eq!(usage.output_tokens, 15);
                    assert_eq!(end_turn, Some(false));
                    saw_completed = true;
                }
                _ => {}
            }
        }
        assert!(saw_tool_call);
        assert!(saw_completed);
    }

    #[tokio::test]
    async fn anthropic_sse_emits_stream_error_on_unexpected_eof() {
        let sse_payload = concat!(
            "event: message_start\n",
            "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_eof\",\"usage\":{\"input_tokens\":5}}}\n\n"
        );
        let body: ByteStream = Box::pin(stream::iter(vec![Ok(Bytes::from_static(sse_payload.as_bytes()))]));
        let (tx, mut rx) = mpsc::channel(16);
        process_anthropic_sse(body, tx, Duration::from_secs(5), HashSet::new()).await;

        let mut saw_eof_err = false;
        while let Some(evt) = rx.recv().await {
            if let Err(ApiError::Stream(msg)) = evt
                && msg.contains("unexpected EOF")
            {
                saw_eof_err = true;
            }
        }
        assert!(saw_eof_err);
    }

    #[tokio::test]
    async fn anthropic_client_retries_502_and_sends_api_key_headers() {
        use codex_client::ReqwestTransport;
        use codex_client::RetryConfig;
        use codex_http_client::ClientRouteClass;
        use codex_http_client::HttpClientFactory;
        use codex_http_client::OutboundProxyPolicy;
        use codex_http_client::RouteAwareClientPool;
        use std::sync::atomic::AtomicUsize;
        use std::sync::atomic::Ordering;
        use wiremock::Mock;
        use wiremock::MockServer;
        use wiremock::Respond;
        use wiremock::ResponseTemplate;
        use wiremock::matchers::header;
        use wiremock::matchers::method;
        use wiremock::matchers::path;

        struct TestAuth;
        impl AuthProvider for TestAuth {
            fn add_auth_headers(&self, headers: &mut HeaderMap) -> Result<(), crate::AuthError> {
                headers.insert(
                    http::header::AUTHORIZATION,
                    HeaderValue::from_static("Bearer sk-ant-test-key"),
                );
                Ok(())
            }
        }

        struct RetryThenSse(Arc<AtomicUsize>);
        impl Respond for RetryThenSse {
            fn respond(&self, _req: &wiremock::Request) -> ResponseTemplate {
                let attempt = self.0.fetch_add(1, Ordering::SeqCst);
                if attempt == 0 {
                    return ResponseTemplate::new(502).set_body_string("bad gateway");
                }
                let sse = concat!(
                    "event: message_start\n",
                    "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_retry\",\"usage\":{\"input_tokens\":4}}}\n\n",
                    "event: content_block_start\n",
                    "data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
                    "event: content_block_delta\n",
                    "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Recovered\"}}\n\n",
                    "event: content_block_stop\n",
                    "data: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
                    "event: message_delta\n",
                    "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n",
                    "event: message_stop\n",
                    "data: {\"type\":\"message_stop\"}\n\n"
                );
                ResponseTemplate::new(200)
                    .insert_header("content-type", "text/event-stream")
                    .set_body_string(sse)
            }
        }

        let server = MockServer::start().await;
        let attempts = Arc::new(AtomicUsize::new(0));
        Mock::given(method("POST"))
            .and(path("/v1/messages"))
            .and(header("x-api-key", "sk-ant-test-key"))
            .and(header("anthropic-version", "2023-06-01"))
            .respond_with(RetryThenSse(Arc::clone(&attempts)))
            .expect(2)
            .mount(&server)
            .await;

        let pool = RouteAwareClientPool::new_without_request_logging(
            HttpClientFactory::new(OutboundProxyPolicy::ReqwestDefault),
            ClientRouteClass::Api,
        )
        .with_legacy_custom_ca_fallback();
        let transport = ReqwestTransport::from_route_aware_client_pool(pool);
        let provider = Provider {
            name: "Anthropic".to_string(),
            base_url: server.uri(),
            query_params: None,
            headers: HeaderMap::new(),
            retry: RetryConfig {
                max_attempts: 3,
                base_delay: Duration::from_millis(10),
                retry_429: true,
                retry_5xx: true,
                retry_transport: true,
            },
            stream_idle_timeout: Duration::from_secs(5),
        };
        let client = AnthropicClient::new(transport, provider, Arc::new(TestAuth));
        let mut stream = client
            .stream_request(&sample_request(), 131_072, HeaderMap::new())
            .await
            .expect("stream after 502 retry");
        let mut text = String::new();
        while let Some(evt) = stream.next().await {
            if let Ok(ResponseEvent::OutputTextDelta(delta)) = evt {
                text.push_str(&delta);
            }
        }
        assert_eq!(attempts.load(Ordering::SeqCst), 2);
        assert_eq!(text, "Recovered");
    }
}
