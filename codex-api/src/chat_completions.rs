//! OpenAI `/v1/chat/completions` request adapter and SSE stream translator.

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
use codex_protocol::models::ResponseItem;
use codex_protocol::protocol::TokenUsage;
use eventsource_stream::Eventsource;
use futures::StreamExt;
use http::HeaderMap;
use http::HeaderValue;
use http::Method;
use crate::wire_tools::WireToolMap;
use crate::wire_tools::convert_tools as convert_wire_tools;
use crate::wire_tools::extract_custom_tool_input;
use serde::Deserialize;
use serde_json::Value;
use serde_json::json;
use std::collections::BTreeMap;
use std::collections::HashSet;
use std::sync::Arc;
use std::time::Duration;
use tokio::sync::mpsc;
use tokio::time::timeout;

pub struct BuiltChatCompletionsRequest {
    pub body: Value,
    pub tool_map: WireToolMap,
}

pub fn build_chat_completions_request(
    request: &ResponsesApiRequest,
    max_tokens: i64,
) -> BuiltChatCompletionsRequest {
    let (wire_tools, tool_map) = convert_wire_tools(request.tools.as_ref());
    let has_tools = !wire_tools.is_empty();
    let mut messages: Vec<Value> = Vec::new();
    // Chat has no native reasoning.summary field. Keep the presentation
    // preference in the stable system prefix instead of sending unknown keys.
    if let Some(summary) = request.reasoning.as_ref().and_then(|r| r.summary) {
        messages.push(json!({"role": "system", "content": format!(
            "Rationale summary: {summary}. Use only a user-facing explanation, never private reasoning."
        )}));
    }
    let mut pending_tool_calls: Vec<Value> = Vec::new();
    let mut pending_assistant_text = String::new();
    let mut active_tool_call_ids: HashSet<String> = HashSet::new();

    let flush_assistant = |messages: &mut Vec<Value>,
                           pending_text: &mut String,
                           pending_calls: &mut Vec<Value>,
                           active_ids: &mut HashSet<String>| {
        if pending_text.is_empty() && pending_calls.is_empty() {
            return;
        }
        if !has_tools && !pending_calls.is_empty() {
            for call in std::mem::take(pending_calls) {
                let name = call
                    .pointer("/function/name")
                    .and_then(Value::as_str)
                    .unwrap_or("tool");
                let args = call
                    .pointer("/function/arguments")
                    .and_then(Value::as_str)
                    .unwrap_or("{}");
                if !pending_text.is_empty() {
                    pending_text.push('\n');
                }
                pending_text.push_str(&format!("[tool_call {name}]: {args}"));
            }
        }
        let mut msg = serde_json::Map::new();
        msg.insert("role".to_string(), Value::String("assistant".to_string()));
        if !pending_text.is_empty() {
            msg.insert(
                "content".to_string(),
                Value::String(std::mem::take(pending_text)),
            );
        } else {
            msg.insert("content".to_string(), Value::Null);
        }
        active_ids.clear();
        if !pending_calls.is_empty() {
            for call in pending_calls.iter() {
                if let Some(id) = call.get("id").and_then(Value::as_str)
                    && !id.is_empty()
                {
                    active_ids.insert(id.to_string());
                }
            }
            msg.insert(
                "tool_calls".to_string(),
                Value::Array(std::mem::take(pending_calls)),
            );
        }
        messages.push(Value::Object(msg));
    };

    for item in &request.input {
        match item {
            ResponseItem::Message { role, content, .. } => {
                if role == "assistant" {
                    for entry in content {
                        if let ContentItem::OutputText { text, .. }
                        | ContentItem::InputText { text } = entry
                        {
                            pending_assistant_text.push_str(text);
                        }
                    }
                    continue;
                }
                flush_assistant(
                    &mut messages,
                    &mut pending_assistant_text,
                    &mut pending_tool_calls,
                    &mut active_tool_call_ids,
                );
                active_tool_call_ids.clear();
                let chat_role = if role == "developer" || role == "system" {
                    "system"
                } else {
                    "user"
                };
                let mut parts: Vec<Value> = Vec::new();
                for entry in content {
                    match entry {
                        ContentItem::InputText { text } | ContentItem::OutputText { text, .. } => {
                            if !text.is_empty() {
                                parts.push(json!({ "type": "text", "text": text }));
                            }
                        }
                        ContentItem::InputImage { image, .. } => {
                            if let ImageReference::Inline { image_url } = image {
                                parts.push(json!({
                                    "type": "image_url",
                                    "image_url": { "url": image_url }
                                }));
                            }
                        }
                        ContentItem::InputAudio { .. } => {}
                    }
                }
                if !parts.is_empty() {
                    if parts.len() == 1 && parts[0].get("type").and_then(Value::as_str) == Some("text")
                    {
                        messages.push(json!({
                            "role": chat_role,
                            "content": parts[0]["text"].clone(),
                        }));
                    } else {
                        messages.push(json!({
                            "role": chat_role,
                            "content": parts,
                        }));
                    }
                }
            }
            ResponseItem::FunctionCall {
                name,
                namespace,
                arguments,
                call_id,
                ..
            } => {
                let wire_name = tool_map.encode_name(namespace.as_deref(), name);
                pending_tool_calls.push(json!({
                    "id": call_id,
                    "type": "function",
                    "function": {
                        "name": wire_name,
                        "arguments": arguments,
                    }
                }));
            }
            ResponseItem::CustomToolCall {
                call_id,
                name,
                namespace,
                input,
                ..
            } => {
                let wire_name = tool_map.encode_name(namespace.as_deref(), name);
                let args = json!({ "input": input }).to_string();
                pending_tool_calls.push(json!({
                    "id": call_id,
                    "type": "function",
                    "function": {
                        "name": wire_name,
                        "arguments": args,
                    }
                }));
            }
            ResponseItem::FunctionCallOutput {
                call_id, output, ..
            } => {
                flush_assistant(
                    &mut messages,
                    &mut pending_assistant_text,
                    &mut pending_tool_calls,
                    &mut active_tool_call_ids,
                );
                let id = call_id.clone().unwrap_or_default();
                push_chat_tool_output(&mut messages, &id, output, has_tools, &active_tool_call_ids);
            }
            ResponseItem::CustomToolCallOutput {
                call_id, output, ..
            } => {
                flush_assistant(
                    &mut messages,
                    &mut pending_assistant_text,
                    &mut pending_tool_calls,
                    &mut active_tool_call_ids,
                );
                push_chat_tool_output(
                    &mut messages,
                    call_id,
                    output,
                    has_tools,
                    &active_tool_call_ids,
                );
            }
            ResponseItem::ToolSearchCall {
                call_id: Some(call_id),
                execution,
                arguments,
                ..
            } if execution == "client" => {
                let wire_name = tool_map.encode_name(None, "tool_search");
                pending_tool_calls.push(json!({
                    "id": call_id,
                    "type": "function",
                    "function": {
                        "name": wire_name,
                        "arguments": arguments.to_string(),
                    }
                }));
            }
            ResponseItem::ToolSearchOutput {
                call_id: Some(call_id),
                execution,
                tools,
                ..
            } if execution == "client" => {
                flush_assistant(
                    &mut messages,
                    &mut pending_assistant_text,
                    &mut pending_tool_calls,
                    &mut active_tool_call_ids,
                );
                let text = serde_json::to_string(tools).unwrap_or_else(|_| "[]".to_string());
                let payload = FunctionCallOutputPayload::from_text(text);
                push_chat_tool_output(
                    &mut messages,
                    call_id,
                    &payload,
                    has_tools,
                    &active_tool_call_ids,
                );
            }
            _ => {}
        }
    }
    flush_assistant(
        &mut messages,
        &mut pending_assistant_text,
        &mut pending_tool_calls,
        &mut active_tool_call_ids,
    );

    let tools: Vec<Value> = wire_tools
        .into_iter()
        .map(|spec| {
            json!({
                "type": "function",
                "function": {
                    "name": spec.wire_name,
                    "description": spec.description,
                    "parameters": spec.input_schema,
                }
            })
        })
        .collect();
    let mut body = json!({
        "model": request.model,
        "messages": messages,
        "stream": true,
        "stream_options": { "include_usage": true },
        "max_tokens": max_tokens.max(1),
    });
    if let Some(effort) = request.reasoning.as_ref().and_then(|r| r.effort.as_ref()) {
        body["reasoning_effort"] = json!(effort);
    }
    if let Some(verbosity) = request.text.as_ref().and_then(|t| t.verbosity.as_ref()) {
        body["verbosity"] = json!(verbosity);
    }
    if let Some(tier) = &request.service_tier {
        body["service_tier"] = json!(tier);
    }
    if !tools.is_empty()
        && let Some(obj) = body.as_object_mut()
    {
        obj.insert("tools".to_string(), Value::Array(tools));
        obj.insert(
            "tool_choice".to_string(),
            Value::String(request.tool_choice.clone()),
        );
        obj.insert(
            "parallel_tool_calls".to_string(),
            Value::Bool(request.parallel_tool_calls),
        );
    }

    BuiltChatCompletionsRequest { body, tool_map }
}

