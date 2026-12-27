# Pakka chat: data use

## Model backend

Pakka invokes `agy` in headless `stream-json` mode. For text-only calls, all
built-in CLI tools (shell commands, file reads/writes, web browsing, MCP, slash
commands) are denied via `--settings` and `--disable-slash-commands`. When a
support reply, ticket triage/draft, or `@pakka` mention includes validated user
image attachments, Pakka stages them read-only in a dedicated per-invocation
temporary directory separate from the CLI home and permits `read_file` solely
on that image directory while keeping `agentMode` pinned to default (`""`),
`allowNonWorkspaceAccess: false`, session credentials explicitly denied, and
all command, write, URL, and MCP tools denied.

Multi-model tiers are supported through configuration:

- `PAKKA_AGY_MODEL` / `PAKKA_AGY_EFFORT`: base default (empty uses `agy`'s
  configured default model).
- `PAKKA_AGY_MONITOR_MODEL` / `PAKKA_AGY_MONITOR_EFFORT`: lightweight/fast
  model for high-volume conversation moderation screening and translations.
- `PAKKA_AGY_DECISION_MODEL` / `PAKKA_AGY_DECISION_EFFORT`: stronger model for
  diagnostics investigations, player chat,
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
- Sticky guides count player messages in Discord history and check timestamps. Only the guide message ID is persisted per channel. Private Discord redirects use a fixed message. They do not download images or send
  player content to a support model. The cooldown stores only channel and user
  identifiers and expiry times in memory, bounded to 4,096 entries per limiter.
  With public support enabled, messages and recent context in configured help
  and bug channels can be sent to the support model. Known Help questions can
  be answered directly from the catalogue. Both public support and ticket review
  can inspect up to four PNG, JPEG, WebP, GIF or HEIC/HEIF images
  (10 MiB each, 20 MiB total). Discord CDN downloads share a 10-second deadline,
  eight attempts and a 20 MiB response body budget. Pakka only retrieves images
  from that CDN or player-visible ticket attachments, excludes staff notes and sends
  them to Google Antigravity for visual inspection (e.g. reading error codes or
  console screens). Keep passwords, login codes, tokens, and personal details
  out of screenshots.
- When all-channel screening is enabled, human messages in staff feeds and known ticket threads are also eligible for human review. Bot posts and private DMs are excluded. When moderation is enabled, screening and optional confirmation use filtered
  message text, attachment filenames (not image contents), and temporary speaker labels across any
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
records acceptance of the notice. Withdrawing consent stops new requests and cancels active replies.
Withdrawal and deletion clear affected temporary screening context and cancel
pending player chat screening. Existing staff review cases remain separate.
Delete conversations separately to remove history. Successful deletion removes
the saved conversation. If a storage error occurs, retry the request. An
account erasure can complete in stages and is safe to repeat.

For each model call, Pakka creates a temporary CLI home for local history,
summaries, logs and caches — and, when user image attachments are inspected, a
separate read-only temporary directory holding the staged image bytes. It
removes both directories when the call finishes or times out. Operators should
use [memory-backed storage](deploy.md#session-storage-and-startup)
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

The usage dashboard contains aggregate feature and profile counters without prompts, replies or player identifiers. Hourly chat accounting uses a hash of the conversation ID in process memory. Expired entries are swept during subsequent activity. The verified answer cache contains static guidance only. Private staff requests send sanitized facts to the selected model. The audit records the requester and purpose. Keep secrets and personal details out of the input.

## Public bug reports

When enabled, Staff intake receives the redacted public post title, reporter
Discord ID and guild, thread and starter IDs for a direct link. The queue
does not receive attachments or message bodies through this integration.
The forum skips conversational triage. Normal moderation still runs.

## Suggestions

Pakka compares titles of active public posts in the same forum and sends
the redacted title, guild and post IDs, initial status and thumbs-up total
to Staff. No voter list or post bodies are sent to the suggestion queue.
Staff decisions update forum tags silently. Normal moderation still runs.

### Pending Community incident summaries

The optional staff feed snapshot includes a generation time, total
incident count and up to 50 groups ordered by priority. Each group has
a receipt, priority and pending count. Treat receipts as confidential.
Pakka reads these on authenticated staff requests and drops snapshots
older than two minutes. It never writes these entries to its feed history,
forwards them to Discord, submits them to a model or takes enforcement
action. Resolved groups disappear after a successful refresh.
