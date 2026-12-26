#!/bin/sh
# CQ-LAN server installer for OpenWrt (procd + fw4 / nftables).
#
# Tested target: OpenWrt 23.05+ / 25.x (x86_64, aarch64, armv7, mipsle).
# The router itself becomes the CQ-LAN server:
#   cqlan (portal/API) + rawgre (gateway tunnel server, userspace GRE/47) + sing-box (VLESS+REALITY)
#
# Usage (run on the router as root):
#   sh install-openwrt.sh --domain vpn.example.com --portal-url http://vpn.example.com:8088
#   sh install-openwrt.sh --domain vpn.example.com --local-dir /tmp/cqlan-dist
#   sh install-openwrt.sh --domain vpn.example.com --skip-rawgre      # VLESS only
#   sh install-openwrt.sh --uninstall [--purge]
#
# It will:
#   1. resolve CPU arch (opkg arch / uname) and fetch cqlan + rawgre from GitHub Releases or --local-dir
#   2. ensure kmod-tun + ip-full (opkg), install sing-box (musl build) when VLESS is enabled
#   3. create /etc/cqlan/server.yaml with auto-detected WAN iface and LAN CIDR
#   4. write procd init scripts /etc/init.d/{rawgre,singbox,cqlan} and enable them
#   5. open WAN input for portal TCP, VLESS TCP and GRE (proto 47) via uci firewall (fw4)
#   6. run `cqlan apply --write` and start services
set -eu

REPO="78757838/cqlan"
DOMAIN=""
PORTAL_URL=""
LOCAL_CIDRS=""
LOCAL_DIR=""
VERSION="latest"
SINGBOX_VERSION="${SINGBOX_VERSION:-1.14.9}"
SRCIF=""
SRCIF_SET=0
SKIP_RAWGRE=0
SKIP_VLESS=0
PORTAL_PASSWORD=""
PORTAL_USER="admin"
BRAND_NAME="CQ-LAN"
BRAND_URL="https://cqiot.cc"
VLESS_PORT_OPT=""
UNINSTALL=0
PURGE=0

CFG=/etc/cqlan/server.yaml
STATE=/etc/cqlan/state.json
CQLAN_BIN=/usr/bin/cqlan
RAWGRE_BIN=/usr/bin/rawgre
SINGBOX_BIN=/usr/bin/sing-box
export CQLAN_CONFIG="$CFG"
export CQLAN_STATE="$STATE"

say() { printf '%s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
have() { command -v "$1" >/dev/null 2>&1; }
put_bin() { mkdir -p "$(dirname "$2")"; cp -f "$1" "$2"; chmod 755 "$2"; }

usage() {
  cat <<'EOF'
CQ-LAN server installer for OpenWrt

Options:
  --domain HOST        public host/IP clients use (required on fresh install)
  --portal-url URL     portal base URL (default http://<domain>:8088)
  --local-cidr LIST    comma separated LAN CIDRs behind this router (default: auto-detected LAN)
  --local-dir DIR      use pre-downloaded binaries in DIR (cqlan + rawgre) instead of GitHub
  --version VER        release tag to download (default: latest)
  --singbox-version V  sing-box version (default 1.14.9)
  --skip-rawgre        VLESS only (no GRE / proto 47, no kmod-tun needed)
  --skip-vless         rawgre only (no sing-box / VLESS)
  --srcif IFACE        WAN interface for rawgre outer socket (default: default-route iface)
  --vless-port PORT    VLESS+REALITY listen/public port (default 443; auto-switches to 18443 if 443 is busy, e.g. LuCI HTTPS)
  --portal-password PW set portal/admin password now
  --uninstall          stop & remove services, binaries and firewall rules (keeps /etc/cqlan)
  --purge              with --uninstall: also delete /etc/cqlan
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --domain) DOMAIN="${2:-}"; shift 2;;
    --portal-url) PORTAL_URL="${2:-}"; shift 2;;
    --local-cidr) LOCAL_CIDRS="${2:-}"; shift 2;;
    --local-dir) LOCAL_DIR="${2:-}"; shift 2;;
    --version) VERSION="${2:-}"; shift 2;;
    --singbox-version) SINGBOX_VERSION="${2:-}"; shift 2;;
    --skip-rawgre) SKIP_RAWGRE=1; shift;;
    --skip-vless) SKIP_VLESS=1; shift;;
    --vless-port) VLESS_PORT_OPT="${2:-}"; shift 2;;
    --srcif) SRCIF="${2:-}"; SRCIF_SET=1; shift 2;;
    --portal-password) PORTAL_PASSWORD="${2:-}"; shift 2;;
    --uninstall) UNINSTALL=1; shift;;
    --purge) PURGE=1; shift;;
    -h|--help) usage; exit 0;;
    *) echo "unknown option: $1" >&2; usage; exit 2;;
  esac
