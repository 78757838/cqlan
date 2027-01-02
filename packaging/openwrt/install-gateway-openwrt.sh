#!/bin/sh
# CQ-LAN gateway client installer for OpenWrt (procd + fw4).
#
# Turns an OpenWrt router into a gateway client: its LAN is shared into the
# CQ-LAN virtual network; remote clients can reach the router and (when
# allow_lan=on) all LAN hosts. The router's normal firewall/routing stays intact:
# cqgw manages a dedicated fw4 zone "cqlan_gw" only.
#
# Usage on the router (as root):
#   wget -O /tmp/invite.cqlan "http://<server>:18088/..."   # or copy the file
#   sh install-gateway-openwrt.sh --invite /tmp/invite.cqlan
#   sh install-gateway-openwrt.sh --link 'cqlan://v1/...'
#   sh install-gateway-openwrt.sh --invite /tmp/invite.cqlan --allow-lan
#   sh install-gateway-openwrt.sh --uninstall [--purge]
set -eu

REPO="78757838/cqlan"
VERSION="latest"
INVITE=""
LINK=""
CONFIG_DIR="/etc/cqlan-gateway"
LOCAL_DIR=""
WEB_LISTEN="127.0.0.1:8099"
WEB_PASSWORD=""
ALLOW_LAN=""
NO_START=0
UNINSTALL=0
PURGE=0

CQGW_BIN=/usr/bin/cqgw
RAWGRE_BIN=/usr/bin/rawgre
CFG="$CONFIG_DIR/config.json"
export CQGW_CONFIG="$CFG"

say() { printf '%s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
have() { command -v "$1" >/dev/null 2>&1; }
put_bin() { mkdir -p "$(dirname "$2")"; cp -f "$1" "$2"; chmod 755 "$2"; }

usage() {
  cat <<'EOF'
CQ-LAN gateway client installer for OpenWrt

Options:
  --invite FILE        .cqlan invite file on the router (e.g. /tmp/home.cqlan)
  --link cqlan://...   invite link instead of a file
  --allow-lan          share this router's LAN with the virtual network (recommended for routers)
  --no-allow-lan       only allow remote access to the router itself
  --web-listen ADDR    status page listen (default 127.0.0.1:8099, loopback only;
                       the LuCI page "服务 → CQ-LAN 网关" is the main UI)
  --web-password PW    HTTP Basic password for the status page (user admin)
  --config-dir DIR     default /etc/cqlan-gateway
  --local-dir DIR      offline binaries (cqgw, rawgre) instead of GitHub Releases
  --version TAG        release tag (default latest)
  --no-start           install only
  --uninstall [--purge] remove service/binaries (--purge also removes config)
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --invite) INVITE="${2:-}"; shift 2;;
    --link) LINK="${2:-}"; shift 2;;
    --allow-lan) ALLOW_LAN=true; shift;;
    --no-allow-lan) ALLOW_LAN=false; shift;;
    --web-listen) WEB_LISTEN="${2:-}"; shift 2;;
    --web-password) WEB_PASSWORD="${2:-}"; shift 2;;
    --config-dir) CONFIG_DIR="${2:-}"; CFG="$CONFIG_DIR/config.json"; shift 2;;
    --local-dir) LOCAL_DIR="${2:-}"; shift 2;;
    --version) VERSION="${2:-}"; shift 2;;
    --no-start) NO_START=1; shift;;
    --uninstall) UNINSTALL=1; shift;;
    --purge) PURGE=1; shift;;
    -h|--help) usage; exit 0;;
    *) echo "unknown option: $1" >&2; usage; exit 2;;
  esac
done

[ "$(id -u)" = "0" ] || { echo "error: run as root on OpenWrt" >&2; exit 1; }

if [ "$UNINSTALL" = "1" ]; then
  if [ -x /etc/init.d/cqgw ]; then
    /etc/init.d/cqgw stop 2>/dev/null || true
    /etc/init.d/cqgw disable 2>/dev/null || true
  fi
  rm -f /etc/init.d/cqgw
  if [ -x "$CQGW_BIN" ] && [ -f "$CFG" ]; then "$CQGW_BIN" cleanup --config "$CFG" >/dev/null 2>&1 || true; fi
  rm -f "$CQGW_BIN" "$RAWGRE_BIN"
  say "removed cqgw service, binaries and firewall rules"
  if [ "$PURGE" = "1" ]; then rm -rf "$CONFIG_DIR"; say "purged $CONFIG_DIR"; else say "kept $CONFIG_DIR (use --purge to delete)"; fi
  exit 0
fi

map_arch() {
  case "$1" in
    x86_64) echo amd64 ;;
    aarch64_*|aarch64|arm64) echo arm64 ;;
    arm_cortex-*|arm_*|armv7*) echo armv7 ;;
    mipsel_*|mipsel) echo mipsle ;;
    mips_*|mips) echo mips ;;
    *) echo "" ;;
  esac
}
ARCH=""
if have opkg; then
  for a in $(opkg print-architecture 2>/dev/null | awk '{print $2}'); do
    ARCH="$(map_arch "$a")"
    if [ -n "$ARCH" ]; then break; fi
  done
