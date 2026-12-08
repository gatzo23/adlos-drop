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
    && adduser -D -u 10001 adlos

COPY --from=builder /out/adlos-drop /usr/local/bin/adlos-drop

USER adlos
WORKDIR /data
VOLUME ["/config", "/drops", "/obsidian"]

ENTRYPOINT ["/usr/local/bin/adlos-drop"]
CMD ["run", "--config", "/config/config.yaml"]
