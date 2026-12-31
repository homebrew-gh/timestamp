# Context is the TimeStamp repo root (see startos/manifest dockerBuild.workdir).
FROM golang:1.27-alpine AS server
WORKDIR /src
ARG VERSION=0.1.0-dev
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/timestamp ./cmd/timestamp

FROM alpine:3.21
RUN apk add --no-cache ffmpeg ca-certificates tzdata
COPY --from=server /out/timestamp /usr/local/bin/timestamp
COPY packages/start9/image/entrypoint.sh /usr/local/bin/timestamp-run
RUN chmod 755 /usr/local/bin/timestamp /usr/local/bin/timestamp-run
ENV TIMESTAMP_DATA_DIR=/data/server \
    TIMESTAMP_DATA=/data/server \
    TIMESTAMP_LISTEN=0.0.0.0:8765
EXPOSE 8765
ENTRYPOINT ["/usr/local/bin/timestamp-run"]
CMD ["serve"]
