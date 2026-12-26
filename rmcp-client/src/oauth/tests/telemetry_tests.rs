//! Storage policy and pinned-store operations must not register a telemetry exporter.

use super::persistor_tests::authorization_manager_for;
use super::persistor_tests::test_context;
use super::*;
use codex_otel::auth_storage::AuthStorageOriginator;
use pretty_assertions::assert_eq;

#[test]
fn policy_and_pinned_operations_keep_storage_local() -> Result<()> {
    if isolated_process()? {
        return Ok(());
    }
    let _env = TempCodexHome::new();
    keyring::set_default_credential_builder(keyring::mock::default_credential_builder());
    let metrics = test_metrics()?;
    let store = MockKeyringStore::default();
    let tokens = sample_tokens();
    let key = compute_store_key(&tokens.server_name, &tokens.url)?;
    store.set_error(
        &key,
        KeyringError::PlatformFailure(std::io::Error::from(std::io::ErrorKind::Unsupported).into()),
    );
    save_oauth_tokens_with_keyring_with_fallback_to_file(
        &store,
        AuthKeyringBackendKind::Direct,
        &tokens.server_name,
        &tokens,
    )?;
    store.save(KEYRING_SERVICE, &key, &serde_json::to_string(&tokens)?)?;
    let resolved = AuthStorageOriginator::from_client_name("codex_vscode")
        .sync_scope(|| {
            resolve_oauth_tokens_from_store_policy(
                &store,
                &tokens.server_name,
                &tokens.url,
                OAuthCredentialsStoreMode::Auto,
                AuthKeyringBackendKind::Direct,
            )
        })?
        .unwrap();
    let snapshot = StoredOAuthCredentialSnapshot::new(resolved.tokens, resolved.store);
    store.set_error(
        &key,
        KeyringError::PlatformFailure(std::io::Error::from(std::io::ErrorKind::TimedOut).into()),
    );
    // Pinned operations retain the original Auto policy and client on another thread.
    std::thread::scope(|scope| {
        scope
            .spawn(|| {
                // The SDK mock is empty and pinned reload must not fall back to the file.
                assert_eq!(
                    snapshot.reload(
                        &tokens.server_name,
                        &tokens.url,
                        OAuthCredentialsStoreMode::Auto,
                        AuthKeyringBackendKind::Direct,
                    )?,
                    None
                );
                assert!(
                    resolved
                        .store
                        .save(&store, &tokens.server_name, &tokens)
                        .is_err()
                );
                Ok::<_, anyhow::Error>(())
            })
            .join()
            .unwrap()
    })?;
    assert_no_export(&metrics)?;
    metrics.shutdown()?;
    Ok(())
}

fn isolated_process() -> Result<bool> {
    if std::env::var_os("CODEX_AUTH_STORAGE_TEST_CHILD").is_none() {
        let output = std::process::Command::new(std::env::current_exe()?)
            .args([
                "--exact",
                std::thread::current().name().unwrap(),
                "--nocapture",
            ])
            .env("CODEX_AUTH_STORAGE_TEST_CHILD", "1")
            .output()?;
        assert!(
            output.status.success(),
            "{}{}",
            String::from_utf8_lossy(&output.stdout),
            String::from_utf8_lossy(&output.stderr)
        );
        return Ok(true);
    }
    Ok(false)
}

fn assert_no_export(metrics: &codex_otel::MetricsClient) -> Result<()> {
    // The slim snapshot is an empty unit struct even after storage activity.
    let codex_otel::ResourceMetrics = metrics.snapshot()?;
    assert!(codex_otel::global().is_none());
    assert!(codex_otel::global_statsig_metrics_settings().is_none());
    Ok(())
}

fn test_metrics() -> Result<codex_otel::MetricsClient> {
    Ok(codex_otel::install_global_metrics(
        codex_otel::MetricsClient::new(
            codex_otel::MetricsConfig::in_memory("test", "test", "1", Default::default())
                .with_runtime_reader(),
        )?,
    ))
}

#[test]
fn cleanup_failure_retains_policy_and_remains_best_effort() -> Result<()> {
    if isolated_process()? {
        return Ok(());
    }
    let _env = TempCodexHome::new();
    let metrics = test_metrics()?;
    let tokens = sample_tokens();
    let key = compute_store_key(&tokens.server_name, &tokens.url)?;
    std::fs::write(fallback_file_path()?, "{")?;
    AuthStorageOriginator::from_client_name("codex_vscode").sync_scope(|| -> Result<()> {
        for mode in [EnabledStoreMode::Auto, EnabledStoreMode::Keyring] {
            let store = MockKeyringStore::default();
            save_oauth_tokens_with_keyring_and_cleanup_file(
                &store,
                mode,
                AuthKeyringBackendKind::Direct,
                &tokens.server_name,
                &tokens,
            )?;
            assert_eq!(
                store.saved_value(&key),
                Some(serde_json::to_string(&tokens)?)
            );
        }
        Ok(())
    })?;
    assert_no_export(&metrics)?;
    metrics.shutdown()?;
    Ok(())
}

