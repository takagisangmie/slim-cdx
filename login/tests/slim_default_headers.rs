//! Run the actual HTTP client tests independently of the upstream storage
//! telemetry tests, which require the SDK removed from the slim workspace.
#![allow(dead_code)]

#[path = "../src/auth/default_client.rs"]
mod default_client;
#[path = "../src/outbound_proxy.rs"]
mod outbound_proxy;

mod test_support {
    use crate::outbound_proxy::AuthRouteConfig;

    pub fn transport_default_auth_route_config() -> AuthRouteConfig {
        let route = codex_login::test_support::transport_default_auth_route_config();
        AuthRouteConfig::from_http_client_factory(route.http_client_factory().clone())
    }
}

#[test]
fn third_party_defaults_have_no_codex_metadata() {
    let standard = codex_login::default_client::user_agent_headers();
    let responses = codex_login::default_client::default_headers();
    assert_eq!(standard.len(), 1);
    assert_eq!(standard["user-agent"], responses["user-agent"]);
    assert!(responses.contains_key("originator"));
}
