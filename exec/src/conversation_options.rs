//! Conversation settings shared by the headless exec and review commands.

use crate::Cli;
use codex_config::TomlValue;
use codex_protocol::openai_models::ReasoningEffort;
use codex_utils_cli::ConversationFlag;

#[derive(clap::Args, Debug, Default)]
pub struct ConversationOptions {
    /// Set the reasoning summary in local exec and review. On resume, replaces the saved summary.
    #[arg(long, global = true, value_parser = ["auto", "concise", "detailed", "none"])]
    pub(crate) reasoning_summary: Option<String>,

    /// Set response detail for supported models in local exec and review.
    #[arg(long, global = true, value_parser = ["low", "medium", "high"])]
    verbosity: Option<String>,

    /// Reasoning effort for the conversation (for example, high). Cloud saves it on the thread.
    #[arg(long, value_name = "LEVEL", global = true)]
    pub(crate) effort: Option<ReasoningEffort>,
}

#[derive(clap::Args, Debug, Default)]
pub(crate) struct NewConversationOptions {
    /// Request a service tier for a new local prompt, fork, or review (e.g. fast or flex).
    #[arg(long, value_name = "TIER", value_parser = clap::builder::NonEmptyStringValueParser::new())]
    service_tier: Option<String>,
}

#[derive(clap::Args, Debug, Default)]
pub(crate) struct MemoryOptions {
    /// Read saved memories for a new local prompt or review when memories are enabled.
    #[arg(long, overrides_with_all = ["read_memories", "no_read_memories"])]
    read_memories: bool,

    /// Skip reading saved memories for a new local prompt or review.
    #[arg(long, overrides_with_all = ["read_memories", "no_read_memories"])]
    no_read_memories: bool,
}

impl MemoryOptions {
    fn preference(&self) -> Option<bool> {
        (self.read_memories || self.no_read_memories).then_some(self.read_memories)
    }
}

impl Cli {
    pub(crate) fn memory_preference(&self) -> anyhow::Result<Option<bool>> {
        let preference = self.memory.preference();
        let selected = match &self.command {
            None => preference,
            Some(crate::Command::Review(args)) => args.memory.preference().or(preference),
            Some(crate::Command::Resume(_) | crate::Command::Fork(_)) => {
                anyhow::ensure!(
                    preference.is_none(),
                    "--read-memories and --no-read-memories require a fresh local prompt or review"
                );
                return Ok(None);
            }
        };
        if self.cloud.enabled || self.remote.is_some() {
            anyhow::ensure!(
                selected.is_none(),
                "--read-memories and --no-read-memories require local exec or review"
            );
            return Ok(None);
        }
        Ok(ConversationFlag::READ_MEMORIES.select(&self.shared.override_usage, selected))
    }

    pub(crate) fn apply_local_value(
        &mut self,
        mut option: ConversationFlag,
        value: Option<String>,
    ) -> anyhow::Result<()> {
        let flag = option.usage;
        if self.cloud.enabled || self.remote.is_some() {
            anyhow::ensure!(value.is_none(), "{flag} requires local exec or review");
            return Ok(());
        }
        // A promptless fork saves conversation settings but never starts a turn.
        if matches!(
            option,
            ConversationFlag::VERBOSITY | ConversationFlag::WEB_SEARCH
        ) && let Some(crate::Command::Fork(args)) = &self.command
            && args.prompt.is_none()
            && self.prompt.is_none()
        {
            anyhow::ensure!(value.is_none(), "{flag} requires a prompt when forking");
            return Ok(());
        }
        if option == ConversationFlag::REASONING_SUMMARY
            && matches!(self.command, Some(crate::Command::Resume(_)))
        {
            option.advice = " to replace the saved summary on resume";
        }
        option.apply(
            &self.shared.override_usage,
            &mut self.config_overrides,
            value.map(TomlValue::String),
        );
        Ok(())
    }