elif have apk; then
  ARCH="$(map_arch "$(apk --print-arch 2>/dev/null || true)")"
fi
if [ -z "$ARCH" ]; then ARCH="$(map_arch "$(uname -m)")"; fi
[ -n "$ARCH" ] || { echo "error: unsupported arch (set CQLAN_ARCH)" >&2; exit 1; }
if [ -n "${CQLAN_ARCH:-}" ]; then ARCH="$CQLAN_ARCH"; fi
say "arch: $ARCH"

pkg_installed() {
  if have apk; then apk info -e "$1" >/dev/null 2>&1
  elif have opkg; then opkg list-installed 2>/dev/null | grep -q "^$1 "
  else return 1; fi
}
ensure_pkg() {
  pkg="$1"
  if pkg_installed "$pkg"; then return 0; fi
  if have apk; then
    say "+ installing package $pkg (apk)"
    apk update >/dev/null 2>&1 || true
    apk add --no-cache "$pkg" >/dev/null 2>&1 || warn "apk add $pkg failed"
  elif have opkg; then
    say "+ installing package $pkg (opkg)"
    opkg update >/dev/null 2>&1 || true
    opkg install "$pkg" >/dev/null 2>&1 || warn "opkg install $pkg failed"
  fi
}

TMP="${TMPDIR:-/tmp}/cqlan-gw-install.$$"
mkdir -p "$TMP"
cleanup() { rm -rf "$TMP"; }
trap cleanup EXIT INT TERM

download() {
  if have curl; then curl -fsSL --connect-timeout 20 --retry 3 --retry-delay 2 -o "$2" "$1";
  elif have wget; then wget -q -T 25 -O "$2" "$1";
  else echo "error: need curl or wget" >&2; return 1; fi
}
resolve_tag() {
  if [ "$VERSION" != "latest" ]; then echo "$VERSION"; return; fi
  tag=""
  if have curl; then
    tag="$(curl -fsSL -m 20 "https://api.github.com/repos/$REPO/releases/latest" 2>/dev/null | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n1 || true)"
  elif have wget; then
    tag="$(wget -q -T 20 -O - "https://api.github.com/repos/$REPO/releases/latest" 2>/dev/null | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n1 || true)"
  fi
  echo "${tag:-v0.8.0}"
}

# ---------- binaries ----------
mkdir -p "$TMP/extract"
if [ -n "$LOCAL_DIR" ]; then
  [ -f "$LOCAL_DIR/cqgw" ] && put_bin "$LOCAL_DIR/cqgw" "$CQGW_BIN" || true
  [ -f "$LOCAL_DIR/rawgre" ] && put_bin "$LOCAL_DIR/rawgre" "$RAWGRE_BIN" || true
  [ -f "$LOCAL_DIR/cqgw-linux-$ARCH" ] && put_bin "$LOCAL_DIR/cqgw-linux-$ARCH" "$CQGW_BIN" || true
  [ -f "$LOCAL_DIR/rawgre-linux-$ARCH" ] && put_bin "$LOCAL_DIR/rawgre-linux-$ARCH" "$RAWGRE_BIN" || true
  say "+ installed binaries from $LOCAL_DIR"
else
  TAG="$(resolve_tag)"
  say "downloading CQ-LAN gateway client $TAG (linux-$ARCH) ..."
  url="https://github.com/$REPO/releases/download/$TAG/cqlan-$TAG-linux-$ARCH.tar.gz"
  if ! download "$url" "$TMP/cqlan.tar.gz"; then
    echo "error: download failed: $url" >&2
    echo "hint: copy cqgw and rawgre to /tmp/dist and use --local-dir /tmp/dist" >&2
    exit 1
  fi
  gzip -dc "$TMP/cqlan.tar.gz" | tar -xf - -C "$TMP/extract"
  [ -f "$TMP/extract/cqgw" ] || { echo "error: archive has no cqgw binary (need v0.8.0+)" >&2; exit 1; }
  put_bin "$TMP/extract/cqgw" "$CQGW_BIN"
  put_bin "$TMP/extract/rawgre" "$RAWGRE_BIN"
  say "+ installed $CQGW_BIN, $RAWGRE_BIN"
fi
[ -x "$CQGW_BIN" ] || { echo "error: $CQGW_BIN missing" >&2; exit 1; }

# ---------- deps ----------
ensure_pkg kmod-tun
if [ ! -c /dev/net/tun ]; then modprobe tun 2>/dev/null || true; sleep 1; fi
if [ ! -c /dev/net/tun ]; then echo "error: /dev/net/tun missing (install kmod-tun)" >&2; exit 1; fi
ensure_pkg ip-full
if ! have nft; then ensure_pkg nftables-json 2>/dev/null || true; fi
have nft || warn "nft not found; allow_lan/firewall zone updates will fail on OpenWrt (fw4 should provide nft)"

