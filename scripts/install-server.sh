#!/usr/bin/env bash
# CQ-LAN server one-click installer for Debian / Ubuntu (systemd).
#
# Fresh install (downloads binaries from GitHub Releases):
#   curl -fsSL https://raw.githubusercontent.com/78757838/cqlan/main/scripts/install-server.sh | sudo bash -s -- \
#        --domain vpn.example.com --portal-url http://192.168.88.61:8088
#
# Existing CT127-style deployment (rawgre-server.conf + sing-box already present):
#   sudo ./scripts/install-server.sh --local-dir ./dist --domain 198712161.xyz \
#        --portal-url http://192.168.88.61:8088 --local-cidr 192.168.88.0/24
#
# What it does:
#   1. installs /usr/local/bin/cqlan (+ rawgre if missing)
#   2. installs sing-box if missing (only when vless is enabled and no binary exists)
#   3. creates /etc/cqlan/server.yaml via `cqlan migrate-legacy` (if legacy files exist)
#      or `cqlan server init`
#   4. installs systemd units cqlan.service / rawgre.service
#   5. runs `cqlan apply --write` and starts services (unless --no-start)
set -euo pipefail

REPO="78757838/cqlan"
GO_DEFAULT="1.22"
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

usage() {
  sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//'
  cat <<'EOF'
Options:
  --domain HOST        public host/IP clients use (required on first install)
  --portal-url URL     portal base URL (default http://<domain>:8088)
  --local-cidr LIST    comma separated CIDRs directly attached to this server
  --local-dir DIR      use pre-downloaded cqlan/rawgre binaries from DIR instead of GitHub
  --version VER        release tag to download (default: latest)
  --singbox-version V  sing-box version to install when missing (default 1.14.9)
  --admin-user NAME    name of the imported VLESS user when migrating (default admin)
  --name / --url / --faq  branding (default CQ-LAN / https://cqiot.cc)
  --no-start           do not enable/start services
  --no-reload          do not restart running services
  --force-reinit       regenerate /etc/cqlan/server.yaml even if it exists (backs up old file)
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
    --name) BRAND_NAME="${2:-}"; shift 2;;
    --url) BRAND_URL="${2:-}"; shift 2;;
    --faq) BRAND_FAQ="${2:-}"; shift 2;;
    --no-start) NO_START=1; shift;;
    --no-reload) NO_RELOAD=1; shift;;
    --force-reinit) FORCE_REINIT=1; shift;;
    -h|--help) usage; exit 0;;
    *) echo "unknown option: $1" >&2; usage; exit 2;;
  esac
done

if [ "$(id -u)" != "0" ]; then
  echo "error: run as root (sudo)" >&2
  exit 1
fi

ARCH_RAW="$(uname -m)"
case "$ARCH_RAW" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  armv7l|armv6l|arm) ARCH=armv7 ;;
  *) echo "unsupported architecture: $ARCH_RAW" >&2; exit 1 ;;
