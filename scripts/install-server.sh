#!/usr/bin/env bash
# CQ-LAN server one-click installer for Debian / Ubuntu (systemd).
#
# Fresh install (downloads release from GitHub):
#   curl -fsSL https://raw.githubusercontent.com/78757838/cqlan/main/scripts/install-server.sh | sudo bash -s -- \
#        --domain vpn.example.com --portal-url http://vpn.example.com:8088
#
# Public cloud / VPS, VLESS only (no GRE protocol 47 needed):
#   curl -fsSL .../install-server.sh | sudo bash -s -- --domain vpn.example.com --skip-rawgre
#
# Behind a router / NAT (current CT127-style deployment):
#   sudo ./scripts/install-server.sh --local-dir ./dist --domain 198712161.xyz \
#        --portal-url http://198712161.xyz:18088 --local-cidr 192.168.88.0/24
#
# Existing rawgre-server.conf + sing-box config are detected and migrated
# automatically (keeps UUID / REALITY parameters / site keys).
#
# What it does:
#   1. downloads & installs cqlan + rawgre (/usr/local/bin) for this CPU arch
#   2. ensures system deps (iproute2, iptables or nftables, curl/wget, tar, ca-certificates)
#   3. downloads & installs sing-box when VLESS is enabled and it is missing
#   4. creates /etc/cqlan/server.yaml (migrate-legacy or server init) and detects the WAN NIC
#   5. generates /etc/systemd/system/{cqlan,rawgre,sing-box}.service from server.yaml
#   6. writes runtime config via `cqlan apply --write` and enables/starts everything
#   7. opens the required ports in ufw / firewalld when active and prints router NAT hints
set -euo pipefail

REPO="78757838/cqlan"
DOMAIN=""
PORTAL_URL=""
LOCAL_CIDRS=""
LOCAL_DIR=""
VERSION="latest"
SINGBOX_VERSION="${SINGBOX_VERSION:-1.14.9}"
NO_START=0
NO_RELOAD=0
ADMIN_USER="admin"
BRAND_NAME="CQ-LAN"
BRAND_URL="https://cqiot.cc"
BRAND_FAQ=""
FORCE_REINIT=0
SKIP_RAWGRE=0
SKIP_VLESS=0
SRCIF=""
SRCIF_SET=0
PORTAL_PASSWORD=""
PORTAL_USER="admin"
UNINSTALL=0
PURGE=0
CFG=/etc/cqlan/server.yaml
CQLAN_BIN=/usr/local/bin/cqlan
RAWGRE_BIN=/usr/local/bin/rawgre
SINGBOX_BIN=/usr/local/bin/sing-box

usage() {
  cat <<'EOF'
CQ-LAN server installer (Debian / Ubuntu, systemd)

Options:
  --domain HOST        public host/IP clients use (required on fresh install)
  --portal-url URL     portal base URL (default http://<domain>:8088)
  --local-cidr LIST    comma separated CIDRs directly attached to this server (LAN behind it)
  --local-dir DIR      use pre-downloaded binaries in DIR instead of GitHub Releases
  --version VER        release tag to download (default: latest)
  --singbox-version V  sing-box version downloaded when missing (default 1.14.9)
  --admin-user NAME    name of the imported VLESS user when migrating (default admin)
  --portal-password PW set portal/admin password now (non-interactive deployments)
  --skip-rawgre        VLESS-only mode: do not run the rawgre GRE tunnel (no proto 47 needed)
  --skip-vless         rawgre-only mode: do not install/run sing-box / VLESS
  --srcif IFACE        override WAN interface used by rawgre (default: auto-detect default route)
  --name / --url / --faq   branding
  --no-start           install files/config but do not start services
  --no-reload          do not restart already-running services
  --force-reinit       regenerate /etc/cqlan/server.yaml even if it exists (backs up old file)
  --uninstall          stop & remove cqlan/rawgre services and binaries (keeps /etc/cqlan + state)
  --purge              with --uninstall: also delete /etc/cqlan and /var/lib/cqlan
  -h, --help           show this help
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
    --admin-user) ADMIN_USER="${2:-}"; shift 2;;
    --portal-password) PORTAL_PASSWORD="${2:-}"; shift 2;;
    --skip-rawgre) SKIP_RAWGRE=1; shift;;
    --skip-vless) SKIP_VLESS=1; shift;;
    --srcif) SRCIF="${2:-}"; SRCIF_SET=1; shift 2;;
    --name) BRAND_NAME="${2:-}"; shift 2;;
    --url) BRAND_URL="${2:-}"; shift 2;;
    --faq) BRAND_FAQ="${2:-}"; shift 2;;
    --no-start) NO_START=1; shift;;
    --no-reload) NO_RELOAD=1; shift;;
    --force-reinit) FORCE_REINIT=1; shift;;
    --uninstall) UNINSTALL=1; shift;;
    --purge) PURGE=1; shift;;
    -h|--help) usage; exit 0;;
    *) echo "unknown option: $1" >&2; usage; exit 2;;
  esac
