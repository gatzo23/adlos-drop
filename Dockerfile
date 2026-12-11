# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS builder
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=none
ARG BUILD_DATE=unknown

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath \
    -ldflags="-s -w -X main.Version=${VERSION} -X main.Commit=${COMMIT} -X main.BuildDate=${BUILD_DATE}" \
    -o /out/adlos-drop ./cmd/adlos-drop

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata \
    && adduser -D -u 1000 adlos \
    && mkdir -p /config /drops /obsidian /data \
    && chown -R adlos:adlos /config /drops /obsidian /data

COPY --from=builder /out/adlos-drop /usr/local/bin/adlos-drop

USER adlos
WORKDIR /data
EXPOSE 8787
VOLUME ["/config", "/drops", "/obsidian"]

HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8787/api/status >/dev/null 2>&1 || exit 1

ENTRYPOINT ["/usr/local/bin/adlos-drop"]
CMD ["run", "--config", "/config/config.yaml", "--web", "--listen", "0.0.0.0:8787"]
