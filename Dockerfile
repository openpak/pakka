# Multi-stage, cross-compiled: the build stage runs on the runner's native arch and Go
# emits the target arch, so linux/arm64 builds need no QEMU.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine@sha256:d8fb4fff81351d1107e8cf6e1e542e556dcb78bb55e70631c65813e4a4e685dd AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/app .

# Fetch and verify the target-arch musl build of Antigravity CLI (agy).
FROM --platform=$BUILDPLATFORM alpine:3.20@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc AS agy
ARG TARGETARCH
RUN apk add --no-cache ca-certificates curl tar
RUN set -eu; \
    manifest=$(curl -fsSL "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_${TARGETARCH}_musl.json"); \
    url=$(printf '%s\n' "$manifest" | sed -n 's/.*"url"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p'); \
    sha512=$(printf '%s\n' "$manifest" | sed -n 's/.*"sha512"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p'); \
    test -n "$url" && test -n "$sha512"; \
    mkdir -p /out /staging; \
    curl -fsSL -o /staging/agy.tar.gz "$url"; \
    actual=$(sha512sum /staging/agy.tar.gz | cut -d' ' -f1); \
    test "$actual" = "$sha512"; \
    tar -xzf /staging/agy.tar.gz -C /staging antigravity; \
    mv /staging/antigravity /out/agy; \
    chmod 0755 /out/agy

FROM alpine:3.20@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
LABEL org.opencontainers.image.source=https://github.com/openpak/pakka
RUN apk add --no-cache ca-certificates tzdata libgcc libstdc++ \
 && adduser -D -u 65532 -h /app app
WORKDIR /app
COPY --from=build /out/app /app/app
COPY --from=agy /out/agy /usr/local/bin/agy

# /app/data holds state/credentials (mount ~/.gemini at /app/.gemini if using OAuth);
# /app/workdir is an empty read-only directory used as cmd.Dir for agy subprocesses.
RUN mkdir -p /app/data /app/workdir \
 && chown -R 65532:65532 /app/data \
 && chmod 0555 /app/workdir
ENV PAKKA_AGY_WORKDIR=/app/workdir
# Runs unprivileged: rootless podman maps this uid into the host's subuid range, and every
# listener is >=20000 so no capability is needed to bind.
USER 65532:65532
ENTRYPOINT ["/app/app"]