done

if [ "$(id -u)" != "0" ]; then
  echo "error: run as root (sudo)" >&2
  exit 1
fi
OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
if [ "$OS" != "linux" ]; then
  echo "error: server installer supports Linux only" >&2
  exit 1
fi

have() { command -v "$1" >/dev/null 2>&1; }
say() { printf '%s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }

# ---------- uninstall ----------
if [ "$UNINSTALL" = "1" ]; then
  if have systemctl; then
    for u in cqlan rawgre; do
      systemctl stop "$u.service" 2>/dev/null || true
      systemctl disable "$u.service" 2>/dev/null || true
      rm -f "/etc/systemd/system/$u.service"
    done
    systemctl daemon-reload || true
  fi
  rm -f "$CQLAN_BIN" "$RAWGRE_BIN" /usr/local/bin/rawgre-up.sh /etc/rawgre-server.conf
  say "removed cqlan / rawgre binaries, systemd units and rawgre runtime config"
  if [ "$PURGE" = "1" ]; then
    rm -rf /etc/cqlan /var/lib/cqlan
    say "purged /etc/cqlan and /var/lib/cqlan (config, keys, state, downloads)"
  else
    say "kept: $CFG, /etc/cqlan, /var/lib/cqlan (re-run with --uninstall --purge to delete)"
  fi
  say "note: sing-box binary/config/unit were NOT removed; remove manually if unused"
  exit 0
fi

if ! have systemctl; then
  cat >&2 <<'EOF'
error: systemd not found.
  - OpenWrt: use packaging/openwrt/install-openwrt.sh
  - Docker : use packaging/docker/
EOF
  exit 1
fi

# ---------- arch ----------
ARCH_RAW="$(uname -m)"
case "$ARCH_RAW" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  armv7l|armv7) ARCH=armv7 ;;
  armv6l|armv6) ARCH=armv6 ;;
  mips64el) ARCH=mips64le ;;
  mips64) ARCH=mips64 ;;
  mipsel) ARCH=mipsle ;;
  mips) ARCH=${CQLAN_ARCH:-mips} ;;
  *) echo "unsupported architecture: $ARCH_RAW (set CQLAN_ARCH=amd64|arm64|armv7|armv6|mips|mipsle)" >&2; exit 1 ;;
esac
if [ -n "${CQLAN_ARCH:-}" ]; then ARCH="$CQLAN_ARCH"; fi
case "$ARCH" in
  amd64|arm64|armv7|armv6|mips|mipsle|mips64|mips64le) ;;
  *) echo "unsupported CQLAN_ARCH: $ARCH" >&2; exit 1 ;;
esac

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

download() { # url out
  if have curl; then
    curl -fsSL --connect-timeout 20 --retry 3 --retry-delay 2 --speed-limit 4096 --speed-time 30 -o "$2" "$1"
  elif have wget; then
    wget -q -T 25 -t 2 -O "$2" "$1"
  else
    echo "error: need curl or wget" >&2; return 1
  fi
}

detect_default_iface() {
  local dev=""
  dev="$(ip -4 route show default 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="dev"){print $(i+1); exit}}' || true)"
  if [ -z "$dev" ]; then
    dev="$(ip -4 route show default 2>/dev/null | awk '{print $NF; exit}' || true)"
  fi
  printf '%s' "${dev:-eth0}"
}

# ---------- system deps ----------
ensure_deps() {
  local need_apt=0 missing=""
  for c in ip tar; do
    if ! have "$c"; then missing="$missing $c"; need_apt=1; fi
  done
  if ! have curl; then missing="$missing curl ca-certificates"; need_apt=1; fi
  if ! have iptables && ! have nft; then missing="$missing iptables"; need_apt=1; fi
  if [ "$need_apt" = "0" ]; then return 0; fi
  if have apt-get && [ -z "$LOCAL_DIR" ]; then
    say "installing missing packages:$missing"
    DEBIAN_FRONTEND=noninteractive apt-get update -qq >/dev/null 2>&1 || true
    DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends \
      iproute2 iptables curl ca-certificates tar $missing >/dev/null 2>&1 || \
      warn "apt-get install failed for:$missing; continuing with what is installed"
  else
    warn "missing tools:$missing (install manually if the next steps fail)"
  fi
}
ensure_deps

