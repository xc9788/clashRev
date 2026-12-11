# syntax=docker/dockerfile:1

FROM golang:1.25-alpine AS build
WORKDIR /src
RUN apk add --no-cache ca-certificates tzdata
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY web ./web
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=linux go build -mod=mod -trimpath \
    -ldflags "-s -w -X main.version=${VERSION}" \
    -o /out/clashrev ./cmd/clashrev

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 clashrev \
    && adduser -S -D -H -u 10001 -G clashrev clashrev \
    && mkdir -p /data \
    && chown -R clashrev:clashrev /data
COPY --from=build /out/clashrev /usr/local/bin/clashrev
COPY LICENSE THIRD_PARTY_NOTICES.md /usr/local/share/clashrev/
COPY LICENSES /usr/local/share/clashrev/LICENSES
USER 10001:10001
WORKDIR /app
ENV CLASHREV_ADDR=0.0.0.0:8787 \
    CLASHREV_DATA_DIR=/data \
    CLASHREV_TIMEZONE=Asia/Shanghai \
    CLASHREV_CORE_ENABLED=true \
    CLASHREV_CORE_MIXED_PORT=18787 \
    CLASHREV_CORE_INTERNAL_PORT=18788 \
    CLASHREV_CORE_BIND_ADDRESS=0.0.0.0 \
    CLASHREV_CORE_ALLOW_LAN=true \
    CLASHREV_MIHOMO_AUTO_DOWNLOAD=true
EXPOSE 8787 18787 18789-18797
VOLUME ["/data"]
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s \
    CMD wget -qO- http://127.0.0.1:8787/healthz >/dev/null || exit 1
ENTRYPOINT ["/usr/local/bin/clashrev"]
