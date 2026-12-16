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
(rootless podman). Release images are built by CI on `v*.*.*` tags.

The Dockerfile pins agy 1.5.30 by versioned URL and SHA-512 for amd64 and arm64. Update both checksums with the URLs and verify both builds before releasing. The child receives only selected runtime, certificate and Google authentication variables. Use `PAKKA_AGY_GEMINI_API_KEY` for API key mode. A bare `GEMINI_API_KEY` is ignored.

Choose one authentication method.

- mount authenticated Antigravity CLI credentials at `/app/.gemini` (read-write if token refresh is needed), or
- set `PAKKA_AGY_GEMINI_API_KEY` (uses Gemini API key mode without a Google account session), or
- mount Google Cloud ADC credentials and set `AGY_ADC_AUTH=true`.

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

Each CLI call gets a private home under `TMPDIR` and removes it on return,
including CLI errors and timeouts. For containers, mount a private tmpfs at
`/app/agy-sessions` so abrupt container termination also clears temporary
data. Size it for peak concurrent requests. Example Quadlet setting:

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
| `PAKKA_MOD_MONITOR`, `PAKKA_DISCORD_MOD_REVIEW_CHANNEL`, `PAKKA_MOD_CHANNELS`, `PAKKA_MOD_COOLDOWN`, `PAKKA_MOD_MIN_SEVERITY`, `PAKKA_MOD_INGEST_KEY` | conversation moderation monitor and Discord moderator review/action queue |
| `PAKKA_INVESTIGATE_STEPS` | investigation step limit |
| `PAKKA_DISCORD_TOKEN` | enables the bot; channel/guild/role IDs per `.env.example` |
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

Never commit credentials, player logs or account data.

## Multi-host

Extra hosts run the same image with `PAKKA_DISCORD_GATEWAY=false` (REST only, no
second gateway session) and a local journal shipper posting to their own
localhost `/v1/log-events`. Each instance announces with its own hostname. Run
the status monitor, welcomer and eShop watcher on one host only to avoid
duplicates. The eShop sync command must run on a host with the hbstore-tools
checkout, toolchain and keys.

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

Original gateway messages and message edits (`MessageUpdate` checked by
original creation timestamp) at or after the start qualify; attachment
filenames are screened alongside message text. Guild owners and configured
moderator roles (`PAKKA_DISCORD_MOD_ROLES`) are never auto-deleted, warned, or
banned. Confirmed `piracy` posts and confirmed `high`-severity posts across any
category are deleted automatically. A first confirmed piracy request/mention
deletes the message and delivers a private warning (counting on the strike
ladder); confirmed piracy distribution/facilitation or repeat confirmed piracy
within 90 days deletes the message, sends a best-effort private notice with the
appeal link, and automatically bans the user from Discord (without waiting for
5-minute burst grouping for distribution). Ordinary flagged messages within five
minutes of one another across channels count as one incident. Screening
continues for serious reports. DM failure on a warning leaves the case open
without a strike; DM failure on an auto-ban does not prevent the ban. Check the
recipient's DM settings and use `!pakka mod warn <case>` to retry warnings.
Check pending delivery against Discord before recovering an interrupted write.
Never resend a delivered strike. If a timeout or auto-ban fails, staff must
check the member and case before intervening. Only applied timeouts count. A
third day-long timeout needs urgent staff review before expiry. The server
releases timeouts automatically.

Use `!pakka mod reverse <case>` (or the **Reverse warning** / **Unban / reverse**
button) for a successful appeal. Have someone other than the original moderator
review it (any human moderator may reverse an automatic Pakka warning or ban).
Reversal recalculates dependent timeouts and only changes a matching policy
timeout; reversing an automatic piracy ban unbans the user on Discord and clears
that strike. Check any later removal manually and send the outcome via the
appeal route if DMs fail. For non-piracy permanent bans, a second moderator must
confirm the same case. Record reasons in the review channel. See the
[player policy](https://docs.openpak.org/players/chat-rules/).

## Process termination

Send `SIGTERM` or `SIGINT` and allow at least ten seconds before forcing a stop.
HTTP shutdown and the wait for triage work share the same six-second deadline.
Check the service logs before retrying interrupted writes.
