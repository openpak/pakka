# Deploy: pakka

## Build and test

Use Go 1.26 or later. The standalone build downloads DiscordGo, pgx, x/text and transitive dependencies pinned in [go.mod](../go.mod) and verified with go.sum.

```sh
GOWORK=off go build ./...
GOWORK=off go vet ./...
GOWORK=off go test -count=1 ./...
gofmt -l .
```

### Checking indirect dependencies

DiscordGo declares older minimum versions of WebSocket and x/crypto. Older
requirements can also appear in the module graph for x/sys. Before updating
the pins, check the versions Go selects for Pakka and compare them with
the dependency inventory on the default branch.

```sh
GOWORK=off go list -m github.com/gorilla/websocket golang.org/x/crypto golang.org/x/sys
GOWORK=off go mod verify
```

## Image

The image uses a static Go 1.27 build, a verified target-arch musl `agy` CLI binary and an Alpine 3.25
runtime. It runs as uid 65532 with `/app/data` writable and `/app/workdir` empty read-only
for `agy` subprocess isolation. Every listener is >= 20000, so no capability is needed
(rootless podman). Release images are built by CI on pushes to `main` (`:latest`) and on `v*.*.*` tags.

The Dockerfile copies only the agy 1.5.30 executable from a digest-pinned multi-architecture Pakka image tagged 0.28.1. The original musl archives are no longer available. Preserve the 0.28.1 tag and both architecture manifests in GHCR. The binary SHA-256 values match the f01dd85 release on amd64 (03ab010a815b9de40f91ac549e3061d78e595404623a9c9f5f329587811dced4) and arm64 (11b5e5767289e0be49eb3e61c9456034eb82f14d57082f3caecf0953772370b6). Verify both architectures and the upstream checksums before changing the CLI version. The child receives only selected runtime, certificate and Google authentication variables. Use `PAKKA_AGY_GEMINI_API_KEY` for API key mode. A bare `GEMINI_API_KEY` is ignored.

Choose one authentication method.

- mount authenticated Antigravity CLI credentials at `/app/.gemini` (read-write if token refresh is needed), or
- set `PAKKA_AGY_GEMINI_API_KEY` (uses Gemini API key mode without a Google account session), or
- mount Google Cloud ADC credentials and set `AGY_ADC_AUTH=true`.

### Community staff routing

Keep the existing Discord IDs for modlog, ops alerts, alerts and moderation review configured as routing keys, separate from public publishing and command channels. Pakka diverts them to the Community staff activity feed. Verify that the website ticket bridge key matches Pakka's ticket ingest key. Staff need history and management rights for private logs and each source channel. Failures never fall back to Discord. Use another authorized staff channel for case commands.

### Model capacity and operational alerts

`PAKKA_AGY_MAX_CONCURRENT` defaults to eight CLI processes across all model
profiles. Queue time counts toward each request timeout. Use the five-minute
operations log to check peak concurrency and each model's request count,
failures, total duration and maximum duration in milliseconds.

One failed news mirror operation, one failed session cleanup or three failed
AI requests in a five-minute window trigger a warning. Set
`PAKKA_DISCORD_OPS_ALERTS_CHANNEL` to a private channel separate from the
public status channel to receive counts. Each category has a 30-minute
cooldown after successful delivery. Test thresholds and delivery failures
with `go test ./internal/ops`. The tests use a fake sender.

Set `PAKKA_MOD_GUILD` to the staff guild and configure
`PAKKA_DISCORD_MOD_ROLES` for staff access. Without roles only the current
guild owner can use staff tools. Check access to each staff channel in Discord.

### Session storage and startup

Each CLI call gets a private home under `TMPDIR` (plus a separate read-only
temporary directory when staging up to 4 downloaded user images, capped at
20 MiB per call) and removes them on return, including CLI errors and timeouts.
For containers, mount a private tmpfs at `/app/agy-sessions` so abrupt
container termination also clears temporary data. Size it for peak concurrent
requests. Example Quadlet setting:

```ini
[Container]
Tmpfs=/app/agy-sessions:rw,noexec,nosuid,nodev,size=512m,mode=1777
```

The mount is private to the container. The sticky bit protects the shared
root, and Pakka creates each invocation directory with mode 0700. This
works with Podman versions that reject tmpfs uid and gid options.

For OAuth, mount a dedicated login directory at `/app/.gemini`. The client
copies the unified OAuth token to the private session with mode 0600 and
links the session lock and installation ID. After a successful call, Pakka
checks the account and expiration time before atomically saving a renewed
token to the login directory. A concurrent change to the stored login takes
precedence. Use one Pakka process per writable login directory. API key and
ADC modes skip OAuth setup.
Provide an explicit ADC credential path with `GOOGLE_APPLICATION_CREDENTIALS`
when using a credentials file.

To verify OAuth persistence, compare the stored expiry before and after a
live diagnostic across a refresh. Restart the container and repeat the check.
Verify the temporary homes disappear and the login directory has no new
conversation history. Never print credential contents.

Provision state and login directories once for container UID and GID 65532.
For rootless Podman use `podman unshare stat -c '%u:%g' PATH` to verify each
directory. Once ownership is correct, omit the recursive `:U` mount option.
It walks the directory tree on every launch and can delay restarts.
On upgrade, verify a synthetic request succeeds before retiring old CLI
history. Session isolation only affects new calls. Keep credentials and
database records separate from any history cleanup.

## Configuration

Environment only; `.env` (git-ignored) is read if present and plain environment
wins. See [.env.example](../.env.example) for a starter configuration. Set `PAKKA_DATABASE_URL` for stateful features. The database role needs permission to create tables at startup. For local JSON development set both `PAKKA_ALLOW_FILE_STORE=1` and `PAKKA_STATE_DIR`.

For [player chat](chat.md), share `PAKKA_CHAT_KEY` with the website, set `PAKKA_CHAT_WEBSITE_URL` to its private base URL and configure model authentication. Run a single chat writer because conversations and consent are cached in memory. Keep the listener private. Other settings follow.