fn push_chat_tool_output(
    messages: &mut Vec<Value>,
    call_id: &str,
    output: &FunctionCallOutputPayload,
    has_tools: bool,
    active_tool_call_ids: &HashSet<String>,
) {
    let (text, images) = tool_output_to_chat_parts(output);
    let can_emit_tool_role = has_tools && !call_id.is_empty() && active_tool_call_ids.contains(call_id);
    if can_emit_tool_role {
        let tool_text = if text.is_empty() && !images.is_empty() {
            "[image attached in following user message]".to_string()
        } else {
            text
        };
        messages.push(json!({
            "role": "tool",
            "tool_call_id": call_id,
            "content": tool_text,
        }));
        if !images.is_empty() {
            let parts: Vec<Value> = images
                .into_iter()
                .map(|url| json!({ "type": "image_url", "image_url": { "url": url } }))
                .collect();
            messages.push(json!({
                "role": "user",
                "content": parts,
            }));
        }
    } else {
        let fallback = format!("[tool_result({call_id})]: {text}");
        if images.is_empty() {
            messages.push(json!({
                "role": "user",
                "content": fallback,
            }));
        } else {
            let mut parts = vec![json!({ "type": "text", "text": fallback })];
            parts.extend(
                images
                    .into_iter()
                    .map(|url| json!({ "type": "image_url", "image_url": { "url": url } })),
            );
            messages.push(json!({
                "role": "user",
                "content": parts,
            }));
        }
    }
}

