# Changelog

## Unreleased

- Support public Discord bug forums with thread-local triage, duplicate hints, Staff intake and fix notifications.

- Detect support-channel Pakka flood spam (`bot_spam`) with tiered auto-escalation (`openpak/prds#637`):
  - Pass anonymized support-channel context (`BotChannelKind`), direct bot-targeting hints (`TargetsBot`), UTC timestamps, and Pakka bot message markers into moderation screening and second-pass confirmation so the two-tier pipeline distinguishes deliberate repeated flooding of `#help`/`#bug-reports` or `@Pakka` mentions from legitimate multi-message support questions.
  - Enforce a 90-day burst-grouped escalation ladder for confirmed `bot_spam` under the Discord warning policy (staff exempt, best-effort localized DMs in 13 languages, automatic message deletion): 1-day timeout on first offence, 7-day timeout on repeat, and automatic Discord server ban on a third offence, all reversible via `!pakka mod reverse` / review card buttons (`Reverse timeout` / `Unban / reverse`).
  - Add a triage flood guard suppressing repeat ignored `@Pakka` mention/invalid bursts and eager `"Researching..."` placeholders within the triage cooldown window.

- Expand `self_harm` moderation context and filter euphemisms (`openpak/prds#585`):
  - Wait for a brief settle window (`SelfHarmContextDelay`, 10s in production) on `self_harm` screener flags and fetch fuller surrounding Discord context (up to 20 messages before, any same-channel replied-to message, and up to 15 messages after, with in-memory post-message fallback) for second-pass confirmation via `ContextDecider`.
  - Refine multilingual screener and decision prompts to distinguish figurative idioms, gaming/tech frustration hyperbole, and casual banter from genuine personal crisis or hostile suicide encouragement, and prohibit punitive warnings/sanctions for personal distress.
  - Drop decider-cleared `self_harm` false positives cleanly in both Discord review (`Service.Process`) and Community (`AssessCommunityWithContext`).

## 0.25.1 - 2026-12-17

- Narrow Pakka piracy moderation prompts in `internal/moderation/classifier.go` (`openpak/prds#581`) to target asking where to get pirated content/sources and sharing/linking/uploading/facilitating pirated material, while explicitly excluding game mods, ROM hacks, custom firmware, sysmodules, `sys-patch`, and sigpatch troubleshooting.

## 0.24.0 - 2026-12-16

- Multilingual piracy moderation, context accuracy, and automated enforcement (`openpak/prds#567`):
  - Add `"piracy"` category and optional ISO 639-1 `"language"` detection across `internal/moderation`, with explicit OpenPak/Switch Patcher/homebrew/self-dump domain context in both screener and decision prompts so legitimate Switch Patcher `.nsp` and homebrew troubleshooting is not false-flagged; drop decider-cleared `piracy` flags cleanly.
  - Screen attachment filenames (including attachment-only messages) and Discord message edits (`MessageUpdate` with Snowflake original-timestamp fallback without re-running commands/FAQ/triage), sanitize attachment names, increase conversation context window to 12 messages, and make `clip` rune-safe for UTF-8.
  - Auto-delete confirmed `piracy` and confirmed `high`-severity Discord messages when `PAKKA_MOD_START` is active, warn on first-time piracy requests/mentions, immediately auto-ban on confirmed piracy distribution/facilitation or repeat piracy within 90 days (best-effort DM before ban, reversible via human `Unban / reverse`), skip automated penalties for guild owners/moderator roles, and add 13-language curated DM wording (`en`, `es`, `pt`, `fr`, `de`, `it`, `ja`, `ko`, `zh`, `ru`, `pl`, `nl`, `tr`).

## 0.23.2 - 2026-12-14

- Fall back to OpenVerse `"Announcements"` in `internal/liveevents` when a game's named community does not exist, and only advance `seen` phase state after a transition announcement publishes so failed posts retry on the next poll.
- Include `live_event` in `GET /v1/publisher/status` `auto_categories`.