# ---------- 1. fetch binaries ----------
resolve_tag() {
  if [ "$VERSION" != "latest" ]; then echo "$VERSION"; return; fi
  local tag=""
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

install_from_dir() {
  local dir="$1" found=0
  for b in cqlan rawgre; do
    if [ -f "$dir/$b" ]; then
      install -m 0755 "$dir/$b" "/usr/local/bin/$b"; say "+ installed /usr/local/bin/$b (from $dir)"; found=1
    elif [ -f "$dir/$b-linux-$ARCH" ]; then
      install -m 0755 "$dir/$b-linux-$ARCH" "/usr/local/bin/$b"; say "+ installed /usr/local/bin/$b"; found=1
    elif [ "$b" = "rawgre" ] && [ -x "$RAWGRE_BIN" ]; then
      say "= keeping existing $RAWGRE_BIN"; found=1
    else
      warn "$b not found in $dir"
    fi
  done
  if [ "$found" = "0" ]; then echo "error: no binaries in $dir" >&2; exit 1; fi
}

if [ -n "$LOCAL_DIR" ]; then
  install_from_dir "$LOCAL_DIR"
else
  TAG="$(resolve_tag)"
  say "downloading cqlan $TAG (linux-$ARCH) from GitHub Releases ..."
  TAR="$TMP/cqlan.tar.gz"
  url="https://github.com/$REPO/releases/download/$TAG/cqlan-$TAG-linux-$ARCH.tar.gz"
  if ! download "$url" "$TAR"; then
    echo "error: failed to download $url" >&2
    echo "hint: build locally (go build ./cmd/cqlan ./cmd/rawgre) and pass --local-dir <dir>" >&2
    exit 1
  fi
  mkdir -p "$TMP/bin"
  tar -xzf "$TAR" -C "$TMP/bin"
  install_from_dir "$TMP/bin"
fi

if [ ! -x "$CQLAN_BIN" ]; then
  echo "error: $CQLAN_BIN missing; aborting" >&2
  exit 1
fi

# ---------- 2. system tools / sing-box ----------
install_singbox() {
  if [ -n "$LOCAL_DIR" ] && [ -x "$LOCAL_DIR/sing-box" ]; then
    install -m 0755 "$LOCAL_DIR/sing-box" "$SINGBOX_BIN"
    say "+ installed $SINGBOX_BIN (from $LOCAL_DIR)"
    return 0
  fi
  if [ -x "$SINGBOX_BIN" ] || [ -x /usr/bin/sing-box ] || have sing-box; then
    if [ ! -x "$SINGBOX_BIN" ]; then
      local p
      p="$(command -v sing-box 2>/dev/null || true)"
      if [ -n "$p" ] && [ "$p" != "$SINGBOX_BIN" ]; then ln -sf "$p" "$SINGBOX_BIN" || true; fi
    fi
    return 0
  fi
  local sbarch="$ARCH"
  case "$sbarch" in
    amd64|arm64|armv7|armv6) ;;
    *) warn "sing-box has no official $ARCH build; skipping download"; return 0 ;;
  esac
  local url="${SINGBOX_URL:-https://github.com/SagerNet/sing-box/releases/download/v${SINGBOX_VERSION}/sing-box-${SINGBOX_VERSION}-linux-${sbarch}.tar.gz}"
  say "downloading sing-box ${SINGBOX_VERSION} (linux-$sbarch) ..."
  if download "$url" "$TMP/sing-box.tar.gz"; then
    mkdir -p "$TMP/sb" && tar -xzf "$TMP/sing-box.tar.gz" -C "$TMP/sb"
    local bin
    bin="$(find "$TMP/sb" -maxdepth 3 -type f -name sing-box | head -n1 || true)"
    if [ -n "$bin" ]; then install -m 0755 "$bin" "$SINGBOX_BIN"; say "+ installed $SINGBOX_BIN"; return 0; fi
  fi
  warn "sing-box download failed; VLESS inbound will need sing-box installed manually"
}