fn tool_output_to_chat_parts(output: &FunctionCallOutputPayload) -> (String, Vec<String>) {
    match &output.body {
        FunctionCallOutputBody::Text(text) => (text.clone(), Vec::new()),
        FunctionCallOutputBody::ContentItems(items) => {
            let mut text_parts = Vec::new();
            let mut images = Vec::new();
            for item in items {
                match item {
                    FunctionCallOutputContentItem::InputText { text } => {
                        text_parts.push(text.as_str());
                    }
                    FunctionCallOutputContentItem::InputImage { image, .. } => {
                        if let ImageReference::Inline { image_url } = image {
                            images.push(image_url.clone());
                        }
                    }
                    _ => {}
                }
            }
            (text_parts.join("\n"), images)
        }
    }
}

pub fn chat_completions_url(provider: &Provider) -> String {
    let base = provider.base_url.trim_end_matches('/');
    if base.ends_with("/chat/completions") {
        provider.url_for_path("")
    } else if base.ends_with("/v1") {
        provider.url_for_path("chat/completions")
    } else {
        provider.url_for_path("v1/chat/completions")
    }
}

pub struct ChatCompletionsClient<T: HttpTransport> {
    transport: T,
    provider: Provider,
    auth: Arc<dyn AuthProvider>,
}

impl<T: HttpTransport> ChatCompletionsClient<T> {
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
        let built = build_chat_completions_request(request, max_tokens);
        let url = chat_completions_url(&self.provider);
        let mut base_headers = self.provider.headers.clone();
        base_headers.extend(extra_headers);
        base_headers.insert(
            http::header::CONTENT_TYPE,
            HeaderValue::from_static("application/json"),
        );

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
            body: Some(codex_client::RequestBody::Json(built.body.clone())),
            compression: RequestCompression::None,
            timeout: None,
            response_body_limit_bytes: None,
        };

        let stream_response: StreamResponse = run_with_retry(policy, make_req, |req, _| async {
            let authed = self.auth.apply_auth(req).await.map_err(TransportError::from)?;
            self.transport.stream(authed).await
        })
        .await
        .map_err(ApiError::Transport)?;

        Ok(spawn_chat_completions_stream(
            stream_response,
            self.provider.stream_idle_timeout,
            built.tool_map,
        ))
    }
}

pub fn spawn_chat_completions_stream(
    stream_response: StreamResponse,
    idle_timeout: Duration,
    tool_map: WireToolMap,
) -> ResponseStream {
    let (tx_event, rx_event) = mpsc::channel::<Result<ResponseEvent, ApiError>>(1600);
    tokio::spawn(async move {
        process_chat_completions_sse(stream_response.bytes, tx_event, idle_timeout, tool_map)
            .await;
    });
    ResponseStream {
        routing_affinity: None,
        rx_event,
        upstream_request_id: None,
        interrupt: None,
    }
}

#[derive(Default)]
struct AccumulatedToolCall {
    id: String,
    name: String,
    arguments: String,
}

#[derive(Debug, Deserialize)]
struct ChatSseChunk {
    #[serde(default)]
    id: Option<String>,
    #[serde(default)]
    choices: Vec<Value>,
    #[serde(default)]
    usage: Option<Value>,
    #[serde(default)]
    error: Option<Value>,
}

