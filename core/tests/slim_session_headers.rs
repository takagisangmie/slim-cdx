use codex_model_provider_info::WireApi;
use core_test_support::responses::ev_assistant_message;
use core_test_support::responses::ev_completed;
use core_test_support::responses::ev_response_created;
use core_test_support::responses::mount_provider_sequence;
use core_test_support::responses::sse;
use core_test_support::responses::start_sse_server;
use core_test_support::test_codex::TestCodexBuilder;
use core_test_support::test_codex::test_codex;
use pretty_assertions::assert_eq;
use serde_json::json;

fn builder(api: WireApi) -> TestCodexBuilder {
    test_codex().with_config(move |config| {
        let provider = &mut config.model_provider;
        provider.wire_api = api;
        provider.env_key = None;
        provider.experimental_bearer_token = Some("mock-only".into());
        provider
            .http_headers
            .get_or_insert_with(Default::default)
            .insert("x-user-setting".into(), "preserved".into());
        provider.stream_max_retries = Some(0);
        provider.request_max_retries = Some(0);
    })
}

fn reply(api: WireApi, n: usize) -> String {
    let id = format!("resp_{n}");
    match api {
        WireApi::Responses => sse(vec![
            ev_response_created(&id),
            ev_assistant_message(&format!("msg_{n}"), "ok"),
            ev_completed(&id),
        ]),
        WireApi::Chat => {
            let chunk =
                json!({"id":id, "choices":[{"delta":{"content":"ok"}, "finish_reason":"stop"}]});
            format!("data: {chunk}\n\ndata: [DONE]\n\n")
        }
        WireApi::Anthropic => sse(vec![
            json!({"type":"message_start","message":{"id":id,"usage":{"input_tokens":1}}}),
            json!({"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}),
            json!({"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}),
            json!({"type":"content_block_stop","index":0}),
            json!({"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}),
            json!({"type":"message_stop","id":id}),
        ]),
    }
}

async fn check(api: WireApi, endpoint: &str) -> anyhow::Result<()> {
    let server = start_sse_server().await;
    mount_provider_sequence(&server, endpoint, (0..4).map(|n| reply(api, n)).collect()).await;
    let first = builder(api).build(&server).await?;
    let id = first.session_configured.session_id.to_string();
    first.submit_text_turn("first").await?;
    first.submit_text_turn("second").await?;
    let resumed = builder(api).restart(&server, &first).await?;
    resumed.submit_text_turn("after restart").await?;
    let fresh = builder(api).build(&server).await?;
    fresh.submit_text_turn("new thread").await?;
    let new_id = fresh.session_configured.session_id.to_string();
    assert_ne!(id, new_id);

    let requests = server.received_requests().await.unwrap();
    let posts: Vec<_> = requests
        .iter()
        .filter(|req| req.method == "POST" && req.url.path() == endpoint)
        .collect();
    assert_eq!(posts.len(), 4);
    for (req, expected) in posts.into_iter().zip([&id, &id, &id, &new_id]) {
        let headers = &req.headers;
        assert_eq!(headers.get_all("session-id").iter().count(), 1);
        assert_eq!(headers["session-id"].to_str()?, expected.as_str());
        assert_eq!(headers["x-user-setting"].to_str()?, "preserved");
        if api == WireApi::Responses {
            assert!(headers.contains_key("thread-id"));
        } else {
            for name in headers.keys().map(|key| key.as_str()) {
                assert!(
                    !name.starts_with("x-codex-")
                        && !name.starts_with("x-oai-")
                        && !matches!(
                            name,
                            "originator" | "thread-id" | "openai-beta" | "x-client-request-id"
                        ),
                    "unexpected {name} on {endpoint}"
                );
            }
        }
    }
    Ok(())
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn anthropic_session_headers() -> anyhow::Result<()> {
    check(WireApi::Anthropic, "/v1/messages").await
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn chat_session_headers() -> anyhow::Result<()> {
    check(WireApi::Chat, "/v1/chat/completions").await
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn responses_session_headers() -> anyhow::Result<()> {
    check(WireApi::Responses, "/v1/responses").await
}
