# Multi-stage, cross-compiled: the build stage runs on the runner's native arch and Go
# emits the target arch, so linux/arm64 builds need no QEMU.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/app .

# Fetch and verify the target-arch musl build of Antigravity CLI (agy).
FROM --platform=$BUILDPLATFORM alpine:3.25@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc AS agy
ARG TARGETARCH
RUN apk add --no-cache ca-certificates curl tar
RUN set -eu; \
    case "$TARGETARCH" in \
      amd64) url="https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.30-6546581994995712/linux-x64-musl/cli_linux_x64_musl.tar.gz"; \
        sha512="a0e4dca2cfb9b745bc8ece3724529438ab9ec970b316c97d4765e0bee8d018425d466892d5e31e415615849143858a9cd0935ebfdfb4a295ccc9e8bd1562ba6c" ;; \
      arm64) url="https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.30-6546581994995712/linux-arm-musl/cli_linux_arm64_musl.tar.gz"; \
        sha512="5bd84a425bcf2a6c7491c741ba26cf2446f121912ee5bbb484cb45413a72d66da0461defe6f26798460ea9e02aae43fec8ed34e507a719eb594d5d95d3398c7b" ;; \
      *) exit 1 ;; \
    esac; \
    mkdir -p /out /staging; \
    curl -fsSL -o /staging/agy.tar.gz "$url"; \
    actual=$(sha512sum /staging/agy.tar.gz | cut -d' ' -f1); \
    test "$actual" = "$sha512"; \
    tar -xzf /staging/agy.tar.gz -C /staging antigravity; \
    mv /staging/antigravity /out/agy; \
    chmod 0755 /out/agy

FROM alpine:3.25@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc
LABEL org.opencontainers.image.source=https://github.com/openpak/pakka
RUN apk add --no-cache ca-certificates tzdata libgcc libstdc++ \
 && adduser -D -u 65532 -h /app app
WORKDIR /app
COPY --from=build /out/app /app/app
COPY --from=agy /out/agy /usr/local/bin/agy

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