done

[ "$(id -u)" = "0" ] || { echo "error: run as root on OpenWrt" >&2; exit 1; }

# ---------- uninstall ----------
if [ "$UNINSTALL" = "1" ]; then
  for s in rawgre singbox cqlan; do
    if [ -x "/etc/init.d/$s" ]; then
      "/etc/init.d/$s" stop 2>/dev/null || true
      "/etc/init.d/$s" disable 2>/dev/null || true
    fi
    rm -f "/etc/init.d/$s"
  done
  if have uci; then
    for r in cqlan_web cqlan_vless cqlan_gre; do uci -q delete "firewall.$r" || true; done
    uci commit firewall 2>/dev/null || true
    [ -x /etc/init.d/firewall ] && /etc/init.d/firewall reload 2>/dev/null || true
  fi
  rm -f "$CQLAN_BIN" "$RAWGRE_BIN" /usr/local/bin/rawgre-up.sh /etc/rawgre-server.conf
  say "removed CQ-LAN services, binaries and firewall rules"
  if [ "$PURGE" = "1" ]; then
    rm -rf /etc/cqlan /etc/sing-box
    say "purged /etc/cqlan and /etc/sing-box"
  else
    say "kept $CFG and $STATE (use --purge to delete)"
  fi
  exit 0
fi

if [ -f /etc/openwrt_release ]; then
  # shellcheck disable=SC1091
  . /etc/openwrt_release
  say "OpenWrt: ${DISTRIB_DESCRIPTION:-unknown}"
else
  warn "not an OpenWrt system? continuing anyway"
fi

# ---------- arch ----------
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
say "arch: $ARCH (uname $(uname -m))"

TMP="${TMPDIR:-/tmp}/cqlan-install.$$"
mkdir -p "$TMP"
cleanup() { rm -rf "$TMP"; }
trap cleanup EXIT INT TERM

download() { # url out
  if have curl; then curl -fsSL --connect-timeout 20 --retry 2 -o "$2" "$1";
  elif have wget; then wget -q -T 20 -O "$2" "$1";
  else echo "error: need curl or wget (opkg install curl)" >&2; return 1; fi
}

resolve_tag() {
  if [ "$VERSION" != "latest" ]; then echo "$VERSION"; return; fi
  tag=""
  if have curl; then
    tag="$(curl -fsSL -m 20 "https://api.github.com/repos/$REPO/releases/latest" 2>/dev/null | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n1 || true)"
    if [ -z "$tag" ]; then
      tag="$(curl -sSI -m 20 -o /dev/null -w '%{redirect_url}' "https://github.com/$REPO/releases/latest" 2>/dev/null | sed 's#.*/tag/##' || true)"
    fi
  elif have wget; then
    tag="$(wget -q -T 20 -O - "https://api.github.com/repos/$REPO/releases/latest" 2>/dev/null | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n1 || true)"
  fi
  echo "${tag:-v0.7.0}"
}