fn map_chat_sse_error(error: &Value) -> ApiError {
    let err_type = error
        .get("type")
        .and_then(Value::as_str)
        .unwrap_or_default();
    let code = error
        .get("code")
        .and_then(Value::as_str)
        .unwrap_or_default();
    let msg = error
        .get("message")
        .and_then(Value::as_str)
        .unwrap_or("Chat stream error")
        .to_string();

    if code == "context_length_exceeded"
        || msg.contains("context_length_exceeded")
        || msg.contains("maximum context length")
        || msg.contains("prompt is too long")
    {
        return ApiError::ContextWindowExceeded;
    }
    if code == "insufficient_quota" {
        return ApiError::QuotaExceeded;
    }
    if code == "rate_limit_exceeded" || err_type == "rate_limit_error" {
        return ApiError::RateLimitExceeded {
            message: msg,
            retry_after: None,
        };
    }
    if matches!(
        err_type,
        "invalid_request_error" | "authentication_error" | "permission_error" | "not_found_error"
    ) {
        return ApiError::InvalidRequest { message: msg };
    }
    if matches!(err_type, "server_error" | "overloaded_error") {
        return ApiError::Retryable {
            message: msg,
            retry_after: None,
        };
    }
    ApiError::Stream(msg)
}

pub async fn process_chat_completions_sse(
    mut body: ByteStream,
    tx_event: mpsc::Sender<Result<ResponseEvent, ApiError>>,
    idle_timeout: Duration,
    tool_map: WireToolMap,
) {
    let mut stream = (&mut body).eventsource();
    let mut response_id = String::new();
    let mut created_sent = false;
    let mut text_buf = String::new();
    let mut reasoning_buf = String::new();
    let mut tool_calls: BTreeMap<usize, AccumulatedToolCall> = BTreeMap::new();
    let mut finish_reason: Option<String> = None;
    let mut token_usage: Option<TokenUsage> = None;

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
                    .send(Err(ApiError::Stream(format!("Chat SSE error: {err}"))))
                    .await;
                return;
            }
            Ok(None) => {
                if finish_reason.is_none() {
                    let _ = tx_event
                        .send(Err(ApiError::Stream(
                            "unexpected EOF: chat stream closed before [DONE]".into(),
                        )))
                        .await;
                    return;
                }
                break;
            }
            Err(_) => {
                let _ = tx_event
                    .send(Err(ApiError::Stream(
                        "idle timeout waiting for chat SSE".into(),
                    )))
                    .await;
                return;
            }
        };

        let raw = sse.data.trim();
        if raw.is_empty() {
            continue;
        }
        if raw == "[DONE]" {
            break;
        }
        let Ok(chunk) = serde_json::from_str::<ChatSseChunk>(raw) else {
            continue;
        };
        if let Some(error) = chunk.error {
            let _ = tx_event.send(Err(map_chat_sse_error(&error))).await;
            return;
        }
        if let Some(id) = chunk.id
            && response_id.is_empty()
        {
            response_id = id;
        }
        if !created_sent {
            created_sent = true;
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
        if let Some(usage) = chunk.usage {
            let input_tokens = usage
                .get("prompt_tokens")
                .and_then(Value::as_i64)
                .unwrap_or(0);
            let cached_input_tokens = usage
                .pointer("/prompt_tokens_details/cached_tokens")
                .and_then(Value::as_i64)
                .unwrap_or(0);
            let output_tokens = usage
                .get("completion_tokens")
                .and_then(Value::as_i64)
                .unwrap_or(0);
            let reasoning_output_tokens = usage
                .pointer("/completion_tokens_details/reasoning_tokens")
                .and_then(Value::as_i64)
                .unwrap_or(0);
            let total_tokens = usage
                .get("total_tokens")
                .and_then(Value::as_i64)
                .unwrap_or(input_tokens + output_tokens);
            token_usage = Some(TokenUsage {
                input_tokens,
                cached_input_tokens,
                cache_write_input_tokens: 0,
                output_tokens,
                reasoning_output_tokens,
                total_tokens,
                codex_rollout_budget_units: None,
            });
        }
        for choice in chunk.choices {
            if let Some(fr) = choice.get("finish_reason").and_then(Value::as_str) {
                finish_reason = Some(fr.to_string());
            }
            let Some(delta) = choice.get("delta") else {
                continue;
            };
            if let Some(reasoning) = delta
                .get("reasoning_content")
                .or_else(|| delta.get("reasoning"))
                .and_then(Value::as_str)
                && !reasoning.is_empty()
            {
                if !text_buf.is_empty()
                    && tx_event.send(Ok(ResponseEvent::OutputItemDone(
                        crate::common::assistant_text(std::mem::take(&mut text_buf)),
                    ))).await.is_err()
                {
                    return;
                }
                if reasoning_buf.is_empty()
                    && tx_event.send(Ok(ResponseEvent::OutputItemAdded(
                        crate::common::assistant_reasoning(String::new()),
                    ))).await.is_err()
                {
                    return;
                }
                reasoning_buf.push_str(reasoning);
                if tx_event
                    .send(Ok(ResponseEvent::ReasoningContentDelta {
                        delta: reasoning.to_string(),
                        content_index: 0,
                    }))
                    .await
                    .is_err()
                {
                    return;
                }
            }
            if let Some(content) = delta.get("content").and_then(Value::as_str)
                && !content.is_empty()
            {
                if !reasoning_buf.is_empty()
                    && tx_event.send(Ok(ResponseEvent::OutputItemDone(
                        crate::common::assistant_reasoning(std::mem::take(&mut reasoning_buf)),
                    ))).await.is_err()
                {
                    return;
                }
                if text_buf.is_empty()
                    && tx_event.send(Ok(ResponseEvent::OutputItemAdded(
                        crate::common::assistant_text(String::new()),
                    ))).await.is_err()
                {
                    return;
                }
                text_buf.push_str(content);
                if tx_event
                    .send(Ok(ResponseEvent::OutputTextDelta(content.to_string())))
                    .await
                    .is_err()
                {
                    return;
                }
            }
            if let Some(calls) = delta.get("tool_calls").and_then(Value::as_array) {
                for call in calls {
                    let index = call.get("index").and_then(Value::as_u64).unwrap_or(0) as usize;
                    let acc = tool_calls.entry(index).or_default();
                    if let Some(id) = call.get("id").and_then(Value::as_str)
                        && !id.is_empty()
                    {
                        acc.id = id.to_string();
                    }
                    if let Some(func) = call.get("function") {
                        if let Some(name) = func.get("name").and_then(Value::as_str)
                            && !name.is_empty()
                        {
                            acc.name = name.to_string();
                        }
                        if let Some(args) = func.get("arguments").and_then(Value::as_str)
                            && !args.is_empty()
                        {
                            acc.arguments.push_str(args);
                            let call_id = if acc.id.is_empty() {
                                format!("call_{index}")
                            } else {
                                acc.id.clone()
                            };
                            if tx_event
                                .send(Ok(ResponseEvent::ToolCallInputDelta {
                                    item_id: call_id.clone(),
                                    call_id: Some(call_id),
                                    delta: args.to_string(),
                                }))
                                .await
                                .is_err()
                            {
                                return;
                            }
                        }
                    }
                }
            }
        }
    }

    let last_item = if !reasoning_buf.is_empty() {
        Some(crate::common::assistant_reasoning(reasoning_buf))
    } else if !text_buf.is_empty() {
        Some(crate::common::assistant_text(text_buf))
    } else {
        None
    };
    if let Some(item) = last_item
        && tx_event.send(Ok(ResponseEvent::OutputItemDone(item))).await.is_err()
    {
        return;
    }
    if matches!(finish_reason.as_deref(), Some("length" | "max_tokens" | "max_output_tokens")) {
        let _ = tx_event
            .send(Err(ApiError::output_limit(response_id, token_usage)))
            .await;
        return;
    }
    if tool_calls.values().any(|call| {
        call.name.is_empty()
            || !matches!(serde_json::from_str::<Value>(&call.arguments), Ok(Value::Object(_)))
    }) {
        let _ = tx_event.send(Err(ApiError::InvalidRequest {
            message: "Incomplete Chat tool batch; no tools were run".to_string(),
        })).await;
        return;
    }
    for (index, acc) in tool_calls {
        let call_id = if acc.id.is_empty() {
            format!("call_{index}")
        } else {
            acc.id
        };
        let args = acc.arguments;
        let (namespace, name) = tool_map.decode_name(&acc.name);
        let item = if tool_map.is_tool_search(&acc.name) {
            let arguments =
                serde_json::from_str::<Value>(&args).unwrap_or_else(|_| json!({ "query": args }));
            ResponseItem::ToolSearchCall {
                encrypted_content: None,
                id: None,
                status: None,
                call_id: Some(call_id),
                execution: "client".to_string(),
                arguments,
                internal_chat_message_metadata_passthrough: None,
            }
        } else if tool_map.is_custom(&acc.name) {
            let input = extract_custom_tool_input(&args);
            ResponseItem::CustomToolCall {
                encrypted_content: None,
                id: None,
                status: None,
                call_id,
                name,
                namespace,
                input,
                internal_chat_message_metadata_passthrough: None,
            }
        } else {
            ResponseItem::FunctionCall {
                encrypted_content: None,
                status: None,
                id: None,
                name,
                namespace,
                arguments: args,
                encrypted_function_args: None,
                call_id,
                internal_chat_message_metadata_passthrough: None,
            }
        };
        if tx_event
            .send(Ok(ResponseEvent::OutputItemDone(item)))
            .await
            .is_err()
        {
            return;
        }
    }

    let end_turn = Some(finish_reason.as_deref() != Some("tool_calls"));
    let _ = tx_event
        .send(Ok(ResponseEvent::Completed {
            response_id,
            engine_timing: None,
            token_usage,
            usage_metadata: None,
            reasoning_removals: None,
            end_turn,
        }))
        .await;
}

