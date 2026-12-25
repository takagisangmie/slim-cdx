use codex_model_provider_info::WireApi;
use codex_protocol::protocol::EventMsg;
use core_test_support::responses::mount_messages_sequence;
use core_test_support::responses::start_mock_server;
use core_test_support::test_codex::test_codex;
use core_test_support::wait_for_event_with_timeout;
use pretty_assertions::assert_eq;
use serde_json::json;
use std::time::Duration;

fn stream(id: usize, stop: &str, text: &str) -> String {
    let mut events = vec![
        json!({"type":"message_start","message":{"id":format!("msg_{id}"),"usage":{"input_tokens":100}}}),
    ];
    if !text.is_empty() {
        events.extend([
            json!({"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}),
            json!({"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":text}}),
            json!({"type":"content_block_stop","index":0}),
        ]);
    }
    events.extend([
        json!({"type":"message_delta","delta":{"stop_reason":stop},"usage":{"output_tokens":16384}}),
        json!({"type":"message_stop"}),
    ]);
    events
        .iter()
        .map(|event| format!("data: {event}\n\n"))
        .collect()
}

async fn exercise(bodies: Vec<String>) -> anyhow::Result<(usize, Vec<String>, Option<String>)> {
    let server = start_mock_server().await;
    mount_messages_sequence(&server, bodies).await;
    let test = test_codex()
        .with_config(|config| {
            config.model_provider.wire_api = WireApi::Anthropic;
            config.model_provider.env_key = None;
            config.model_provider.experimental_bearer_token = Some("mock-only".into());
            config.model_provider.stream_max_retries = Some(0);
            config.model_provider.request_max_retries = Some(0);
            config.max_output_tokens = 16_384;
            config.model_context_window = Some(64_000);
        })
        .build(&server)
        .await?;
    test.start_text_turn("Check the work").await?;
    let mut warnings = 0;
    let mut errors = Vec::new();
    let done = wait_for_event_with_timeout(
        &test.codex,
        |event| {
            match event {
                EventMsg::Warning(w) if w.message.contains("max_tokens") => warnings += 1,
                EventMsg::Error(e) => errors.push(e.message.clone()),
                EventMsg::StreamError(e) => panic!("unexpected transport retry: {e:?}"),
                _ => {}
            }
            matches!(event, EventMsg::TurnComplete(_))
        },
        Duration::from_secs(30),
    )
    .await;
    let EventMsg::TurnComplete(done) = done else {
        unreachable!()
    };
    let expected_id = test.session_configured.session_id.to_string();
    for request in server.received_requests().await.unwrap() {
        if request.url.path() == "/v1/messages" {
            assert_eq!(request.headers["session-id"].to_str()?, expected_id.as_str());
        }
    }
    Ok((warnings, errors, done.last_agent_message))
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn max_tokens_can_recover_without_a_transport_retry() -> anyhow::Result<()> {
    let result = exercise(vec![
        stream(0, "max_tokens", ""),
        stream(1, "end_turn", "done"),
    ])
    .await?;
    assert_eq!(result, (1, Vec::new(), Some("done".to_string())));
    Ok(())
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn max_tokens_stops_after_two_continuations() -> anyhow::Result<()> {
    let (warnings, errors, _) =
        exercise((0..3).map(|i| stream(i, "max_tokens", "cut")).collect()).await?;
    assert_eq!(warnings, 2);
    assert_eq!(errors.len(), 1);
    assert!(errors[0].contains("max_tokens_truncated"), "{errors:?}");
    Ok(())
}