# ---------- config / invite ----------
mkdir -p "$CONFIG_DIR"
chmod 700 "$CONFIG_DIR"
if [ -n "$LINK" ]; then
  "$CQGW_BIN" import --link "$LINK" --config "$CFG"
elif [ -n "$INVITE" ]; then
  [ -f "$INVITE" ] || { echo "error: invite file not found: $INVITE" >&2; exit 1; }
  "$CQGW_BIN" import "$INVITE" --config "$CFG"
elif [ ! -f "$CFG" ]; then
  echo "error: no existing $CFG and no --invite/--link given" >&2
  exit 1
else
  say "= keeping existing $CFG"
fi

SET_ARGS=""
add_set() { SET_ARGS="$SET_ARGS $1"; }
if [ -n "$WEB_LISTEN" ]; then add_set "web_listen=$WEB_LISTEN"; fi
if [ -n "$WEB_PASSWORD" ]; then add_set "web_password=$WEB_PASSWORD"; fi
if [ -n "$ALLOW_LAN" ]; then add_set "allow_lan=$ALLOW_LAN"; fi
if [ -n "$SET_ARGS" ]; then
  # shellcheck disable=SC2086
  if ! "$CQGW_BIN" set --config "$CFG" $SET_ARGS; then
    echo "error: applying options failed (allow_lan=true needs lan_cidrs in the invite)" >&2
    exit 1
  fi
fi

# ---------- procd init script ----------
cat > /etc/init.d/cqgw <<EOF
#!/bin/sh /etc/rc.common
USE_PROCD=1
START=92
STOP=10

start_service() {
	procd_open_instance
	procd_set_param command $CQGW_BIN run --config $CFG
	procd_set_param respawn 3600 5 0
	procd_set_param stdout 1
	procd_set_param stderr 1
	procd_close_instance
}
EOF
chmod 755 /etc/init.d/cqgw
say "+ /etc/init.d/cqgw"

# apk-based OpenWrt (24.10+/25.12) verifies package signatures when installing
# an .apk from LuCI's "Upload Package..." dialog. Trust the CQ-LAN signing key
# so the LuCI app package can be uploaded and installed with no SSH/CLI step.
if [ -d /etc/apk/keys ]; then
  cat > /etc/apk/keys/cqlan.rsa.pub <<'EOF'
-----BEGIN PUBLIC KEY-----
MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAryIddx0M/YrtUlUuQ1X4
ckRbNAzoT6WxzNHk9RubOSckOMxRgtXlg4YV4HvRmMOsvMa4TN07ZHRqElZzmNta
lM+X7stWX4pAPEGmT3+ohovBHGuA7HO7Ns2p+r3Rbf21hgc71ntWlqZdYmZKafua
dDbEJtMizk1fJa0kHK0fhZPtYcezKpOWeKNsfeJVn0syEIbALJaj/ejCUu7TVu0E
wgObZqtB4p7LyhZ0N2Aj6SqChTKKGe9i99h9uXygAeoVNaeDURMeazYszwZahtd6
hBCRcc4eG2s1Nr/3otCk1WTb+I6pl9mhDfK3Opj21pioesvPHf/QZOT9x2TY+WHL
LQIDAQAB
-----END PUBLIC KEY-----
EOF
  chmod 644 /etc/apk/keys/cqlan.rsa.pub
  say "+ /etc/apk/keys/cqlan.rsa.pub (CQ-LAN apk signing key)"
fi

# OpenWrt's lan zone accepts input, but the fw4 zone managed by cqgw requires
# the firewall reload cqgw performs itself; nothing else to configure here.
if [ "$NO_START" = "0" ]; then
  /etc/init.d/cqgw enable 2>/dev/null || true
  if ! /etc/init.d/cqgw restart >/dev/null 2>&1; then /etc/init.d/cqgw start >/dev/null 2>&1 || true; fi
  sleep 3
  say ""
  say "CQ-LAN gateway client installed on OpenWrt."
  "$CQGW_BIN" status --config "$CFG" || true
else
  say "= --no-start: start later with: /etc/init.d/cqgw start"
fi
say ""
case "$WEB_LISTEN" in
  127.0.0.1:*|localhost:*) say "Status page : http://$WEB_LISTEN/   (loopback only)" ;;
  *) say "Status page : http://<router-LAN-IP>:${WEB_LISTEN##*:}/   (listening on $WEB_LISTEN)" ;;
esac
say "LuCI page   : 系统 → 软件包 → 上传软件包… → dist/luci-app-cqlan-0.10.0-r1.apk (apk 系统)"
say "              或 dist/luci-app-cqlan_0.10.0-r1_all.ipk (opkg 系统)；装完在 服务 → CQ-LAN 网关"
say "              也可在路由器执行: sh packaging/openwrt/luci-app-cqlan/install.sh"
say "CLI         : cqgw status --config $CFG"
say "              cqgw set --config $CFG allow_lan=true   # or use the LuCI page"
say "If allow_lan=on, the router shares its LAN with the virtual network via fw4 zone cqlan_gw."