#[cfg(test)]
mod tests {
    use super::*;
    use bytes::Bytes;
    use futures::stream;
    use pretty_assertions::assert_eq;

    #[tokio::test]
    async fn chat_sse_streams_text_tool_calls_and_eof() {
        let sse_payload = concat!(
            "data: {\"id\":\"chat_1\",\"choices\":[{\"delta\":{\"content\":\"OK\"}}]}\n\n",
            "data: {\"id\":\"chat_1\",\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"shell\",\"arguments\":\"{\\\"cmd\\\":\\\"echo 1\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n",
            "data: [DONE]\n\n"
        );
        let body: ByteStream =
            Box::pin(stream::iter(vec![Ok(Bytes::from_static(sse_payload.as_bytes()))]));
        let (tx, mut rx) = mpsc::channel(16);
        process_chat_completions_sse(body, tx, Duration::from_secs(5), WireToolMap::default()).await;

        let mut got_tool = false;
        let mut got_completed = false;
        while let Some(evt) = rx.recv().await {
            match evt.unwrap() {
                ResponseEvent::OutputItemDone(ResponseItem::FunctionCall { name, call_id, .. }) => {
                    assert_eq!(name, "shell");
                    assert_eq!(call_id, "call_1");
                    got_tool = true;
                }
                ResponseEvent::Completed { token_usage: Some(usage), end_turn, .. } => {
                    assert_eq!(usage.total_tokens, 15);
                    assert_eq!(end_turn, Some(false));
                    got_completed = true;
                }
                _ => {}
            }
        }
        assert!(got_tool);
        assert!(got_completed);
    }