# ---------- 3. config ----------
mkdir -p /etc/cqlan/keys /var/lib/cqlan/downloads /etc/sing-box
chmod 700 /etc/cqlan /etc/cqlan/keys
CFG_EXISTED=0
if [ -f "$CFG" ]; then CFG_EXISTED=1; fi
if [ "$CFG_EXISTED" = "1" ] && [ "$FORCE_REINIT" = "1" ]; then
  cp -a "$CFG" "$CFG.bak-$(date +%Y%m%d-%H%M%S)"
  CFG_EXISTED=0
fi

if [ -z "$SRCIF" ]; then SRCIF="$(detect_default_iface)"; fi

if [ "$CFG_EXISTED" = "0" ]; then
  PORTAL="${PORTAL_URL:-http://${DOMAIN:-127.0.0.1}:8088}"
  if [ -f /etc/rawgre-server.conf ] && [ -f /etc/sing-box/config.json ] && [ "$FORCE_REINIT" = "0" ]; then
    say "legacy rawgre + sing-box configuration detected -> migrating"
    EXTRA=()
    if [ -n "$LOCAL_CIDRS" ]; then EXTRA+=(--local-cidr "$LOCAL_CIDRS"); fi
    if [ -z "$DOMAIN" ]; then DOMAIN="$(hostname -f 2>/dev/null || hostname)"; fi
    "$CQLAN_BIN" migrate-legacy --rawgre /etc/rawgre-server.conf --singbox /etc/sing-box/config.json \
      --config "$CFG" --domain "$DOMAIN" --portal-url "$PORTAL" --admin "$ADMIN_USER" \
      --name "$BRAND_NAME" --url "$BRAND_URL" --faq "$BRAND_FAQ" --force "${EXTRA[@]}"
  else
    if [ -z "$DOMAIN" ]; then echo "error: --domain is required for a fresh install" >&2; exit 1; fi
    if [ "$SKIP_RAWGRE" = "1" ] && [ "$SKIP_VLESS" = "1" ]; then
      echo "error: --skip-rawgre and --skip-vless cannot be used together" >&2; exit 1
    fi
    INIT_EXTRA=(--srcif "$SRCIF")
    if [ "$SKIP_RAWGRE" = "1" ]; then INIT_EXTRA+=(--no-rawgre); fi
    if [ "$SKIP_VLESS" = "1" ]; then INIT_EXTRA+=(--no-vless); fi
    if [ -n "$LOCAL_CIDRS" ]; then INIT_EXTRA+=(--local-cidr "$LOCAL_CIDRS"); fi
    "$CQLAN_BIN" server init --dir /etc/cqlan --domain "$DOMAIN" --portal-url "$PORTAL" \
      --downloads /var/lib/cqlan/downloads --name "$BRAND_NAME" --url "$BRAND_URL" --faq "$BRAND_FAQ" \
      --force "${INIT_EXTRA[@]}"
  fi
else
  say "= keeping existing $CFG (use --force-reinit to regenerate, backs up old file)"
fi

cfg_get() { "$CQLAN_BIN" config get "$1" --config "$CFG"; }

# apply explicit switches to migrated / existing configs
if [ "$CFG_EXISTED" = "1" ] && [ "$SRCIF_SET" = "1" ]; then
  "$CQLAN_BIN" config set rawgre.srcif "$SRCIF" --config "$CFG" >/dev/null
fi
if [ "$SKIP_RAWGRE" = "1" ]; then "$CQLAN_BIN" config set rawgre.enabled false --config "$CFG" >/dev/null; fi
if [ "$SKIP_VLESS" = "1" ]; then "$CQLAN_BIN" config set vless.enabled false --config "$CFG" >/dev/null; fi

RAWGRE_ON=0
VLESS_ON=0
if [ "$(cfg_get rawgre.enabled)" = "true" ]; then RAWGRE_ON=1; fi
if [ "$(cfg_get vless.enabled)" = "true" ]; then VLESS_ON=1; fi
if [ "$RAWGRE_ON" = "0" ] && [ "$VLESS_ON" = "0" ]; then
  echo "error: both rawgre and vless are disabled in $CFG" >&2; exit 1
fi

if [ "$VLESS_ON" = "1" ]; then
  install_singbox
  if [ ! -x "$SINGBOX_BIN" ]; then
    echo "error: sing-box is required for VLESS but was not installed." >&2
    echo "       retry with network/proxy, or pass --local-dir containing sing-box, or use --skip-vless." >&2
    exit 1
  fi
fi

if [ -n "$PORTAL_PASSWORD" ]; then
  "$CQLAN_BIN" portal set-password --user "$PORTAL_USER" --password "$PORTAL_PASSWORD" --config "$CFG" >/dev/null
  say "+ portal/admin password set for user $PORTAL_USER"
