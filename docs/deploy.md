# Deploy: pakka

## Build and test

Go 1.26+, standard library only. Builds standalone; the workspace `go.work` is ignored.

```sh
GOWORK=off go build ./...
GOWORK=off go vet ./...
GOWORK=off go test -count=1 ./...
gofmt -l .
```

## Image

`Dockerfile`: static Go build + verified target-arch musl `agy` CLI binary, alpine
runtime, runs as uid 65532 with `/app/data` writable and `/app/workdir` empty read-only
for `agy` subprocess isolation. Every listener is >= 20000, so no capability is needed
(rootless podman). Release images are built by CI on `v*.*.*` tags.

For `agy` authentication in the container, either:
- mount authenticated Antigravity CLI credentials at `/app/.gemini` (read-write if token refresh is needed), or
- set `PAKKA_AGY_GEMINI_API_KEY` (uses Gemini API key mode without a Google account session), or
- mount Google Cloud ADC credentials and set `AGY_ADC_AUTH=true`.

## Configuration

Environment only; `.env` (git-ignored) is read if present and plain environment
wins. See `.env.example` for the full list. Core variables:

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

Never commit credentials, player logs or account data.

## Multi-host

Extra hosts run the same image with `PAKKA_DISCORD_GATEWAY=false` (REST only, no
second gateway session) and a local journal shipper posting to their own
localhost `/v1/log-events`. Each instance announces with its own hostname. Run
the status monitor, welcomer and eShop watcher on one host only to avoid
duplicates. The eShop sync command must run on a host with the hbstore-tools
checkout, toolchain and keys.