    #[tokio::test]
    async fn chat_length_is_not_a_completed_turn() {
        let data = concat!(
            "data: {\"id\":\"chat_limit\",\"choices\":[{\"delta\":{\"content\":\"partial\"},\"finish_reason\":\"length\"}]}\n\n",
            "data: [DONE]\n\n"
        );
        let body: ByteStream = Box::pin(stream::iter([Ok(Bytes::from_static(data.as_bytes()))]));
        let (tx, mut rx) = mpsc::channel(16);
        process_chat_completions_sse(body, tx, Duration::from_secs(5), WireToolMap::default()).await;
        let mut incomplete = false;
        while let Some(event) = rx.recv().await {
            match event {
                Err(ApiError::ResponseIncomplete(err)) => incomplete = err.reason == "max_tokens",
                Ok(ResponseEvent::Completed { .. }) | Err(_) => panic!("unexpected termination"),
                _ => {}
            }
        }
        assert!(incomplete);
    }

    #[tokio::test]
    async fn chat_sse_reports_unexpected_eof_when_truncated() {
        let sse_payload = "data: {\"id\":\"chat_1\",\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n";
        let body: ByteStream =
            Box::pin(stream::iter(vec![Ok(Bytes::from_static(sse_payload.as_bytes()))]));
        let (tx, mut rx) = mpsc::channel(16);
        process_chat_completions_sse(body, tx, Duration::from_secs(5), WireToolMap::default()).await;

        let mut got_eof = false;
        while let Some(evt) = rx.recv().await {
            if let Err(ApiError::Stream(msg)) = evt
                && msg.contains("unexpected EOF")
            {
                got_eof = true;
            }
        }
        assert!(got_eof);
    }