pkg_installed() { # pkg
  if have apk; then
    apk info -e "$1" >/dev/null 2>&1
  elif have opkg; then
    opkg list-installed 2>/dev/null | grep -q "^$1 "
  else
    return 1
  fi
}
ensure_pkg() { # pkg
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

detect_iface() {
  dev="$(ip -4 route show default 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="dev"){print $(i+1); exit}}' || true)"
  if [ -z "$dev" ]; then
    dev="$(ip -4 route show default 2>/dev/null | awk '{print $NF; exit}' || true)"
  fi
  printf '%s' "$dev"
}
detect_lan_cidr() {
  dev="$(uci -q get network.lan.device 2>/dev/null || true)"
  if [ -z "$dev" ]; then dev="$(uci -q get network.lan.ifname 2>/dev/null || true)"; fi
  [ -n "$dev" ] || dev="br-lan"
  cidr="$(ip -4 route show dev "$dev" scope link 2>/dev/null | awk '{print $1; exit}')"
  printf '%s' "$cidr"
}

# ---------- binaries ----------
if [ -n "$LOCAL_DIR" ]; then
  [ -f "$LOCAL_DIR/cqlan" ] && put_bin "$LOCAL_DIR/cqlan" "$CQLAN_BIN" || true
  [ -f "$LOCAL_DIR/rawgre" ] && put_bin "$LOCAL_DIR/rawgre" "$RAWGRE_BIN" || true
  if [ -f "$LOCAL_DIR/cqlan-linux-$ARCH" ]; then put_bin "$LOCAL_DIR/cqlan-linux-$ARCH" "$CQLAN_BIN"; fi
  if [ -f "$LOCAL_DIR/rawgre-linux-$ARCH" ]; then put_bin "$LOCAL_DIR/rawgre-linux-$ARCH" "$RAWGRE_BIN"; fi
  say "+ installed binaries from $LOCAL_DIR"
else
  TAG="$(resolve_tag)"
  say "downloading cqlan $TAG (linux-$ARCH) from GitHub Releases ..."
  url="https://github.com/$REPO/releases/download/$TAG/cqlan-$TAG-linux-$ARCH.tar.gz"
  if ! download "$url" "$TMP/cqlan.tar.gz"; then
    echo "error: download failed: $url" >&2
    echo "hint: build locally and copy cqlan/rawgre, then run with --local-dir /tmp/dist" >&2
    exit 1
  fi
  mkdir -p "$TMP/extract"
  gzip -dc "$TMP/cqlan.tar.gz" | tar -xf - -C "$TMP/extract"
  put_bin "$TMP/extract/cqlan" "$CQLAN_BIN"
  put_bin "$TMP/extract/rawgre" "$RAWGRE_BIN"
  say "+ installed $CQLAN_BIN, $RAWGRE_BIN"
fi
[ -x "$CQLAN_BIN" ] || { echo "error: $CQLAN_BIN missing" >&2; exit 1; }

# ---------- deps ----------
if [ "$SKIP_RAWGRE" != "1" ]; then
  ensure_pkg kmod-tun
  if [ ! -c /dev/net/tun ]; then
    modprobe tun 2>/dev/null || true
    sleep 1
  fi
  if [ ! -c /dev/net/tun ]; then
    echo "error: /dev/net/tun missing (opkg install kmod-tun failed?); use --skip-rawgre for VLESS only" >&2
    exit 1
  fi
  # ip-full is needed for `ip addr replace` / `ip route replace`
  ensure_pkg ip-full
  if ! have nft && ! have iptables; then
    echo "error: nftables (fw4) or iptables required for rawgre forwarding/NAT" >&2
    exit 1
  fi
fi

install_singbox() {
  if [ -n "$LOCAL_DIR" ] && [ -f "$LOCAL_DIR/sing-box" ]; then
    put_bin "$LOCAL_DIR/sing-box" "$SINGBOX_BIN"
    say "+ installed $SINGBOX_BIN (from $LOCAL_DIR)"
    return 0
  fi
  if [ -x "$SINGBOX_BIN" ]; then return 0; fi
  case "$ARCH" in
    amd64) sb="amd64-musl" ;;
    arm64) sb="arm64-musl" ;;
    armv7) sb="armv7-musl" ;;
    mipsle) sb="mipsle-softfloat-musl" ;;
    mips) sb="mips-softfloat" ;;
    *) warn "no official sing-box build for $ARCH; skip (use --skip-vless)"; return 0 ;;
  esac
  url="https://github.com/SagerNet/sing-box/releases/download/v${SINGBOX_VERSION}/sing-box-${SINGBOX_VERSION}-linux-${sb}.tar.gz"
  say "downloading sing-box ${SINGBOX_VERSION} (linux-$sb) ..."
  if download "$url" "$TMP/sing-box.tar.gz"; then
    mkdir -p "$TMP/sb"
    gzip -dc "$TMP/sing-box.tar.gz" | tar -xf - -C "$TMP/sb"
    bin="$(find "$TMP/sb" -maxdepth 3 -type f -name sing-box | head -n1 || true)"
    if [ -n "$bin" ]; then put_bin "$bin" "$SINGBOX_BIN"; say "+ installed $SINGBOX_BIN"; return 0; fi
  fi
  warn "sing-box download failed; install manually or use --skip-vless"
}

