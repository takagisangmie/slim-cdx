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
use codex_protocol::models::ReasoningItemContent;
use codex_protocol::models::ResponseItem;
use codex_protocol::protocol::TokenUsage;
use eventsource_stream::Eventsource;
use futures::StreamExt;
use http::HeaderMap;
use http::HeaderValue;
use http::Method;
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
    pub custom_tool_names: HashSet<String>,
}

pub fn build_chat_completions_request(
    request: &ResponsesApiRequest,
    max_tokens: i64,
) -> BuiltChatCompletionsRequest {
    let mut messages: Vec<Value> = Vec::new();
    let mut pending_tool_calls: Vec<Value> = Vec::new();
    let mut pending_assistant_text = String::new();

    let flush_assistant = |messages: &mut Vec<Value>,
                           pending_text: &mut String,
                           pending_calls: &mut Vec<Value>| {
        if pending_text.is_empty() && pending_calls.is_empty() {
            return;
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
        if !pending_calls.is_empty() {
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
                );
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
                arguments,
                call_id,
                ..
            } => {
                pending_tool_calls.push(json!({
                    "id": call_id,
                    "type": "function",
                    "function": {
                        "name": name,
                        "arguments": arguments,
                    }
                }));
            }
            ResponseItem::CustomToolCall {
                call_id,
                name,
                input,
                ..
            } => {
                let args = json!({ "input": input }).to_string();
                pending_tool_calls.push(json!({
                    "id": call_id,
                    "type": "function",
                    "function": {
                        "name": name,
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
                );
                messages.push(json!({
                    "role": "tool",
                    "tool_call_id": call_id.clone().unwrap_or_default(),
                    "content": tool_output_to_chat_content(output),
                }));
            }
            ResponseItem::CustomToolCallOutput {
                call_id, output, ..
            } => {
                flush_assistant(
                    &mut messages,
                    &mut pending_assistant_text,
                    &mut pending_tool_calls,
                );
                messages.push(json!({
                    "role": "tool",
                    "tool_call_id": call_id,
                    "content": tool_output_to_chat_content(output),
                }));
            }
            _ => {}
        }
    }
    flush_assistant(
        &mut messages,
        &mut pending_assistant_text,
        &mut pending_tool_calls,
    );

    let (tools, custom_tool_names) = convert_tools(request.tools.as_ref());
    let mut body = json!({
        "model": request.model,
        "messages": messages,
        "stream": true,
        "stream_options": { "include_usage": true },
        "max_tokens": max_tokens.max(1),
    });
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

    BuiltChatCompletionsRequest {
        body,
        custom_tool_names,
    }
}

fn tool_output_to_chat_content(output: &FunctionCallOutputPayload) -> String {
    match &output.body {
        FunctionCallOutputBody::Text(text) => text.clone(),
        FunctionCallOutputBody::ContentItems(items) => items
            .iter()
            .filter_map(|item| match item {
                FunctionCallOutputContentItem::InputText { text } => Some(text.as_str()),
                _ => None,
            })
            .collect::<Vec<_>>()
            .join("\n"),
    }
}

fn convert_tools(tools: Option<&crate::ResponsesApiTools>) -> (Vec<Value>, HashSet<String>) {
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
                out.push(json!({
                    "type": "function",
                    "function": {
                        "name": name,
                        "description": tool.get("description").and_then(Value::as_str).unwrap_or(""),
                        "parameters": tool.get("parameters").cloned().unwrap_or_else(|| json!({"type": "object", "properties": {}})),
                    }
                }));
            }
            "custom" => {
                let Some(name) = tool.get("name").and_then(Value::as_str) else {
                    continue;
                };
                custom_tool_names.insert(name.to_string());
                out.push(json!({
                    "type": "function",
                    "function": {
                        "name": name,
                        "description": tool.get("description").and_then(Value::as_str).unwrap_or(""),
                        "parameters": {
                            "type": "object",
                            "properties": {
                                "input": {
                                    "type": "string",
                                    "description": "Raw patch or tool input text"
                                }
                            },
                            "required": ["input"]
                        },
                    }
                }));
            }
            _ => {}
        }
    }
    (out, custom_tool_names)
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
            built.custom_tool_names,
        ))
    }
}

pub fn spawn_chat_completions_stream(
    stream_response: StreamResponse,
    idle_timeout: Duration,
    custom_tool_names: HashSet<String>,
) -> ResponseStream {
    let (tx_event, rx_event) = mpsc::channel::<Result<ResponseEvent, ApiError>>(1600);
    tokio::spawn(async move {
        process_chat_completions_sse(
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

pub async fn process_chat_completions_sse(
    mut body: ByteStream,
    tx_event: mpsc::Sender<Result<ResponseEvent, ApiError>>,
    idle_timeout: Duration,
    custom_tool_names: HashSet<String>,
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
            let msg = error
                .get("message")
                .and_then(Value::as_str)
                .unwrap_or("Chat stream error")
                .to_string();
            let _ = tx_event.send(Err(ApiError::Stream(msg))).await;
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

    if !reasoning_buf.is_empty()
        && tx_event
            .send(Ok(ResponseEvent::OutputItemDone(
                ResponseItem::Reasoning {
                    id: None,
                    summary: Vec::new(),
                    content: Some(vec![ReasoningItemContent::ReasoningText {
                        text: reasoning_buf,
                    }]),
                    encrypted_content: None,
                    internal_chat_message_metadata_passthrough: None,
                },
            )))
            .await
            .is_err()
    {
        return;
    }
    if !text_buf.is_empty()
        && tx_event
            .send(Ok(ResponseEvent::OutputItemDone(ResponseItem::Message {
                id: None,
                role: "assistant".to_string(),
                content: vec![ContentItem::OutputText {
                    text: text_buf,
                    annotations: None,
                    logprobs: None,
                }],
                phase: None,
                encrypted_content: None,
                status: None,
                internal_chat_message_metadata_passthrough: None,
            })))
            .await
            .is_err()
    {
        return;
    }
    for (index, acc) in tool_calls {
        let call_id = if acc.id.is_empty() {
            format!("call_{index}")
        } else {
            acc.id
        };
        let args = if acc.arguments.trim().is_empty() {
            "{}".to_string()
        } else {
            acc.arguments
        };
        let item = if custom_tool_names.contains(&acc.name) {
            let input = serde_json::from_str::<Value>(&args)
                .ok()
                .and_then(|v| v.get("input").and_then(Value::as_str).map(str::to_string))
                .unwrap_or(args);
            ResponseItem::CustomToolCall {
                encrypted_content: None,
                id: None,
                status: None,
                call_id,
                name: acc.name,
                namespace: None,
                input,
                internal_chat_message_metadata_passthrough: None,
            }
        } else {
            ResponseItem::FunctionCall {
                encrypted_content: None,
                status: None,
                id: None,
                name: acc.name,
                namespace: None,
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
        process_chat_completions_sse(body, tx, Duration::from_secs(5), HashSet::new()).await;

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
    async fn chat_sse_reports_unexpected_eof_when_truncated() {
        let sse_payload = "data: {\"id\":\"chat_1\",\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n";
        let body: ByteStream =
            Box::pin(stream::iter(vec![Ok(Bytes::from_static(sse_payload.as_bytes()))]));
        let (tx, mut rx) = mpsc::channel(16);
        process_chat_completions_sse(body, tx, Duration::from_secs(5), HashSet::new()).await;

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
}
