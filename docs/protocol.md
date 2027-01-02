# Protocol: pakka

Pakka is a Go harness exposing a small HTTP API and a Discord bot over the same
in-process checks and investigations. Design background: [architecture](architecture.md).

## HTTP API

Listens on `PAKKA_ADDR` (default `127.0.0.1:24800`).

- `GET /healthz`, `GET /readyz` - liveness and readiness.
- `POST /v1/runs` - run diagnostic checks, e.g. `{"mode":"fixture","scenario":"local-misconfig"}`.
  `mode` is `fixture` (synthetic, no key needed) or `live`.
- `POST /v1/investigations` - model-driven diagnosis, e.g.
  `{"mode":"fixture","scenario":"service-outage","symptoms":"cannot connect"}`.
  Fixture investigations use embedded results and never contact live targets.
  A decisive finding needs a summary and cited checks. A fault requires a
  cited failure. Health requires all checks run to have passed. Unsupported
  findings return `insufficient-evidence`.
  Live mode needs `agy` CLI enabled (`PAKKA_AGY_ENABLED=true`); steps are bounded by `PAKKA_INVESTIGATE_STEPS`.
- `POST /v1/moderation/messages` - external chat message intake (`{source, room_id, author_id, content, attachments, ...}`)
  for async conversation moderation screening (requiring `content` or `attachments`). The source name `discord` is reserved for gateway events and returns HTTP 400 on this endpoint. Reachable only over localhost / private network (and gated by `PAKKA_MOD_INGEST_KEY` when set).