esac
OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
[ "$OS" = "linux" ] || { echo "error: server installer supports Linux only" >&2; exit 1; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

have() { command -v "$1" >/dev/null 2>&1; }

download() { # url out
  if have curl; then curl -fsSL --connect-timeout 15 -o "$2" "$1";
  elif have wget; then wget -q -O "$2" "$1";
  else echo "error: need curl or wget" >&2; return 1; fi
}

# ---------- 1. fetch binaries ----------
resolve_tag() {
  if [ "$VERSION" != "latest" ]; then echo "$VERSION"; return; fi
  local tag=""
  if have curl; then
    tag="$(curl -fsSL "https://api.github.com/repos/$REPO/releases/latest" 2>/dev/null | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n1 || true)"
  fi
  echo "${tag:-v0.1.0}"
}

install_from_dir() {
  local dir="$1"
  for b in cqlan rawgre; do
    if [ -f "$dir/$b" ]; then install -m 0755 "$dir/$b" "/usr/local/bin/$b"; echo "+ installed /usr/local/bin/$b";
    elif [ -f "$dir/$b-linux-$ARCH" ]; then install -m 0755 "$dir/$b-linux-$ARCH" "/usr/local/bin/$b"; echo "+ installed /usr/local/bin/$b";
    elif [ -f "$dir/$b.exe" ] && [ "$b" = "cqlan" ]; then echo "warning: $b.exe is a Windows binary, skipping" >&2;
    elif [ "$b" = "rawgre" ] && [ -x /usr/local/bin/rawgre ]; then echo "= rawgre already installed";
    else echo "warning: $b not found in $dir" >&2; fi
  done
}

if [ -n "$LOCAL_DIR" ]; then
  install_from_dir "$LOCAL_DIR"
else
  TAG="$(resolve_tag)"
  echo "downloading cqlan $TAG for linux-$ARCH ..."
  TAR="$TMP/cqlan.tar.gz"
  url="https://github.com/$REPO/releases/download/$TAG/cqlan-$TAG-linux-$ARCH.tar.gz"
  if ! download "$url" "$TAR"; then
    echo "error: failed to download $url" >&2
    echo "hint: build locally and pass --local-dir <dir> with cqlan and rawgre binaries" >&2
    exit 1
  fi
  tar -xzf "$TAR" -C "$TMP"
  mkdir -p "$TMP/bin" && find "$TMP" -maxdepth 3 -type f \( -name cqlan -o -name rawgre \) -exec cp {} "$TMP/bin/" \;
  install_from_dir "$TMP/bin"
fi

if [ ! -x /usr/local/bin/cqlan ]; then
  echo "error: /usr/local/bin/cqlan missing; aborting" >&2
  exit 1
fi

# ---------- 2. sing-box (only if VLESS is going to be used and no binary exists) ----------
SINGBOX_OK=0
if [ -x /usr/local/bin/sing-box ] || [ -x /usr/bin/sing-box ] || have sing-box; then
  SINGBOX_OK=1
elif [ -z "$LOCAL_DIR" ] || [ "${INSTALL_SINGBOX:-auto}" = "1" ]; then
  SB_ARCH="$ARCH"; [ "$SB_ARCH" = "armv7" ] && SB_ARCH="armv7"
  SB_URL="https://github.com/SagerNet/sing-box/releases/download/v${SINGBOX_VERSION}/sing-box-${SINGBOX_VERSION}-linux-${SB_ARCH}.tar.gz"
  echo "downloading sing-box ${SINGBOX_VERSION} ..."
  if download "$SB_URL" "$TMP/sing-box.tar.gz"; then
    mkdir -p "$TMP/sb" && tar -xzf "$TMP/sing-box.tar.gz" -C "$TMP/sb"
    SB_BIN="$(find "$TMP/sb" -maxdepth 3 -type f -name sing-box | head -n1 || true)"
    if [ -n "$SB_BIN" ]; then install -m 0755 "$SB_BIN" /usr/local/bin/sing-box; SINGBOX_OK=1; echo "+ installed /usr/local/bin/sing-box"; fi
  else
    echo "warning: sing-box download failed (VLESS subscriptions will need it later)" >&2
  fi
fi

# ---------- 3. config ----------
mkdir -p /etc/cqlan/keys /var/lib/cqlan/downloads
chmod 700 /etc/cqlan
CFG=/etc/cqlan/server.yaml
if [ -f "$CFG" ] && [ "$FORCE_REINIT" = "1" ]; then
  cp -a "$CFG" "$CFG.bak-$(date +%Y%m%d-%H%M%S)"
fi
if [ ! -f "$CFG" ] || [ "$FORCE_REINIT" = "1" ]; then
  PORTAL="${PORTAL_URL:-http://${DOMAIN:-127.0.0.1}:8088}"
  if [ -f /etc/rawgre-server.conf ] && [ -f /etc/sing-box/config.json ]; then
    echo "legacy rawgre + sing-box configuration detected -> migrating"
    EXTRA=()
    [ -n "$LOCAL_CIDRS" ] && EXTRA+=(--local-cidr "$LOCAL_CIDRS")
    /usr/local/bin/cqlan migrate-legacy --rawgre /etc/rawgre-server.conf --singbox /etc/sing-box/config.json \
      --config "$CFG" --domain "$DOMAIN" --portal-url "$PORTAL" --admin "$ADMIN_USER" \
      --name "$BRAND_NAME" --url "$BRAND_URL" --faq "$BRAND_FAQ" --force "${EXTRA[@]}"
  else
    [ -n "$DOMAIN" ] || { echo "error: --domain is required for a fresh install" >&2; exit 1; }
    /usr/local/bin/cqlan server init --dir /etc/cqlan --domain "$DOMAIN" --portal-url "$PORTAL" \
      --name "$BRAND_NAME" --url "$BRAND_URL" --faq "$BRAND_FAQ" --force
  fi
else
  echo "= keeping existing $CFG"
fi

# ---------- 4. systemd units ----------
SELF_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" 2>/dev/null && pwd || true)"
UNIT_SRC=""
for d in "$SELF_DIR/../packaging/systemd" "$SELF_DIR/packaging/systemd"; do
  [ -f "$d/cqlan.service" ] && UNIT_SRC="$d" && break
done
if [ ! -f /etc/systemd/system/cqlan.service ]; then
  if [ -n "$UNIT_SRC" ]; then
    install -m 0644 "$UNIT_SRC/cqlan.service" /etc/systemd/system/cqlan.service
  else
    cat >/etc/systemd/system/cqlan.service <<'EOF'
[Unit]
Description=CQ-LAN subscription portal & management API
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/local/bin/cqlan serve --config /etc/cqlan/server.yaml
Restart=always
RestartSec=2
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
EOF
  fi
  echo "+ /etc/systemd/system/cqlan.service"
fi
if [ ! -f /etc/systemd/system/rawgre.service ] && [ -x /usr/local/bin/rawgre ]; then
  if [ -n "$UNIT_SRC" ] && [ -f "$UNIT_SRC/rawgre.service" ]; then
    install -m 0644 "$UNIT_SRC/rawgre.service" /etc/systemd/system/rawgre.service
  else
    cat >/etc/systemd/system/rawgre.service <<'EOF'
[Unit]
Description=CQ-LAN rawgre multi-peer userspace GRE(proto47) tunnel server
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/local/bin/rawgre -mode server -iface rawgre0 -srcif eth0 -peers-config /etc/rawgre-server.conf -keepalive 10s
ExecStartPost=/usr/local/bin/rawgre-up.sh
Restart=always
RestartSec=2

[Install]
WantedBy=multi-user.target
EOF
  fi
  echo "+ /etc/systemd/system/rawgre.service"
fi

# ---------- 5. apply + start ----------
/usr/local/bin/cqlan apply --write --no-singbox

if have systemctl && [ "$NO_START" = "0" ]; then
  systemctl daemon-reload
  systemctl enable cqlan.service >/dev/null 2>&1 || true
  if [ "$NO_RELOAD" = "0" ]; then
    if [ -x /usr/local/bin/sing-box ] || [ -x /usr/bin/sing-box ]; then
      systemctl is-active --quiet sing-box && systemctl restart sing-box || true
    fi
    systemctl is-active --quiet rawgre && systemctl restart rawgre || true
    systemctl restart cqlan.service || systemctl start cqlan.service
  fi
else
  echo "start manually: cqlan serve &   rawgre -mode server ... "
fi

echo
echo "CQ-LAN server installed."
echo "  config : $CFG"
echo "  portal : $(sed -n 's/^portal_url: *//p' "$CFG" | head -n1)"
echo "  next   : cqlan user add <name>   # 终端订阅"
echo "           cqlan site add <name> --kind windows --lan-cidr 192.168.1.0/24 --allow-lan"
echo "           cqlan status"
echo "  note   : sing-box config is NOT overwritten by the installer; after adding users run:"
echo "           cqlan apply --write --singbox-out /etc/sing-box/config.json && systemctl restart sing-box"
