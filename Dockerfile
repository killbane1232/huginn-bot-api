# syntax=docker/dockerfile:1
FROM golang:1.27.4-bookworm AS builder
WORKDIR /src

# Initialize the pinned submodule before creating the build context. The vendored
# RNS module is required by go.mod's local replacement during dependency download.
COPY third_party/huginn-messenger/go.mod third_party/huginn-messenger/go.sum ./third_party/huginn-messenger/
COPY third_party/huginn-messenger/third_party/reticulum-go ./third_party/huginn-messenger/third_party/reticulum-go
RUN --mount=type=cache,target=/go/pkg/mod \
    cd third_party/huginn-messenger && go mod download

COPY third_party/huginn-messenger ./third_party/huginn-messenger
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    mkdir -p /out && cd third_party/huginn-messenger && \
    CGO_ENABLED=1 go build -ldflags='-checklinkname=0' -buildmode=c-shared \
      -o /out/libhuginn_messenger.so .

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=1 go build -o /out/huginn-bot-api ./cmd/huginn-bot-api

FROM debian:bookworm-slim
RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates gosu && \
    rm -rf /var/lib/apt/lists/* && \
    useradd --create-home --uid 10001 --user-group bot && \
    install -d -o bot -g bot /app/data/uploads /app/lib
COPY --from=builder /out/huginn-bot-api /app/huginn-bot-api
COPY --from=builder /out/libhuginn_messenger.so /app/lib/libhuginn_messenger.so
COPY --chmod=755 docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
WORKDIR /app
ENV BOT_API_ADDR=:8081 \
    HUGINN_CORE_LIBRARY=/app/lib/libhuginn_messenger.so \
    HUGINN_DB_PATH=/app/data/huginn.db \
    BOT_API_UPLOAD_DIR=/app/data/uploads
EXPOSE 8081
VOLUME ["/app/data"]
ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
CMD ["/app/huginn-bot-api"]