| Variable | Purpose |
|---|---|
| `PAKKA_ADDR` | listen address, default `127.0.0.1:24800` |
| `PAKKA_DNS_HOST`, `PAKKA_TCP_ADDR`, `PAKKA_HEALTH_URL` | live-check targets |
| `PAKKA_CHECK_TIMEOUT`, `PAKKA_MAX_RUNS` | check bounds |
| `PAKKA_AGY_ENABLED`, `PAKKA_AGY_BIN`, `PAKKA_AGY_MODEL`, `PAKKA_AGY_EFFORT` | Antigravity CLI (`agy`) model backend (leave model empty to use `agy`'s default) |
| `PAKKA_AGY_MONITOR_MODEL`, `PAKKA_AGY_MONITOR_EFFORT` | fast/lightweight model for chat moderation screening and support routing |
| `PAKKA_AGY_DECISION_MODEL`, `PAKKA_AGY_DECISION_EFFORT` | stronger model for investigations, `@pakka` agent, and moderation confirmation |
| `PAKKA_AGY_PROVIDER`, `PAKKA_AGY_GEMINI_API_KEY`, `PAKKA_AGY_WORKDIR`, `PAKKA_AGY_TIMEOUT` | optional `agy` provider/auth/isolation overrides |
| `PAKKA_MOD_MONITOR`, `PAKKA_DISCORD_MOD_REVIEW_CHANNEL`, `PAKKA_MOD_CHANNELS`, `PAKKA_MOD_COOLDOWN`, `PAKKA_MOD_MIN_SEVERITY`, `PAKKA_MOD_INGEST_KEY` | conversation moderation monitor and Community review notices |
| `PAKKA_INVESTIGATE_STEPS` | investigation step limit |
| `PAKKA_DISCORD_TOKEN` | enables the bot; channel/guild/role IDs per `.env.example` |
| `PAKKA_FLUXER_ORIGIN`, `PAKKA_FLUXER_UPDATES_CHANNEL`, `PAKKA_FLUXER_BOT_TOKEN` | Optional [Fluxer Updates mirror](publisher.md#fluxer-updates). Set all three only on the publisher host after verifying channel permissions. |
| `PAKKA_SPLATFEST_ENABLED`, `PAKKA_SPLATFEST_INTERVAL` | Splatfest watcher enable flag and poll interval (default `5m`) |
| `PAKKA_SPLATFEST_S1_URL`, `PAKKA_SPLATFEST_S1_JUDD_URL`, `PAKKA_SPLATFEST_S1_JUDD_KEY`, `PAKKA_SPLATFEST_S1_PUBLISH_URL`, `PAKKA_SPLATFEST_S1_PUBLISH_KEY` | OpenSplat, Judd (`JUDD_HISTORY_KEY` Bearer), and Rotationator internal API endpoints for S1 |
| `PAKKA_SPLATFEST_S2_URL`, `PAKKA_SPLATFEST_S2_PUBLISH_URL`, `PAKKA_SPLATFEST_S2_PUBLISH_KEY`, `PAKKA_SPLATFEST_S2_INTERNAL_KEY` | switch-nex `splatoon-2` read/participant endpoint and `bcatserve` S2 `Festival.byaml` publisher (`BCAT_S2_FEST_ADMIN_KEY`) |
| `PAKKA_SPLATFEST_S3_URL`, `PAKKA_SPLATFEST_S3_ADMIN_KEY` | NPLN `splatoon-3` read/admin/participant endpoint and `X-Internal-Key` secret |
| `PAKKA_REWARDS_URL`, `PAKKA_REWARDS_ADMIN_KEY` | OpenPak Rewards internal base URL (`http://openpak-rewards:20180`) and `X-Admin-Key` for staff-approved badge grants and operator Rewards commands |
| `PAKKA_SPLATFEST_COMMUNITY_S1`, `_S2`, `_S3` | target OpenVerse community names (falling back to `Announcements`) |
| `PAKKA_EVENTS_ENABLED`, `PAKKA_EVENTS_INTERVAL` | live-events watcher enable flag (auto-enabled when any event URL is set unless explicitly `false`) and poll interval (default `5m`) |
| `PAKKA_MK8_URL`, `PAKKA_MK8_ADMIN_KEY` | `nex` Mario Kart 8 Weekend Cups URL and `X-Internal-Key` (`MK8_TOURNAMENT_ADMIN_KEY`) |
| `PAKKA_MK8D_URL`, `PAKKA_MK8D_ADMIN_KEY` | `switch-nex` Mario Kart 8 Deluxe Weekend Cups URL and `X-Internal-Key` (`MK8D_TOURNAMENT_ADMIN_KEY`) |
| `PAKKA_ARMS_URL`, `PAKKA_ARMS_ADMIN_KEY` | `switch-nex` ARMS Party Crash URL and `X-Internal-Key` (`ARMS_FESTA_ADMIN_KEY`) |
| `PAKKA_BCAT_URL`, `PAKKA_BCAT_ADMIN_KEY` | `bcatserve` Switch BCAT admin URL and `X-Internal-Key` (falls back to `PAKKA_SPLATFEST_S2_PUBLISH_URL`/`_KEY`) |
| `PAKKA_T99_URL`, `PAKKA_T99_INTERNAL_KEY` | `switch-nex` Tetris 99 participant tracker URL and `X-Internal-Key` (`NX_INTERNAL_KEY`) |
| `PAKKA_ESHOP_API_BASE`, `PAKKA_ESHOP_INTERNAL_KEY` | `nx-shop` store admin API base URL (`http://openpak-nx-shop:20070`) and `X-Internal-Key` for the eShop catalog watcher |
| `PAKKA_NXBAAS_URL`, `PAKKA_NXBAAS_INTERNAL_KEY` | `nx-baas` internal API base URL (`http://openpak-nx-baas:20070`) and `X-Internal-Key` for PakkaOfficial weekend gift drops (falls back to `PAKKA_ESHOP_API_BASE`/`_INTERNAL_KEY` if unset) |
| `PAKKA_FLUXER_ESHOP_SOURCE` | `discord` (default) or `catalog` for direct [eShop notifications](publisher.md#catalog-updates). Configure the store API and internal key, publisher, guild, Updates channel, bot token and eShop role on one host. Check the silent baseline after launch. |
| `PAKKA_COMMUNITY_BULLETIN_TARGET` | Destination for [staff-reviewed bulletins](publisher.md#community-updates). Use `chat` (default) or `fluxer`. The latter requires one writer, persistent storage, Fluxer origin, guild, Updates channel and bot token. |
| `PAKKA_COMMUNITY_URL`, `PAKKA_COMMUNITY_PUBLISH_KEY` | `chat` internal base URL and `X-Publish-Key` used for Community Updates announcements, calendar sync, and multi-language Help Forum entry sync/publishing |
| `PAKKA_HELP_FORUM_SYNC`, `PAKKA_HELP_FORUM_AUTO_ADD`, `PAKKA_HELP_FORUM_SYNC_INTERVAL`, `PAKKA_GUIDES_MEDIA_URL` | Community Help Forum catalog seeding across all 11 help languages (default `true` when `PAKKA_COMMUNITY_URL`/`_PUBLISH_KEY` are set, interval `15m`), automatic multi-language publishing of newly reported triage problems (`default true`), and Video Guides media base URL (`https://openpak.org/media/guides`) |
| `PAKKA_COMMUNITY_RELEASES`, `PAKKA_COMMUNITY_RELEASES_INTERVAL` | Community-built emulator and app release announcer (GitHub + Codeberg) posting new releases to `PAKKA_DISCORD_ANNOUNCE_CHANNEL`. Empty watches built-in defaults (`LemoNX`, `Ryujinx-OpenPak`, `Eden Harbor`, `OpenPak HOME`, `openpak/sd-tool`); set `off` to disable; default interval `1h` |

Never commit credentials, player logs or account data.

## Storage upgrade

Back up PostgreSQL and stop old writers before upgrading. Startup creates
`pakka_chat_messages` with a cascading foreign key. The first append to each
legacy conversation moves its inline messages into rows in the same transaction.
Publisher drafts override the old snapshot individually. Older binaries cannot
read the new writes. Before a downgrade, stop writes and reconcile post-upgrade
changes against the backup. Check [approval recovery](publisher.md#approval-recovery)
for interrupted deliveries.

## Multi-host

Run one Pakka instance on core and bind the host port to `127.0.0.1:24800`.
Keep the gateway, publisher, state, status monitor and scheduled jobs on core.
If enabled, the eShop sync command needs its checkout, toolchain and keys there.

For each remote host, allow TCP 22 from core over NetBird. Pin the SSH host key
and use a dedicated identity with a forced read-only command restricted to the
core peer. Disable forwarding and terminal access. The remote command follows
new operational events and emits only numeric capacity readings and generic
unit failure notices. Revalidate each record on core, assign a trusted host
label and post to the loopback log endpoint. Check for HTTP 202 after a capacity
reading. A disconnected stream resumes with new events and does not replay
history. Keep SSH keys outside the container and model environment.

## Discord warning policy

Use one gateway with durable storage, a review channel, the monitor enabled
at low severity, distinct monitor and decision profiles, and Discord bot
permissions to **Manage Messages**, **Moderate Members**, and **Ban Members**
(with the bot's highest role positioned above moderated member roles). Verify
the review channel is staff-only. With no `PAKKA_MOD_START` the service only
queues cases. Set this variable to the announced RFC3339 instant and
`PAKKA_MOD_GUILD` to the server ID. Map channel IDs in `PAKKA_MOD_LANGUAGES`
as comma-separated `id=lang` fallback entries (`en`, `es`, `pt`, `fr`, `de`,
`it`, `ja`, `ko`, `zh`, `ru`, `pl`, `nl`, `tr`; default `en`) — when the model
identifies the message language, Pakka prefers that language for the private DM.
Restart and check the effective time in the startup log. Remove the start and
restart to pause automatic actions. Preserve the original start when resuming.

For server-wide message screening, enable `PAKKA_MOD_MONITOR=true` and
`PAKKA_MOD_ALL_CHANNELS=true`, set `PAKKA_MOD_GUILD` and leave `PAKKA_MOD_CHANNELS`
empty. Keep review destinations staff-only. Check `all_channels=true` in the
moderation startup event. Human messages and edits in visible guild channels,
forum posts and threads are screened, including newly created ones. Staff log,
alert, review and known ticket channels added by this switch are review-only.
Explicit channel allowlists take precedence. Bot messages, DMs and voice audio
are excluded. Turn the all-channel flag off and restart to restore the usual
exclusions without stopping ordinary screening.

Original gateway messages and message edits (`MessageUpdate` checked by
original creation timestamp) at or after the start qualify; attachment
filenames are screened alongside message text. Guild owners and configured
moderator roles (`PAKKA_DISCORD_MOD_ROLES`) are never auto-deleted, warned,
timed out, or banned. Confirmed `piracy` posts, confirmed `bot_spam` posts, and
confirmed `high`-severity posts across any category are deleted automatically.
A first confirmed piracy request/mention deletes the message and delivers a
private warning (counting on the strike ladder); confirmed piracy
distribution/facilitation or repeat confirmed piracy within 90 days deletes the
message, sends a best-effort private notice with the appeal link, and
automatically bans the user from Discord (without waiting for 5-minute burst
grouping for distribution). Confirmed `bot_spam` (repeatedly spamming or
flooding Pakka auto-response support channels such as `#help`, localized help
channels, or `#bug-reports`, or repeatedly pinging Pakka to flood
auto-responses) deletes the message, sends a best-effort private notice with
the appeal link, and enforces a separate 90-day escalating ladder: a **1-day
timeout** on the first incident, a **7-day timeout** on a repeat incident, and
an **automatic Discord server ban** on a third incident (messages within a
5-minute burst or during an active restriction are grouped as one incident so
one spam burst does not immediately escalate to 7 days or a ban). Ordinary
flagged messages within five minutes of one another across channels count as
one incident. Screening continues for serious reports. DM failure on a warning
leaves the case open without a strike; DM failure on a `bot_spam` timeout or
auto-ban does not prevent the timeout or ban. Check the recipient's DM settings
and use `!pakka mod warn <case>` to retry warnings. Check pending delivery
against Discord before recovering an interrupted write. Never resend a
delivered strike. If a timeout or auto-ban fails, staff must check the member
and case before intervening. Only applied timeouts count. A third day-long
timeout on the ordinary warning ladder needs urgent staff review before expiry.
The server releases timeouts automatically.

Use `!pakka mod reverse <case>` (or the **Reverse warning** / **Reverse
timeout** / **Unban / reverse** button) for a successful appeal. Have someone
other than the original moderator review it (any human moderator may reverse an
automatic Pakka warning, timeout, or ban). Reversal recalculates dependent
timeouts and only changes a matching policy timeout; reversing an automatic
ban unbans the user on Discord and clears that strike. Check any later removal
manually and send the outcome via the appeal route if DMs fail. For permanent
bans outside confirmed piracy and third-strike `bot_spam`, a second moderator
must confirm the same case. Record reasons in the review channel. See the
[player policy](https://docs.openpak.org/players/chat-rules/).

## Process termination

Send `SIGTERM` or `SIGINT` and allow at least ten seconds before forcing a stop.
HTTP shutdown and the wait for triage work share the same six-second deadline.
Check the service logs before retrying interrupted writes.

## Ticket intake

Private tickets start in Companion or on the website. For public support, set
`PAKKA_DISCORD_PUBLIC_SUPPORT=true` on the single gateway, with `PAKKA_MOD_GUILD`,
`PAKKA_AGY_ENABLED=true`, `PAKKA_DISCORD_TRIAGE=true`, Message Content Intent and
permissions to view, read and send messages. Configure `PAKKA_DISCORD_SETUP_CHANNEL`
for Help, `PAKKA_DISCORD_HELP_CHANNELS` for additional comma-separated IDs such as
`id=es,id=pt`, and `PAKKA_DISCORD_BUG_CHANNEL` for Bugs. Channel names are cosmetic.
Check for `public_support=true` in the support monitor startup event.

To use a single Help forum, set `PAKKA_DISCORD_SETUP_CHANNEL` to the public
forum ID and remove archived chat IDs from `PAKKA_DISCORD_HELP_CHANNELS` and
`PAKKA_DISCORD_STICKY_CHANNELS`. Allow Send Messages in Threads. Use native
language tags (English, Español, Português, Deutsch, Français, Italiano,
日本語, 한국어, Polski, Nederlands, Русский). Platform and Solved tags
do not select a language. Require a tag and ask members to choose both a
language and platform. Keep help-videos separate from the monitored forum.
Grant Pakka Manage Threads and configure moderated tags named Open, Awaiting
reply, Solved, Needs staff and Inactive. Leave a free slot on each post.
Only public Help posts are eligible. Owner replies control confirmations and
reopening. A delivered answer or request for information sets Awaiting reply.
An unsuccessful suggestion, verified bug, unresolved assessment or owner
request sets Needs staff. Filter by this tag to review cases. The hourly
scan includes archived posts and skips locked, solved and staff cases.
Status changes preserve other tags and never send a reminder.

For a public Discord Bugs forum set `PAKKA_DISCORD_BUG_CHANNEL` to its parent ID.
Keep the private ticket forum separate. Enable Manage Threads and Send Messages
in Threads for Pakka, and Manage Threads for trusted moderators in Bugs.
Configure moderated New, Investigating, Confirmed, Fixed and Duplicate tags.
Pakka adds New when there is a free slot and no staff tag. Only the starter
receives a greeting. Staff handle replies and tag changes silently update the
status. Moderation continues on every message. Switching the
ID back to a text channel restores ordinary channel triage.

For Staff intake set `PAKKA_BUG_BRIDGE_KEY` to the website's Discord bridge
secret and `PAKKA_TICKETS_WEBSITE_URL` to the trusted internal website origin.
The website's Staff pilot and Discord guild must match. A starter submits
`POST /internal/discord/reports` with key `bug:<thread ID>` and no moderation
subject. Failures retry twice and log the thread ID. Staff queue assignment and
closure are independent of Discord tags. Removing the bridge key disables
submission. Duplicate hints compare normalized titles of at least three words
and twelve characters among older active posts in the same forum.

Pakka accepts standalone questions, direct mentions, replies to Pakka and
`!pakka help <question>`. Help chatter between players skips replies.
Clear matches use the guide catalogue. Bug reports still get evaluated
for staff escalation. The per-user/channel cooldown defaults to two minutes.
Set the public support flag to false and restart to pause replies independently
of quiet guides, ticket handling and moderation. Staff commands retain their
own role and channel checks.

Set `PAKKA_DISCORD_STICKY_CHANNELS` to comma-separated channel IDs on the single core gateway only. Leave it empty to disable. Use a persistent writable `PAKKA_STATE_DIR`. The bot needs channel access, message history, send and unpin permissions. Only allowlisted text channels named `help`, `ayuda` and `ajuda` are supported. Seed each with a pinned message authored by Pakka matching the corresponding text in `internal/discord/sticky.go` exactly. Pakka saves the message ID before unpinning it. If the checkpoint is lost, re-pin the existing guide. Missing or edited guides halt updates instead of creating another copy.

The worker checks every 30 seconds. Only regular player messages and replies count. It posts with notifications, embeds and mentions suppressed, then deletes only the previous matching Pakka message. After interrupted cleanup it adopts the newer copy without posting again.

For an active Discord-origin ticket only, a DM beginning with `#123 ` followed by a message or attachment can add a follow-up. Pakka verifies the original sender and active status before fetching a file. Linked accounts alone do not enable DM delivery of website or app replies. Private staff ticket mirrors, ticket assistance, moderation, operational alerts and publishing remain enabled. Keep the gateway and ticket bridge configured while those workflows depend on them.

Deploy the website with `POST /internal/tickets/{id}/resolve-opening` first.
Set the website’s `PAKKA_URL` to core and match its `PAKKA_TICKETS_KEY` to
`PAKKA_TICKETS_INGEST_KEY` on Pakka. The callback uses `PAKKA_TICKETS_WEBSITE_URL`
and `PAKKA_TICKETS_WEBSITE_KEY` (the website internal key). Set
`PAKKA_TICKETS_AUTO_RESOLVE=false` to turn off automatic first replies.
The default is enabled when both keys are configured.

Only new web and app tickets are considered. The deterministic English
templates in `internal/tickets/resolve.go` cover specific short questions
and error codes. Both the subject and body must match the same rule or
an allowed neutral phrase. The model and generated forum content cannot
close a ticket. Account and save categories, bug reports, attachments,
follow-ups, assigned tickets and ambiguous requests go to staff. Existing
tickets are never scanned. Discord-origin tickets are excluded. A matched
opening skips staff forum creation after the website confirms the write.

## Fluxer bug tickets

Run one poller with durable state on the OpenPak publisher. Set
`PAKKA_FLUXER_ORIGIN=https://community.openpak.org`, `PAKKA_FLUXER_BOT_TOKEN`
and these numeric IDs. Removing `PAKKA_FLUXER_BUGS` and restarting stops intake.

| Variable | Required configuration |
| --- | --- |
| `PAKKA_FLUXER_GUILD` | OpenPak guild |
| `PAKKA_FLUXER_BUGS` | Text parent. Deny everyone send and public thread creation. Allow viewing, history, private thread creation and replies in threads. Give Pakka and trusted moderators Manage Threads and replies on this parent only. |
| `PAKKA_FLUXER_TICKETS` | Staff text queue with an explicit everyone View Channel denial. Allow Pakka read, history and send. |
| `PAKKA_FLUXER_ADMIN_ROLE` | Dedicated administrator role. Membership is checked for each command. |

Use the stock client to open a private thread. Ask reporters to disable
invitations. Thread owners can invite participants. Pakka polls active threads
every ten seconds and asks for platform, game, hardware, firmware and a message.
Consecutive messages between polls count as one answer. A reporter can use
`!restart` before completion to start again in the current language.
Use `!restart en`, `!restart es` or `!restart pt` to restart in English,
Spanish or Portuguese. Only the reporter can change the language. This
resets the recorded answer references and keeps the original messages.
Pakka stores the language with intake progress. Older tickets default to
English. Staff replies and player messages are never auto-translated.
Answers remain in Fluxer. The queue receives a
thread reference. A ticket ID is the numeric thread ID.

In the staff queue send a new, unedited message. Use `!tickets` to list tickets,
`!claim ID` to mark responsibility, `!reply ID text` to reply as Pakka, and
`!close ID` to archive and lock the thread. Claims do not exclude other admins.
`!forward ID reviewed summary` requests a new agent thread only when both
`PAKKA_T3_WEBHOOK_URL` and `PAKKA_T3_WEBHOOK_SECRET` are configured. Review
and redact the summary yourself. The signed request carries that summary,
a report reference and approving admin ID. Pakka omits the player identity,
conversation, attachments and staff notes. A timeout is recorded as
unconfirmed. Check T3 manually before any further action. Repeating the command
cannot trigger a duplicate. The bot stores cursors, thread IDs, intake progress,
claimant ID and handoff status in its own document. It never imports historical
staff commands on initial setup.

### Ticket forum and private replies

Set `PAKKA_FLUXER_BOT_ID` to Pakka's user ID and `PAKKA_FLUXER_FORUM` to
the admin-only Tickets forum. Keep `PAKKA_FLUXER_TICKETS` pointed at the
restricted ticket-commands text channel. Deny everyone View Channel on both.
Grant Pakka forum view, history, send, manage threads and send in threads.
On Bugs also grant Pakka private thread creation. Private thread owners remain
the reporters. For users with parent posting permission, `!ticket` creates a
non-invitable private thread and adds the requester. The default language
is English. The same command accepts one optional language code, such as
`!ticket es` or `!ticket pt`. Do not grant public posting just for language
selection. Reporters may choose a language inside a private thread. On first startup, only
exact unedited commands in the latest page are considered. Gateway presence
and notifications supplement the ten-second poll.

In an open private Bugs thread, the reporter can send `!help` by itself.
Pakka replies in the intake language with static setup, service status,
troubleshooting and staff review guidance. No assistant service is called.
Check that help leaves answer references intact and does not notify staff
as a follow-up after submission. Edited help commands are ignored.

Use the tags Open, Waiting, Claimed, Forwarded, Closed, OpenPak and Fluxer.
Keep this forum private. Pakka adds a post for each active support record
and completed Fluxer intake, one per poll. The support service currently
returns up to 50 records per state. The restricted forum shows a sanitized subject,
report and recent reply excerpts, dates, category and status. Notes and attachment
files stay out. For completed Fluxer reports, Pakka reads the reporter’s answers
by message ID and shows the issue, console, game, setup, firmware and most recent
private thread follow-up. Older intakes require the full prompt and answer sequence for backfill. Missing answers are skipped. Provision only Admins and Pakka with explicit view access. The bot
refuses to update if another override grants visibility. In a post, omit the ID from the
commands above. Use `!show` for current metadata. In ticket-commands,
prefix website ticket numbers with #, for example `!show #12`.
The original support backend handles website and Discord tickets.
In a native Fluxer post, `!reply message` sends a DM. Only a text reply
from the same reporter referencing that specific DM is copied to the
post. The cursor and reference IDs persist so unrelated conversations
are excluded. Delivery can fail when DMs are disabled. Use the private
thread to follow up. A signed T3 request requires an explicit admin
`!forward reviewed summary`.

### T3 Code triage webhooks and callbacks

When `PAKKA_T3_WEBHOOK_URL` is set (and optionally `PAKKA_T3_WEBHOOK_SECRET` for `X-Pakka-Signature: sha256=...`), approving a Discord `#bug-reports` card, running `!t3 [note]` in a `#tickets` thread, or calling `POST /v1/tickets/assist` with `action: "t3"` sends `event: "bug_report_approved"` with `delivery_key`, `subject`, `attachment_details` (carrying `ticket_id` and `message_id` for player-visible ticket attachments), and `images` (freshly fetched `cdn.discordapp.com` / `media.discordapp.net` image URLs only; internal notes and internal note attachments are excluded). Fluxer `!forward` remains summary-only and omits player identity, conversation, and attachments.

Pakka records `deliveryId`, `threadId`, and `threadUrl` when returned by the webhook and persists them on `triage-bugs`. Running `!t3 <note>` or calling `action: "t3"` with a `note` or newly added public ticket attachments on a ticket that already has an opened T3 report sends `event: "bug_report_followup"` (with `delivery_key` set to `followup_id`, `report_id`, `t3_thread_id`, `t3_delivery_id`, and `attachment_details` containing only newly added attachments) to `PAKKA_T3_FOLLOWUP_WEBHOOK_URL` when set, or `PAKKA_T3_WEBHOOK_URL` otherwise.

Two private callback endpoints (authenticated via `Authorization: Bearer` or `X-Internal-Key` matching `PAKKA_T3_WEBHOOK_SECRET`, fail-closed when unset) support two-way thread tracking:

- `POST /v1/triage/reports/{id}/thread` — records `t3_thread_id`, `t3_thread_url` (`t3-thread://` or `https://`), and optional `t3_delivery_id` on an existing report and updates its Discord card.
- `POST /v1/triage/reports/{id}/followup` — posts a curated, staff-only update or clarifying question (`message`, 1–1800 characters) to the ticket's private `#tickets` forum thread (or the report's staff alerts channel). It never messages players directly.

## Fluxer dashboards

Run one Pakka worker with the Fluxer origin, guild, bot ID and bot token
described above. Enable each dashboard independently with a numeric text
channel ID. Start with empty channels. Give Pakka View Channel, Read Message
History and Send Messages on those channels only. Pakka edits one post per
channel about once per minute and looks up its own post after a restart.
If history contains other messages but no matching Pakka card, the worker
leaves it alone. Unset the channel ID and restart to stop refreshing it.
Remove stale cards after disabling a dashboard.

| Setting | Channel and prerequisites |
| --- | --- |
| `PAKKA_FLUXER_STATUS` | `#status` with an explicit everyone Send Messages denial. Requires outbound HTTPS to the public OpenPak status service. |
| `PAKKA_FLUXER_LOBBIES` | `#lobbies` with the same denial. Set `PAKKA_TICKETS_WEBSITE_URL` and `PAKKA_TICKETS_WEBSITE_KEY` or their Discord gate fallbacks. The private website must serve `GET /internal/community/lobby-board`. |
| `PAKKA_FLUXER_ALERTS` | `#alerts` with an explicit everyone View Channel denial. Set `PAKKA_FLUXER_DEV_ROLE` and `PAKKA_FLUXER_ADMIN_ROLE`. Only these roles and the bot may have explicit view grants. |

For an existing installation set `PAKKA_FLUXER_STATUS_MESSAGE`,
`PAKKA_FLUXER_LOBBIES_MESSAGE` and `PAKKA_FLUXER_ALERTS_MESSAGE` to
the original Pakka message IDs on the enabled channels. Each configured
message is edit-only. Missing cards, a different author, an unexpected
heading or changed channel permissions stop that refresh. Status accepts
the exact channel names `status` and `📡・status`. Only the configured
developer and admin roles and Pakka’s own member overwrite may explicitly
grant access to Alerts.

Check the UTC time on each post. Missing health data is reported as unknown.
Alerts use the failed checks from the public monitor. They exclude server logs
and private incident details. The lobby board includes occupied public rooms
and the number of responding servers. It never needs a player token.

### Community interest roles

Use `python3 scripts/community_interests.py` with the existing Pakka
Fluxer origin, guild, bot ID and bot token environment. This is scoped to
the Pakka-owned OpenPak guild. The default run checks for missing roles.
Enable self-assignable role setup for Pakka in Fluxer's instance settings
with zero general rollout and only the owner bot in the included user IDs.
Keep the guild's self-assignable roles feature enabled for members.

Run with `--apply` to create the missing permissionless roles and append
the Emulators and Community projects sections. A retry reuses roles after
a partial run. The script refuses privileged, managed, mentionable or
duplicate matches. Keep other role edits paused during reconciliation
because the section update replaces the full list. Confirm both sections
in Roles and check that the original console and game selections remain.
No subscriptions are assigned and no announcements are sent. To opt in to eShop mentions
on the Updates mirror, set `PAKKA_FLUXER_ESHOP_ROLE` to the verified
numeric eShop role ID and `PAKKA_FLUXER_GUILD` to the matching guild.
Set `PAKKA_FLUXER_UPDATES_SCOPE=eshop` to mirror only app updates.
Use `interests` instead to include reviewed game, console and project headings.
See [Fluxer Updates](publisher.md#fluxer-updates) for the polling rules.

### Fluxer Calendar

Leave `PAKKA_FLUXER_CALENDAR` unset to disable publication. To test, set it
to the ID of a forum named `calendar` in the configured Fluxer guild.
Create Upcoming, Live, Ended and Cancelled tags. Deny everyone Send Messages
on the forum. Grant it only to Pakka's user. Allow members to view, read
history and reply in threads. Give Pakka these permissions plus Embed Links
and Manage Threads. Enable the instance search service for forum search.

Use the same bot settings as the ticket forum, including `PAKKA_FLUXER_BOT_ID`.
Enable the publisher with its OpenVerse credentials. Choose one calendar
source with `PAKKA_FLUXER_CALENDAR_SOURCE`.

- `chat` (default) reads the private Chat calendar via `PAKKA_COMMUNITY_URL`
  and `PAKKA_COMMUNITY_PUBLISH_KEY`.
- `pakka` uses Pakka's public event projection directly. This mode needs
  neither the Chat calendar nor Discord. Enable the relevant event watchers.
  Optional trusted HTTP(S) origins `PAKKA_FLUXER_MK8_ORIGIN` (Wii U) and
  `PAKKA_FLUXER_MK8D_ORIGIN` (Switch) supply official cups via
  `/api/v1/tournaments?official=true&limit=20`. Set `PAKKA_FLUXER_S3_ORIGIN`
  for six hours of rotations via `/api/v1/schedule.json`. Use origins without
  credentials, paths or query strings. The worker sends no credentials to
  these endpoints, refuses redirects and refreshes the snapshot at most once
  per minute. A missing feed leaves other feeds active. No fallback to Chat
  occurs. Keep the same guild, forum and stored state when switching sources.

Unknown sources disable the worker. Source selection does not enable reminder
or group commands. Leave both disabled until their delivery paths are verified.

Choose the relevant categories in `PAKKA_PUBLISH_CATEGORIES` from
`splatfest`, `live_event` and `tournament`. Run one worker with persistent
storage. It checks every 20 seconds and syncs one event at a time up to
28 days ahead. Verify a test event appears once and a schedule change
updates its thread. Missing events alone never signal cancellation.
Confirmed cancellations and elapsed end times lock the thread on refresh.
The publisher kill switch pauses updates. Unsetting the forum ID and
restarting stops sync and leaves existing discussions in place.

If the native website bridge and Fluxer server have reminder delivery
enabled for the same Pakka account, set `PAKKA_FLUXER_REMINDERS=1` to
show the private reminder command on upcoming posts. The code is the
12-character public event marker. Saved reminders, recipients and
delivery status never appear on the forum. Leave the switch unset if
private reminders are unavailable.

Enable `PAKKA_FLUXER_EVENT_GROUPS=1` after the matching website and
Fluxer server support the lobby bot. Live Calendar starters and start
notices then show the event-specific Find players command. The forum
displays no membership data. Disabling the switch removes the command
from active starters on refresh. Previous notices remain in history.

### Fluxer Games

Optional. Create a forum named `games` with tags `Live`, `Beta` and
the catalogue console names (Switch, Wii U, 3DS, Wii, DS). Deny Send
Messages to everyone in the forum and allow it only for Pakka. Allow
members to reply in threads. Grant Pakka thread management for archiving.
Set `PAKKA_FLUXER_GAMES` to the forum ID alongside the existing Fluxer
origin, guild, bot ID and bot token. Configure the matching website
Games integration for personalized reads.

Enabling publishes public forum starters, one title per 15-second poll.
The public catalogue refreshes every ten minutes. Only live and beta
titles with OpenVerse communities are added. Withdrawals require an
explicit status change. A missing entry or an unavailable catalogue
does not remove a thread. Keep the receipt store across restarts. On
receipt loss Pakka checks active threads for the matching title, owner
and game marker. Check archived threads before restoring an old backup.
The publisher kill switch pauses updates. Unset the forum ID to stop
the worker without deleting any conversations.

### Stock Fluxer forum thumbnails

With Games or Calendar enabled, set `PAKKA_FLUXER_COVERS=1` to populate
stock list and gallery thumbnails. Pakka needs Attach Files in the two
forums. It checks at most one existing starter per forum per poll. A
failed fetch or upload backs off for an hour. The normal publisher keeps
running independently. Disabling the option stops uploads and keeps
existing files and discussions.

The worker checks the forum, thread owner, starter author and public
game or calendar marker before editing. It skips starters that already
have attachments. Only public OpenPak title icons and catalogue JPEG paths
are fetched, without bot credentials or redirects. Files must decode as
JPEG or PNG within 2 MiB and 2048 pixels per side. Missing art leaves
a text card. Verify an existing thread keeps its ID, tags and content
and gains one image attachment. Restart and check for duplicate files.

## Capacity stream freshness

Set `PAKKA_EXPECTED_HOSTS` to space-separated trusted collector labels, including
the local hostname when monitoring core. With five-minute capacity samples,
the publisher status response reports waiting after restart, fresh on a
validated sample, and stale after 16 minutes of silence. Unknown hosts do
not register themselves. Keep log intake restricted to the trusted collector.
The counter resets on process restart. A stale record needs investigation of
the source timer and collector before assuming an outage.

## Model work budgets

Enable `PAKKA_ADAPTIVE=true` on core after checking the available profiles. Use Hydrogen Low for the monitor and Neon Medium for decisions and technical triage. Adaptive chat and highlights respect their dedicated overrides. Remove the flag to revert profile selection and disable private advice. Budget checks, aggregate usage and compact chat history remain active.

Discord Help prefetches documentation, guide matches and service status before a single model call for questions with images. Text research uses at most three model calls, with tools disabled on the last call. Each round runs up to four tools and clips each result to 4,096 bytes before the truncation marker. Evaluation errors on Help starters and explicit requests use a localized handoff, editing any research placeholder. This does not retry the model or bypass the task budget.

The service estimates one token per three formatted bytes, adds 1,024 per image and reserves 1,024 for the response. Larger estimated or reported usage is charged after the call. These are admission checks. A running response can exceed its allowance. Single calls and chat turns allow 32,000 units. Triage and investigations allow 48,000 and inherit an enclosing task's remaining allowance. Ticket evaluation caps each tool result at 4,096 bytes before the truncation marker and uses at most three model calls within that allowance. Chat allows 96,000 per conversation per hour. Calls without a conversation ID do not share the chat allowance. Routine traffic shares two million units per five-hour window and leaves one concurrent slot available when the process limit exceeds one. Moderation, investigations and deeper triage bypass the routine pool and retain task and concurrency limits. A denied call appears as a refusal. These local windows start on first use and reset on restart. Provider quotas are independent.

Check /admin/pakka for calls, mean elapsed time including queueing, escalations per call, failures, refusals, verified answer hits and token coverage. Compare these with staff corrections, reopens and moderation reversals before tuning the policy.

## Optional Discord link roles

Only the existing gateway owner runs this job. Leave PAKKA_MEMBERSHIP_KEY unset to disable it. Use the private website base URL in PAKKA_TICKETS_WEBSITE_URL, a dedicated WEBSITE_DISCORD_BRIDGE_KEY of at least 32 bytes as PAKKA_MEMBERSHIP_KEY and the matching guild in PAKKA_MOD_GUILD. Set PAKKA_ROLE_LAYOUT to the reviewed JSON map from the Discord project. It contains Guild and Channels keyed by channel ID with Name, Type, Parent, Console and Game. Keep internal/memberroles/role_channels.json aligned with the approved channel policy.

Provide a writable persistent PAKKA_STATE_DIR and the server members intent. Create one non-mentionable zero-permission ✅ Verified Player role below the bot with no channel overrides. Reserve it for the bot. Exclude it from self-assignment. Allow Manage Roles only for the existing bot. Test in a sandbox before enabling. Verify linking, saving choices, clearing choices, unlinking and an unavailable website.

Every five minutes Pakka requests a complete active-link snapshot from POST /internal/discord/memberships. Invalid snapshots skip the pass. It applies the verification role and selected interests only after checking hierarchy, duplicates, permissions and channel overrides. No private play activity selects roles. A mode-0600 member-roles file tracks Discord IDs and roles added by the bot, preserving previously held manual interests on unlink. Back it up with bot state. Unlinked entries are pruned on successful removal and departed members after a full scan. Removing the key stops synchronization and leaves current roles in place. Never use a cached role to authorize access to account data.

## Suggestions

Use the public support guild and gateway, `PAKKA_DISCORD_SUGGESTIONS_FORUM`
and the same trusted website origin and `PAKKA_BUG_BRIDGE_KEY` as Bugs.
The gateway needs View Channel, Read Message History, Send Messages in Threads,
Add Reactions and Manage Threads in the forum. Keep the ID distinct from
private tickets and Bugs. Set moderated tags New, Under Review, Planned,
In Progress, Completed, Declined and Duplicate. Make decisions in Staff.
If all five slots contain player tags, delivery stays pending until a slot opens.

Active posts sync every five minutes via POST /internal/discord/suggestions.
Votes exclude Pakka's seed reaction. The status at import initializes the
queue. Staff owns subsequent status updates. Decisions poll every 30 seconds.
Delivery updates the moderated tag silently. Only the starter receives a
greeting. Mentions and direct replies are left for staff.
Unset the forum ID and restart the gateway to stop replies and sync.

### Optional Fluxer report summaries

Keep this disabled until the staff bridge enforces moderation access.
Install the website's `scripts/fluxer-native/deploy/report-queue.sql`
and configure a dedicated PostgreSQL login with schema USAGE and SELECT
only on `public.openpak_pending_message_reports`. Verify denial on
`public.fluxer_kv`. Keep the connection local to Fluxer and supply
credentials to the exporter through a protected PostgreSQL service file.

Run the following once per minute under a single writer. Use a private
directory with the same mapped UID as Pakka. The script replaces the
file atomically with mode 0600. A failed query leaves the previous file
intact. An optional command prefix after the filename runs psql inside
a container with stdin attached.

```sh
PGSERVICE=community_reader scripts/refresh-fluxer-reports.sh /srv/reports/current
```

Mount only the directory read-only at /run/reports in Pakka and set
`PAKKA_FLUXER_REPORT_SNAPSHOT=/run/reports/current`. Unset it to disable
the integration. Check the authenticated GET `/v1/staff/reports` route for the
moderation stream. Missing, invalid or stale data yields an unavailable
notice. Check the database view directly during outages or overflow.
Grant no database or container management rights to Pakka.

For verification, use a throwaway cluster with local authentication and
an empty database named pakka_queue_test. Export PGHOST, PGDATABASE and
a writable TMPDIR. Run the website's scripts/fluxer-native/check-queue.sh
then scripts/check-fluxer-reports.sh from this repository. Discard the
cluster after the test.

### Community calendar and multilingual help

Set `PAKKA_COMMUNITY_CALENDAR_DIR` to a dedicated writable directory shared
read-only with the static web server. This replaces forum publication. Pakka
atomically refreshes calendar.json every five minutes from the public schedule
and configured game origins. Serve it with short cache lifetimes. Consumers
should flag data older than 15 minutes. Unset the forum target when using this mode.

Splatoon 3 versus slots use OpenSplat's English queue, rule and stage labels.
Keep the tables in `internal/server/fluxer_calendar.go` aligned with
`splatnet/locales/en_US.json` and the public schedule. Unknown stage IDs
retain a numbered label. Mirror OpenSplat’s visibleModes filter by excluding
the raw league row. Only publish Challenges from scheduled live event slots.
Unknown queues and rules are omitted. Rotation IDs
remain `s3/<start-unix-seconds>` for event links and calendar subscriptions.

For Challenges, GET /api/v1/events.json supplies the numeric rule and two
stage IDs. Keep challengeDetail in internal/server/calendar.go aligned with
the game service’s ruleNames. Rule 0 is Turf War. A missing or unknown rule
leaves the stage pair visible. Invalid pairs are omitted. Each playable slot
retains its own ID as details change. Run
`GOWORK=off go test ./internal/server -run 'Challenge|Calendar'`.

Mount this directory read-only at `web/static/announce/community` on
the website for `/calendar.ics`. If a configured source reports an outage,
Pakka marks the snapshot `complete: false`. Community can still show
available games. Subscriptions retry until the next complete snapshot.

Run `python3 scripts/publish-help-videos.py` with requests installed and
PAKKA_FLUXER_BOT_TOKEN supplied by the secret manager to preview missing
guides. Pass `--publish` to post as Pakka. Each guide links all ten languages.
After a timeout check active and archived threads before retrying.

### Community presence

With PAKKA_FLUXER_ORIGIN set to https://community.openpak.org, a valid
PAKKA_FLUXER_BOT_ID and PAKKA_FLUXER_BOT_TOKEN, Pakka maintains one gateway
connection even when ticket intake is disabled. Expect "Fluxer gateway ready"
after startup. If identification does not produce READY within 30 seconds,
Pakka logs "Fluxer gateway timed out waiting for READY" and reconnects even
if the server still acknowledges heartbeats. Check the next ready log after
a restart. Missed heartbeats and failed identification share the reconnect
backoff capped at one minute. Presence alone never opens tickets or processes commands.