    #[tokio::test]
    async fn chat_flattens_namespace_tools_and_restores_namespace_on_sse() {
        let tools_raw: Arc<serde_json::value::RawValue> = serde_json::value::to_raw_value(&json!([
            {
                "type": "namespace",
                "name": "multi_agent_v1",
                "description": "Multi-agent orchestration",
                "tools": [
                    {
                        "type": "function",
                        "name": "spawn_agent",
                        "description": "Spawn a subagent",
                        "parameters": { "type": "object", "properties": { "message": { "type": "string" } } }
                    }
                ]
            },
            {
                "type": "custom",
                "name": "apply_patch",
                "description": "Apply a patch. This is a FREEFORM tool, so do not wrap the patch in JSON.",
                "format": { "type": "grammar", "syntax": "lark", "definition": "start: /.+/" }
            }
        ]))
        .expect("tools json")
        .into();

        let req = ResponsesApiRequest {
            model: "gpt-4.1".to_string(),
            stream: true,
            service_tier: None,
            input: vec![
                ResponseItem::Message {
                    id: None,
                    role: "developer".to_string(),
                    content: vec![ContentItem::InputText {
                        text: "sys".to_string(),
                    }],
                    phase: None,
                    encrypted_content: None,
                    status: None,
                    internal_chat_message_metadata_passthrough: None,
                },
                ResponseItem::FunctionCall {
                    id: None,
                    call_id: "c1".to_string(),
                    namespace: Some("multi_agent_v1".to_string()),
                    name: "spawn_agent".to_string(),
                    arguments: "{\"message\":\"hi\"}".to_string(),
                    status: None,
                    encrypted_content: None,
                    encrypted_function_args: None,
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
        };

        let built = build_chat_completions_request(&req, 4096);
        let wire_tools = built.body["tools"].as_array().expect("tools array");
        assert_eq!(wire_tools.len(), 2);
        assert_eq!(
            wire_tools[0]["function"]["name"],
            "multi_agent_v1__spawn_agent"
        );
        assert_eq!(wire_tools[1]["function"]["name"], "apply_patch");
        let patch_desc = wire_tools[1]["function"]["description"]
            .as_str()
            .expect("desc");
        assert!(!patch_desc.contains("do not wrap the patch in JSON"));
        assert!(patch_desc.contains("start: /.+/"));

        let msgs = built.body["messages"].as_array().expect("messages");
        assert_eq!(
            msgs[1]["tool_calls"][0]["function"]["name"],
            "multi_agent_v1__spawn_agent"
        );

        let sse_payload = concat!(
            "data: {\"id\":\"chat_2\",\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_ns\",\"function\":{\"name\":\"multi_agent_v1__spawn_agent\",\"arguments\":\"{\\\"message\\\":\\\"go\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n",
            "data: [DONE]\n\n"
        );
        let body: ByteStream =
            Box::pin(stream::iter(vec![Ok(Bytes::from_static(sse_payload.as_bytes()))]));
        let (tx, mut rx) = mpsc::channel(16);
        process_chat_completions_sse(body, tx, Duration::from_secs(5), built.tool_map).await;

        let mut restored = None;
        while let Some(evt) = rx.recv().await {
            if let Ok(ResponseEvent::OutputItemDone(ResponseItem::FunctionCall {
                namespace,
                name,
                ..
            })) = evt
            {
                restored = Some((namespace, name));
            }
        }
        assert_eq!(
            restored,
            Some((Some("multi_agent_v1".to_string()), "spawn_agent".to_string()))
        );
    }

    #[test]
    fn chat_preserves_multimodal_tool_output_and_strips_orphan_tools() {
        let req = ResponsesApiRequest {
            model: "gpt-4.1".to_string(),
            stream: true,
            service_tier: None,
            input: vec![
                ResponseItem::Message {
                    id: None,
                    role: "developer".to_string(),
                    content: vec![ContentItem::InputText {
                        text: "sys".to_string(),
                    }],
                    phase: None,
                    encrypted_content: None,
                    status: None,
                    internal_chat_message_metadata_passthrough: None,
                },
                ResponseItem::FunctionCallOutput {
                    id: None,
                    call_id: Some("orphan_1".to_string()),
                    name: None,
                    namespace: None,
                    output: FunctionCallOutputPayload {
                        body: FunctionCallOutputBody::Text("stale".to_string()),
                        success: Some(true),
                    },
                    internal_chat_message_metadata_passthrough: None,
                },
                ResponseItem::FunctionCall {
                    id: None,
                    call_id: "call_img".to_string(),
                    namespace: None,
                    name: "view_image".to_string(),
                    arguments: "{\"path\":\"a.png\"}".to_string(),
                    status: None,
                    encrypted_content: None,
                    encrypted_function_args: None,
                    internal_chat_message_metadata_passthrough: None,
                },
                ResponseItem::FunctionCallOutput {
                    id: None,
                    call_id: Some("call_img".to_string()),
                    name: None,
                    namespace: None,
                    output: FunctionCallOutputPayload {
                        body: FunctionCallOutputBody::ContentItems(vec![
                            FunctionCallOutputContentItem::InputText {
                                text: "image loaded".to_string(),
                            },
                            FunctionCallOutputContentItem::InputImage {
                                image: ImageReference::Inline {
                                    image_url: "data:image/png;base64,iVBOR".to_string(),
                                },
                                detail: None,
                            },
                        ]),
                        success: Some(true),
                    },
                    internal_chat_message_metadata_passthrough: None,
                },
            ],
            tools: None,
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
        };

        // Even with tools=None (compaction), no orphan tool output or raw tool_call without tools is emitted.
        let compaction_built = build_chat_completions_request(&req, 1024);
        let compaction_msgs = compaction_built.body["messages"].as_array().expect("messages");
        assert!(compaction_msgs.iter().all(|m| m["role"] != "tool"));

        // With tools present, active call_img stays paired and preserves InputImage content part.
        let tools_raw: Arc<serde_json::value::RawValue> = serde_json::value::to_raw_value(&json!([
            {
                "type": "function",
                "name": "view_image",
                "description": "View image",
                "parameters": { "type": "object", "properties": {} }
            }
        ]))
        .expect("tools")
        .into();
        let with_tools_req = ResponsesApiRequest {
            tools: Some(tools_raw.into()),
            ..req
        };
        let built = build_chat_completions_request(&with_tools_req, 1024);
        let msgs = built.body["messages"].as_array().expect("messages");
        assert!(!msgs.iter().any(|m| m["tool_call_id"] == "orphan_1"));
        let tool_pos = msgs
            .iter()
            .position(|m| m["tool_call_id"] == "call_img")
            .expect("paired tool_msg");
        assert_eq!(msgs[tool_pos]["content"], "image loaded");
        let img_msg = &msgs[tool_pos + 1];
        assert_eq!(img_msg["role"], "user");
        let parts = img_msg["content"].as_array().expect("multimodal image parts");
        assert_eq!(parts[0]["type"], "image_url");
        assert_eq!(parts[0]["image_url"]["url"], "data:image/png;base64,iVBOR");
    }

    #[tokio::test]
    async fn chat_sse_maps_invalid_request_error_non_retryable() {
        let sse_payload = "data: {\"error\":{\"type\":\"invalid_request_error\",\"message\":\"bad schema\"}}\n\n";
        let body: ByteStream =
            Box::pin(stream::iter(vec![Ok(Bytes::from_static(sse_payload.as_bytes()))]));
        let (tx, mut rx) = mpsc::channel(4);
        process_chat_completions_sse(body, tx, Duration::from_secs(5), WireToolMap::default())
            .await;

        let evt = rx.recv().await.expect("error event");
        assert!(matches!(evt, Err(ApiError::InvalidRequest { .. })));
    }

    #[tokio::test]
    async fn chat_supports_client_tool_search_roundtrip() {
        let tools_raw: Arc<serde_json::value::RawValue> = serde_json::value::to_raw_value(&json!([
            {
                "type": "tool_search",
                "execution": "client",
                "description": "Search deferred tools",
                "parameters": {
                    "type": "object",
                    "properties": { "query": { "type": "string" } },
                    "required": ["query"]
                }
            }
        ]))
        .expect("tools")
        .into();

        let req = ResponsesApiRequest {
            model: "gpt-4.1".to_string(),
            stream: true,
            service_tier: None,
            input: vec![
                ResponseItem::ToolSearchCall {
                    encrypted_content: None,
                    id: None,
                    status: None,
                    call_id: Some("search_0".to_string()),
                    execution: "client".to_string(),
                    arguments: json!({ "query": "mcp" }),
                    internal_chat_message_metadata_passthrough: None,
                },
                ResponseItem::ToolSearchOutput {
                    id: None,
                    call_id: Some("search_0".to_string()),
                    status: "completed".to_string(),
                    execution: "client".to_string(),
                    tools: vec![json!({ "name": "mcp__demo__ping" })],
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
        };

        let built = build_chat_completions_request(&req, 4096);
        assert_eq!(built.body["tools"][0]["function"]["name"], "tool_search");
        assert!(built.tool_map.is_tool_search("tool_search"));

        let sse_payload = concat!(
            "data: {\"id\":\"chat_ts\",\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_ts\",\"function\":{\"name\":\"tool_search\",\"arguments\":\"{\\\"query\\\":\\\"git\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n",
            "data: [DONE]\n\n"
        );
        let body: ByteStream =
            Box::pin(stream::iter(vec![Ok(Bytes::from_static(sse_payload.as_bytes()))]));
        let (tx, mut rx) = mpsc::channel(16);
        process_chat_completions_sse(body, tx, Duration::from_secs(5), built.tool_map).await;

        let mut got_search_call = false;
        while let Some(evt) = rx.recv().await {
            if let Ok(ResponseEvent::OutputItemDone(ResponseItem::ToolSearchCall {
                call_id,
                execution,
                arguments,
                ..
            })) = evt
            {
                assert_eq!(call_id.as_deref(), Some("call_ts"));
                assert_eq!(execution, "client");
                assert_eq!(arguments["query"], "git");
                got_search_call = true;
            }
        }
        assert!(got_search_call);
    }
}
