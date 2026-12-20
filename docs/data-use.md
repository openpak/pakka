# Pakka chat: data use

## Model backend

Pakka invokes `agy` in headless `stream-json` mode with all built-in CLI tools
(shell commands, file reads/writes, web browsing, MCP, slash commands) denied
via `--settings` and `--disable-slash-commands`.

Multi-model tiers are supported through configuration:

- `PAKKA_AGY_MODEL` / `PAKKA_AGY_EFFORT`: base default (empty uses `agy`'s
  configured default model).
- `PAKKA_AGY_MONITOR_MODEL` / `PAKKA_AGY_MONITOR_EFFORT`: lightweight/fast
  model for high-volume conversation moderation screening and Discord support
  routing.
- `PAKKA_AGY_DECISION_MODEL` / `PAKKA_AGY_DECISION_EFFORT`: stronger model for
  diagnostics investigations, `@pakka` moderator agent replies, player chat,
  publisher drafts, and second-pass moderation confirmation.

## Provider terms and policies

- Google Antigravity Terms: https://antigravity.google/terms/
- Google Privacy Policy: https://policies.google.com/privacy

## What follows for Pakka

- Players are told their messages are processed through Google Antigravity
  (`agy`) to generate replies and must accept the data-use notice before the
  first message. Acceptance is stored per account and per notice version
  (`NoticeVersion` in `internal/chat/consent.go`); the migration bumped
  `NoticeVersion` to `2026-12-13` so existing users review and accept the
  updated notice.
- Pakka chat remains restricted to accounts aged 18 or over, with no parental
  override. Pakka asks the website (`eligibility`) on every gated call and
  refuses when the answer is no or cannot be obtained.
- Pakka filters player messages and tool results for common identifiers and
  credentials, including bearer tokens. Pattern matching can miss personal data.
  Never paste passwords, access tokens or personal details into chat.

## What is sent to Google Antigravity

- Replies use a system prompt, up to 20 recent messages and filtered tool
  summaries such as console names, friend counts and service status.
- When moderation is enabled, screening and optional confirmation use filtered
  message text, attachment filenames, and temporary speaker labels across any
  language. For flagged Discord messages, second-pass confirmation may also
  fetch surrounding messages in that channel (before, replied-to, and after the
  flagged message), all filtered and speaker-anonymized before reaching the
  model. Pakka keeps account, author and room metadata and website grants out
  of these prompts.
- Staff may receive flagged excerpts and identifiers for review. Player chat
  flags require human review. The separate [Discord warning policy](deploy.md#discord-warning-policy)
  can act on eligible Discord messages (including edits), delete confirmed
  piracy, support-channel `bot_spam`, and high-severity posts, and issue
  warnings, timeouts, or bans.

## What OpenPak stores

Pakka stores conversation text, including the original player messages, and
records acceptance of the notice. Withdrawing consent stops new requests.
Delete conversations separately to remove history. Successful deletion removes
the saved conversation. If a storage error occurs, retry the request. An
account erasure can complete in stages and is safe to repeat.

For each model call, Pakka creates a temporary CLI home for local history,
summaries, logs and caches. It removes that directory when the call finishes
or times out. Operators should use [memory-backed storage](deploy.md#session-storage-and-startup)
to clear leftover files on container shutdown. Saved chat history and OAuth
credentials have separate lifetimes.

The default retention period is 30 days after the last message. Pakka checks
at startup and hourly and retries failed cleanup on subsequent sweeps.
OpenPak does not train on chats. Deletion cannot recall data already sent to
Google, which follows Google's own terms and retention policies.

## Community screening

POST /v1/moderation/community requires an explicit PAKKA_MOD_INGEST_KEY in
X-Internal-Key and a working moderation monitor. Only the private chat
service should call it. Supply a room ID, message ID, author ID and content (or
attachment filenames), plus optional recent channel context. Community posts,
including restricted channel posts, are evaluated across any language with
OpenPak domain context using the configured moderation models. This endpoint
returns only clear, review, urgent or warning_review, with an optional
category and confirmed remove/ban flags. It creates no Discord review message,
assistant conversation or warning. The chat service owns the report, removal,
restriction and staff access. Screening failures remain retryable. An
uncertain second assessment sends the first flag to human review without
automatic removal or restriction.
