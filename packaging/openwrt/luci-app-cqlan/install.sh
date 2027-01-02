#!/bin/sh
# Install the CQ-LAN LuCI app on OpenWrt (menu: 服务 → CQ-LAN 网关).
#
# Usage (on the router as root):
#   sh install.sh                  # install / update
#   sh install.sh --uninstall      # remove the LuCI page (keeps cqgw/config)
#   sh install.sh --keep-web       # don't move the built-in status page to 127.0.0.1:8099
#
# Files installed:
#   /usr/share/luci/menu.d/luci-app-cqlan.json
#   /usr/share/rpcd/acl.d/luci-app-cqlan.json
#   /www/luci-static/resources/view/cqlan/index.js
set -eu

SRC="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
MENU_DST=/usr/share/luci/menu.d/luci-app-cqlan.json
ACL_DST=/usr/share/rpcd/acl.d/luci-app-cqlan.json
VIEW_DST=/www/luci-static/resources/view/cqlan
CQGW=/usr/bin/cqgw
CFG=/etc/cqlan-gateway/config.json

UNINSTALL=0
KEEP_WEB=0
for a in "$@"; do
  case "$a" in
    --uninstall) UNINSTALL=1 ;;
    --keep-web) KEEP_WEB=1 ;;
    -h|--help) sed -n '2,14p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown option: $a" >&2; exit 2 ;;
  esac
done

[ "$(id -u)" = "0" ] || { echo "error: run as root on OpenWrt" >&2; exit 1; }
[ -d /usr/share/luci/menu.d ] && [ -d /usr/share/rpcd/acl.d ] || {
  echo "error: LuCI (luci-base) not found on this system" >&2
  exit 1
}

refresh_luci() {
  rm -rf /tmp/luci-modulecache /tmp/luci-indexcache* 2>/dev/null || true
  [ -x /etc/init.d/rpcd ] && /etc/init.d/rpcd restart
  if [ -x /etc/init.d/uhttpd ]; then
    /etc/init.d/uhttpd reload 2>/dev/null || /etc/init.d/uhttpd restart 2>/dev/null || true
  fi
}

if [ "$UNINSTALL" = "1" ]; then
  rm -f "$MENU_DST" "$ACL_DST"
  rm -rf "$VIEW_DST"
  refresh_luci
  echo "removed CQ-LAN LuCI app"
  exit 0
fi

[ -f "$SRC/menu.d/luci-app-cqlan.json" ] || { echo "error: missing $SRC/menu.d/luci-app-cqlan.json" >&2; exit 1; }
[ -f "$SRC/acl.d/luci-app-cqlan.json" ] || { echo "error: missing $SRC/acl.d/luci-app-cqlan.json" >&2; exit 1; }
[ -f "$SRC/view/index.js" ] || { echo "error: missing $SRC/view/index.js" >&2; exit 1; }

mkdir -p "$VIEW_DST"
cp -f "$SRC/menu.d/luci-app-cqlan.json" "$MENU_DST"
cp -f "$SRC/acl.d/luci-app-cqlan.json" "$ACL_DST"
cp -f "$SRC/view/index.js" "$VIEW_DST/index.js"
chmod 644 "$MENU_DST" "$ACL_DST" "$VIEW_DST/index.js"

# The built-in status page on :8099 is no longer needed as the main entry:
# keep it loopback-only (diagnostics / legacy tooling) unless --keep-web.
if [ "$KEEP_WEB" = "0" ] && [ -x "$CQGW" ] && [ -f "$CFG" ]; then
  "$CQGW" set --config "$CFG" web_listen=127.0.0.1:8099 >/dev/null 2>&1 || true
  [ -x /etc/init.d/cqgw ] && /etc/init.d/cqgw restart >/dev/null 2>&1 || true
fi

refresh_luci
echo "installed: LuCI → 服务 → CQ-LAN 网关  (http://<router>/cgi-bin/luci/admin/services/cqlan)"
