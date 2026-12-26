#!/bin/sh
# CQ-LAN container entrypoint: initializes config on first run, applies runtime
# config and supervises rawgre / sing-box / cqlan in one container.
set -eu

CFG="${CQLAN_CONFIG:-/etc/cqlan/server.yaml}"
STATE="${CQLAN_STATE:-/var/lib/cqlan/state.json}"
export CQLAN_CONFIG="$CFG"
export CQLAN_STATE="$STATE"

mkdir -p /etc/cqlan/keys /var/lib/cqlan/downloads /etc/sing-box
chmod 700 /etc/cqlan /etc/cqlan/keys

if [ ! -f "$CFG" ]; then
  if [ -z "${CQLAN_DOMAIN:-}" ]; then
    echo "error: $CFG not found. Mount a config at /etc/cqlan or set CQLAN_DOMAIN." >&2
    exit 1
  fi
  set -- --dir /etc/cqlan --domain "$CQLAN_DOMAIN" \
    --portal-url "${CQLAN_PORTAL_URL:-http://$CQLAN_DOMAIN:8088}" \
    --downloads /var/lib/cqlan/downloads --srcif "${CQLAN_SRCIF:-eth0}"
  if [ -n "${CQLAN_LOCAL_CIDR:-}" ]; then set -- "$@" --local-cidr "$CQLAN_LOCAL_CIDR"; fi
  if [ "${CQLAN_SKIP_RAWGRE:-0}" = "1" ]; then set -- "$@" --no-rawgre; fi
  if [ "${CQLAN_SKIP_VLESS:-0}" = "1" ]; then set -- "$@" --no-vless; fi
  cqlan server init "$@"
fi

cfg_get() { cqlan config get "$1"; }
RAWGRE_ON=0
VLESS_ON=0
if [ "$(cfg_get rawgre.enabled)" = "true" ]; then RAWGRE_ON=1; fi
if [ "$(cfg_get vless.enabled)" = "true" ]; then VLESS_ON=1; fi

if [ -n "${CQLAN_PORTAL_PASSWORD:-}" ]; then
  cqlan portal set-password --user "${CQLAN_PORTAL_USER:-admin}" --password "$CQLAN_PORTAL_PASSWORD" >/dev/null
fi

cqlan apply --write

PIDS=""
if [ "$RAWGRE_ON" = "1" ]; then
  if [ ! -c /dev/net/tun ]; then
    echo "error: rawgre enabled but /dev/net/tun missing; pass --device /dev/net/tun:/dev/net/tun (or CQLAN_SKIP_RAWGRE=1)" >&2
    exit 1
  fi
  IFACE="$(cfg_get rawgre.iface)"
  SRCIF="$(cfg_get rawgre.srcif)"
  PEERS="$(cfg_get rawgre.peers_conf)"
  UPSH="$(cfg_get rawgre.up_script)"
  /usr/local/bin/rawgre -mode server -iface "$IFACE" -srcif "$SRCIF" -peers-config "$PEERS" -keepalive 10s -state "$STATE" &
  PIDS="$PIDS $!"
  sleep 1
  "$UPSH" || echo "warning: $UPSH failed" >&2
fi

if [ "$VLESS_ON" = "1" ] && [ -x /usr/local/bin/sing-box ]; then
  /usr/local/bin/sing-box run -c "$(cfg_get vless.config_path)" &
  PIDS="$PIDS $!"
fi

cqlan serve --config "$CFG" &
CPID=$!

stop() {
  echo "stopping cqlan container services ..."
  kill $PIDS "$CPID" 2>/dev/null || true
  wait 2>/dev/null || true
  exit 0
}
trap stop TERM INT

wait "$CPID"
