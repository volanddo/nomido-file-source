# Nomidocloud File NAS runtime image (multi-stage build from repository root).
FROM node:26-alpine AS web-build

# Deterministic web build id: passed by release CI, else a content hash of the web tree.
ARG WEB_BUILD_ID=""

RUN npm install -g pnpm@11.28.12
WORKDIR /src/web
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml ./
COPY web/ ./
RUN rm -rf node_modules packages/*/node_modules && \
    pnpm install --frozen-lockfile && \
    if [ -z "$WEB_BUILD_ID" ]; then \
        WEB_BUILD_ID="$(find . -path ./node_modules -prune -o -type f -print0 2>/dev/null | sort -z | xargs -0 sha256sum 2>/dev/null | sha256sum | cut -c1-16)"; \
    fi && \
    echo "web build id: $WEB_BUILD_ID" && \
    VITE_WEB_BUILD_ID="$WEB_BUILD_ID" WEB_BUILD_ID="$WEB_BUILD_ID" pnpm build && \
    test -s dist/.build-id

FROM golang:1.26-alpine AS server-build

ARG TARGETOS=linux
ARG TARGETARCH=amd64

WORKDIR /src/server
COPY server/go.mod server/go.sum ./
RUN go mod download
COPY server/ ./
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -tags disable_crypt -ldflags "-s -w" -o /out/opencloud ./opencloud/cmd/opencloud

FROM alpine:3.24

ARG WEB_BUILD_ID=""

RUN apk add --no-cache attr ca-certificates curl inotify-tools mailcap tree && \
    echo 'hosts: files dns' >| /etc/nsswitch.conf && \
    addgroup -g 10001 -S nomido && \
    adduser -S -D -u 10001 -G nomido -h /data nomido && \
    mkdir -p /data/config /data/storage /usr/share/nomido-file/web/assets/core && \
    chown -R 10001:10001 /data

LABEL org.opencontainers.image.title="Nomidocloud File" \
      org.opencontainers.image.vendor="Nomidocloud" \
      org.opencontainers.image.description="Nomidocloud File NAS server" \
      org.opencontainers.image.source="https://nomidocloud.com"

COPY --from=server-build /out/opencloud /usr/bin/opencloud
COPY --from=web-build /src/web/dist /usr/share/nomido-file/web/assets/core
COPY deploy/nas/entrypoint.sh /usr/local/bin/entrypoint.sh
RUN chmod +x /usr/local/bin/entrypoint.sh && \
    if [ -n "$WEB_BUILD_ID" ]; then \
        printf '%s\n' "$WEB_BUILD_ID" > /usr/share/nomido-file/web/assets/core/.build-id; \
    fi

ENV OC_BASE_DATA_PATH=/data/storage \
    OC_CONFIG_DIR=/data/config \
    PROXY_HTTP_ADDR=0.0.0.0:8090 \
    PROXY_TLS=false \
    WEB_ASSET_CORE_PATH=/usr/share/nomido-file/web/assets/core \
    NOMIDOCLOUD_WEB_BUILD_ID=${WEB_BUILD_ID}

WORKDIR /data
VOLUME ["/data"]

USER 10001:10001
EXPOSE 8090/tcp

HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
    CMD ["curl", "-fsS", "http://127.0.0.1:8090/health"]

ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
CMD ["server"]
