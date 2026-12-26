#!/bin/sh
# CQ-LAN NAS server setup core (shared by Synology SPK / fnOS fpk wrappers).
# Runs as root. Initializes or updates <etcdir>/server.yaml, installs the
# service controller, renders rawgre + sing-box artifacts via `cqlan apply`.
#
# Exit 0 on success; prints a short summary.
set -u

ETCDIR=""
VARDIR=""
BINDIR="/usr/local/bin"
DOWNLOADS=""
STATE=""
CTL_TPL=""
CTL_OUT=""
DOMAIN=""
PORTAL_URL=""
PORTAL_URL_SET=0
PORTAL_PASSWORD=""
PORTAL_PORT=""
VLESS_PORT="auto"
VLESS_PORT_SET=0
LOCAL_CIDR=""
LOCAL_CIDR_SET=0
NAME="CQ-LAN"
SKIP_VLESS=0
SKIP_RAWGRE=0
REINIT=0
UPDATE=0

say() { printf '%s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

while [ $# -gt 0 ]; do
  case "$1" in
    --etcdir) ETCDIR="${2:-}"; shift 2;;
    --vardir) VARDIR="${2:-}"; shift 2;;
    --bindir) BINDIR="${2:-}"; shift 2;;
    --downloads) DOWNLOADS="${2:-}"; shift 2;;
    --state) STATE="${2:-}"; shift 2;;
    --ctl-tpl) CTL_TPL="${2:-}"; shift 2;;
    --ctl-out) CTL_OUT="${2:-}"; shift 2;;
    --domain) DOMAIN="${2:-}"; shift 2;;
    --portal-url) PORTAL_URL="${2:-}"; PORTAL_URL_SET=1; shift 2;;
    --portal-password) PORTAL_PASSWORD="${2:-}"; shift 2;;
    --portal-port) PORTAL_PORT="${2:-}"; shift 2;;
    --vless-port) VLESS_PORT="${2:-}"; VLESS_PORT_SET=1; shift 2;;
    --local-cidr) LOCAL_CIDR="${2:-}"; LOCAL_CIDR_SET=1; shift 2;;
    --name) NAME="${2:-}"; shift 2;;
    --skip-vless) SKIP_VLESS=1; shift;;
    --skip-rawgre) SKIP_RAWGRE=1; shift;;
    --reinit) REINIT=1; shift;;
    --update) UPDATE=1; shift;;
    -h|--help) sed -n '2,8p' "$0" | sed 's/^# \{0,1\}//'; exit 0;;
    *) die "unknown option: $1";;
  esac
done

[ -n "$ETCDIR" ] || die "--etcdir is required"
[ -n "$VARDIR" ] || VARDIR="$ETCDIR"
[ -n "$DOWNLOADS" ] || DOWNLOADS="$VARDIR/downloads"
[ -n "$STATE" ] || STATE="$VARDIR/state.json"
[ -n "$CTL_OUT" ] || CTL_OUT="$VARDIR/control"
CQLAN="$BINDIR/cqlan"
CFG="$ETCDIR/server.yaml"

[ "$(id -u)" = "0" ] || die "run as root"
[ -x "$CQLAN" ] || die "cqlan binary not found: $CQLAN"
[ -n "$CTL_TPL" ] || die "--ctl-tpl is required"
[ -f "$CTL_TPL" ] || die "control template not found: $CTL_TPL"

port_in_use() {
  p="$1"
  if command -v ss >/dev/null 2>&1; then
    ss -ltn 2>/dev/null | awk 'NR>1 {print $4}' | grep -Eq "[:.]$p\$" && return 0
  fi
  if command -v netstat >/dev/null 2>&1; then
    netstat -ltn 2>/dev/null | grep -Eq "[:.]$p[[:space:]]" && return 0
  fi
  return 1
}