## v0.23.1 — 2026-12-14

- Handle termination during service restarts. HTTP shutdown and the wait for triage work share the same six-second deadline.

## 0.23.0 - 2026-12-14

- Unified live-events watcher, scheduling, and Rewards orchestration across Splatoon 3 (`npln`), Mario Kart 8 (`nex`), Mario Kart 8 Deluxe (`switch-nex`), ARMS (`switch-nex`), and Switch BCAT (`bcatserve` + `switch-nex` for Pokémon SV Tera Raids and Tetris 99 Maximus Cups):
  - Add `internal/liveevents` covering all 8 kinds (`s3_big_run`, `s3_eggstra_work`, `s3_challenge`, `mk8_cup`, `mk8d_cup`, `arms_party_crash`, `sv_tera_raid`, `t99_maximus_cup`) with status aggregation, dry-run validation, approved publish/cancel flows, participant export + Rewards batch grants, and transition announcements (`announced`, `started`, `result`).
  - Add `events:publish` scope, `events.publish` and `events.reward` publisher tools (`live_event` and `tournament` templates), `/v1/events/*` admin API routes, `!pakka events` Discord commands, config env vars (`PAKKA_EVENTS_*`, `PAKKA_MK8_*`, `PAKKA_MK8D_*`, `PAKKA_ARMS_*`, `PAKKA_BCAT_*`, `PAKKA_T99_*`), and Discord redaction for all new backend URLs/keys.

## 0.22.2 - 2026-12-14

- Persist renewed OAuth credentials when the CLI replaces the token file in its temporary home.
- Keep a changed login intact when concurrent calls finish out of order.

## 0.22.1 - 2026-12-14

- Limit staff commands to authorized guilds and protect alert controls and public status posts.
- Remove requester identity fields from triage prompts and filter common secrets.
- Validate diagnoses against check outcomes and keep fixture investigations offline.
- Bound concurrent CLI calls and report AI, news mirror and cleanup failures.
- Update PostgreSQL dependencies, container images and release actions.

## 0.21.4 - 2026-12-14

- Normalize mirrored news to the OpenVerse post alphabet.
- Use a separate temporary home for each model call and clean it on return.
- Document fast container startup and add weekly dependency and CLI checks.

## 0.21.3 - 2026-12-14

- Update Gorilla WebSocket and the Go crypto, sys, sync and text modules.

## 0.21.2 - 2026-12-14

- Remove identity metadata from moderation prompts and filter bearer tokens.
- Report chat persistence failures and retry failed retention cleanup.
- Limit the CLI environment, pin agy 1.5.30 and update Alpine to 3.23.
- Refresh configuration, deployment and privacy guidance.

## 0.21.1 - 2026-12-14

- Gracefully drain in-flight `#help`/`#ajuda`/`#ayuda`/`#bug-reports`/`#tickets` Neon triage evaluations during shutdown (up to 45s) instead of immediately canceling active `agy` calls on `SIGTERM`, preventing dropped replies across service restarts.

## 0.21.0 - 2026-12-14

- Full Splatoon 2 BCAT scheduling and Splatfest OpenPak Rewards orchestration (`openpak/prds#274`):
  - Wire `S2Client` to `openpak/news` (`bcatserve`) `/internal/v1/s2/festival/{current,dry-run,publish}` (`PAKKA_SPLATFEST_S2_PUBLISH_URL`, `PAKKA_SPLATFEST_S2_PUBLISH_KEY`) and merge scheduled S2 metadata into `Snapshot` and watcher announcements.
  - Add participant fetching across S1 (`judd` Bearer `PAKKA_SPLATFEST_S1_JUDD_KEY`), S2 (`switch-nex` `PAKKA_SPLATFEST_S2_INTERNAL_KEY`), and S3 (`npln` `PAKKA_SPLATFEST_S3_ADMIN_KEY`), surface S3 match tallies/leader/keys, and add `RewardsClient` (`PAKKA_REWARDS_URL`, `PAKKA_REWARDS_ADMIN_KEY`, chunked 500-identity grants).
  - Add approval-gated `splatfest.reward` (`rewards:grant`) publisher tool, `/v1/splatfest/reward/{preview,propose}` endpoints, and `!pakka splatfest reward` + `s2` CLI support.