fi

# ---------- 4. preflight ----------
IN_LXC=0
if grep -qa 'container=lxc' /proc/1/environ 2>/dev/null; then IN_LXC=1; fi
if [ -f /run/systemd/container ] && [ "$(cat /run/systemd/container 2>/dev/null || true)" = "lxc" ]; then IN_LXC=1; fi

if [ "$RAWGRE_ON" = "1" ]; then
  if [ ! -c /dev/net/tun ]; then
    if have modprobe; then modprobe tun 2>/dev/null || true; fi
    if [ ! -c /dev/net/tun ]; then
      if [ "$IN_LXC" = "1" ]; then
        cat >&2 <<'EOF'
error: /dev/net/tun is missing inside this LXC container.
Add these two lines to the container config on the PVE host, then restart the CT:
  lxc.cgroup2.devices.allow: c 10:200 rwm
  lxc.mount.entry: /dev/net/tun dev/net/tun none bind,optional,create=file
(or re-run this installer with --skip-rawgre for VLESS-only mode)
EOF
      else
        echo "error: /dev/net/tun not found. Load the tun module (modprobe tun) or use --skip-rawgre." >&2
      fi
      exit 1
    fi
  fi
  if ! have iptables && ! have nft; then
    echo "error: neither iptables nor nft found; rawgre needs one for NAT/forwarding (or use --skip-rawgre)" >&2
    exit 1
  fi
fi

if [ "$RAWGRE_ON" = "1" ]; then
  mkdir -p /etc/sysctl.d
  printf 'net.ipv4.ip_forward=1\n' > /etc/sysctl.d/99-cqlan.conf
  sysctl -w net.ipv4.ip_forward=1 >/dev/null 2>&1 || true
fi

# ---------- 5. systemd units ----------
STATE_PATH="$(cfg_get state_path)"
cat > /etc/systemd/system/cqlan.service <<EOF
[Unit]
Description=CQ-LAN subscription portal & management API
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
Environment=CQLAN_STATE=$STATE_PATH
ExecStart=$CQLAN_BIN serve --config $CFG
Restart=always
RestartSec=2
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
EOF
say "+ /etc/systemd/system/cqlan.service (state=$STATE_PATH)"

if [ "$RAWGRE_ON" = "1" ]; then
  IFACE="$(cfg_get rawgre.iface)"
  SRCIF_CFG="$(cfg_get rawgre.srcif)"
  PEERS="$(cfg_get rawgre.peers_conf)"
  UPSH="$(cfg_get rawgre.up_script)"
  cat > /etc/systemd/system/rawgre.service <<EOF
[Unit]
Description=CQ-LAN rawgre multi-peer userspace GRE(proto47) tunnel server
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=$RAWGRE_BIN -mode server -iface $IFACE -srcif $SRCIF_CFG -peers-config $PEERS -keepalive 10s -state $STATE_PATH
ExecStartPost=$UPSH
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
EOF
  say "+ /etc/systemd/system/rawgre.service (iface=$IFACE srcif=$SRCIF_CFG)"
else
  rm -f /etc/systemd/system/rawgre.service
fi

if [ "$VLESS_ON" = "1" ]; then
  SBCFG="$(cfg_get vless.config_path)"
  if [ -x "$SINGBOX_BIN" ]; then
    cat > /etc/systemd/system/sing-box.service <<EOF
[Unit]
Description=sing-box service (CQ-LAN VLESS+REALITY)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=$SINGBOX_BIN run -c $SBCFG
Restart=on-failure
RestartSec=3
LimitNOFILE=1048576

[Install]
WantedBy=multi-user.target
EOF
    say "+ /etc/systemd/system/sing-box.service (config=$SBCFG)"
  else
    warn "$SINGBOX_BIN not installed; sing-box.service not generated"
  fi
fi

# ---------- 6. apply ----------
"$CQLAN_BIN" apply --write --config "$CFG"