detect_srcif() {
  dev=$(ip -4 route show default 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="dev"){print $(i+1); exit}}')
  [ -n "$dev" ] || dev=$(ip -4 -br addr 2>/dev/null | awk '$1!="lo" && $2!="DOWN" {print $1; exit}' | sed 's/@.*//')
  printf '%s' "${dev:-eth0}"
}

is_port() { case "$1" in ''|*[!0-9]*) return 1;; esac; [ "$1" -ge 1 ] && [ "$1" -le 65535 ]; }

mkdir -p "$ETCDIR" "$ETCDIR/keys" "$VARDIR" "$VARDIR/logs" "$VARDIR/run" "$DOWNLOADS"
chmod 700 "$ETCDIR" "$ETCDIR/keys" "$VARDIR" 2>/dev/null || true
[ -n "$PORTAL_PORT" ] || PORTAL_PORT=8088
is_port "$PORTAL_PORT" || die "bad --portal-port: $PORTAL_PORT"

# resolve srcif for this host (keep existing value on update unless empty)
SRCIF="$(detect_srcif)"
OLD_SRCIF=""
if [ -f "$CFG" ]; then
  OLD_SRCIF="$("$CQLAN" config get rawgre.srcif --config "$CFG" 2>/dev/null || true)"
fi
if [ "$UPDATE" = "1" ] && [ -n "$OLD_SRCIF" ]; then SRCIF="$OLD_SRCIF"; fi

FRESH=0
if [ ! -f "$CFG" ] || [ "$REINIT" = "1" ]; then FRESH=1; fi

if [ "$FRESH" = "1" ]; then
  [ -n "$DOMAIN" ] || die "--domain is required for a fresh install"
  if [ -f "$CFG" ]; then
    cp -a "$CFG" "$CFG.bak-$(date +%Y%m%d-%H%M%S)" || true
  fi
  if [ "$SKIP_VLESS" = "1" ] && [ "$SKIP_RAWGRE" = "1" ]; then
    die "cannot disable both vless and rawgre"
  fi
  USED_VLESS_PORT=""
  if [ "$SKIP_VLESS" = "0" ]; then
    case "$VLESS_PORT" in
      ""|auto)
        if port_in_use 443; then USED_VLESS_PORT=18443; else USED_VLESS_PORT=443; fi
        ;;
      *)
        is_port "$VLESS_PORT" || die "bad --vless-port: $VLESS_PORT"
        USED_VLESS_PORT="$VLESS_PORT"
        ;;
    esac
    if [ "$USED_VLESS_PORT" != "443" ] && port_in_use "$USED_VLESS_PORT"; then
      say "warning: TCP port $USED_VLESS_PORT is already in use; sing-box may fail to bind" >&2
    fi
  fi
  if [ "$PORTAL_URL_SET" = "0" ] || [ -z "$PORTAL_URL" ]; then
    PORTAL_URL="http://$DOMAIN:$PORTAL_PORT"
  fi
  INIT_ARGS="--dir $ETCDIR --domain $DOMAIN --portal-url $PORTAL_URL --downloads $DOWNLOADS --listen 0.0.0.0:$PORTAL_PORT --srcif $SRCIF --name $NAME"
  # shellcheck disable=SC2086
  set -- $INIT_ARGS
  [ -n "$LOCAL_CIDR" ] && set -- "$@" --local-cidr "$LOCAL_CIDR"
  [ "$SKIP_VLESS" = "1" ] && set -- "$@" --no-vless
  [ "$SKIP_RAWGRE" = "1" ] && set -- "$@" --no-rawgre
  "$CQLAN" server init "$@" || die "cqlan server init failed"
  rm -f "$ETCDIR/state.json" 2>/dev/null || true