## 0.20.0 - 2026-12-14

- End-to-end Splatfest orchestration (`openpak/prds#268`):
  - New `internal/splatfest` watcher and backend clients for Splatoon 1 (OpenSplat, Judd, Rotationator API), Splatoon 2 (`switch-nex` read-only tally), and Splatoon 3 (`npln` read + internal admin API), with silent Postgres-backed baselining (`splatfest-watch`) and idempotent lifecycle announcements (`announced`, `started`, `halftime`, `result`) to OpenVerse and `#announcements`.
  - New publisher tool `splatfest.publish` (`splatfest:publish`, approval-gated, audited, idempotent), `@pakka` tools (`splatfest_status`, `propose_splatfest`), HTTP admin routes (`/v1/splatfest/*`), and `!pakka splatfest` Discord staff/status commands.

## 0.19.0 - 2026-12-14

- Add prospective Discord warnings, timed restrictions, reversal and two-person ban approval. Reserve the Discord source for gateway messages.

## 0.17.1 - 2026-12-13

- Allow Discord replies directed at Pakka's own messages (`ReplyToBot`) in `#help`, `#ajuda`, and `#ayuda` to be triaged as follow-ups while continuing to ignore replies to other human members.

## 0.17.0 - 2026-12-13

- Authenticated fair-play evidence, review decisions, and appeals (`internal/fairplay`).

## 0.16.7 - 2026-12-13

- Immediate "researching/investigating" status reply in `#help`, `#ajuda`, `#ayuda`, and `#bug-reports` (localized EN/PT/ES): Pakka shows a typing indicator immediately, posts an inline researching reply as soon as Neon starts checking docs/status (or immediately on direct `@Pakka` mentions), and edits that reply in-place with the verified answer (or deletes it cleanly if ignored).
- Allow non-moderator `@Pakka` mentions in watched help / bug-reports channels (`#help`, `#ajuda`, `#ayuda`, `#bug-reports`) to fall through to Neon triage (with a `DirectMention` signal) instead of being silently dropped by the privileged moderator-mention gate.
- Fix `docs_search` (`internal/chat/docs.go`) tokenization and ranking: preserve dotted versions (`23.6.0`, `1.12.2`) and hyphenated error codes (`2124-4007`), fold Latin diacritics so `atmosphere`/`pokemon` match `Atmosphère`/`Pokémon`, and prefer `players/` guides over contributor backlogs.
- Add relative timestamps and Pakka's own replies to triage channel history, balance the `#help` prompt so standalone questions by returning users aren't falsely ignored, and log Neon's `reason` in `"triage decision"`.

## 0.16.6 - 2026-12-13

- Multi-language help channel triage (`PAKKA_DISCORD_HELP_CHANNELS`, supporting CSV of channel IDs or `id=lang` pairs such as `1581747580314984458=pt,1581747543724007614=es`): monitors `#help` (EN), `#ajuda` (PT), and `#ayuda` (ES) with strict standalone-help-only reply filtering, English keyword `docs_search`, and replies in the channel's / user's language.

## 0.16.5 - 2026-12-13

- Stricter `#help` triage filtering: captures Discord reply references (`ReplyToMessageID`) and skips replies in `#help` (while keeping rolling channel history for context) plus tightens the `#help` prompt to only answer genuine standalone help requests and ignore follow-ups/related chatter.
- Support ticket verification & T3 Code thread launch: newly opened tickets (Discord modal/DM, website `/help`, and OpenPak app) are automatically verified by Neon with live docs/status tools inside their staff `#tickets` forum thread. Verified bug tickets include **`Open T3 Thread`** + **`Dismiss`** buttons and mirror a link to `#alerts`; non-bug tickets include a staff triage note + suggested `!reply`; staff can also run `!t3 [note]` inside any `#tickets` thread to open a T3 thread manually.

