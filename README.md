# Pakka

OpenPak's AI assistant for players and network maintainers, powered by the Google Antigravity CLI (`agy`).

[OpenPak](https://github.com/openpak) is an open-source, multi-console network where players can keep their identity, friends and community across devices. Multiplayer compatibility depends on each game.

## Roadmap

Pakka will investigate connection problems, collect diagnostic evidence, suggest repairs and verify the outcome. Console homebrew apps and dashboards are intended entry points, starting with selected platforms.

Players will also be able to invite their own AI agent into a shared troubleshooting session. Pakka checks OpenPak services while the player's agent investigates the local setup and carries out permitted repairs. Nexus Chat is a candidate transport; its room creation, access controls and integration terms still need validation. A chat invitation does not authorize changes to a player's device.

For maintainers, Pakka will combine network health signals, player feedback and consented diagnostic results to identify recurring problems, prepare bug reports and propose fixes for human review.

## Current service

Pakka runs as a Go agent harness deployed on an OpenPak server. It connects multi-tier Antigravity CLI (`agy`) model reasoning (a lightweight monitor model for screening/routing and a stronger decision model for investigations, agent replies, and moderation confirmation) to a registered tool set for OpenPak services, with Discord role checks and website-authenticated player chat. Text-only invocations request strict CLI permissions and deny all built-in command, file, URL and MCP tools; invocations carrying downloaded user image attachments stage validated images read-only in a dedicated per-call temporary directory (`allowNonWorkspaceAccess: false`, `agentMode: ""`, explicit `read_file` allow for the staged image directory only, explicit deny on session credentials and all command/write/URL/MCP tools) and delete the directory immediately on exit. Model credentials stay on the server.

See [player chat](docs/chat.md) for access and retention settings and [data use](docs/data-use.md) for filtering, moderation and deletion. Console clients and personal-agent collaboration remain planned.

## Planned recovery milestone

One supported platform, one reproducible connection failure, one reversible repair and a verified retest. Include a service outage scenario where Pakka correctly avoids unnecessary local changes. Broader console support follows working evidence rather than a blanket compatibility claim.

## Project documents

- [Architecture](docs/architecture.md)
- [Implementation plan](docs/plan.md)
- [M1 evidence proposal](docs/m1-proposal.md)
- [Hackathon contribution record](HACKATHON.md)
- [Agent instructions](AGENTS.md)

## Development

Use Go 1.26 or later. [go.mod](go.mod) pins DiscordGo, pgx, x/text and their dependencies. Build standalone with the workspace disabled.

```sh
GOWORK=off go build ./...
GOWORK=off go vet ./...
GOWORK=off go test -count=1 ./...
gofmt -l .
```

Run the harness (listens on `127.0.0.1:24800` by default):

```sh
GOWORK=off go run .
curl localhost:24800/healthz
curl -X POST localhost:24800/v1/runs -d '{"mode":"fixture","scenario":"local-misconfig"}'
curl -X POST localhost:24800/v1/investigations -d '{"mode":"fixture","scenario":"service-outage","symptoms":"cannot connect"}'
```

Configuration is environment-only (see `.env.example`; copy to `.env`,
which is git-ignored, for local secrets — plain environment wins):
`PAKKA_ADDR`, `PAKKA_DNS_HOST`, `PAKKA_TCP_ADDR`, `PAKKA_HEALTH_URL`,
`PAKKA_CHECK_TIMEOUT`, `PAKKA_MAX_RUNS`, `PAKKA_AGY_ENABLED`, `PAKKA_AGY_BIN`
(default `agy`), `PAKKA_AGY_MODEL` / `PAKKA_AGY_EFFORT` (empty = `agy`'s default),
`PAKKA_AGY_MONITOR_MODEL` / `PAKKA_AGY_MONITOR_EFFORT` (fast model for chat
screening & routing), `PAKKA_AGY_DECISION_MODEL` / `PAKKA_AGY_DECISION_EFFORT`
(stronger model for decisions & tool loops), `PAKKA_AGY_PROVIDER`,
`PAKKA_AGY_GEMINI_API_KEY`, `PAKKA_INVESTIGATE_STEPS`.
Live-check targets come only from the environment, never from requests.
Live investigations need `agy` CLI enabled; fixture mode works without it.

Never commit credentials, player logs, account data or private research. Use synthetic diagnostic fixtures in public examples.

## Website and Companion support

Both surfaces read and write the same website ticket. On a new request, Pakka
checks for a single clear question covered by a video, a game update prompt
or a documented limitation. The answer and closure are saved together. Replying
in either surface reopens the existing ticket for staff. This path does not
require a Discord connection or a language model. See [ticket intake](docs/deploy.md#ticket-intake).

## Maintenance

Dependabot checks Go modules, GitHub Actions and container images weekly.
A separate weekly [CLI check](.github/workflows/cli-version.yml) compares
both pinned downloads with the upstream manifests. Review and test updates
before releasing. See the [operator guide](docs/deploy.md) for volume ownership
and temporary session storage.

## Discord

The harness doubles as a Discord bot when `PAKKA_DISCORD_TOKEN` is set. The
bot runs the same in-process checks and investigations as the HTTP API.

Setup: create an application at
[discord.com/developers/applications](https://discord.com/developers/applications),
add a Bot, copy its token, and enable the **Message Content Intent** (without
it the bot cannot read commands). Invite it via OAuth2 URL Generator with the
`bot` scope and Send Messages + Read Messages/View Channels permissions.

Staff commands (prefix `!pakka`, configurable via `PAKKA_DISCORD_PREFIX`):

- `!pakka help` — usage
- `!pakka run [scenario] [fixture|live]` — run checks (default: all-pass fixture)
- `!pakka investigate [fixture [scenario]|live] <symptoms>` — diagnose a problem
- `!pakka eshop` — eShop update watch status (tracked/behind titles, last sync)
- `!pakka splatfest [status] [s1|s2|s3]` — Splatfest status across Splatoon 1, 2, and 3 (staff: `results`, `dry-run`, `propose`, `reward`, `approve`, `reject`, `poll`, `cancel s3 <id>`)
- `!pakka events [status] [kind]` — Live events status across Splatoon 3 (Big Run, Eggstra Work, Challenges), Mario Kart 8 / 8 Deluxe cups, ARMS Party Crash, Pokémon SV Tera Raids, and Tetris 99 Maximus Cups (staff: `dry-run`, `propose`, `reward`, `approve`, `reject`, `poll`, `cancel <kind> <id>`)
- `!pakka mod list|show|warn|reverse|dismiss|silence|kick|ban` — review and act on flagged chat moderation cases (staff only)

With `PAKKA_DISCORD_PUBLIC_SUPPORT=true`, Pakka answers player questions in
the configured Help and localized help channels of `PAKKA_MOD_GUILD`.
In a Help forum, start a post with a question and choose a language and
platform. Pakka uses the title and body, reads the language tag and replies
inside the public thread. Follow up by replying to Pakka or mentioning it.
Ordinary thread comments stay silent, including staff advice. Moderation and
owner status updates still run. Explicit follow-ups skip automatic guide replies.
If research fails on a new Help post, Pakka leaves a short reply and
marks the post Needs staff when the status tag is available.
Private threads and unrelated forums stay outside public triage.
Pakka labels new questions Open and delivered answers Awaiting reply. Only
the author's clear confirmation (for example “solved”, “ya funciona” or
“funcionou”) automatically marks a post Solved. “Reopen” resumes a solved
post. Failed suggestions and “needs staff” flag a post for review. Unanswered
questions become Inactive after seven days without messages.
In text channels, ask directly, mention Pakka or reply to its answer. Clear matches in Help
get a link to the matching multilingual Discord video thread. Bugs still go through verification
before Pakka adds a related video and flags confirmed problems for staff.
When Bugs is a Discord forum, Pakka acknowledges each public starter, suggests
earlier active posts with matching titles and submits a link to the Staff
Discord reports queue when configured. Staff handle all follow-ups. Pakka skips
public triage for the entire thread, including mentions. Fixed tags are silent.
Existing private ticket follow-ups and quiet guides remain available.
See [ticket intake](docs/deploy.md#ticket-intake) for settings and rollback.

Commands require a configured moderator role or the current guild owner in an allowed channel. Set `PAKKA_MOD_GUILD` to restrict staff tools to one guild.

Set `PAKKA_DISCORD_GUILDS` to a comma-separated guild allowlist to restrict
where the bot answers (empty = everywhere it can read). Live investigations
need `PAKKA_AGY_ENABLED=true` too. Discord identity is never treated as an
OpenPak account.

Channel gating: `PAKKA_DISCORD_CHANNELS` limits where commands work (empty =
everywhere). `investigate` can be further restricted with
`PAKKA_DISCORD_OPS_CHANNELS` (empty = unrestricted).

Status monitor: with `PAKKA_DISCORD_STATUS_CHANNEL` and
`PAKKA_STATUS_TARGETS` (`name=https://...` or `name=tcp://host:port`,
comma-separated) set, the bot polls every `PAKKA_STATUS_INTERVAL` (default
60s) and posts up/down transitions to the status channel. DOWN pages only
after `PAKKA_STATUS_DOWN_AFTER` consecutive failures (default 3), and the
posts carry triage inline: failing duration and bad-poll count going down,
outage length coming back up. The first poll only baselines, so restarts
never flood. With `PAKKA_DISCORD_ALERTS_CHANNEL` set, transitions are also
recorded in Community as tagged staff alerts (`[Area - service] ...` for targets
named `Area/service`, `[Status - name]` otherwise). `!pakka ack <service>
[duration]` silences a flapping target (default 1h, recovery clears
early); bare `!pakka ack` lists. `PAKKA_STATUS_DEPENDS`
(`child=parent,...`) suppresses cascade pages: a child failing while its
parent is posted-down stays silent, and pages if still failing once the
parent recovers.

Community staff delivery: the configured Discord IDs for logs, alerts and
moderation identify traffic to divert to **Staff → Logs**. Pakka keeps the latest
100 sanitized entries per stream in durable storage. Staff can filter by
service, error and moderation. Review summaries omit excerpts and user details.
Use the case ID with staff commands in an authorized command channel. No new
Discord review cards are sent, even when storage fails.

Log watching: a host service on core submits filtered operational signals
to the loopback `POST /v1/log-events` endpoint. Core collects remote signals
over restricted SSH on NetBird.
Pakka filters by `PAKKA_LOG_WATCH_UNITS` (glob list, default `openpak-*`),
posts priority warning+ to `PAKKA_DISCORD_OPS_ALERTS_CHANNEL` and
moderation signals to `PAKKA_DISCORD_MODLOG_CHANNEL`, with a 30-minute
cooldown per distinct message. Both feed Community staff logs. Actionable `[Area - service]` alerts go to
`PAKKA_DISCORD_ALERTS_CHANNEL` instead. The ingest endpoint is reachable
only through loopback on the core host.

Chat moderation monitor: with `agy` enabled and `PAKKA_DISCORD_MOD_REVIEW_CHANNEL`
(defaults to `PAKKA_DISCORD_MODLOG_CHANNEL`) set, Pakka monitors conversations
(including message edits and attachment filenames, in any language, with
OpenPak/Switch Patcher/homebrew domain context) across Discord (ordinary channels by default,
an optional `PAKKA_MOD_CHANNELS` allowlist, or `PAKKA_MOD_ALL_CHANNELS=true`
to include staff feeds and ticket threads for review), website/app player chat, and external chat
services posting to `POST /v1/moderation/messages` (authenticated with
`PAKKA_MOD_INGEST_KEY` when set). A lightweight monitor model
(`PAKKA_AGY_MONITOR_MODEL`) screens messages in conversation context; when a
stronger decision model (`PAKKA_AGY_DECISION_MODEL`) is configured, it fetches
wider surrounding Discord channel context (messages before, replied-to, and
after, with a brief follow-up window for `self_harm`) and runs a second-pass
check to drop false positives (including figurative `self_harm` euphemisms or
gaming hyperbole) and recommend an action. By default
staff review each flag. With the optional
[Discord warning policy](docs/deploy.md#discord-warning-policy) enabled,
confirmed piracy, support-channel `bot_spam`, and high-severity posts are
deleted automatically; a first confirmed piracy request issues a private
warning (counting on the strike ladder), and confirmed piracy distribution or
repeat piracy within 90 days triggers an automatic Discord ban (reversible by a
human moderator). Confirmed `bot_spam` (repeatedly flooding Pakka-monitored
support channels or pinging Pakka to flood auto-responses) escalates within a
rolling 90-day window from a 1-day timeout to a 7-day timeout and then an
automatic Discord ban on a third offence (all reversible by a human moderator).
Confirmed minor warnings send a private notice; three warnings in 14 days
trigger a one-hour timeout, the third such timeout in 30 days becomes 24 hours,
and a third day-long timeout in 90 days goes to staff for removal review. Only
staff can kick; permanent bans outside confirmed piracy and third-strike
`bot_spam` require two distinct moderators. External chat remains review-only.

Deploy Pakka only on the core server. Keep the Discord gateway, publisher,
monitoring and scheduled jobs together there. Remote hosts need no Pakka
container, listener or application credentials. See [remote alerts](docs/deploy.md#multi-host).

eShop watch: with `PAKKA_ESHOP_API_BASE` (the `nx-shop` store admin API root, e.g.
`http://openpak-nx-shop:20070`), `PAKKA_DISCORD_ALERTS_CHANNEL` (staff-only) and
`PAKKA_DISCORD_ANNOUNCE_CHANNEL` (#announcements) set, Pakka polls the
eShop catalog every `PAKKA_ESHOP_INTERVAL` (default 1h) plus each tracked
title's upstream GitHub releases. Transient catalog fetch errors retry with
short backoff before posting `[Switch - eshop] catalog unreachable`, so brief
container restarts do not fire false alerts. Titles whose catalog source is a GitHub
release URL track that repo directly; `PAKKA_ESHOP_SOURCES` (sources.json
format, inline or `@path`) covers the rest. `PAKKA_GITHUB_TOKEN` lifts the
releases rate limit. A new upstream release posts `[Switch - eshop] ...`
to alerts and, with `PAKKA_ESHOP_SYNC_COMMAND` set (e.g. hbstore-tools
`./run-hb.sh sync` on a host with the toolchain and keys), triggers the
pipeline that builds the new NSP and publishes it — single-flight with
`PAKKA_ESHOP_SYNC_TIMEOUT` and `PAKKA_ESHOP_SYNC_COOLDOWN`. When new
versions land in the catalog, Pakka posts to #announcements: one update
keeps its own notice, several landing in the same poll share a single
digest listing. Brand-new titles get the same treatment: one arrival keeps
its own `:new:` notice, several share a single listing. A drifted title
that still hasn't landed six hours after its release was announced gets
one `[Switch - eshop] … failed to update` staff alert instead of public
silence. Every `PAKKA_ESHOP_DIGEST_INTERVAL` (default 168h) Pakka posts
one staff digest of titles stuck behind upstream. The first poll only
baselines, so restarts never flood. After each sync, run-hb.sh posts the
broken-package set to `POST /v1/eshop-broken`; packages still broken after
`PAKKA_ESHOP_BROKEN_AFTER` (default 168h) get one staff alert, batched.
Broken first-seen persists in Postgres (`PAKKA_DATABASE_URL`; see State below), so redeploys keep the clock.

**One shop surface for every console.** The broken tracker is per console:
`POST /v1/shop/broken` takes `{"console": "wiiu", "broken": {...}}`, and
`POST /v1/eshop-broken` stays as an alias for `console=switch` (run-hb.sh
keeps working). `PAKKA_SHOP_CONSOLES` (default `switch`, e.g. `switch,wiiu,ps3`)
names the managed consoles; `PAKKA_SHOP_CORE_URL` and `PAKKA_SHOP_CORE_KEY`
point at shop-core, where the broken state is then kept durably (table
`shop_broken`; the Switch's old state doc is migrated there once). Alerts
read `[Switch - eshop]` for the Switch and `[<Console> - shop]` for the rest.
`!pakka shop [console]` shows every shop's status (`!pakka eshop` is
unchanged); staff also get `shop sync|pause|resume <console>`,
`shop retire|unretire <console> <title> [reason]` (hides from new buyers,
owners keep their download), `shop broken [console]` and `shop runs [console]`.

Game landings: with `PAKKA_NEWS_ADMIN_BASE` (default
`http://openpak-news-experiment:20043`), `PAKKA_NEWS_ADMIN_KEY` and both
announce channels set, `POST /v1/land` (`name`, required `image_url`,
optional 16-hex `title_id`, optional one-paragraph `blurb`) lands a game
end to end: a news channel for the game, launch articles in OpenPak Games,
OpenPak News and the new channel (all carrying the game's cover image),
publish to consoles, a #announcements post, and a staff report.
Re-landing an existing channel answers 409; partial failures name the step
and what completed, and page staff. Run from the workstation with
`clients/tools/land-game.sh "Name" "<image-url>" [title-id] [blurb...]`.

Deploy confirmations: `POST /v1/announce` (`channel`, `text`) relays one
operator post to Discord (localhost-only, redacted, 2000 chars max).
Verify `/healthz` first, then confirm from the workstation with
`clients/tools/pakka-announce.sh <channel-id> <text...>` — e.g.
`[Switch - nx-baas] deployed v1.2.3, healthy` to Community staff alerts.

Feature announcements: `clients/tools/announce-feature.sh "<title>" "<text>" "<image-url>"`
posts one feature everywhere in one command: Discord #announcements (the
`/v1/announce` relay; the image URL goes on its own line so Discord embeds
it), an OpenVerse Announcements post and an OpenPak News article (both queued
as publisher drafts and approved as the operator, so the audit log records
them; News gets the image as its banner via `news.publish` `image_url`).
The script appends the alpha notice ("OpenPak is in alpha: everything here is
experimental and may change or break.") to every post automatically.
**A cover `image_url` is required for every Switch News article** (`news.publish`,
`send_as_news`, and `POST /v1/land` reject requests without one): use a 16:9
game screenshot or custom artwork featuring the game logo/name for game posts,
or fitting topic-specific artwork for OpenPak news (never reuse the same
generic fallback imagery). Keep key text/logos inside the middle 65%
vertically so both the 358×201 Switch News card and the 800×364 hero crop
cleanly. The image must be a JPEG on our own host, e.g. a file under
`https://openpak.org/static/announce/`.
The OpenVerse Announcements community takes no images, so that post is text
only. Text must fit Discord's 2000 characters and News's 1200 bytes, in
points wording, with no claim that has not been tested. `ANNOUNCE_DRY_RUN=1`
prints the payloads and sends nothing.

Release watch: with `PAKKA_RELEASE_WATCH` (comma-separated openpak/*
repos) set, Pakka nudges staff once a repo's latest release ages past
`PAKKA_RELEASE_STALE_AFTER` (default 72h) without a newer one:
`[Releases - pakka] v0.8.0 released 4d ago — confirm it's deployed.` The
first sight of a tag baselines silently, so pre-existing old releases
never nag; state persists in Postgres (`PAKKA_DATABASE_URL`).

Community release watch: when `PAKKA_DISCORD_ANNOUNCE_CHANNEL` is set,
Pakka polls OpenPak SD Tool and watched community-built emulators and apps on GitHub and
Codeberg every `PAKKA_COMMUNITY_RELEASES_INTERVAL` (default 1h) and
posts new releases to the public announcements channel (auto-crossposted
and mirrored to the Community Updates feed). When `PAKKA_COMMUNITY_RELEASES`
is empty, Pakka watches the built-in community apps (`LemoNX`,
`Ryujinx-OpenPak`, `Eden Harbor`, and `OpenPak HOME`); set `PAKKA_COMMUNITY_RELEASES=off`
to disable or pass a comma-separated list of `[forge:]owner/repo[|Name|Summary]`
entries (or full GitHub/Codeberg URLs). First sight baselines silently
and state persists in Postgres (`community-releases`). The built-in list also includes
`openpak/sd-tool`. Only new stable SD Tool tags with both architectures for
Windows, Linux and macOS and a nonempty SHA256SUMS.txt are announced.
Renames, older publication dates, drafts and prereleases do not trigger a post.

Splatfest orchestration: with `PAKKA_SPLATFEST_S1_URL` / `_JUDD_URL` / `_JUDD_KEY` /
`_PUBLISH_URL` (Rotationator internal API), `PAKKA_SPLATFEST_S2_URL` / `_PUBLISH_URL` /
`_INTERNAL_KEY` (`switch-nex` + `bcatserve`), `PAKKA_SPLATFEST_S3_URL` (`npln`),
and `PAKKA_REWARDS_URL` / `_ADMIN_KEY` (`openpak-rewards`), Pakka monitors
Splatfests across all three games, baselines silently on first start,
posts templated lifecycle and result updates (`announced`, `started`,
`halftime`, `result`) to OpenVerse and `#announcements`, lets staff
dry-run, propose (`splatfest.publish` draft -> staff approval), and
cancel S3 schedules, and lets staff preview and grant verified event/supporter
Rewards items (`splatfest.reward`) via `!pakka splatfest`, `@pakka`
(`splatfest_status`, `propose_splatfest`), `/v1/splatfest/*`, and website `/admin/pakka/splatfest`.
Each game's owner service keeps its own encoder, BOSS/BCAT keys, and DB.

Live events orchestration: with `PAKKA_SPLATFEST_S3_URL` (`npln`), `PAKKA_MK8_URL` (`nex`),
`PAKKA_MK8D_URL` / `PAKKA_ARMS_URL` / `PAKKA_T99_URL` (`switch-nex`), and `PAKKA_BCAT_URL`
(`bcatserve` for Pokémon SV Tera Raids and Tetris 99 Maximus Cups), Pakka monitors all 8
live-event kinds (`s3_big_run`, `s3_eggstra_work`, `s3_challenge`, `mk8_cup`, `mk8d_cup`,
`arms_party_crash`, `sv_tera_raid`, `t99_maximus_cup`), baselines silently on first start, posts
templated `announced`, `started`, and `result` updates (`live_event` and `tournament` categories),
and supports dry-run validation, staff-approved scheduling (`events.publish`), cancellation, and
participant reward grants (`events.reward`) via `!pakka events`, `/v1/events/*`, and website
`/admin/pakka/events`.

PakkaOfficial weekend gift & visit events: with `PAKKA_NXBAAS_URL` / `PAKKA_NXBAAS_INTERNAL_KEY`
(set explicitly to `http://openpak-nx-baas:20070` when `PAKKA_ESHOP_API_BASE` points directly at `nx-shop`;
otherwise defaults to `PAKKA_ESHOP_API_BASE` / `PAKKA_ESHOP_INTERNAL_KEY`), Pakka runs recurring
`PakkaOfficial` weekend gift series (`official.gift_drop`), auto-drafting each weekend's drop
48 hours ahead with a dry-run preview into `publisher-queue` for single-staff approval before
delivering ACNH reward letters (`/api/v1/rewards`, default) or postcards (`message_cards`) through
`nx-baas` `/internal/acbaa/gift-drops` (honoring per-account `opt_out_official_gifts`
preferences). Managed over `/v1/official-events/*` (`status`, `series`, `dry-run`, `propose`,
`tick`, `visit`) and reflected in `/v1/community/calendar`.

## Community

- [OpenPak](https://openpak.org)
- [Discord](https://discord.gg/dmztkueT5u)

## Docs

- [Protocol](docs/protocol.md): HTTP API, Discord commands, background jobs.
- [Deploy](docs/deploy.md): build, image, environment, multi-host.

## License

AGPL-3.0-only. See [LICENSE](LICENSE).

## State

All durable state (eShop broken first-seen, release watch, community releases, publisher queue, mirror and audit, chat
conversations and consents) lives in Postgres, so one database backup covers it. Set
`PAKKA_DATABASE_URL`; tables are created at start with a pool of at most 3 connections. Any feature
that keeps state refuses to start without it (an instance running none of them, like the
diagnostics-only status box, needs no database). On start, JSON files found in `PAKKA_STATE_DIR` are
copied in once (existing rows are never overwritten and each file is then renamed `<name>.imported-20261104` so an erased row cannot come back at the next start). For local
development only, `PAKKA_ALLOW_FILE_STORE=1` keeps state in JSON files under `PAKKA_STATE_DIR`.
Tests that need Postgres read `PAKKA_TEST_DATABASE_URL` and run with `-p 1`.

See [Fair play](docs/fair-play.md) for the optional server-side moderation queue.

### Game network diagnostics

Staff in a configured ops channel can use `!pakka network mario-kart-8-deluxe`.
Set `PAKKA_NETWORK_TARGETS` to a JSON map of exact title slugs to trusted HTTPS
origins or loopback HTTP listeners, for example
`{"mario-kart-8-deluxe":"http://127.0.0.1:22152"}`. Set
`PAKKA_NETWORK_DIAGNOSTICS_KEY` to the same dedicated secret as
`SWITCH_NEX_DIAGNOSTICS_KEY` on those servers (at least 32 bytes).
Only aggregate counters are returned. Lobby age and traversal reports do
not establish gameplay duration or explain an individual player's disconnect.

The same command reads Wii U/3DS NEX (`NEX_DIAGNOSTICS_KEY`), NPLN
(`NPLN_DIAGNOSTICS_KEY`) and Wii/DS NATNEG (`WFC_DIAGNOSTICS_KEY`, slug
`wfc-natneg`) when configured with the matching read-only secret. The title
must match the server response exactly. NPLN reports ICE credential issuance,
Wii/DS reports NATNEG results across games, and legacy NEX reports client
traversal verdicts. All values reset on service restart.

On a trusted private Podman bridge only, `PAKKA_NETWORK_PODMAN=1` also
permits HTTP to the host gateway `host.containers.internal` and the
matching `openpak-<title-slug>` container. Specify each origin and port
explicitly. Diagnostics requests bypass HTTP proxies and reject redirects.

Use `unix://mario-kart-7` for a matching per-title Unix socket. Mount
the diagnostics directory read-only at /run/openpak-net with one subdirectory
per configured slug, each containing counters.sock. The same bearer check
applies on the socket. Arbitrary paths are rejected.

Use `terraria-wiiu` for the private Wii U NEX socket and `terraria` for Switch ICE. Both titles report `terraria` on the wire.

## Rewards administration

Operators can list missions and metric limits with `pakka rewards missions ACTOR_ID`
and `pakka rewards metrics ACTOR_ID`. Use the acting administrator's OpenPak
account ID. To replace a mission, pass its ID and the complete reviewed JSON
definition on stdin, for example `pakka rewards missions ACTOR_ID race-daily < race.json`.
Include `reward_points`, `target`, `active` and `auto_claim` alongside the title,
kind, metric and any existing requirements, dates or item grant. Omitting optional
fields resets them. Use `pakka rewards metrics ACTOR_ID METRIC_ID` with
`daily_cap`, `max_delta` and `enabled` to update an existing metric.
These commands use the configured Rewards URL and admin key. They run outside
the chat and model interfaces. Rewards audits successful updates.

For an incremental sum metric, `points_per_unit` converts each server-confirmed
unit into that many points. Leave it at zero for normal counters, progression
and any activity already rewarded by a mission. Only enable it for authoritative
awards with stable occurrence IDs. The daily cap times the rate cannot exceed
1,000 automatic points per account for that metric. Held events keep their
original rate for staff review. Omitting the rate on an update preserves it.

## Native Community pilot

The optional [Community assessment endpoint](docs/data-use.md#community-screening)
lets chat use Pakka's monitor and second reviewer independently of Discord.
It does not publish to any channel or issue automatic penalties.

The optional [Community publisher](docs/publisher.md#community-updates) sends
reviewed bulletins to Pakka Updates from the website staff queue.
Set `PAKKA_COMMUNITY_BULLETIN_TARGET=fluxer` for direct delivery to
Community with two administrators and no Discord dependency. The default
destination remains chat.

The Community Status, Lobbies and Alerts dashboards can refresh existing
cards by ID without creating a replacement. See the Fluxer dashboards
section of `docs/deploy.md` for permissions and configuration.

The public schedule snapshot includes a `complete` boolean. Consumers
that reconcile missing events as cancellations must wait for a fresh,
complete snapshot. See `docs/deploy.md` for the shared directory.

Community calendar reads use GET /v1/community/calendar with the existing
Community ingest key in X-Internal-Key. Keep this route private. Enable
the Splatfest and live event watchers for the corresponding sources. Only
scheduled times, opaque identifiers, public labels and event details go to chat.
Each playable Challenge slot lists the reported rule and stage pair when
available. Changing these details preserves the slot ID. An unavailable source is reported
separately. No publisher credentials or participant lists go to the client.

### Community ticket assistance

The authenticated website bridge can request a private suggested reply, open or follow up on a manual T3 Code thread (with optional `note`), or query its linked thread metadata (`action: "t3_status"`) through `POST /v1/tickets/assist`. This requires the configured ticket ingest key. Pakka reloads the ticket and excludes internal notes and internal note attachments. Drafts use player-visible text, attachment names and eligible images. Ticket evaluation includes at most three model calls, including any initial classification. The last call has no tools and asks for a reply based on available evidence. Staff review the private draft before sending. The draft response returns the staff-only recap in `staff_summary`, separately from the player-facing `result`. T3 Code escalations send a signed webhook containing the subject, player-visible discussion, structured `attachment_details` (including `ticket_id` and `message_id` for player-visible ticket attachments), and fresh Discord CDN image attachment links (when mirrored in the staff ticket thread). Subsequent `!t3 <note>` runs or `action: "t3"` calls with a `note` or newly added public attachments on an already-opened ticket send `bug_report_followup` updates containing only newly added attachments instead of opening a duplicate thread.

### Public Updates feed

PAKKA_COMMUNITY_FEED_DIR enables a read-only mirror of Pakka’s own public Discord announcements for Community. See [the publisher guide](docs/publisher.md#community-updates).

### Discord Help Channels, Video Guides & Community Help Forum

Direct messages, ticket panels and rotating English, Spanish and Portuguese guides point to Discord’s help-videos forum and private web support. Keep the slug-to-thread mapping in `internal/helpforum/discord.go` current when adding guides. Verify each Discord starter post against its video filenames. Unknown topics fall back to the searchable forum. Internal forum links stay out of public answers.

- **Multi-language Community Help Forum sync:** Reusing `PAKKA_COMMUNITY_URL` and `PAKKA_COMMUNITY_PUBLISH_KEY` (`PAKKA_HELP_FORUM_SYNC`, default `true` when configured; interval `PAKKA_HELP_FORUM_SYNC_INTERVAL`, default `15m`), Pakka idempotently seeds and maintains all 19 curated problem guides (all 15 Video Guides plus core recurring troubleshooting topics) across every active public Help forum language channel on `openpak-chat` (`help`, `ayuda`, `ajuda`, `aide`, `hilfe`, `aiuto`, `ヘルプ`, `도움말`, `pomoc`, `hulp`, `помощь`).
- **Staff commands:** `!pakka help-forum status`, `!pakka help-forum sync`, and `!pakka help-forum add <tag> <slug> | <title> | <body>`.

The optional [native Fluxer Updates mirror](docs/publisher.md#fluxer-updates)
sends new public Pakka announcements with an optional image to a read-only
channel. The bot applies corrections to recent posts. It starts with a silent baseline and is disabled by default.

For [direct eShop notifications](docs/publisher.md#catalog-updates),
select `PAKKA_FLUXER_ESHOP_SOURCE=catalog`. This read-only poller
can run without a Discord bot. It sends approved update templates
to eShop subscribers and suppresses duplicate Discord copies.
Each listed Switch app links to its OpenPak catalogue entry and includes
a filtered change note when available.

[Fluxer bug tickets](docs/deploy.md#fluxer-bug-tickets) guide a player through
five questions in English, Spanish or Portuguese in a private thread.
Send `!help` there for setup and connection guides without advancing the report.
Administrators manage replies and approve a signed
T3 handoff in the restricted tickets channel.

The restricted ticket forum also tracks open and waiting support records.
For Fluxer reports, Pakka routes replies to a specific support DM back to
the corresponding forum post.

### Guide checks and staff review

Website and app drafts use the same matcher as ticket intake. An optional
guide check has no publication side effects. Recent confirmed account,
connectivity, matchmaking or shop incidents can replace advice with a
status link and suppress automatic closure. Catalog checks use the latest
successful Switch shop poll and exact known names. Unknown titles do not
establish availability. See [protocol](docs/protocol.md) for read-only
preflight and staff metrics, [deployment](docs/deploy.md) for stream
labels and [publishing](docs/publisher.md) for partial retries.

## Adaptive model routing

Set `PAKKA_ADAPTIVE=true` to enable the [routing policy](docs/architecture.md#adaptive-routing) with the configured monitor and decision profiles. See [work budgets](docs/deploy.md#model-work-budgets) and the [staff API](docs/protocol.md#staff-model-review). Website and Community app tickets share the same review history.

### Suggestions forum

With public support enabled, set `PAKKA_DISCORD_SUGGESTIONS_FORUM` to a
dedicated public forum ID. Pakka acknowledges new posts, adds a thumbs-up
reaction and suggests similar older titles in the greeting. Staff handle all
follow-ups. OpenPak Staff decisions update tags silently.
Existing posts are imported quietly. See [deployment](docs/deploy.md#suggestions).