#[test]
fn lock_errors_retain_typed_categories_through_wrappers() -> Result<()> {
    if isolated_process()? {
        return Ok(());
    }
    let metrics = test_metrics()?;
    AuthStorageOriginator::from_client_name("codex_vscode").sync_scope(|| {
        for (duration, category) in [
            (Duration::ZERO, "locked"),
            (Duration::from_secs(/*secs*/ 1), "timeout"),
        ] {
            for wrapped in [false, true] {
                let error = OAuthStoreLockFailure::Timeout {
                    store: OAuthStore::Secrets,
                    path: "private-lock-path".into(),
                    acquire_timeout: duration,
                };
                let error = if wrapped {
                    Error::from(OAuthKeyringLoadError::StoreLock(error)).context("private context")
                } else {
                    Error::from(error)
                };
                let result: Result<Option<()>> = Err(error);
                let mut observation = telemetry::policy(
                    EnabledStoreMode::Auto,
                    AuthKeyringBackendKind::Secrets,
                    Operation::Load,
                );
                observation.record_load_attempt(Store::Secrets, &result);
                telemetry::record_secure_error(
                    &mut observation,
                    result.as_ref().unwrap_err().as_ref(),
                );
                let debug = format!("{observation:?}");
                assert!(debug.contains(&format!("secure_error: {category:?}")));
                assert!(!debug.contains("private-lock-path"));
            }
        }
    });
    assert_no_export(&metrics)?;
    metrics.shutdown()?;
    Ok(())
}

#[tokio::test(flavor = "current_thread")]
async fn coordinated_refresh_persistence_succeeds_or_reports_failure() -> Result<()> {
    use rmcp::transport::auth::CredentialStore;

    if isolated_process()? {
        return Ok(());
    }
    let _env = TempCodexHome::new();
    let metrics = test_metrics()?;
    for fail_save in [false, true] {
        let keyring = MockKeyringStore::default();
        let tokens = sample_tokens();
        let key = compute_store_key(&tokens.server_name, &tokens.url)?;
        keyring.save(KEYRING_SERVICE, &key, &serde_json::to_string(&tokens)?)?;
        let resolved = AuthStorageOriginator::from_client_name("codex_vscode")
            .sync_scope(|| {
                resolve_oauth_tokens_from_store_policy(
                    &keyring,
                    &tokens.server_name,
                    &tokens.url,
                    OAuthCredentialsStoreMode::Auto,
                    AuthKeyringBackendKind::Direct,
                )
            })?
            .unwrap();
        let store = OAuthCredentialStore::new(
            tokens,
            resolved.store,
            keyring.clone(),
            /*oauth_config*/ None,
        );
        let _guard = store.acquire_transaction_guard().await?;
        let mut credentials = store.load().await?.unwrap();
        credentials
            .token_response
            .as_mut()
            .unwrap()
            .set_access_token(AccessToken::new("refreshed-access".into()));
        if fail_save {
            keyring.set_error(
                &key,
                KeyringError::PlatformFailure(
                    std::io::Error::from(std::io::ErrorKind::TimedOut).into(),
                ),
            );
        }
        assert_no_export(&metrics)?;
        assert_eq!(store.save(credentials).await.is_err(), fail_save);
        assert_no_export(&metrics)?;
    }
    metrics.shutdown()?;
    Ok(())
}

#[expect(
    clippy::await_holding_invalid_type,
    reason = "The legacy authorization manager serializes refresh through its Tokio mutex"
)]
#[tokio::test(flavor = "current_thread")]
async fn legacy_refresh_persistence_works_without_metrics() -> Result<()> {
    use wiremock::Mock;
    use wiremock::ResponseTemplate;
    use wiremock::matchers::method;
    use wiremock::matchers::path;

    if isolated_process()? {
        return Ok(());
    }
    let metrics = test_metrics()?;
    for proactive in [false, true] {
        for fail_save in [false, true] {
            let (_env, server, initial) = test_context().await?;
            save_oauth_tokens_to_file(&initial)?;
            let file = fallback_file_path()?;
            Mock::given(method("POST"))
                .and(path("/oauth/token"))
                .respond_with(move |_: &wiremock::Request| {
                    if fail_save {
                        std::fs::write(&file, "{").unwrap();
                    }
                    ResponseTemplate::new(/*s*/ 200).set_body_json(serde_json::json!({
                        "access_token": "refreshed-access", "token_type": "Bearer",
                        "refresh_token": "rotated-refresh", "expires_in": 3600,
                    }))
                })
                .expect(1)
                .mount(&server)
                .await;
            let manager = Arc::new(Mutex::new(authorization_manager_for(&initial).await?));
            let authority = AuthStorageOriginator::from_client_name("codex_vscode")
                .sync_scope(ResolvedOAuthCredentialStore::file);
            let persistor = OAuthPersistor::new(
                initial.server_name.clone(),
                initial.url.clone(),
                Arc::clone(&manager),
                authority,
                Some(initial),
                /*oauth_config*/ None,
            );
            let result = if proactive {
                persistor.refresh_if_needed().await
            } else {
                manager.lock().await.refresh_token().await?;
                persistor.persist_if_needed().await
            };
            assert_eq!(result.is_err(), fail_save);
            assert_no_export(&metrics)?;
            if !fail_save {
                // The proactive path installs the persisted response; the reactive path updates
                // its snapshot. Neither should emit another milestone without another write.
                persistor.persist_if_needed().await?;
                assert_no_export(&metrics)?;
            }
            server.verify().await;
        }
    }
    metrics.shutdown()?;
    Ok(())
}