# ---------- 7. firewall ----------
PORTAL_PORT="$(cfg_get portal.listen | sed 's/.*://')"
VLESS_PORT="$(cfg_get vless.listen | sed 's/.*://')"
VLESS_PUB="$(cfg_get vless.public_port)"
FW_ALLOWED=""
if have ufw && ufw status 2>/dev/null | grep -q "Status: active"; then
  ufw allow "$PORTAL_PORT/tcp" >/dev/null 2>&1 || true
  FW_ALLOWED="tcp/$PORTAL_PORT"
  if [ "$VLESS_ON" = "1" ]; then
    ufw allow "$VLESS_PORT/tcp" >/dev/null 2>&1 || true
    FW_ALLOWED="$FW_ALLOWED tcp/$VLESS_PORT"
  fi
  if [ "$RAWGRE_ON" = "1" ]; then
    if ufw allow proto gre >/dev/null 2>&1; then
      FW_ALLOWED="$FW_ALLOWED gre"
    else
      warn "ufw could not add GRE: run 'ufw allow proto gre' manually"
    fi
  fi
  say "+ ufw allowed: $FW_ALLOWED"
elif have firewall-cmd && firewall-cmd --state >/dev/null 2>&1; then
  firewall-cmd --permanent --add-port="$PORTAL_PORT/tcp" >/dev/null 2>&1 || true
  FW_ALLOWED="tcp/$PORTAL_PORT"
  if [ "$VLESS_ON" = "1" ]; then
    firewall-cmd --permanent --add-port="$VLESS_PORT/tcp" >/dev/null 2>&1 || true
    FW_ALLOWED="$FW_ALLOWED tcp/$VLESS_PORT"
  fi
  if [ "$RAWGRE_ON" = "1" ]; then
    firewall-cmd --permanent --add-protocol=gre >/dev/null 2>&1 || true
    FW_ALLOWED="$FW_ALLOWED gre"
  fi
  firewall-cmd --reload >/dev/null 2>&1 || true
  say "+ firewalld allowed: $FW_ALLOWED"
else
  say "= no active ufw/firewalld; remember to allow the ports in cloud security groups / other firewalls"
fi

# ---------- 8. start ----------
if [ "$NO_START" = "0" ]; then
  systemctl daemon-reload
  systemctl enable cqlan.service >/dev/null 2>&1 || true
  restart_service() {
    local unit="$1"
    if [ ! -f "/etc/systemd/system/$unit.service" ]; then return 0; fi
    systemctl enable "$unit.service" >/dev/null 2>&1 || true
    if systemctl is-active --quiet "$unit.service" && [ "$NO_RELOAD" = "1" ]; then
      say "= $unit already active (not reloaded)"
    else
      systemctl restart "$unit.service" || systemctl start "$unit.service"
      say "+ $unit restarted"
    fi
  }
  if [ "$RAWGRE_ON" = "1" ]; then restart_service rawgre; fi
  if [ "$VLESS_ON" = "1" ]; then restart_service sing-box; fi
  restart_service cqlan
else
  say "= --no-start: files installed; start later with: systemctl enable --now cqlan rawgre sing-box"
fi

sleep 1
say ""
say "CQ-LAN server installed."
say "  config   : $CFG"
say "  portal   : $(cfg_get portal_url)"
if [ "$RAWGRE_ON" = "1" ]; then
  say "  rawgre   : enabled (iface $(cfg_get rawgre.iface), srcif $(cfg_get rawgre.srcif))"
else
  say "  rawgre   : disabled"
fi
if [ "$VLESS_ON" = "1" ]; then
  say "  vless    : enabled (listen $(cfg_get vless.listen), public port $VLESS_PUB)"
else
  say "  vless    : disabled"
fi
say ""
say "Ports to allow / forward to this server:"
say "  - TCP $PORTAL_PORT            portal / admin web (optional; needed for phone Karing to refresh subscription)"
if [ "$VLESS_ON" = "1" ]; then
  if [ "$VLESS_PUB" != "$VLESS_PORT" ]; then
    say "  - TCP $VLESS_PUB -> $VLESS_PORT      VLESS+REALITY (router / security-group mapping)"
  else
    say "  - TCP $VLESS_PORT            VLESS+REALITY"
  fi
fi
if [ "$RAWGRE_ON" = "1" ]; then
  say "  - IP protocol 47 (GRE)      rawgre gateway clients (router DNAT proto 47 needed when behind NAT)"
fi
say ""
say "Next:"
say "  cqlan doctor                                  # 自检（服务 / 端口 / 隧道 / 配置）"
if [ -z "$PORTAL_PASSWORD" ]; then
  say "  cqlan portal set-password                     # 公网门户 / 后台登录口令"
  say "  systemctl restart cqlan"
fi
say "  cqlan user add zhangsan                       # 添加 Karing 个人客户端"
say "  cqlan site add home --lan-cidr 192.168.1.0/24 --allow-lan   # 添加网关客户端"
