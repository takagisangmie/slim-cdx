use clap::Parser;
use codex_core::config::LoaderOverrides;
use codex_core::init_state_db;
use codex_protocol::ThreadId;
use codex_state::NfsDbMigration;
use codex_state::NfsDbMigrationOutcome;
use codex_thread_store::LocalThreadStore;
use codex_thread_store::LocalThreadStoreConfig;
use codex_thread_store::RolloutMigrationMode;
use codex_thread_store::RolloutMigrationOptions;
use codex_thread_store::RolloutMigrationStatus;
use codex_utils_cli::CliConfigOverrides;

#[derive(Debug, Parser)]
pub struct MigrateRolloutsCommand {
    /// Publish the migration. Without this flag the command only reports eligible sessions.
    #[arg(long, default_value_t = false)]
    pub apply: bool,

    /// Restrict inspection or migration to one or more thread IDs.
    #[arg(long = "thread", value_name = "THREAD_ID")]
    pub threads: Vec<String>,

    /// Limit aggregate rollout read and write throughput, in MiB per second.
    #[arg(long, value_name = "MIB")]
    pub max_mib_per_second: Option<u64>,

    /// Emit the complete per-thread report as JSON.
    #[arg(long, default_value_t = false)]
    pub json: bool,

    /// Print one line for every inspected rollout.
    #[arg(long, default_value_t = false)]
    pub verbose: bool,
}

#[derive(Debug, Parser)]
pub struct MigrateNfsDbCommand {
    /// Apply WAL -> DELETE journal conversion where supported (Unix POSIX locking required).
    #[arg(long, default_value_t = false)]
    pub apply: bool,

    /// Emit report as JSON.
    #[arg(long, default_value_t = false)]
    pub json: bool,
}

pub async fn run_migrate_rollouts(
    cmd: MigrateRolloutsCommand,
    config_overrides: CliConfigOverrides,
    loader_overrides: LoaderOverrides,
) -> anyhow::Result<()> {
    let config =
        crate::session_cmd::build_cli_config(&config_overrides, loader_overrides, false).await?;
    let state_db = init_state_db(&config).await;
    let store = LocalThreadStore::new(LocalThreadStoreConfig::from_config(&config), state_db);

    let thread_ids = cmd
        .threads
        .iter()
        .map(|raw| ThreadId::from_string(raw))
        .collect::<Result<Vec<_>, _>>()?;

    let options = RolloutMigrationOptions {
        mode: if cmd.apply {
            RolloutMigrationMode::Apply
        } else {
            RolloutMigrationMode::DryRun
        },
        thread_ids,
        max_mib_per_second: cmd.max_mib_per_second,
    };

    let report = store.migrate_rollouts(options).await?;
    if cmd.json {
        println!("{}", serde_json::to_string_pretty(&report)?);
        return Ok(());
    }

    let mut eligible = 0usize;
    let mut migrated = 0usize;
    let mut paginated = 0usize;
    let mut skipped = 0usize;
    let mut failed = 0usize;

    for outcome in &report.outcomes {
        match outcome.status {
            RolloutMigrationStatus::Eligible => eligible += 1,
            RolloutMigrationStatus::Migrated => migrated += 1,
            RolloutMigrationStatus::AlreadyPaginated => paginated += 1,
            RolloutMigrationStatus::SkippedEmpty | RolloutMigrationStatus::SkippedBusy => {
                skipped += 1
            }
            RolloutMigrationStatus::Failed => failed += 1,
        }
        if cmd.verbose || matches!(outcome.status, RolloutMigrationStatus::Failed) {
            println!(
                "  {:?} {} ({}){}",
                outcome.status,
                outcome
                    .thread_id
                    .map(|id| id.to_string())
                    .unwrap_or_else(|| "-".to_string()),
                outcome.rollout_path.display(),
                outcome
                    .message
                    .as_deref()
                    .map(|m| format!(": {m}"))
                    .unwrap_or_default()
            );
        }
    }

    let mode = if cmd.apply { "apply" } else { "dry-run" };
    println!(
        "migrate-rollouts ({mode}): total={} eligible={eligible} migrated={migrated} paginated={paginated} skipped={skipped} failed={failed}",
        report.outcomes.len()
    );
    Ok(())
}

pub async fn run_migrate_nfs_db(
    cmd: MigrateNfsDbCommand,
    config_overrides: CliConfigOverrides,
    loader_overrides: LoaderOverrides,
) -> anyhow::Result<()> {
    let config =
        crate::session_cmd::build_cli_config(&config_overrides, loader_overrides, false).await?;
    let sqlite_home = config.sqlite_config().home();
    let db_names = [
        "state_5.sqlite",
        "logs_2.sqlite",
        "queue_1.sqlite",
        "thread_history_1.sqlite",
        "goals_1.sqlite",
        "memories_1.sqlite",
    ];

    let mut rows = Vec::new();
    let mut lock = if cmd.apply {
        Some(NfsDbMigration::lock(sqlite_home)?)
    } else {
        None
    };

    for name in db_names {
        let path = sqlite_home.join(name);
        let needs = NfsDbMigration::needs_migration(&path).await?;
        let outcome = if let Some(guard) = lock.as_mut() {
            if needs {
                match guard.migrate(&path, sqlite_home).await? {
                    NfsDbMigrationOutcome::Missing => "missing".to_string(),
                    NfsDbMigrationOutcome::AlreadyDelete => "already_delete".to_string(),
                    NfsDbMigrationOutcome::Migrated { backup_directory } => {
                        format!("migrated (backup: {})", backup_directory.display())
                    }
                }
            } else {
                "not_needed".to_string()
            }
        } else if needs {
            "needs_migration".to_string()
        } else if path.exists() {
            "ok_delete_or_non_wal".to_string()
        } else {
            "missing".to_string()
        };

        rows.push(serde_json::json!({
            "database": name,
            "path": path,
            "needs_migration": needs,
            "status": outcome,
        }));
    }

    if cmd.json {
        println!("{}", serde_json::to_string_pretty(&rows)?);
    } else {
        println!("SQLite home: {}", sqlite_home.display());
        for row in &rows {
            println!(
                "  {:<26} needs_migration={:<5} status={}",
                row["database"].as_str().unwrap_or(""),
                row["needs_migration"].as_bool().unwrap_or(false),
                row["status"].as_str().unwrap_or("")
            );
        }
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use clap::Parser;

    #[test]
    fn parses_migrate_rollouts_flags() {
        let cmd = MigrateRolloutsCommand::try_parse_from([
            "migrate-rollouts",
            "--apply",
            "--max-mib-per-second",
            "16",
            "--json",
            "--verbose",
        ])
        .expect("parse migrate-rollouts");
        assert!(cmd.apply);
        assert_eq!(cmd.max_mib_per_second, Some(16));
        assert!(cmd.json);
        assert!(cmd.verbose);
    }
}
