use std::collections::HashMap;
use std::path::Path;

use codex_network_proxy::ManagedNetworkSandboxContext;
use codex_protocol::models::PermissionProfile;
use codex_protocol::permissions::FileSystemSandboxPolicy;
use codex_utils_absolute_path::AbsolutePathBuf;

pub const CODEX_WINDOWS_MXC_ARG1: &str = "--codex-run-as-windows-mxc";

pub struct CreateMxcCommandArgsParams<'a> {
    pub command: Vec<String>,
    pub permission_profile: &'a PermissionProfile,
    pub sandbox_policy_cwd: &'a AbsolutePathBuf,
    pub managed_network: Option<&'a ManagedNetworkSandboxContext>,
    pub env: &'a mut HashMap<String, String>,
}

pub fn is_available() -> bool {
    false
}

pub fn prepare_file_system_policy(
    policy: FileSystemSandboxPolicy,
    _env: &HashMap<String, String>,
    _cwd: &AbsolutePathBuf,
    _command_cwd: &Path,
) -> Result<FileSystemSandboxPolicy, String> {
    Ok(policy)
}

pub fn create_command_args(_params: CreateMxcCommandArgsParams<'_>) -> Result<Vec<String>, String> {
    Err("Windows MXC sandbox is disabled in slim-cdx".to_string())
}

pub fn run_main() -> ! {
    std::process::exit(1);
}