- `POST /v1/tickets/events` accepts authenticated website ticket events.
  For an eligible web or app opening, Pakka posts `opening_id` and `message`
  to the website’s internal resolution endpoint. The website serializes
  changes, checks eligibility, and stores the public reply and closed status.
  A later player reply restores open status. See [ticket intake](deploy.md#ticket-intake).
- `POST /v1/log-events` - journal shipper ingest (`journalctl -o json` lines).
  Bind to core loopback. Collect remote events using [SSH over NetBird](deploy.md#multi-host).
- `GET /v1/splatfest/status`, `POST /v1/splatfest/dry-run`, `POST /v1/splatfest/propose`, `POST /v1/splatfest/reward/preview`, `POST /v1/splatfest/reward/propose`, `POST /v1/splatfest/poll`, `DELETE /v1/splatfest/s3/{id}` - Splatfest status, dry-run validation, schedule/reward draft proposals, manual poll, and S3 cancellation (`X-Admin-Key` required; `404` when unset).
- `GET /v1/events/status`, `POST /v1/events/dry-run`, `POST /v1/events/propose`, `POST /v1/events/reward/preview`, `POST /v1/events/reward/propose`, `POST /v1/events/poll`, `DELETE /v1/events/{kind}/{id}` - Unified live-event status, dry-run validation, schedule/reward draft proposals, manual poll, and cancellation across all 8 kinds (`s3_big_run`, `s3_eggstra_work`, `s3_challenge`, `mk8_cup`, `mk8d_cup`, `arms_party_crash`, `sv_tera_raid`, `t99_maximus_cup`) (`X-Admin-Key` required; `404` when unset).

Live-check targets come only from the environment, never from requests. Fixture
scenarios: `all-pass`, `local-misconfig`, `service-outage`.

- `GET /v1/staff/activity` uses the ticket bridge bearer key and returns private, uncached JSON entries with id, at, stream and message. Only the Community staff backend should fetch this feed. It applies current channel permissions before returning any entry.
- `GET /v1/staff/moderation/cases` and `POST /v1/staff/moderation/cases/{id}/action` use the ticket bridge bearer key (`Cache-Control: private, no-store`) to let the Staff backend list Pakka chat/Discord moderation cases (open reviews, warnings, timeouts, kicks, bans, dismissals, and reversals with summary counts and resolved Discord channel names) and execute audited staff actions (`dismiss`, `warn`, `silence`, `kick`, `ban` with two-moderator approval, and `reverse` / Discord unban).

## Discord

Staff commands use prefix `!pakka` (`PAKKA_DISCORD_PREFIX`):

- `help` - usage
- `run [scenario] [fixture|live]` - run checks
- `investigate [fixture [scenario]|live] <symptoms>` - diagnose a problem
- `eshop` - eShop update watch status
- `splatfest [status] [s1|s2|s3]` - Splatfest status (staff: `results`, `dry-run`, `propose`, `reward`, `approve`, `reject`, `poll`, `cancel s3 <id>`)
- `events [status] [kind]` - Live events status across S3/MK8/MK8D/ARMS/SV/T99 (staff: `dry-run`, `propose`, `reward`, `approve`, `reject`, `poll`, `cancel <kind> <id>`)
- `mod list|show|warn|reverse|dismiss|silence|kick|ban` - moderation review queue (staff only, new case notices appear in Community)

Public mentions, commands and direct replies receive the Community help link only in the primary help channel.
Only staff commands run in approved channels. All chat-bound output is redacted (IPs, tokens,
secrets, paths). Discord identity is never treated as an OpenPak account.

Gateway intents required: Message Content, Server Members (moderator roles). Without Message Content the gateway closes with 4014.

## Background jobs

- Status monitor: polls `PAKKA_STATUS_TARGETS` (`Area/service=https://...` or
  `=tcp://host:port`) every `PAKKA_STATUS_INTERVAL` (60s); posts up/down
  transitions only. The first poll baselines, so restarts never flood.
- Log watching: filters shipped units by `PAKKA_LOG_WATCH_UNITS` (glob list),
  warning+ and moderation signals to Community staff logs,
  30-minute cooldown per distinct message.
- eShop watch: polls the store catalog (`PAKKA_ESHOP_API_BASE`, `nx-shop`) and upstream
  GitHub releases every `PAKKA_ESHOP_INTERVAL` (1h), retrying transient catalog
  fetch errors with short backoff before alerting; alerts as
  `[Switch - eshop] ...`; announcements to the announce channel (several
  updates in one poll share a digest); a title still not landed six hours after
  release gets one staff "failed to update" alert. `PAKKA_ESHOP_SYNC_COMMAND`
  triggers the build/publish pipeline, single-flight with
  `PAKKA_ESHOP_SYNC_TIMEOUT` (2h) and `PAKKA_ESHOP_SYNC_COOLDOWN` (6h).

## Support previews and operational review

- POST /v1/tickets/suggest uses the ticket bridge bearer token. JSON fields
  are subject, category and message. The response has answer and guide.
  Empty means no match. A review result leaves the ticket for staff. No
  ticket is created, no model runs and no attachment is accepted as evidence.
- GET /v1/publisher/status includes streams, review_by_source, review_by_rule
  and delivery for the staff console. Reviews cover up to 1,000 retained
  moderation cases. Decisions in other services are outside that count.
  Delivery outcomes cover at most 500 recent audit entries.
- POST /v1/events/preflight uses the publisher admin key. Supply start and
  end as RFC 3339, optional image_url and optional reward in reward preview
  format. The response lists overlapping calendar entries, offline sources,
  cover availability and eligible count when known. Read-only. A cover
  availability check cannot confirm its relevance or uniqueness.

## Staff model review

`GET /v1/publisher/status` includes `staff_advice` and a `usage` map keyed by feature and profile. Each value carries Calls, Failures, Escalations, EstimatedTokens, ReportedTokens, ReportedCalls, TotalMS, Refused and Hits since process start. Reported and estimated totals overlap.

`POST /v1/publisher/advice` requires the publisher X-Admin-Key, X-Approver and JSON with kind (`announcement` or `investigation`), text (1–4,000 bytes) and confirm set to true. The publisher kill switch and audit must permit the request. The response contains private text for staff review. No draft is queued or sent.

### Channel reply drafts

The trusted Community bridge calls `POST /v1/community/draft` with its bearer key, a selected message (`target`) and up to eight preceding visible messages (`context`). Pakka sanitizes input and output and requests one text reply in the target language. No tools or publishing operations run. The requesting staff member reviews the private result and selects a sender separately.

With PAKKA_FLUXER_REPORT_SNAPSHOT configured, GET /v1/staff/reports
returns only current Community report summaries on the moderation stream.
Use the ticket ingest bearer key on the internal network. Filter by
the viewer's staff permissions before display. Replace summaries on
refresh. Their timestamp is snapshot time and the first pending receipt
can change after a resolution. The feed includes an overflow notice
above 50 groups and responds with HTTP 503 for expired snapshots.

## Staff investigations and private conversations

The website calls `POST /v1/staff/threads` using the ticket ingest bearer. The
website supplies current permissions and actor for each request. Actions are
`list` (summaries), `view` (one retained thread), `ask` (private advice with up
to 12 previous turns and no tools) and `investigate` (an approved activity
summary with a stable delivery key). The existing signed webhook and callback
routes handle thread receipts and staff updates. Activity callbacks stay in
Staff. Verify a repeated request produces a single delivery before enabling it.
The triage monitor and persistent store must be configured. Set up the channel
model for questions and the investigation webhook for delivery.

The staff-conversations document holds the last 80 sanitized turns in each
of the 500 most recently updated conversations. Ticket drafts require ticket
access. Personal questions are visible only to their author. Investigation
receipts use the retained triage reports. The view includes recorded staff
follow-ups and curated callbacks, excluding player chat, raw diagnostics,
attachments and private model internals. External conversation history from
before capture began is available only through the original thread.
