//! Exercise pre-sampling compaction over local HTTP, including its ordering.
use codex_model_provider_info::WireApi;
use core_test_support::responses::ev_assistant_message;
use core_test_support::responses::ev_completed_with_tokens;
use core_test_support::responses::mount_sse_sequence;
use core_test_support::responses::sse;
use core_test_support::responses::start_mock_server;
use core_test_support::test_codex::test_codex;
use pretty_assertions::assert_eq;
use serde_json::json;

fn reply(id: &str, tokens: i64) -> String {
    sse(vec![
        ev_assistant_message(id, id),
        ev_completed_with_tokens(id, tokens),
    ])
}

async fn exercise(seed: bool, inject: bool, large: bool) -> anyhow::Result<()> {
    let server = start_mock_server().await;
    let compact = seed && !inject && large;
    let mut replies = vec![];
    if seed {
        replies.push(reply("first-answer", 2_000));
    }
    if compact {
        replies.push(reply("condensed-history", 300));
    }
    replies.push(reply("final-answer", 400));
    let requests = mount_sse_sequence(&server, replies).await;
    let test = test_codex()
        .with_config(|config| {
            config.model_provider.name = "Local gateway".into();
            config.model_provider.wire_api = WireApi::Responses;
            config.model_provider.env_key = None;
            config.model_provider.experimental_bearer_token = Some("local-test-key".into());
            config.model_provider.request_max_retries = Some(0);
            config.model_provider.stream_max_retries = Some(0);
            config.model_provider.supports_websockets = false;
            config.model_auto_compact_token_limit = Some(5_000);
            config.compact_prompt = Some("SUMMARIZE_PREVIOUS_ONLY".into());
        })
        .build(&server)
        .await?;
    if seed {
        test.submit_text_turn("earlier user turn").await?;
    }
    if inject {
        test.codex
            .inject_response_items_for_turn(vec![serde_json::from_value(json!({
                "type":"message","role":"developer",
                "content":[{"type":"input_text","text":"fresh-instruction"}]
            }))?])
            .await?;
    }
    let incoming = "word".repeat(if large { 6_000 } else { 4 });
    test.submit_text_turn(&incoming).await?;
    let posts = requests.requests();
    assert_eq!(
        posts.len(),
        1 + usize::from(seed) + usize::from(compact),
        "endpoints contacted: {:?}",
        server
            .received_requests()
            .await
            .unwrap()
            .iter()
            .map(|req| req.url.path())
            .collect::<Vec<_>>()
    );
    let final_post = posts.last().unwrap();
    assert!(final_post.message_input_texts("user").contains(&incoming));
    if compact {
        assert!(
            posts[1]
                .message_input_texts("user")
                .iter()
                .any(|s| s.contains("SUMMARIZE_PREVIOUS_ONLY"))
        );
        assert!(!posts[1].message_input_texts("user").contains(&incoming));
        assert!(
            final_post
                .message_input_texts("user")
                .iter()
                .any(|s| s.contains("condensed-history"))
        );
    }
    if inject {
        assert!(
            final_post
                .message_input_texts("developer")
                .iter()
                .any(|s| s == "fresh-instruction")
        );
    }
    Ok(())
}

fn run_exercise(seed: bool, inject: bool, large: bool) -> anyhow::Result<()> {
    let runtime = tokio::runtime::Builder::new_multi_thread()
        .worker_threads(2)
        .thread_stack_size(16 * 1024 * 1024)
        .enable_all()
        .build()?;
    let handle = std::thread::Builder::new()
        .stack_size(16 * 1024 * 1024)
        .spawn(move || runtime.block_on(Box::pin(exercise(seed, inject, large))))?;
    match handle.join() {
        Ok(result) => result,
        Err(payload) => std::panic::resume_unwind(payload),
    }
}

#[test]
fn pending_text_triggers_one_summary_before_sampling() -> anyhow::Result<()> {
    run_exercise(true, false, true)
}

#[test]
fn first_large_input_skips_empty_summary() -> anyhow::Result<()> {
    run_exercise(false, false, true)
}

#[test]
fn pending_instruction_stays_with_input() -> anyhow::Result<()> {
    run_exercise(true, true, true)
}

#[test]
fn short_followup_does_not_compact() -> anyhow::Result<()> {
    run_exercise(true, false, false)
}
