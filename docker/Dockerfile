# =============================================================================
# Build Stage - Compile Go binary
# =============================================================================
FROM casjaysdev/go:latest AS builder

ARG TARGETARCH
ARG VERSION=devel
ARG BUILD_DATE
ARG BUILD_EPOCH
ARG COMMIT_ID
ARG OFFICIAL_SITE

WORKDIR /build

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} go build \
    -buildvcs=false -trimpath \
    -ldflags "-s -w \
      -X main.Version=${VERSION} \
      -X main.CommitID=${COMMIT_ID} \
      -X 'main.BuildEpoch=${BUILD_EPOCH}' \
      -X 'main.OfficialSite=${OFFICIAL_SITE}'" \
    -o /out/casai ./src

# =============================================================================
# Runtime Stage
# =============================================================================
FROM alpine:latest

ARG VERSION=devel
ARG BUILD_DATE
ARG COMMIT_ID
ARG LICENSE=GPL-3.0-or-later

RUN apk upgrade --no-cache && \
    apk add --no-cache git curl bash tini tzdata ca-certificates

COPY --from=builder /out/casai /usr/local/bin/casai
COPY docker/rootfs/ /
COPY docker/Dockerfile /usr/local/share/casai/Dockerfile

RUN chmod 755 /usr/local/bin/casai /usr/local/bin/entrypoint.sh

ENV HOME=/home/casai \
    CGO_ENABLED=0 \
    CONFIG_DIR=/config \
    DATA_DIR=/data \
    CACHE_DIR=/data/cache \
    LOG_DIR=/data/log \
    BACKUP_DIR=/data/backup \
    DATABASE_DIR=/data/db \
    PORT=80

STOPSIGNAL SIGRTMIN+3
EXPOSE 80

HEALTHCHECK --start-period=10m --interval=5m --timeout=15s --retries=3 \
    CMD curl -q -LSsf http://127.0.0.1/api/v1/server/healthz || exit 1

ENTRYPOINT [ "tini", "-p", "SIGTERM", "--", "/usr/local/bin/entrypoint.sh" ]
CMD [ "casai" ]