# ---------- config ----------
mkdir -p /etc/cqlan/keys /etc/cqlan/downloads /etc/sing-box
chmod 700 /etc/cqlan /etc/cqlan/keys

if [ -z "$SRCIF" ]; then SRCIF="$(detect_iface)"; fi
[ -n "$SRCIF" ] || SRCIF="eth0"
if [ -z "$LOCAL_CIDRS" ]; then LOCAL_CIDRS="$(detect_lan_cidr)"; fi
say "detected WAN iface: $SRCIF   LAN CIDR: ${LOCAL_CIDRS:-none}"

if [ ! -f "$CFG" ]; then
  [ -n "$DOMAIN" ] || { echo "error: --domain is required for a fresh install" >&2; exit 1; }
  if [ "$SKIP_RAWGRE" = "1" ] && [ "$SKIP_VLESS" = "1" ]; then
    echo "error: --skip-rawgre and --skip-vless cannot be combined" >&2; exit 1
  fi
  set -- --dir /etc/cqlan --domain "$DOMAIN" --portal-url "${PORTAL_URL:-http://$DOMAIN:8088}" \
    --downloads /etc/cqlan/downloads --srcif "$SRCIF" --name "$BRAND_NAME" --url "$BRAND_URL" --force
  if [ -n "$LOCAL_CIDRS" ]; then set -- "$@" --local-cidr "$LOCAL_CIDRS"; fi
  if [ "$SKIP_RAWGRE" = "1" ]; then set -- "$@" --no-rawgre; fi
  if [ "$SKIP_VLESS" = "1" ]; then set -- "$@" --no-vless; fi
  "$CQLAN_BIN" server init "$@"
else
  say "= keeping existing $CFG"
  if [ "$SRCIF_SET" = "1" ]; then "$CQLAN_BIN" config set rawgre.srcif "$SRCIF" >/dev/null; fi
  if [ "$SKIP_RAWGRE" = "1" ]; then "$CQLAN_BIN" config set rawgre.enabled false >/dev/null; fi
  if [ "$SKIP_VLESS" = "1" ]; then "$CQLAN_BIN" config set vless.enabled false >/dev/null; fi
fi

# OpenWrt /var is tmpfs: keep state.json on persistent overlay
"$CQLAN_BIN" config set state_path /etc/cqlan/state.json >/dev/null
export CQLAN_STATE=/etc/cqlan/state.json
cfg_get() { "$CQLAN_BIN" config get "$1"; }
STATE="$(cfg_get state_path)"
RAWGRE_ON=0; VLESS_ON=0
if [ "$(cfg_get rawgre.enabled)" = "true" ]; then RAWGRE_ON=1; fi
if [ "$(cfg_get vless.enabled)" = "true" ]; then VLESS_ON=1; fi
if [ "$RAWGRE_ON" = "0" ] && [ "$VLESS_ON" = "0" ]; then
  echo "error: both rawgre and vless disabled in $CFG" >&2; exit 1
fi

