#!/bin/sh
# Build the CQ-LAN server fnOS app package (fpk) using pack-fpk.py (no fnpack needed).
# Usage:
#   packaging/fnos/build-server-fpk.sh --bin-dir DIR --out FILE.fpk \
#       [--version 0.10.0] [--work DIR]
# Expects DIR to contain cqlan-{amd64,arm64}, rawgre-{amd64,arm64}, sing-box-{amd64,arm64}.
set -e
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../.." && pwd)
VER=0.10.0
BIN_DIR=""
OUT=""
WORK="$ROOT/build/fnos-server"

while [ $# -gt 0 ]; do
    case "$1" in
        --version) VER=$2; shift 2 ;;
        --bin-dir) BIN_DIR=$2; shift 2 ;;
        --out) OUT=$2; shift 2 ;;
        --work) WORK=$2; shift 2 ;;
        -h|--help) sed -n '2,7p' "$0"; exit 0 ;;
        *) echo "unknown argument: $1" >&2; exit 2 ;;
    esac
done
[ -n "$BIN_DIR" ] || { echo "--bin-dir required" >&2; exit 2; }
[ -n "$OUT" ] || { echo "--out required" >&2; exit 2; }
for a in amd64 arm64; do
    for b in cqlan rawgre sing-box; do
        [ -f "$BIN_DIR/$b-$a" ] || { echo "missing $BIN_DIR/$b-$a" >&2; exit 1; }
    done
done

STAGE="$WORK/cqlanserver"
rm -rf "$STAGE" "$WORK"/*.fpk
mkdir -p "$WORK"
cp -R "$HERE/../fnos-server/src" "$STAGE"
mkdir -p "$STAGE/app/bin" "$STAGE/app/server"
sed -i "s/^version=.*/version=$VER/" "$STAGE/manifest"
for a in amd64 arm64; do
    for b in cqlan rawgre sing-box; do
        cp "$BIN_DIR/$b-$a" "$STAGE/app/bin/$b-$a"
    done
done
cp "$HERE/../nas-server/cqlan-server-setup-core.sh" "$STAGE/app/server/"
cp "$HERE/../nas-server/cqlan-server-ctl.tpl.sh" "$STAGE/app/server/"
chmod 755 "$STAGE/cmd/"* "$STAGE/app/bin/"* "$STAGE/app/server/"*.sh
chmod 644 "$STAGE/manifest" "$STAGE/wizard/"* "$STAGE/config/"* "$STAGE/ICON.PNG" "$STAGE/ICON_256.PNG" "$STAGE/app/server/"*.tpl.sh

mkdir -p "$(dirname "$OUT")"
python3 "$HERE/pack-fpk.py" "$STAGE" "$OUT" || python "$HERE/pack-fpk.py" "$STAGE" "$OUT"
