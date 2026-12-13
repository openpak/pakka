# Pakka chat: data use

Updated 2026-12-13 after migrating Pakka from the Meta Model API (`muse-spark-1.3-contributor`)
to Google Antigravity CLI (`agy`) via `internal/agy`.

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
- Everything sent to the model passes through `chat.Sanitize` (emails, friend
  codes, IP addresses, IDs, serials, phone-like numbers, `"password is ..."`
  statements, bearer tokens). Players are told not to share passwords or
  personal details.

## What is sent to Google Antigravity

- The system prompt, the last 20 turns of the conversation (sanitised), and tool
  results (sanitised and infrastructure-redacted).
- Tool results are summaries: console names (not serials), the friends count (no
  names), the Rewards balance and mission progress, public service status,
  documentation excerpts, connection check outcomes.
- Never sent: account id, email, display name, session or grant tokens, friend names.
- For chat moderation screening, recent room messages (bounded and redacted when
  flagged) are evaluated in context; confirmed flags are queued only for human
  moderators on Discord.

## What OpenPak stores

Conversation text per account, for 30 days after the last message, or until the
player deletes it (removed at once). OpenPak does not train on it. Data already
sent to Google follows Google's terms and retention policies.
