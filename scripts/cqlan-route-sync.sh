#!/bin/sh
# cqlan-route-sync: pull the routes this site needs from the cqlan server and
# keep the local routing table in sync.
#
# OpenWrt / Linux / NAS usage (run from cron or procd every 60s):
#   cqlan-route-sync.sh --server http://192.168.88.61:8088 \
#       --token <site-token> --iface rawgre0 --src 100.100.100.10 \
#       --state /etc/cqlan-route-sync.state
#
# Loop mode (daemon-less; for systems without cron):
#   cqlan-route-sync.sh ... --loop 60
#
# The script only touches routes it created itself (tracked in --state).
set -u

SERVER=""
TOKEN=""
IFACE="rawgre0"
SRC=""
STATE="/etc/cqlan-route-sync.state"
DRY=0
LOOP=0
TIMEOUT=10

usage() {
  cat <<'EOF'
usage: cqlan-route-sync.sh --server URL --token TOKEN [--iface rawgre0] [--src IP]
                           [--state FILE] [--dry-run] [--loop SECONDS] [--once]
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --server) SERVER="${2:-}"; shift 2;;
    --token) TOKEN="${2:-}"; shift 2;;
    --iface) IFACE="${2:-}"; shift 2;;
    --src) SRC="${2:-}"; shift 2;;
    --state) STATE="${2:-}"; shift 2;;
    --dry-run) DRY=1; shift;;
    --loop) LOOP="${2:-60}"; shift 2;;
    --once) LOOP=0; shift;;
    -h|--help) usage; exit 0;;
    *) echo "unknown option: $1" >&2; usage >&2; exit 2;;
  esac
done

[ -n "$SERVER" ] && [ -n "$TOKEN" ] || { usage >&2; exit 2; }
SERVER="${SERVER%/}"

fetch() {
  url="$SERVER/api/routes/$TOKEN"
  if command -v curl >/dev/null 2>&1; then
    curl -fsS -m "$TIMEOUT" -H 'Accept: application/json' "$url" 2>/dev/null
  elif command -v uclient-fetch >/dev/null 2>&1; then
    uclient-fetch -q -T "$TIMEOUT" -O - "$url" 2>/dev/null
  elif command -v wget >/dev/null 2>&1; then
    wget -q -T "$TIMEOUT" -O - "$url" 2>/dev/null
  else
    echo "error: need curl, wget or uclient-fetch" >&2
    return 1
  fi
}

valid_cidr() {
  case "$1" in
    ""|*[!0-9./]*) return 1;;
  esac
  case "$1" in
    *.*.*.*/*) return 0;;
    *) return 1;;
  esac
}

read_state_rev() {
  [ -f "$STATE" ] || { echo 0; return; }
  sed -n 's/^rev=//p' "$STATE" 2>/dev/null | head -n1 | grep -E '^[0-9]+$' || echo 0
}

read_state_routes() {
  [ -f "$STATE" ] || return 0
  sed -n 's/^route=//p' "$STATE" 2>/dev/null
}

write_state() { # rev, routes(newline separated)
  rev="$1"; routes="$2"
  tmp="$STATE.tmp.$$"
  {
    echo "rev=$rev"
    printf '%s\n' "$routes" | while IFS= read -r r; do
      [ -n "$r" ] && echo "route=$r"
    done
  } >"$tmp" && mv "$tmp" "$STATE"
}

sync_once() {
  body="$(fetch)" || { echo "cqlan-route-sync: fetch failed" >&2; return 1; }
  rev="$(printf '%s' "$body" | sed -n 's/.*"rev"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p' | head -n1)"
  [ -n "$rev" ] || { echo "cqlan-route-sync: bad response (no rev)" >&2; return 1; }
  new_routes="$(printf '%s' "$body" | sed -n 's/.*"routes"[[:space:]]*:[[:space:]]*\[\([^]]*\)\].*/\1/p' | sed 's/"//g; s/,/ /g' | tr ' ' '\n' | while IFS= read -r r || [ -n "$r" ]; do
      r="$(printf '%s' "$r" | tr -d ' \t\r')"
      valid_cidr "$r" && echo "$r"
    done | sort -u)"

  old_rev="$(read_state_rev)"
  old_routes="$(read_state_routes | sort -u)"
  [ "$old_rev" = "$rev" ] && [ "$old_routes" = "$new_routes" ] && return 0

  # remove routes no longer announced
  printf '%s\n' "$old_routes" | while IFS= read -r r; do
    [ -n "$r" ] || continue
    if ! printf '%s\n' "$new_routes" | grep -qxF "$r"; then
      if [ "$DRY" = "1" ]; then echo "would del $r dev $IFACE";
      else ip route del "$r" dev "$IFACE" 2>/dev/null || true; fi
    fi
  done
  # add/replace announced routes
  printf '%s\n' "$new_routes" | while IFS= read -r r; do
    [ -n "$r" ] || continue
    if [ "$DRY" = "1" ]; then
      if [ -n "$SRC" ]; then echo "would replace $r dev $IFACE src $SRC"; else echo "would replace $r dev $IFACE"; fi
    else
      if [ -n "$SRC" ]; then ip route replace "$r" dev "$IFACE" src "$SRC";
      else ip route replace "$r" dev "$IFACE"; fi
    fi
  done
  if [ "$DRY" = "1" ]; then echo "dry-run: rev $old_rev -> $rev, routes: $(printf '%s' "$new_routes" | tr '\n' ' ')";
  else
    write_state "$rev" "$new_routes"
    echo "cqlan-route-sync: rev $old_rev -> $rev, routes: $(printf '%s' "$new_routes" | tr '\n' ' ')"
  fi
  return 0
}

if [ "$LOOP" -gt 0 ] 2>/dev/null; then
  while :; do
    sync_once || true
    sleep "$LOOP"
  done
else
  sync_once
fi
