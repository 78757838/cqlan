# CQ-LAN server container (all-in-one: cqlan + rawgre + sing-box)
#
# Build (from repository root):
#   docker build -f packaging/docker/Dockerfile -t cqlan-server:latest .
#
# Run (must use host network + tun device for rawgre GRE/47 tunnel):
#   docker run -d --name cqlan --restart unless-stopped \
#     --network host --cap-add NET_ADMIN --cap-add NET_RAW \
#     --device /dev/net/tun:/dev/net/tun \
#     -v cqlan-etc:/etc/cqlan -v cqlan-state:/var/lib/cqlan -v cqlan-singbox:/etc/sing-box \
#     -e CQLAN_DOMAIN=vpn.example.com -e CQLAN_SRCIF=eth0 -e CQLAN_LOCAL_CIDR=192.168.1.0/24 \
#     cqlan-server:latest

FROM golang:1.22-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.Version=docker" -o /out/cqlan ./cmd/cqlan \
 && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/rawgre ./cmd/rawgre

FROM alpine:3.20
ARG SINGBOX_VERSION=1.14.9
ARG TARGETARCH
ARG TARGETVARIANT
RUN apk add --no-cache ca-certificates iptables ip6tables iproute2 tzdata curl tar \
 && case "${TARGETARCH}${TARGETVARIANT}" in \
      amd64) SB=amd64-musl ;; \
      arm64) SB=arm64-musl ;; \
      armv7|arm) SB=armv7-musl ;; \
      *) SB="${TARGETARCH}-musl" ;; \
    esac \
 && curl -fsSL "https://github.com/SagerNet/sing-box/releases/download/v${SINGBOX_VERSION}/sing-box-${SINGBOX_VERSION}-linux-${SB}.tar.gz" -o /tmp/sb.tar.gz \
 && tar -xzf /tmp/sb.tar.gz -C /tmp \
 && cp /tmp/sing-box-*/sing-box /usr/local/bin/sing-box \
 && chmod 755 /usr/local/bin/sing-box \
 && rm -rf /tmp/* /var/cache/apk/*

COPY --from=build /out/cqlan /usr/local/bin/cqlan
COPY --from=build /out/rawgre /usr/local/bin/rawgre
COPY packaging/docker/entrypoint.sh /usr/local/bin/entrypoint.sh
RUN chmod 755 /usr/local/bin/cqlan /usr/local/bin/rawgre /usr/local/bin/entrypoint.sh

EXPOSE 8088 443
VOLUME ["/etc/cqlan", "/var/lib/cqlan", "/etc/sing-box"]
ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
