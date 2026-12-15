# The Pixel Radio server: one static Go binary on Alpine. Built for amd64 and arm64.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /pixel-radio ./cmd/pixel-radio

FROM alpine:3.22
RUN apk add --no-cache tzdata ca-certificates su-exec
COPY --from=builder /pixel-radio /app/pixel-radio
COPY deploy/entrypoint.sh /usr/local/bin/pixel-radio
# The server runs as PUID:PGID (default 1000:1000), set to whoever should own the data folder on the host.
ENV DATA_DIR=/data MUSIC_ROOT=/music PUID=1000 PGID=1000
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/pixel-radio"]
