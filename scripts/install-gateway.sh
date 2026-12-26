#!/usr/bin/env bash
# CQ-LAN gateway client installer (systemd Linux: Debian/Ubuntu/VM/LXC/国产系统).
#
# Fresh install from a one-time invite:
#   curl -fsSL https://raw.githubusercontent.com/78757838/cqlan/main/scripts/install-gateway.sh | sudo bash -s -- \
#        --invite home.cqlan --allow-lan
#   # or --invite 'cqlan://v1/...'
#
# What it installs:
#   /usr/local/bin/cqgw, /usr/local/bin/rawgre
#   /etc/cqlan-gateway/config.json (+ rawgre.key, device.key, status.json, gateway.log)
#   /etc/systemd/system/cqgw.service
#   status page on http://<host>:8099/ (configurable with --web-listen)
set -euo pipefail

REPO="78757838/cqlan"
VERSION="latest"
INVITE=""
CONFIG_DIR="/etc/cqlan-gateway"
LOCAL_DIR=""
WEB_LISTEN="0.0.0.0:8099"
WEB_PASSWORD=""
ALLOW_LAN="" # "", "true", "false"
NO_START=0
UNINSTALL=0
PURGE=0
CQGW_BIN=/usr/local/bin/cqgw
RAWGRE_BIN=/usr/local/bin/rawgre
CFG=""

say() { printf '%s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
have() { command -v "$1" >/dev/null 2>&1; }

usage() {
  cat <<'EOF'
CQ-LAN gateway client installer (systemd Linux)

Options:
  --invite FILE|LINK   .cqlan invite file or cqlan:// link (required on first install)
  --allow-lan          share this machine's local LAN with the virtual network (allow_lan=true)
  --no-allow-lan       only allow remote access to this machine itself (allow_lan=false)
  --web-listen ADDR    status page listen address (default 0.0.0.0:8099; use 127.0.0.1:8099 for local only)
  --web-password PW    protect the status page / config UI with HTTP Basic auth (user admin)
  --config-dir DIR     config directory (default /etc/cqlan-gateway)
  --local-dir DIR      offline install: use cqgw/rawgre binaries from DIR
  --version TAG        release tag (default latest)
  --no-start           install only, do not start service
  --uninstall          stop & remove service/binaries (keeps config dir unless --purge)
  --purge              with --uninstall: delete config dir too
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --invite) INVITE="${2:-}"; shift 2;;
    --allow-lan) ALLOW_LAN=true; shift;;
    --no-allow-lan) ALLOW_LAN=false; shift;;
    --web-listen) WEB_LISTEN="${2:-}"; shift 2;;
    --web-password) WEB_PASSWORD="${2:-}"; shift 2;;
    --config-dir) CONFIG_DIR="${2:-}"; shift 2;;
    --local-dir) LOCAL_DIR="${2:-}"; shift 2;;
    --version) VERSION="${2:-}"; shift 2;;
    --no-start) NO_START=1; shift;;
    --uninstall) UNINSTALL=1; shift;;
    --purge) PURGE=1; shift;;
    -h|--help) usage; exit 0;;
    *) echo "unknown option: $1" >&2; usage; exit 2;;
  esac
done

[ "$(id -u)" = "0" ] || { echo "error: run as root (sudo)" >&2; exit 1; }
CFG="$CONFIG_DIR/config.json"

if [ "$UNINSTALL" = "1" ]; then
  if have systemctl; then
    systemctl stop cqgw.service 2>/dev/null || true
    systemctl disable cqgw.service 2>/dev/null || true
    rm -f /etc/systemd/system/cqgw.service
    systemctl daemon-reload || true
  fi
  if [ -x "$CQGW_BIN" ] && [ -f "$CFG" ]; then "$CQGW_BIN" cleanup --config "$CFG" || true; fi
  rm -f "$CQGW_BIN" "$RAWGRE_BIN"
  say "removed cqgw / rawgre binaries and service"
  if [ "$PURGE" = "1" ]; then
    rm -rf "$CONFIG_DIR"
    say "purged $CONFIG_DIR"
  else
    say "kept config: $CONFIG_DIR (use --uninstall --purge to delete)"
  fi
  exit 0
fi

if ! have systemctl; then
  if [ -f /etc/openwrt_release ]; then
    echo "error: OpenWrt detected; use packaging/openwrt/install-gateway-openwrt.sh instead" >&2
  else
    echo "error: systemd not found (this installer supports Debian/Ubuntu/VM/LXC; OpenWrt has its own script)" >&2
  fi
  exit 1
fi

# ---------- arch ----------
ARCH_RAW="$(uname -m)"
case "$ARCH_RAW" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  armv7l|armv7) ARCH=armv7 ;;
  armv6l|armv6) ARCH=armv6 ;;
  mipsel) ARCH=mipsle ;;
  mips) ARCH=${CQLAN_ARCH:-mips} ;;
  *) echo "unsupported architecture: $ARCH_RAW" >&2; exit 1 ;;
esac
[ -n "${CQLAN_ARCH:-}" ] && ARCH="$CQLAN_ARCH"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

