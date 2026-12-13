# Fair play

The optional Pakka queue serves the OpenPak website and trusted game services.
Run one writer with durable storage. The production backend is PostgreSQL.
This service has no model tools, chat commands or automatic account bans.

## Configure

Give Pakka two independently generated secrets, `FAIRPLAY_INGEST_KEY` and
`FAIRPLAY_WEB_KEY`, each at least 32 bytes. Keep them out of source control.
Set `FAIRPLAY_MODE=monitor` for the initial rollout. Both keys absent disables
the endpoint. Partial credentials or missing storage prevent startup.

Use a protected internal network or loopback. Set `FAIRPLAY_URL` to Pakka's
full internal POST endpoint ending in `/v1/fair-play`. Give the website only
the web key. Give Switch NEX, matchmaking, rewards and leaderboards only
the ingest key. Clients send bearer credentials. The website authenticates
sessions, verifies CSRF and restricts staff requests to admins. Keep the web
key private because it authorizes moderator decisions.

- Players use Help → Fair play to report someone from a recorded room or
  appeal an active decision. Only participants see peer choices. The report
  window covers up to seven days, the latest 500 snapshots and 100 peer choices.
  Each player can send ten reports per day, once per peer per snapshot.
- Staff use Reports → Fair play. Filter by account to compare cases across
  games. Reasons are required. The account page handles network-wide bans
  separately through account core. A report, unusual result or room membership
  alone does not establish misconduct.
- The queue retains up to 2,000 cases. Resolved or inactive records age out
  after 90 days on subsequent writes. The website's Pakka account erasure
  removes linked snapshots and reports. Keep free text free of personal data.
  At capacity new incidents return 503. Check queue capacity before enforcement.

## What monitoring measures

Switch NEX samples verified shared rooms every 20 seconds. Shared matchmaking
also reports successful joins. A snapshot establishes presence, not race
completion. The server cannot see console memory, cheat toggles or local mods.
Deluxe checks numeric course IDs 0–191 and replay times within (0, 300000) ms.
Sub-ten-second results, rapid score changes, rating increases of at least
1,000 in ten minutes, replay mismatches, unusual reward deltas and version
inconsistencies are review signals. Last-value baselines are in memory.
Ghost checks cover decoded public uploads with an existing score only.
A mismatch may be normal when a replay is older than a best or uploads arrive
out of order. Neither replay authenticity nor driving physics are verified.

## Enforcement and rollback

Monitoring leaves existing game rules, reward caps and outdated-version
refusals intact. Only enable `FAIRPLAY_MODE=enforce` after reviewing real
distributions and client compatibility. Restart Pakka to change mode.

In enforcement mode invalid Deluxe course results stay out of rankings
and cannot emit a best-score reward. The case retains evidence, not the
original replay or a restorable submission. Review-only signals never cause
automatic suspensions. A moderator may restrict new matchmaking for 24 hours,
hide rankings and hold reward events for seven days, or suspend new joins
and submissions for 72 hours across connected services. Leaderboard visibility
updates every 30 seconds. Held rewards use the existing rewards review flow.
Lifting a restriction restores eligibility without rewriting scores.
Existing connections continue. Switch NEX checks at login. Independent
servers without these integrations do not consult this policy.

Return Pakka to monitor mode to stop new holds and restrictions and clear the
read-side exclusions at the next successful sync. Keep the clients configured
through that sync. If Pakka is unavailable, the 750 ms game-service checks
fail open. Existing hidden entries retain their original expiry. Native
account bans and version checks remain independent.