else
  # existing install: update provided fields if requested
  if [ "$UPDATE" = "1" ]; then
    if [ -n "$DOMAIN" ]; then
      "$CQLAN" config set public_host "$DOMAIN" --config "$CFG" >/dev/null || die "set public_host failed"
    fi
    if [ "$SKIP_VLESS" = "1" ]; then
      "$CQLAN" config set vless.enabled false --config "$CFG" >/dev/null || die "set vless.enabled failed"
    else
      "$CQLAN" config set vless.enabled true --config "$CFG" >/dev/null || die "set vless.enabled failed"
      if [ "$VLESS_PORT_SET" = "1" ] && [ "$VLESS_PORT" != "auto" ] && [ -n "$VLESS_PORT" ]; then
        is_port "$VLESS_PORT" || die "bad --vless-port: $VLESS_PORT"
        "$CQLAN" config set vless.listen "0.0.0.0:$VLESS_PORT" --config "$CFG" >/dev/null || die "set vless.listen failed"
        "$CQLAN" config set vless.public_port "$VLESS_PORT" --config "$CFG" >/dev/null || die "set vless.public_port failed"
      fi
    fi
    if [ "$SKIP_RAWGRE" = "1" ]; then
      "$CQLAN" config set rawgre.enabled false --config "$CFG" >/dev/null || die "set rawgre.enabled failed"
    else
      "$CQLAN" config set rawgre.enabled true --config "$CFG" >/dev/null || die "set rawgre.enabled failed"
    fi
    if [ "$LOCAL_CIDR_SET" = "1" ]; then
      "$CQLAN" config set local_cidrs "$LOCAL_CIDR" --config "$CFG" >/dev/null || die "set local_cidrs failed"
    fi
    if [ "$PORTAL_URL_SET" = "1" ]; then
      if [ -z "$PORTAL_URL" ] && [ -n "$DOMAIN" ]; then PORTAL_URL="http://$DOMAIN:$PORTAL_PORT"; fi
      [ -n "$PORTAL_URL" ] && "$CQLAN" config set portal_url "$PORTAL_URL" --config "$CFG" >/dev/null || true
    fi
  fi
fi

# common config keys (paths, ports, controller)
"$CQLAN" config set rawgre.peers_conf "$ETCDIR/rawgre-server.conf" --config "$CFG" >/dev/null || die "set rawgre.peers_conf failed"
"$CQLAN" config set rawgre.up_script "$ETCDIR/rawgre-up.sh" --config "$CFG" >/dev/null || die "set rawgre.up_script failed"
"$CQLAN" config set rawgre.down_script "$ETCDIR/rawgre-down.sh" --config "$CFG" >/dev/null || die "set rawgre.down_script failed"
"$CQLAN" config set rawgre.srcif "$SRCIF" --config "$CFG" >/dev/null || die "set rawgre.srcif failed"
"$CQLAN" config set vless.config_path "$ETCDIR/sing-box.json" --config "$CFG" >/dev/null || die "set vless.config_path failed"
"$CQLAN" config set state_path "$STATE" --config "$CFG" >/dev/null || die "set state_path failed"
"$CQLAN" config set portal.listen "0.0.0.0:$PORTAL_PORT" --config "$CFG" >/dev/null || die "set portal.listen failed"
"$CQLAN" config set portal.downloads_dir "$DOWNLOADS" --config "$CFG" >/dev/null || die "set portal.downloads_dir failed"
"$CQLAN" config set service.control "$CTL_OUT" --config "$CFG" >/dev/null || die "set service.control failed"
if [ "$FRESH" = "1" ] && [ "$SKIP_VLESS" = "0" ]; then
  "$CQLAN" config set vless.listen "0.0.0.0:$USED_VLESS_PORT" --config "$CFG" >/dev/null || die "set vless.listen failed"
  "$CQLAN" config set vless.public_port "$USED_VLESS_PORT" --config "$CFG" >/dev/null || die "set vless.public_port failed"
fi
if [ -n "$PORTAL_URL" ]; then
  "$CQLAN" config set portal_url "$PORTAL_URL" --config "$CFG" >/dev/null || true
