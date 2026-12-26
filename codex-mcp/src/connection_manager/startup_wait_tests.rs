//! Exercise the binding directly. The slim build has no OpenTelemetry SDK.
#![cfg(test)]

use super::*;
use pretty_assertions::assert_eq;

#[tokio::test(start_paused = true)]
async fn capture_binding_waits_concurrently_for_server_startup() -> anyhow::Result<()> {
    let mut manager = McpConnectionSet::empty(/*prefix_mcp_tool_names*/ false);
    let fast_name = "fast-server";
    let slow_name = "team/slow.server:v1";
    let (fast, mut fast_started, release_fast) = create_gated_async_managed_client(
        create_test_managed_client(vec![create_test_tool(fast_name, "echo")]).await,
    );
    let (slow, mut slow_started, _hold_slow) =
        create_gated_async_managed_client(create_test_managed_client(vec![]).await);
    manager.insert_test_client(fast_name, fast);
    // Same-named registrations in different scopes must not block each other.
    manager.insert_test_client(slow_name, slow);
    let slow_key = McpServerKey::in_environment("private-environment", slow_name);
    let mut slow_view = manager
        .servers
        .remove(&McpServerKey::unscoped(slow_name))
        .unwrap();
    slow_view.metadata.server_key = slow_key.clone();
    manager.servers.insert(slow_key, slow_view);
    manager.insert_test_client(slow_name, create_ready_async_managed_client(vec![]).await);
    let home = tempdir()?;
    let manager = Arc::new(manager);
    let mut config = crate::mcp::tests::test_mcp_config(home.path().to_path_buf());
    let grace = Duration::from_millis(50);
    config.optional_mcp_startup_grace = grace;
    config.server_permissions.insert(
        McpServerKey::unscoped(fast_name),
        McpServerPermissions::Thread,
    );
    let required_plugins = HashSet::new();
    let mut capture = Box::pin(manager.capture_binding_with_metadata(
        Arc::new(config),
        /*plugins_available*/ false,
        /*required_servers*/ &[],
        &required_plugins,
    ));
    assert!(futures::poll!(&mut capture).is_pending());
    fast_started.try_recv()?;
    slow_started.try_recv()?;
    release_fast.send(()).expect("release fast startup");
    assert!(futures::poll!(&mut capture).is_pending());
    // The slow optional server must not keep the binding waiting past its grace period.
    tokio::time::advance(grace).await;
    let binding = capture.await;
    assert!(
        binding
            .prepare_call(&McpServerKey::unscoped(fast_name), "echo")
            .is_some()
    );

    assert!(
        binding
            .prepare_call(&McpServerKey::unscoped(slow_name), "echo")
            .is_none()
    );
    Ok(())
}

#[tokio::test]
async fn capture_binding_distinguishes_skipped_waits_and_startup_errors() -> anyhow::Result<()> {
    let mut manager = McpConnectionSet::empty(/*prefix_mcp_tool_names*/ false);
    let mut hidden = create_test_tool("complete", "app_only");
    hidden.tool.meta = Some(serde_json::from_value(serde_json::json!({
        "ui": {"visibility": ["app"]}
    }))?);
    manager.insert_test_client(
        "complete",
        create_ready_async_managed_client(vec![create_test_tool("complete", "echo"), hidden]).await,
    );

    let home = tempdir()?;
    let cache = create_codex_apps_tools_cache_context(
        home.path().to_path_buf(),
        /*account_id*/ None,
        /*chatgpt_user_id*/ None,
    );
    store_current_tools(
        &cache,
        vec![create_test_tool(CODEX_APPS_MCP_SERVER_NAME, "cached_tool")],
    );
    let (mut cached, _cached_started, _hold_cached) =
        create_gated_async_managed_client(create_test_managed_client(vec![]).await);
    cached.is_codex_apps_mcp_server = true;
    cached.codex_apps_tools_cache_context = Some(cache);
    manager.insert_test_client(CODEX_APPS_MCP_SERVER_NAME, cached);

    for (name, error) in [
        (
            "failed",
            StartupOutcomeError::Failed {
                error: "sensitive startup detail".to_string(),
                is_authentication_required: false,
                http_status: None,
                retryable_since: None,
                is_ema_authentication_required: false,
                shutdown: None,
            },
        ),
        ("cancelled", StartupOutcomeError::Cancelled),
    ] {
        let mut client = create_ready_async_managed_client(vec![]).await;
        client.startup_complete.store(false, Ordering::Release);
        client.client = futures::future::ready(Err(error)).boxed().shared();
        manager.insert_test_client(name, client);
    }

    let binding = capture_binding(&Arc::new(manager)).await;
    assert_eq!(binding.tools().len(), 2);
    assert!(
        binding
            .prepare_call(&McpServerKey::unscoped("complete"), "echo")
            .is_some()
    );
    // A cached tool is advertised before its gated transport can accept a call.
    let cached_key = McpServerKey::unscoped(CODEX_APPS_MCP_SERVER_NAME);
    assert!(
        binding
            .tools()
            .iter()
            .any(|info| { info.server_key == cached_key && info.tool.name == "cached_tool" })
    );
    assert!(binding.prepare_call(&cached_key, "cached_tool").is_none());
    for name in ["failed", "cancelled"] {
        assert!(
            binding
                .prepare_call(&McpServerKey::unscoped(name), "echo")
                .is_none()
        );
    }
    Ok(())
}

#[tokio::test]
async fn capture_binding_allows_interrupting_required_wait() -> anyhow::Result<()> {
    let mut manager = McpConnectionSet::empty(/*prefix_mcp_tool_names*/ false);
    let (client, _started, _hold) =
        create_gated_async_managed_client(create_test_managed_client(vec![]).await);
    let key = McpServerKey::unscoped("required");
    manager.insert_test_client(key.name(), client);
    manager.required_servers.push(key);
    let manager = Arc::new(manager);
    let mut capture = Box::pin(capture_binding(&manager));
    assert!(futures::poll!(&mut capture).is_pending());
    drop(capture);
    assert!(
        Arc::try_unwrap(manager).is_ok(),
        "cancelled wait retained its manager"
    );
    Ok(())
}