download() {
  if have curl; then curl -fsSL --connect-timeout 20 --retry 3 --retry-delay 2 --speed-limit 4096 --speed-time 30 -o "$2" "$1";
  elif have wget; then wget -q -T 25 -t 2 -O "$2" "$1";
  else echo "error: need curl or wget" >&2; return 1; fi
}
resolve_tag() {
  if [ "$VERSION" != "latest" ]; then echo "$VERSION"; return; fi
  local tag=""
  if have curl; then
    tag="$(curl -fsSL -m 20 "https://api.github.com/repos/$REPO/releases/latest" 2>/dev/null | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n1 || true)"
    if [ -z "$tag" ]; then tag="$(curl -sSI -m 20 -o /dev/null -w '%{redirect_url}' "https://github.com/$REPO/releases/latest" 2>/dev/null | sed 's#.*/tag/##' || true)"; fi
  elif have wget; then
    tag="$(wget -q -T 20 -O - "https://api.github.com/repos/$REPO/releases/latest" 2>/dev/null | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -1 || true)"
  fi
  echo "${tag:-v0.8.0}"
}

# ---------- binaries ----------
mkdir -p "$TMP/bin"
if [ -n "$LOCAL_DIR" ]; then
  for b in cqgw rawgre; do
    if [ -f "$LOCAL_DIR/$b" ]; then cp "$LOCAL_DIR/$b" "$TMP/bin/$b"
    elif [ -f "$LOCAL_DIR/$b-linux-$ARCH" ]; then cp "$LOCAL_DIR/$b-linux-$ARCH" "$TMP/bin/$b"
    else echo "error: $b not found in $LOCAL_DIR" >&2; exit 1; fi
  done
  say "+ using binaries from $LOCAL_DIR"
else
  TAG="$(resolve_tag)"
  say "downloading CQ-LAN gateway client $TAG (linux-$ARCH) from GitHub Releases ..."
  if ! download "https://github.com/$REPO/releases/download/$TAG/cqlan-$TAG-linux-$ARCH.tar.gz" "$TMP/cqlan.tar.gz"; then
    echo "error: download failed. Check network/proxy, or build locally and pass --local-dir" >&2
    exit 1
  fi
  tar -xzf "$TMP/cqlan.tar.gz" -C "$TMP/bin"
  [ -f "$TMP/bin/cqgw" ] || { echo "error: release archive has no cqgw binary (need v0.8.0+)" >&2; exit 1; }
fi
install -m 0755 "$TMP/bin/cqgw" "$CQGW_BIN"
install -m 0755 "$TMP/bin/rawgre" "$RAWGRE_BIN"
say "+ installed $CQGW_BIN, $RAWGRE_BIN"

# ---------- preflight ----------
if [ ! -c /dev/net/tun ]; then
  have modprobe && modprobe tun 2>/dev/null || true
  if [ ! -c /dev/net/tun ]; then
    echo "error: /dev/net/tun not found. In an LXC container add:" >&2
    echo "  lxc.cgroup2.devices.allow: c 10:200 rwm" >&2
    echo "  lxc.mount.entry: /dev/net/tun dev/net/tun none bind,optional,create=file" >&2
    exit 1
  fi
fi
mkdir -p "$CONFIG_DIR"
chmod 700 "$CONFIG_DIR"

# ---------- config / invite ----------
if [ -n "$INVITE" ]; then
  if [ -f "$INVITE" ]; then
    "$CQGW_BIN" import "$INVITE" --config "$CFG"
  else
    "$CQGW_BIN" import --link "$INVITE" --config "$CFG"
  fi
elif [ ! -f "$CFG" ]; then
  echo "error: no existing $CFG and no --invite given (get an invite from the server admin console)" >&2
  exit 1
else
  say "= keeping existing $CFG"
fi

# apply installer options
SET_ARGS=()
[ -n "$WEB_LISTEN" ] && SET_ARGS+=("web_listen=$WEB_LISTEN")
[ -n "$WEB_PASSWORD" ] && SET_ARGS+=("web_password=$WEB_PASSWORD")
[ -n "$ALLOW_LAN" ] && SET_ARGS+=("allow_lan=$ALLOW_LAN")
if [ "${#SET_ARGS[@]}" -gt 0 ]; then
  if ! "$CQGW_BIN" set --config "$CFG" "${SET_ARGS[@]}"; then
    if [ -n "$ALLOW_LAN" ] && [ "$ALLOW_LAN" = "true" ]; then
      echo "error: allow_lan=true requires lan_cidrs in the invite; ask the server admin to set the site's LAN." >&2
    fi
    exit 1
  fi
fi

# ---------- systemd unit ----------
cat > /etc/systemd/system/cqgw.service <<EOF
[Unit]
Description=CQ-LAN gateway client (cqgw)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=$CQGW_BIN run --config $CFG
Restart=always
RestartSec=3
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
EOF
say "+ /etc/systemd/system/cqgw.service"

systemctl daemon-reload
systemctl enable cqgw.service >/dev/null 2>&1 || true
if [ "$NO_START" = "0" ]; then
  systemctl restart cqgw.service
  sleep 3
  say ""
  say "CQ-LAN gateway client installed."
  "$CQGW_BIN" status --config "$CFG" || true
else
  say "= --no-start: start later with: systemctl enable --now cqgw"
fi
say ""
say "Status page : http://<this-host>:${WEB_LISTEN##*:}/   (listening on $WEB_LISTEN)"
say "CLI         : cqgw status --config $CFG"
say "              cqgw set --config $CFG allow_lan=true   # or edit on the status page"
say "Note        : changing server/key/tunnel_ip after device binding requires the admin to"
say "              unbind the site and issue a new invite; re-import with --invite."