# OpenWrt's uhttpd/LuCI listens on TCP 443 by default: pick a free port instead
# of failing to bind. The subscription and firewall rules follow this value.
if [ "$VLESS_ON" = "1" ]; then
  if [ -n "$VLESS_PORT_OPT" ]; then
    "$CQLAN_BIN" config set vless.listen "0.0.0.0:$VLESS_PORT_OPT" >/dev/null
    "$CQLAN_BIN" config set vless.public_port "$VLESS_PORT_OPT" >/dev/null
  else
    cur_port="$(cfg_get vless.listen | sed 's/.*://')"
    holder="$(netstat -ltnp 2>/dev/null | grep -E "[:.]$cur_port[[:space:]]" | head -n1 || true)"
    case "$holder" in
      *sing-box*) ;;
      "") ;;
      *)
        new_port=18443
        say "TCP/$cur_port is already in use ($(echo "$holder" | awk '{print $NF}')); switching VLESS to $new_port"
        "$CQLAN_BIN" config set vless.listen "0.0.0.0:$new_port" >/dev/null
        "$CQLAN_BIN" config set vless.public_port "$new_port" >/dev/null
        ;;
    esac
  fi
fi

if [ "$VLESS_ON" = "1" ]; then
  avail_kb="$(df -Pk / | awk 'NR==2 {print $4}')"
  if [ "${avail_kb:-0}" -lt 110000 ]; then
    echo "error: only ${avail_kb}KB free on /; VLESS needs sing-box (~93MB)." >&2
    echo "       use --skip-vless for the rawgre-only server, or free space / use --local-dir." >&2
    exit 1
  fi
  install_singbox
  if [ ! -x "$SINGBOX_BIN" ]; then
    echo "error: sing-box missing (download failed or unsupported arch). Use --skip-vless or put sing-box into --local-dir." >&2
    exit 1
  fi
fi

if [ -n "$PORTAL_PASSWORD" ]; then
  "$CQLAN_BIN" portal set-password --user "$PORTAL_USER" --password "$PORTAL_PASSWORD" >/dev/null
  say "+ portal/admin password set for $PORTAL_USER"
fi

# ---------- procd init scripts ----------
IFACE="$(cfg_get rawgre.iface)"
SRCIF_CFG="$(cfg_get rawgre.srcif)"
PEERS="$(cfg_get rawgre.peers_conf)"
UPSH="$(cfg_get rawgre.up_script)"
SBCFG="$(cfg_get vless.config_path)"

if [ "$RAWGRE_ON" = "1" ]; then
  cat > /etc/init.d/rawgre <<EOF
#!/bin/sh /etc/rc.common
USE_PROCD=1
START=90
STOP=10

start_service() {
	procd_open_instance
	procd_set_param command $RAWGRE_BIN -mode server -iface $IFACE -srcif $SRCIF_CFG -peers-config $PEERS -keepalive 10s -state $STATE
	procd_set_param respawn 3600 5 0
	procd_set_param stdout 1
	procd_set_param stderr 1
	procd_close_instance
	( $UPSH >/dev/null 2>&1 & ) &
}
EOF
  chmod 755 /etc/init.d/rawgre
  say "+ /etc/init.d/rawgre (iface=$IFACE srcif=$SRCIF_CFG)"
else
  rm -f /etc/init.d/rawgre
fi

if [ "$VLESS_ON" = "1" ] && [ -x "$SINGBOX_BIN" ]; then
  cat > /etc/init.d/singbox <<EOF
#!/bin/sh /etc/rc.common
USE_PROCD=1
START=91
STOP=10

start_service() {
	procd_open_instance
	procd_set_param command $SINGBOX_BIN run -c $SBCFG
	procd_set_param respawn 3600 5 0
	procd_set_param stdout 1
	procd_set_param stderr 1
	procd_close_instance
}
EOF
  chmod 755 /etc/init.d/singbox
  say "+ /etc/init.d/singbox (config=$SBCFG)"
else
  rm -f /etc/init.d/singbox
fi

cat > /etc/init.d/cqlan <<EOF
#!/bin/sh /etc/rc.common
USE_PROCD=1
START=95
STOP=5

start_service() {
	procd_open_instance
	procd_set_param command $CQLAN_BIN serve --config $CFG
	procd_set_param env CQLAN_STATE=$STATE
	procd_set_param respawn 3600 5 0
	procd_set_param stdout 1
	procd_set_param stderr 1
	procd_close_instance
}
EOF
chmod 755 /etc/init.d/cqlan
say "+ /etc/init.d/cqlan"

