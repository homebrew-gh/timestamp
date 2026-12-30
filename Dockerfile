# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS builder

WORKDIR /src

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=0.1.0-dev

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
    -o /out/timestamp ./cmd/timestamp

FROM alpine:3.21

RUN apk add --no-cache ffmpeg ca-certificates tzdata wget && \
    addgroup -g 1000 -S timestamp && \
    adduser -u 1000 -S -G timestamp -h /data timestamp && \
    mkdir -p /data && chown -R timestamp:timestamp /data

COPY --from=builder /out/timestamp /usr/local/bin/timestamp

USER timestamp
WORKDIR /data

ENV TIMESTAMP_DATA_DIR=/data
ENV TIMESTAMP_LISTEN=0.0.0.0:8765

VOLUME ["/data"]
EXPOSE 8765

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1:8765/api/v1/health || exit 1

ENTRYPOINT ["/usr/local/bin/timestamp"]
CMD ["serve"]