fi
if [ "$FRESH" = "1" ] && [ "$LOCAL_CIDR_SET" = "1" ] && [ -n "$LOCAL_CIDR" ]; then
  "$CQLAN" config set local_cidrs "$LOCAL_CIDR" --config "$CFG" >/dev/null || die "set local_cidrs failed"
fi

if [ -n "$PORTAL_PASSWORD" ]; then
  if [ "${#PORTAL_PASSWORD}" -lt 8 ]; then die "portal password must be at least 8 characters"; fi
  "$CQLAN" portal set-password --user admin --password "$PORTAL_PASSWORD" --config "$CFG" >/dev/null || die "set portal password failed"
fi

# render service controller (bake ports/flags so firewall cleanup works even after binaries/config are gone)
P_LISTEN="$("$CQLAN" config get portal.listen --config "$CFG" 2>/dev/null || true)"
VL_LISTEN="$("$CQLAN" config get vless.listen --config "$CFG" 2>/dev/null || true)"
VL_EN="$("$CQLAN" config get vless.enabled --config "$CFG" 2>/dev/null || true)"
RG_EN="$("$CQLAN" config get rawgre.enabled --config "$CFG" 2>/dev/null || true)"
PORTAL_PORT="${P_LISTEN##*:}"; VLESS_PORT="${VL_LISTEN##*:}"
sed -e "s|@@ETC@@|$ETCDIR|g" -e "s|@@VAR@@|$VARDIR|g" -e "s|@@BIN@@|$BINDIR|g" -e "s|@@CFG@@|$CFG|g" \
  -e "s|@@PORTAL_PORT@@|$PORTAL_PORT|g" -e "s|@@VLESS_PORT@@|$VLESS_PORT|g" \
  -e "s|@@VLESS_ENABLED@@|$VL_EN|g" -e "s|@@RAWGRE_ENABLED@@|$RG_EN|g" \
  "$CTL_TPL" > "$CTL_OUT.tmp" || die "render control script failed"
chmod 755 "$CTL_OUT.tmp" || true
mv -f "$CTL_OUT.tmp" "$CTL_OUT" || die "install control script failed"

# optional convenience symlink
if [ -d "$BINDIR" ] && [ "$BINDIR" != "$VARDIR" ]; then
  ln -sf "$CTL_OUT" "$BINDIR/cqlan-server-ctl" 2>/dev/null || true
fi

# render runtime artifacts (rawgre peers/up/down, sing-box config)
"$CQLAN" apply --write --config "$CFG" || die "cqlan apply --write failed"

if [ "$( "$CQLAN" config get rawgre.enabled --config "$CFG" 2>/dev/null )" = "true" ]; then
  mkdir -p /etc/sysctl.d 2>/dev/null || true
  printf 'net.ipv4.ip_forward=1\n' > /etc/sysctl.d/99-cqlan.conf 2>/dev/null || true
  sysctl -w net.ipv4.ip_forward=1 >/dev/null 2>&1 || true
fi

PUB="$("$CQLAN" config get portal_url --config "$CFG" 2>/dev/null || true)"
PURL="$("$CQLAN" config get portal.listen --config "$CFG" 2>/dev/null || true)"
VL="$("$CQLAN" config get vless.listen --config "$CFG" 2>/dev/null || true)"
VEN="$("$CQLAN" config get vless.enabled --config "$CFG" 2>/dev/null || true)"
REN="$("$CQLAN" config get rawgre.enabled --config "$CFG" 2>/dev/null || true)"
say "CQ-LAN server configured"
say "  config : $CFG"
say "  portal : $PUB  (listen $PURL)"
say "  admin  : ${PUB%/}/admin"
if [ "$VEN" = "true" ]; then say "  vless  : enabled, listen $VL"; else say "  vless  : disabled"; fi
if [ "$REN" = "true" ]; then say "  rawgre : enabled (iface rawgre0, srcif $SRCIF)"; else say "  rawgre : disabled"; fi
say "  ctl    : $CTL_OUT {start|stop|restart|status} [all|cqlan|rawgre|sing-box]"
exit 0