## 0.16.4 - 2026-12-13

- Staff-approved T3 Code thread trigger on validated bug reports (`PAKKA_T3_WEBHOOK_URL`, `PAKKA_T3_WEBHOOK_SECRET`): when Neon validates a `#bug-reports` post (`valid_bug`), the `#alerts` card now includes **`Open T3 Thread`** and **`Dismiss`** buttons backed by durable Postgres storage (`triage-bugs`). Clicking **`Open T3 Thread`** (moderators/guild owner only) sends an HMAC-SHA256 signed (`X-Pakka-Signature: sha256=...`) webhook payload to T3 Code to open a new top-level investigation thread, then updates the card in-place.

## 0.16.3 - 2026-12-13

- Neon-powered `#help` and `#bug-reports` triage monitor (`internal/discord/triage.go`): watches both Discord channels, verifies incoming help requests and bug reports against `docs.openpak.org`, live service status, recent log alerts, and connectivity diagnostics using the Neon decision/triage model (`PAKKA_AGY_TRIAGE_MODEL` / `PAKKA_AGY_TRIAGE_EFFORT`, inheriting `PAKKA_AGY_DECISION_MODEL`), replies inline to valid questions, asks for missing details when incomplete (`needs_info` with fast 15s follow-up cooldown), redirects misplaced posts (`wrong_channel`), politely declines out-of-scope/unsupported reports (`invalid`), ignores casual chatter (`ignore`), and mirrors validated bug summaries with Discord jump links to `PAKKA_DISCORD_ALERTS_CHANNEL`.

## 0.16.2 - 2026-12-13

- Tickets: include all OpenPak console networks in the Discord selector and forum tags.

## 0.16.1 - 2026-12-13

- News-channel format for public announcements (`#news`, Discord channel type 5): eShop updates, digests, new homebrew releases, and game landings now render in editorial Markdown article format (`## Headline`, lead paragraph, `###` section subheading) and automatically crosspost (publish) via Discord's `ChannelMessageCrosspost` API.

## 0.16.0 - 2026-12-13

