# Publisher

Pakka is OpenPak's publisher and the official OpenVerse account. The owner decided this on 2026-11-01. It is implemented as explicit, scoped, audited permissions, not a blanket bypass. Code: `internal/publisher`.

## Player-facing tone

Every announcement, OpenVerse post, Community update, Discord `#updates` post, player chat reply, and Switch News article produced by Pakka is written for players, not developers:

- Describe features, modes, events, and Rewards in plain, friendly language focused on what players can do.
- Never include internal protocol/transport names (`NEX`, `NPLN`, `BCAT`, `BOSS`, `Pia`, `TURN`, `STUN`, `DataStore`, `PlayLog`, `webview`, `Demonware`, `PlayFab`, `EOS`, `UGS`, `GameSpy`, `NATNEG`, `SAKE`, `NAS`, `NASC`, `NNCS`, `BAAS`, `Penne`, `Lhub`, `ovln`), internal service/repo/container names (`switch-nexd`, `nx-baas`, `bcatserve`, `nn-account`, `shop-core`), RPC codes, port numbers, build/version internals, or raw hex title IDs.
- Never include raw internal event IDs or BCAT pack directories (`JUEA-00201`, `ev0001`), placeholder team IDs (`alpha`/`bravo`/`charlie`), raw environment variable names (`PAKKA_*`, `BCAT_*`, `NPLN_*`) or backend error prefixes, retired emulator names (`Ryujinx`, `Citron`, `Cemu`, `Dolphin`, `Eden`), or AI tool/CLI names.
- Guardrails enforced in code:
  - `docs_search` (`internal/chat/docs.go`) returns only `players/` documentation pages, excluding `contributors/` and `self-host/` pages from player chat and triage results.
  - System prompts and model tool definitions (`internal/chat/agent.go`, `internal/discord/triage.go`, `internal/discord/agent.go`, `internal/publisher/highlights.go`, `internal/publisher/registry.go`) enforce plain player-facing language.
  - Automated watchers, templates, and public status commands (`internal/splatfest`, `internal/liveevents`, `internal/eshop`, `internal/publisher/templates.go`, `internal/discord`) fall back to friendly event titles, strip markdown headings/jargon from changelog excerpts, reject links/mentions/raw hex title IDs in templated facts, and hide diagnostic env/backend errors from non-staff status output.
- Keep technical details in developer/self-hoster documentation (`docs.openpak.org/contributors/`, `docs.openpak.org/self-host/`, and repository docs).

## What publishes without a person

Only templated, factual posts, and only to OpenVerse. The text comes from a fixed template and checked facts (no links, no mentions, no control characters, 80 characters per fact). No model output and no free text can take this path. The rule is in code (`autoEligible`); configuration can switch a category on or off but cannot change its mode.

| Category | Source | Template |
| --- | --- | --- |
| `news_mirror` | every published News article | the article's title and text, plus a Discuss link |
| `splatfest` | Splatfest watcher / `POST /v1/publisher/events` | `announced`, `started`, `halftime`, `result` (`"{winner} won the {event} Splatfest!"`) |
| `live_event` | Live-events watcher / `POST /v1/publisher/events` | `announced`, `started`, `result` (Splatoon 3 Big Run / Eggstra Work / Challenges, ARMS Party Crash, Pokémon SV Tera Raids) |
| `tournament` | Live-events watcher / `POST /v1/publisher/events` | `announced`, `started`, `result` (Mario Kart 8 / 8 Deluxe Weekend Cups, Tetris 99 Maximus Cups) or `winner` (`"{winner} won {tournament}!"`) |
| `course` | `POST /v1/publisher/events` | "Featured course: {course} by {creator}." |

Pakka composes accented letters and replaces unsupported symbols such as
emoji with spaces in the OpenVerse preview. The original article and event
ID are unchanged. The OpenVerse API reserves space for the Discuss link
when shortening the preview.

The News mirror baselines silently on first start (the archive is not flooded into OpenVerse), then posts each new article once into the matching game community, or a general room (Announcements, Switch, Help) when the game has no community. A post that Pakka itself sent as News is never mirrored back. Badge-earned activity is not Pakka's job; that is the OpenVerse activity system.

The event endpoint is ready; the game servers do not call it yet.

## What waits for a staff member