    fn apply_new_conversation_options(&mut self) -> anyhow::Result<()> {
        let child = match &self.command {
            Some(crate::Command::Resume(_)) => {
                anyhow::ensure!(
                    self.new_conversation.service_tier.is_none(),
                    "--service-tier requires a new local prompt, fork, or review"
                );
                return Ok(());
            }
            Some(crate::Command::Fork(args)) => Some(&args.new_conversation),
            Some(crate::Command::Review(args)) => Some(&args.new_conversation),
            None => None,
        };
        let tier = child
            .and_then(|opts| opts.service_tier.clone())
            .or_else(|| self.new_conversation.service_tier.clone());
        self.apply_local_value(ConversationFlag::SERVICE_TIER, tier)
    }

    pub(crate) fn apply_conversation_options(&mut self) -> anyhow::Result<()> {
        self.apply_local_value(
            ConversationFlag::VERBOSITY,
            self.conversation.verbosity.clone(),
        )?;
        self.apply_local_value(
            ConversationFlag::REASONING_SUMMARY,
            self.conversation.reasoning_summary.clone(),
        )?;
        self.apply_new_conversation_options()?;
        if self.cloud.enabled {
            // Cloud drops unknown levels. `disabled` is the only custom level it recognizes.
            anyhow::ensure!(
                !matches!(&self.conversation.effort, Some(ReasoningEffort::Custom(s)) if s != "disabled"),
                "Unsupported --effort level for --cloud. Try low, medium, or high."
            );
            return Ok(());
        }
        let flag = ConversationFlag::EFFORT;
        if self.conversation.effort.is_some() {
            // Remote exec validates each value, so replace even shadowed legacy entries.
            self.config_overrides.raw_overrides.retain(|s| {
                s.split_once('=')
                    .is_none_or(|(key, _)| key.trim() != flag.key)
            });
        }
        flag.apply(
            &self.shared.override_usage,
            &mut self.config_overrides,
            self.conversation
                .effort
                .as_ref()
                .map(|effort| TomlValue::String(effort.to_string())),
        );
        Ok(())
    }
}

#[cfg(test)]
mod slim_tests {
    use super::*;
    use clap::Parser;

    #[test]
    fn explicit_local_controls_override_legacy_values() -> anyhow::Result<()> {
        for action in [vec!["hello"], vec!["review", "--uncommitted"]] {
            let args = [
                "slim-cdx",
                "--effort",
                "high",
                "--verbosity",
                "low",
                "--reasoning-summary",
                "concise",
                "--service-tier",
                "flex",
                "--no-read-memories",
            ];
            let mut cli = Cli::try_parse_from(args.into_iter().chain(action))?;
            // The outer slim-cdx parser owns -c and forwards these to exec.
            cli.config_overrides
                .raw_overrides
                .push("model_reasoning_effort=low".into());
            cli.apply_conversation_options()?;
            assert_eq!(cli.memory_preference()?, Some(false));
            let pairs = cli
                .config_overrides
                .parse_overrides()
                .map_err(anyhow::Error::msg)?;
            for (key, expected) in [
                ("model_reasoning_effort", "high"),
                ("model_verbosity", "low"),
                ("model_reasoning_summary", "concise"),
                ("service_tier", "flex"),
            ] {
                let values: Vec<_> = pairs
                    .iter()
                    .filter(|(k, _)| k == key)
                    .map(|(_, v)| v.as_str())
                    .collect();
                assert_eq!(values, [Some(expected)]);
            }
        }
        Ok(())
    }

    #[test]
    fn malformed_controls_and_resume_only_conflicts_are_rejected() {
        for option in [
            "--verbosity",
            "--reasoning-summary",
            "--web-search",
            "--approvals-reviewer",
        ] {
            assert!(Cli::try_parse_from(["slim-cdx", option, "bogus", "hello"]).is_err());
        }
        let mut cli = Cli::parse_from(["slim-cdx", "--service-tier", "flex", "resume", "--last"]);
        assert!(cli.apply_conversation_options().is_err());
        let cli = Cli::parse_from(["slim-cdx", "--read-memories", "resume", "--last"]);
        assert!(cli.memory_preference().is_err());
    }
}