# ---------- apply ----------
"$CQLAN_BIN" apply --write

# ---------- firewall (fw4 uci rules) ----------
PORTAL_PORT="$(cfg_get portal.listen | sed 's/.*://')"
VLESS_PORT="$(cfg_get vless.listen | sed 's/.*://')"
add_fw_rule() { # name proto port
  uci -q delete "firewall.$1" || true
  uci set "firewall.$1=rule"
  uci set "firewall.$1.name=$1"
  uci set "firewall.$1.src=wan"
  uci set "firewall.$1.proto=$2"
  if [ -n "${3:-}" ]; then uci set "firewall.$1.dest_port=$3"; fi
  uci set "firewall.$1.target=ACCEPT"
}
if have uci; then
  if uci -q show firewall 2>/dev/null | grep -q "\.name='wan'"; then
    add_fw_rule cqlan_web tcp "$PORTAL_PORT"
    FW_MSG="tcp/$PORTAL_PORT"
    if [ "$VLESS_ON" = "1" ]; then
      add_fw_rule cqlan_vless tcp "$VLESS_PORT"
      FW_MSG="$FW_MSG tcp/$VLESS_PORT"
    fi
    if [ "$RAWGRE_ON" = "1" ]; then
      add_fw_rule cqlan_gre gre ""
      FW_MSG="$FW_MSG gre"
    fi
    uci commit firewall
    [ -x /etc/init.d/firewall ] && /etc/init.d/firewall reload >/dev/null 2>&1 || true
    say "+ firewall WAN accept: $FW_MSG"
  else
    FW_NEED="TCP $PORTAL_PORT"
    if [ "$VLESS_ON" = "1" ]; then FW_NEED="$FW_NEED, TCP $VLESS_PORT"; fi
    if [ "$RAWGRE_ON" = "1" ]; then FW_NEED="$FW_NEED, proto gre"; fi
    warn "no 'wan' firewall zone found; open $FW_NEED manually on WAN"
  fi
fi

# ---------- enable + start ----------
for s in rawgre singbox cqlan; do
  if [ -x "/etc/init.d/$s" ]; then
    "/etc/init.d/$s" enable 2>/dev/null || true
  fi
done
restart_svc() { # name
  if ! "/etc/init.d/$1" restart >/dev/null 2>&1; then
    "/etc/init.d/$1" start >/dev/null 2>&1 || warn "/etc/init.d/$1 start failed"
  fi
}
if [ "$RAWGRE_ON" = "1" ]; then restart_svc rawgre; fi
if [ "$VLESS_ON" = "1" ] && [ -x /etc/init.d/singbox ]; then restart_svc singbox; fi
restart_svc cqlan

sleep 2
say ""
say "CQ-LAN server installed on OpenWrt."
say "  config : $CFG"
say "  portal : $(cfg_get portal_url)"
if [ "$RAWGRE_ON" = "1" ]; then say "  rawgre : enabled (iface $IFACE, srcif $SRCIF_CFG)"; else say "  rawgre : disabled"; fi
if [ "$VLESS_ON" = "1" ]; then say "  vless  : enabled (listen $(cfg_get vless.listen), public port $(cfg_get vless.public_port))"; else say "  vless  : disabled"; fi
say ""
say "Open ports on this router's WAN (already added to fw4):"
FW_SUM="TCP $PORTAL_PORT (portal/admin)"
if [ "$VLESS_ON" = "1" ]; then FW_SUM="$FW_SUM, TCP $VLESS_PORT (VLESS+REALITY)"; fi
if [ "$RAWGRE_ON" = "1" ]; then FW_SUM="$FW_SUM, GRE proto 47 (rawgre)"; fi
say "  - $FW_SUM"
say "If the router itself is behind an upstream modem/ISP NAT, forward the same ports on the upstream device."
say ""
say "Next:"
say "  cqlan doctor"
if [ -z "$PORTAL_PASSWORD" ]; then say "  cqlan portal set-password && /etc/init.d/cqlan restart"; fi
say "  cqlan user add zhangsan"
say "  cqlan site add home --lan-cidr 192.168.1.0/24 --allow-lan"
