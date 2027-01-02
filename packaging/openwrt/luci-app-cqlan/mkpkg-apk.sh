#!/bin/sh
# Build a signed OpenWrt .apk (apk-tools 3 / v3 ADB container) for the CQ-LAN LuCI app.
#
# Run this on any Linux host that has `apk mkpkg` (apk-tools >= 3.0), e.g. an
# OpenWrt 24.10+/25.12 router with the full apk binary or an Alpine Linux box.
# The stock /usr/bin/apk on some routers is built without the mkpkg applet;
# apk-tools-static (Alpine) or the OpenWrt SDK apk binary both work.
#
# Usage:
#   sh mkpkg-apk.sh [--apk-bin /path/to/apk] --key /path/to/private.key \
#                   [--version 0.10.0-r1] [--output FILE]
#
# The matching public key must be trusted by the target router
# (/etc/apk/keys/cqlan.rsa.pub) or `apk add` rejects the package as UNTRUSTED.
set -eu

SRC="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
APK_BIN="${APK_BIN:-apk}"
KEY=""
OUT=""
VER="0.10.0-r1"
ARCH="noarch"
PKG="luci-app-cqlan"
DESC="CQ-LAN gateway LuCI status and configuration page (Services > CQ-LAN)"

while [ $# -gt 0 ]; do
	case "$1" in
		--apk-bin) APK_BIN="$2"; shift 2 ;;
		--key) KEY="$2"; shift 2 ;;
		--output) OUT="$2"; shift 2 ;;
		--version) VER="$2"; shift 2 ;;
		-h|--help) sed -n '2,16p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
		*) echo "unknown option: $1" >&2; exit 2 ;;
	esac
done

[ -n "$KEY" ] || { echo "error: --key <private signing key> is required" >&2; exit 1; }
[ -f "$KEY" ] || { echo "error: key not found: $KEY" >&2; exit 1; }
[ -n "$OUT" ] || OUT="luci-app-cqlan-${VER}.apk"
for f in menu.d/luci-app-cqlan.json acl.d/luci-app-cqlan.json view/index.js apk-post-install.sh apk-pre-deinstall.sh; do
	[ -f "$SRC/$f" ] || { echo "error: missing $SRC/$f" >&2; exit 1; }
done

work="$(mktemp -d)" || exit 1
trap 'rm -rf "$work"' EXIT HUP INT TERM
mkdir -p "$work/usr/share/luci/menu.d" "$work/usr/share/rpcd/acl.d" "$work/www/luci-static/resources/view/cqlan"
cp "$SRC/menu.d/luci-app-cqlan.json"       "$work/usr/share/luci/menu.d/"
cp "$SRC/acl.d/luci-app-cqlan.json"        "$work/usr/share/rpcd/acl.d/"
cp "$SRC/view/index.js"                     "$work/www/luci-static/resources/view/cqlan/"
chmod 644 "$work/usr/share/luci/menu.d/luci-app-cqlan.json" \
          "$work/usr/share/rpcd/acl.d/luci-app-cqlan.json" \
          "$work/www/luci-static/resources/view/cqlan/index.js"

"$APK_BIN" mkpkg \
	--info "name:$PKG" --info "version:$VER" --info "arch:$ARCH" \
	--info "description:$DESC" \
	--info 'url:https://github.com/78757838/cqlan' --info 'license:MIT' \
	--info "origin:$PKG" --info 'maintainer:CQ-LAN' \
	--info 'depends:luci-base' \
	--script "post-install:$SRC/apk-post-install.sh" \
	--script "pre-deinstall:$SRC/apk-pre-deinstall.sh" \
	--sign-key "$KEY" \
	--files "$work" --output "$OUT"

echo "built: $OUT"