Anything with free text, and anything that is not a post: `highlights` (the weekly "Best of OpenVerse", written by the model from the week's most liked posts, links and mentions stripped), `announcement`, `community` (new communities), `news` (News articles), `boss`. A "send as News" flag on any post also makes it a draft.

Set `PAKKA_MOD_GUILD` to limit Discord review to one guild. Staff approve with `!pakka publish list|show|approve|reject <id>` in Discord (moderator role or guild owner; with no moderator role set only the owner passes) or through the admin API below. Approval needs the `queue:approve` scope plus the tool's own scope, refuses while the kill switch is on or the category is off, and cannot publish twice. A failed approval stays in the queue and can be retried; every post carries an event id, so a retry never duplicates. New drafts are announced in the staff alerts channel. The website `/admin` has the queue page (System Settings, Pakka posts): approve, edit then approve, or reject with a reason, with each draft's audit history.

## Scopes

| Actor | Scopes |
| --- | --- |
| `system:*` (Pakka's own jobs) | `openverse:post`, `queue:draft` |
| `model` (anything the language model asked for) | `queue:draft` only |
| `staff:*` (Discord staff, admin key) | all of them, including `queue:approve` |

Tool scopes: `openverse:post`, `openverse:community`, `news:publish`, `boss:queue`, `splatfest:publish`, `events:publish`, `rewards:grant`. The model's tools (`propose_post`, `propose_community`, `propose_news`, `propose_splatfest`) only create drafts.

## Tools

- `openverse.post`: post as Pakka in a community, optional image from our own hosts (`PAKKA_PUBLISH_IMAGE_HOSTS`, https, JPEG, 4 MiB, no off-list redirects), optional Discuss link, optional send-as-News.
- `openverse.community`: create a community (artwork is generated; found again by name or title id, so it is repeatable).
- `news.publish`: optional `image_url` (own host, JPEG) becomes the article banner. One article per fitting channel (the game's channel by title id, plus `openpak_news`) and one publish. The article text is one paragraph. Wii U and 3DS News are not involved.
- `boss.notify`: always answers `blocked: no BOSS keys`; the draft stays failed and retryable.
- `splatfest.publish`: always waits for staff approval (`splatfest:publish`). Dispatches validated plans to Rotationator's internal API for Splatoon 1 (BOSS `optdat2`), `bcatserve` for Splatoon 2 (`fesdata/Festival.byaml`), or NPLN for Splatoon 3 (`PUT /internal/v1/fests`); idempotent per `event_id`.
- `splatfest.reward`: always waits for staff approval (`rewards:grant`). Queries verified participants from Judd (S1), `switch-nex` (S2), or NPLN (S3), applies match/team/winner filters, and dispatches chunked identity grants (`POST /internal/v1/admin/grants`) to OpenPak Rewards; idempotent per `event_id`.
- `events.publish`: always waits for staff approval (`events:publish`). Dispatches validated event plans to Splatoon 3 (`npln`), Mario Kart 8 (`nex`), Mario Kart 8 Deluxe / ARMS (`switch-nex`), or Switch BCAT (`bcatserve` for Pokémon SV Tera Raids and Tetris 99 Maximus Cups); idempotent per `event_id`.
- `events.reward`: always waits for staff approval (`rewards:grant`). Queries verified participants from NPLN, `nex`, or `switch-nex`, applies match/team/winner filters, and dispatches chunked identity grants to OpenPak Rewards (`sv_tera_raid` has no online participant ledger and is rejected); idempotent per `event_id`.
- The Xbox 360 feed and OpenVerse Lite read from OpenVerse, so posts reach them without anything extra.

## Controls

- `PAKKA_PUBLISH_KILL=1` stops every publish and approval. `POST /v1/publisher/kill` engages it at runtime; only an environment change and restart releases it.
- `PAKKA_PUBLISH_CATEGORIES` lists the categories that are on (comma list). Unlisted means refused, for auto posts and drafts alike. Empty means nothing publishes.
- Every attempt, denial, queueing, approval, rejection and publish is appended to the `pakka_publisher_audit` table in Postgres before it happens. If the log cannot be written, Pakka refuses to publish.

## Configuration

`PAKKA_OPENVERSE_URL`, `PAKKA_OPENVERSE_KEY` (the OpenVerse `PN_MIIVERSE_API_OFFICIAL_KEY`), `PAKKA_NEWS_ADMIN_BASE`, `PAKKA_NEWS_ADMIN_KEY`, `PAKKA_PUBLISH_ADMIN_KEY`, `PAKKA_PUBLISH_CATEGORIES`, `PAKKA_PUBLISH_KILL`, `PAKKA_PUBLISH_MIRROR_INTERVAL` (default 10m, 0 = off), `PAKKA_PUBLISH_HIGHLIGHTS_EVERY` (default 0 = manual only), `PAKKA_VERSE_URL`, `PAKKA_DATABASE_URL`, `PAKKA_PUBLISH_AGY_ENABLED` / `PAKKA_PUBLISH_AGY_MODEL` / `PAKKA_PUBLISH_AGY_EFFORT` (the highlights writer's own `agy` CLI model profile; without any model the weekly draft is a plain count with community names). Without the OpenVerse URL and key the publisher is off. Run it on one host only.

## Admin API

All need `X-Admin-Key`; with no admin key set they answer 404. `X-Approver` names the person for the audit log. Localhost and the private network only.

`GET /v1/publisher/status`, `GET /v1/publisher/drafts?status=pending|all`, `GET /v1/publisher/drafts/{id}` (the draft with its audit history), `POST /v1/publisher/drafts` (queue an action), `POST /v1/publisher/drafts/{id}/approve` (optional JSON `{revision,body,title,description}` edits the free text first; the proposal is kept on the draft as `original`), `.../reject` (optional `{reason}`), `POST /v1/publisher/run` (staff publish now), `POST /v1/publisher/events`, `POST /v1/publisher/mirror` (`{topic, news_id}`), `POST /v1/publisher/mirror/run`, `POST /v1/publisher/highlights/run`, `POST /v1/publisher/kill`, `GET /v1/publisher/audit?n=`, `DELETE /v1/publisher/posts/{id}` (remove one of Pakka's own OpenVerse posts; rollback and test cleanup, audited).

### Approval recovery

Pass the draft’s top-level `revision` with approval to reject stale previews.
Pakka commits edits and the approval claim together before sending. PostgreSQL
stores individual drafts in `pakka_docs` as `publisher-draft:<id>`. These
override matching entries in the legacy queue snapshot.

An interrupted approval or a failed outcome save leaves an `uncertain` draft.
List these with `GET /v1/publisher/drafts?status=uncertain`. Compare the event
ID, audit log and destination receipts. Approval stays disabled. After checking
delivery, reject the uncertain entry with a reconciliation note. Only submit a
replacement for confirmed missing delivery, preserving the event ID.

## Known limits

- `news.publish` goes through the News admin API (create article, publish). Consoles read News from nx-bcat; while nx-bcat serves its static tree (`NX_BCAT_SYNC_URL` unset) an article published this way does not reach consoles. The News to OpenVerse mirror does not depend on that.
- The Discord approval commands need the process that holds the queue to have the Discord gateway. Core hosts both the publisher and the gateway. The admin API is also available there.
- Splatoon 1, Splatoon 2, and Splatoon 3 Splatfest lifecycle notices (`announced`, `started`, `halftime`, `result`) are emitted by Pakka's Splatfest watcher (`internal/splatfest`); S1/S2 result posts skip cleanly with a staff alert if no matches or leader are recorded. Live-event lifecycle notices (`announced`, `started`, `result`) for Splatoon 3 events, Mario Kart 8 / 8 Deluxe Weekend Cups, ARMS Party Crash, Pokémon SV Tera Raids, and Tetris 99 Maximus Cups are emitted by `internal/liveevents`. Custom course posts still wait for game servers to call `POST /v1/publisher/events`.
- Splatoon 3 scheduling sets metadata, optional phase decryption keys, and team entry/results on NPLN; Splatoon 2 schedules update native BCAT (`bcatserve`) and track matches via `switch-nex`.

### Community Updates

With the existing OpenVerse publisher and admin API enabled, add
`announcement` to PAKKA_PUBLISH_CATEGORIES. For the default chat destination set PAKKA_COMMUNITY_URL
to the internal chat origin and match PAKKA_COMMUNITY_PUBLISH_KEY to
CHAT_COMMUNITY_PUBLISH_KEY. Use a separate secret from all read keys.

A website administrator proposes a `community.publish` draft. A different
administrator reviews the destination, publication key, revision, title and
message before approving. Start at revision 1. Use the same key and the
next revision for corrections. For chat, retry a lost response unchanged.
The kill switch stops publication. Discord commands and model proposals
cannot publish these drafts.

For direct delivery without Discord, set `PAKKA_COMMUNITY_BULLETIN_TARGET=fluxer`,
`PAKKA_FLUXER_ORIGIN`, `PAKKA_FLUXER_BOT_TOKEN`, `PAKKA_FLUXER_GUILD` and
`PAKKA_FLUXER_UPDATES_CHANNEL`. Use the permissions below and a single
publisher with persistent file or PostgreSQL storage. Invalid configuration
disables bulletins. Reject obsolete pending drafts before switching destinations
and start with fresh keys. Never submit the same story through the Discord
mirror and this queue.

Check the submitted destination and audience before approval. With the
`interests` scope below, an approved heading such as `[ACNH] Island weekend`
can notify subscribers on revision 1. The body cannot select roles. The eShop
digest is separate. Changing the audience requires a fresh draft. Keep the
rendered heading, text and role mentions within 4,000 characters. Corrections
update the same message silently.

If a create request times out or returns no confirmed message ID, Pakka
blocks further sends for that key. Stop the writer, back up the store and
compare the channel history with the approved text and pending digest in
the corresponding `fluxer-bulletin-*` document. Confirm the message ID,
revision and digest before recording delivery and clearing Pending. Clear a
reservation without recording delivery only after confirming no post exists.
If uncertain, leave the reservation in place. Retry a lost correction with
identical content and revision.

For the public archive, set PAKKA_COMMUNITY_FEED_DIR to a dedicated writable directory with a reviewed baseline.json (items in newest-first order, plus optional rules) and existing images. Mount only that directory read-only on the website as COMMUNITY_NEWS_DIR. Run one writer. Every minute Pakka checks the latest 100 posts in PAKKA_DISCORD_ANNOUNCE_CHANNEL, which must be a public, non-NSFW announcement channel. It refreshes news.json atomically with its own standard text posts newer than the baseline, including one supported JPEG or PNG attachment. Mentions, webhooks, other authors and private channels are excluded. Advance the reviewed baseline before 100 more posts accumulate to retain older entries. An unavailable source leaves the last feed intact.

This only reflects already published announcements. The publisher must be enabled with the announcement category and kill switch off. The separate approval process above still applies to original Community bulletins.

### Catalog updates

The default eShop source is the Discord mirror below. To follow the store
directly set `PAKKA_FLUXER_ESHOP_SOURCE=catalog` on one publisher with
persistent storage. Enable the OpenVerse publisher and announcement
category. Configure the Fluxer destination, token, guild and self-assignable
eShop role below. Set `PAKKA_ESHOP_API_BASE` and `PAKKA_ESHOP_INTERNAL_KEY`.
The poller reads `GET /internal/store/titles` at startup and every
`PAKKA_ESHOP_INTERVAL` (default one hour). It never requests a store sync.
The publisher kill switch and category gate apply.

Confirm `Community eShop catalog baseline saved` on first use. Empty or
ambiguous catalogs cannot initialize it. Newly published titles establish
a baseline without a ping. Only increases above the highest published
version observed for a title trigger an update. Multiple increases in a
poll use one digest. The Switch update template uses filtered names, version labels
and a short player-facing change excerpt when available. It links each
visible entry to `https://openpak.org/eshop?app=<slug>` using the first 24
hex digits of SHA-256 of the trimmed lowercase title ID. A digest ends with
a link to the full catalogue even when the list is shortened. Check the
website's `/eshop` route before enabling this source. The mirror skips new eShop update copies and still reconciles
previously mirrored posts. Other approved topics keep their own routing.

A definite rejection leaves the previous versions available for retry.
If confirmation is lost, stop the writer, back up the store and compare
the `fluxer.eshop` audit event and Updates history with the
`fluxer-catalog-*` document. If delivery is confirmed, replace Versions
with Proposed and set Message to the confirmed ID. If absence is confirmed,
retain the old versions. Only then clear Pending and Proposed. Leave
unresolved reservations intact. When switching sources, allow the mirror
to catch up first. Before returning to catalog mode after using Discord,
archive the inactive catalog document and start a fresh silent baseline
to prevent replay of updates announced during the intervening period.

### Fluxer Updates

This optional mirror uses Fluxer's native bot API. It is off by default. It
copies new public announcements Pakka has already posted to
Discord. It does not expose a new command, accept model drafts, grant
moderation rights or relay private messages. The existing approval rules
still apply at the source.

1. Create a dedicated Pakka bot on your Fluxer instance. Use a guild text or
   announcement channel for Updates. Give ordinary members View Channel
   and Read Message History. Explicitly deny Send Messages to `@everyone`
   on the channel. Allow only Pakka to send there. Give Pakka Attach Files for images. Check member and role
   overrides and test with an ordinary member. Pakka checks the channel
   type and the explicit denial before each send. It cannot verify every
   effective role permission.
2. On the single publisher host, enable the OpenVerse publisher, durable
   state and Discord bot. Set `PAKKA_DISCORD_ANNOUNCE_CHANNEL` to a public
   announcement channel and include `announcement` in
   `PAKKA_PUBLISH_CATEGORIES`. The archive directory is optional.
3. Set `PAKKA_FLUXER_ORIGIN` to the trusted HTTPS instance origin with
   no path, `PAKKA_FLUXER_UPDATES_CHANNEL` to the numeric channel ID
   and `PAKKA_FLUXER_BOT_TOKEN` to the bot secret. Use a secret store.
   Never supply a person's session token. Restart Pakka.
4. The first successful source poll for each source and destination pair
   records a baseline silently. Check the next authorized announcement
   against `fluxer.updates` audit entries and the read-only member view.
   To stop immediately use the publisher kill switch. To disable only
   Fluxer remove all three Fluxer settings and restart.

With `PAKKA_FLUXER_ESHOP_ROLE` and `PAKKA_FLUXER_GUILD` configured,
Pakka verifies the destination guild and the permissionless, self-assignable
eShop role at baseline and before mentioning it. Only a new single app
update or Homebrew Updates digest can mention that one ID. Corrections,
new listings and other announcements never ping it. No role IDs come from
the source message. A failed role check stops delivery until corrected.
Use `PAKKA_FLUXER_UPDATES_SCOPE=eshop` to mirror only these updates.
For game and project alerts alongside eShop updates, set
`PAKKA_FLUXER_UPDATES_SCOPE=interests` with the same guild and eShop
role settings. Put one exact tag at the start of the approved announcement
title. The public source message must start with a heading such as
`## [ACNH] Island update`. The usual announcement tool inserts the
`## ` prefix. This does not change approval or publication on Discord.

| Example tag | Community audience |
| --- | --- |
| `[ACNH]` or `[Animal Crossing: New Horizons]` | Switch and Animal Crossing: New Horizons |
| `[Mario Kart 8]` | Wii U and Mario Kart 8 |
| `[Switch]` | Switch only |
| `[Harbor]` | Community Emulators and Harbor |
| `[OpenVerse]` | OpenVerse only |

Use exact names from `internal/memberroles/role_channels.json` for games
and consoles. Individual emulator tags also include Community Emulators.
The release watcher inserts `[Community Emulators]` for new releases from
the three repositories reviewed in `emulatorReleaseTitle` (`LemoNX`,
`OpenJinx` and `Eden Harbor`). It selects the group by forge and
repository, never by display name or changelog. This tag is visible on the
public Discord heading. Only the Community mirror adds a role mention.
Older untagged releases stay out of the mirror. Announcements include the
project name, version, maintainer, short description, direct release link
and the Community downloads link.

The project tags Community Emulators, OpenPak Community, OpenPak Companion
and OpenVerse select just that project. The eShop templates remain separate.
Unknown tags and body text cannot select an audience. The resolver checks
every destination name against the guild and unrestricted opt-in sections,
rejecting ambiguous, privileged, managed, hoisted or publicly mentionable
roles. Self-assignment must be enabled. Each audience needs a section with
an explicit empty `required_role_ids` list and no `max_roles` limit. If a
section closes, Pakka holds the entire tagged announcement until all
audiences qualify again. Check these settings before retrying.
An edited source never pings members, even on first observation.

Each restricted scope has its own cursor and edit receipts. Changing scope
starts a silent baseline on first use. Check for `Community Updates baseline saved`.
Posts from the previous scope stay in place and their edits do not transfer.
Remove the scope and role variables when disabling this integration.

Every minute Pakka checks the latest 100 source messages. It sends eligible
new announcements in order with mentions disabled by default. Pakka can include one
non-spoiler JPEG or PNG from Discord’s CDN. It re-encodes images and limits
them to 4 MiB, 4096 pixels per side and eight million pixels total. Text
can arrive first if an image is unavailable. Pakka retries missing images
and applies text and image corrections in place while the source remains
in the polling window. Check `fluxer.updates.edit` for corrections.

Pakka keeps up to 100 delivery receipts in `pakka_docs` across restarts.
It does not backfill posts from before receipt tracking or propagate source
deletions. Failed sends retry on the next poll with the same nonce.
A long outage can lose posts beyond the 100-message window. A lost
acknowledgment can lead to a duplicate after Fluxer's nonce cache expires.

## Partial deliveries

A combined OpenVerse and News draft retains destination receipts on failure.
After the post succeeds, the draft text is locked. Approve the same draft
again to retry News. Each successfully recorded topic article and cover is
reused on retry. Do not start a new draft for a partial delivery. Verify
ambiguous transport failures and uncertain writes with the destination
before retrying. Other channels have independent actions and receipts.
