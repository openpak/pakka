# Multi-stage, cross-compiled: the build stage runs on the runner's native arch and Go
# emits the target arch, so linux/arm64 builds need no QEMU.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/app .

# Retain the verified 1.5.30 binary from the last successful multi-arch build.
# The upstream versioned archives have been removed.
FROM ghcr.io/openpak/pakka@sha256:4a5ccf5e0a028c87105632224d12f838a0c74d2ae45f993ccf40e5c06e2f5b22 AS agy

FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
LABEL org.opencontainers.image.source=https://github.com/openpak/pakka
RUN apk add --no-cache ca-certificates tzdata libgcc libstdc++ \
 && adduser -D -u 65532 -h /app app
WORKDIR /app
COPY --from=build /out/app /app/app
COPY --from=agy /usr/local/bin/agy /usr/local/bin/agy

# /app/data holds state/credentials (mount ~/.gemini at /app/.gemini if using OAuth);
# /app/workdir is an empty read-only directory used as cmd.Dir for agy subprocesses.
RUN mkdir -p /app/data /app/workdir /app/agy-sessions \
 && chown -R 65532:65532 /app/data /app/agy-sessions \
 && chmod 0700 /app/agy-sessions \
 && chmod 0555 /app/workdir
ENV PAKKA_AGY_WORKDIR=/app/workdir TMPDIR=/app/agy-sessions
# Runs unprivileged: rootless podman maps this uid into the host's subuid range, and every
# listener is >=20000 so no capability is needed to bind.
USER 65532:65532
ENTRYPOINT ["/app/app"]
