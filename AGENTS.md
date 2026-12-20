# Pakka agent instructions

- This is an independent repository, not a monorepo component.
- Read `README.md` and the relevant `docs/` guides (`architecture.md`, `protocol.md`, `chat.md`, `data-use.md`, `fair-play.md`, `publisher.md`, `deploy.md`) before implementation. `HACKATHON.md` and `docs/plan.md` are historical milestone records.
- Distinguish plans, preparation and event-built working features accurately.
- Use English and AGPL-3.0-only for new code unless explicitly directed otherwise.
- Keep changes focused. Verify meaningful behavior when runtime code is added.
- Never publish credentials, raw player diagnostics, personal data or private research.
- Write all player-facing announcements, OpenVerse posts, `#updates` bulletins, and Switch News articles in plain, non-technical language (no internal protocol/service names, RPC codes, or hex title IDs); keep technical details in developer/self-hoster docs.
- Do not give the model arbitrary command execution or deploy its proposals autonomously.
- Do not send messages to players, issue penalties, or publish issues/patches without authorization. Standing automated actions are strictly limited to the configured, audited scopes documented in `docs/publisher.md` (templated announcements/OpenVerse/Community updates; free text waits for staff; kill switch and per-category toggles), `docs/chat.md` / `docs/data-use.md` (account-gated player support and review-only screening), `README.md` (Discord help channel zero-token Video Guide / Help Forum redirects and idempotent multi-language Community Help Forum problem sync/auto-publishing when `PAKKA_HELP_FORUM_SYNC` / `PAKKA_HELP_FORUM_AUTO_ADD` are enabled), and `docs/deploy.md` (opt-in Discord warning/timeout policy, automatic deletion of confirmed piracy, `bot_spam`, and high-severity posts, tiered piracy auto-warn/auto-ban, and tiered support-channel `bot_spam` 1d/7d/ban enforcement; kicks require staff and other permanent bans require two distinct moderators). Do not widen these scopes.
- Use supported OpenPak emulator forks; Harbor is the current Switch target.
- Do not write to /tmp. In the OpenPak workspace, use workspace scratch/tmp for throwaway work; outside it, use a local ignored scratch directory.
- Runtime: Go harness (`main.go`, `internal/`). Build and test with `GOWORK=off` (the repo builds standalone; workspace `go.work` is ignored). See README. Release tags publish multi-architecture images. See docs/deploy.md before releasing.