- Replaced the Meta Model API (`muse-spark-1.3-contributor`, `internal/meta`) with the Google Antigravity CLI (`agy`, `internal/agy`) in headless `stream-json` mode with all built-in CLI tools denied via `--settings` and `--disable-slash-commands`. Bundles the verified target-arch musl `agy` binary (`amd64`/`arm64`) in the Alpine image.
- Multi-model tiering: `PAKKA_AGY_MONITOR_MODEL`/`EFFORT` for lightweight monitoring and support routing, `PAKKA_AGY_DECISION_MODEL`/`EFFORT` for investigations, `@pakka` moderator agent, chat/publisher defaults, and second-pass moderation confirmation (`PAKKA_AGY_MODEL` defaults unset to use `agy`'s configured default).
- Chat moderation monitor (`internal/moderation`, `internal/discord/moderation.go`, `POST /v1/moderation/messages`): monitors conversations across Discord, player chat, and external chat services, confirms flagged items with the decision model when distinct, and posts human-moderator review cards to Discord with Dismiss / Silence 1h / Silence 24h / Kick / Ban buttons and `!pakka mod` commands. Never enforces autonomously.
- Unified Discord + website tickets (`openpak/prds#210`): Discord `#tickets` forum console, `[Open a Support Ticket]` modal, Modmail DMs, and bidirectional sync via `POST /v1/tickets/events` without requiring Discord account linking.
- Bumped chat consent `NoticeVersion` to `2026-12-13` and updated data-use notices from Meta to Google Antigravity CLI.

## 0.15.0 - 2026-11-06

- `news.publish` takes an optional `image_url` (same own-host JPEG rules as posts): Pakka fetches it and uploads it as the article's banner image before publishing. Used by `clients/tools/announce-feature.sh`.

## 0.14.2 - 2026-11-04

- PlayStation 3 as a managed shop console (card #130): set `PAKKA_SHOP_CONSOLES=switch,wiiu,ps3`; `!pakka shop` shows "PS3". Everything else is the console-neutral surface unchanged. Needs shop-core v0.2.0 (`ps3` console row, `OPHB#####` ids).

## 0.14.1 - 2026-11-04

- The `shop` commands are enabled by `PAKKA_SHOP_CORE_URL` alone, so the gateway instance (which has no eShop watcher settings) answers `!pakka shop` too; `sync` and the Switch watch detail stay with the instance that runs the watcher.

## 0.14.0 - 2026-11-04

- One console-neutral shop surface (openpak/prds#124, phase P2). The broken-package tracker has a console field: `POST /v1/shop/broken` `{console, broken}`; `POST /v1/eshop-broken` stays as an alias for `console=switch`. Alerts keep the `[Switch - eshop]` wording for the Switch and read `[<Console> - shop]` for others.
- Durable in shop-core: with `PAKKA_SHOP_CORE_URL`/`PAKKA_SHOP_CORE_KEY` the tracker keeps its state in shop-core's `shop_broken` table; the Switch's old `eshop-broken` state doc is moved there once and emptied. Without them nothing changes. A shop-core that is down at start is retried on every report and never overwritten by a partial view.
- `!pakka shop [console]` (status of every managed shop; `!pakka eshop` is unchanged) and staff commands `shop sync|pause|resume <console>`, `shop retire|unretire <console> <title> [reason]`, `shop broken [console]`, `shop runs [console]`. A paused shop starts no sync run. `PAKKA_SHOP_CONSOLES` names the managed consoles (default `switch`).

## 0.13.1 - 2026-11-04

- The one-shot import of the legacy state directory renames each imported file to `<name>.imported-20261104` (never deletes it). Before, the files stayed and every start re-imported them, so a conversation erased from Postgres (account erasure, user delete) could come back. Test: import, erase, re-import. (openpak/prds#85)

## 0.13.0 - 2026-11-04

- Discord account gate (`internal/discordgate`): before the model answers a free-text mention, the Discord user must be linked to an OpenPak account (website `GET /internal/discord/{id}`), be an adult with no supervision, and have accepted the Meta data-use notice. Child accounts are never answered, and anything that cannot be verified is refused (fails closed). Commands are unchanged.
- Env: `PAKKA_DISCORD_GATE_KEY` (the website internal key; without it every free-text answer is refused), `PAKKA_DISCORD_GATE_URL`, `PAKKA_DISCORD_LINK_URL`, `PAKKA_DISCORD_NOTICE_URL`.

## 0.12.0 - 2026-11-04

- Publisher review for the website admin queue: `POST /v1/publisher/drafts/{id}/approve` takes an optional edit of the free text (the model's proposal is kept on the draft as `original`, with `edited_by`), `.../reject` takes a reason, and `GET /v1/publisher/drafts/{id}` returns the draft with its audit history from Postgres. Edits are validated and audited (`edited`) before anything publishes; templated posts cannot be edited.
- `DELETE /v1/chat/account`: erases every chat conversation, the consent record and the rate-limit state of one account, for the website's account-erasure finaliser.

## 0.11.0 - 2026-11-03

- All durable state moved to Postgres (`PAKKA_DATABASE_URL`, pool of 3): chat consents and conversations, eShop broken first-seen, release watch, publisher queue, mirror, done set and audit log. One database backup now covers Pakka.
- Existing JSON files under `PAKKA_STATE_DIR` are imported on start (copy, never overwrite an existing row, files left in place).
- Any enabled stateful feature (publisher, chat, eShop broken watch, release watch) now refuses to start without `PAKKA_DATABASE_URL`; `PAKKA_ALLOW_FILE_STORE=1` keeps the old JSON files for local development. Instances with no stateful feature (the status box) start without a database.
