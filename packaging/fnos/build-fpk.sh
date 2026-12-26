#!/bin/sh
# Build the CQ-LAN fnOS app package (fpk).
# Usage:
#   packaging/fnos/build-fpk.sh --bin-dir DIR --key-file FILE --out FILE.fpk \
#       [--version 2.0.0] [--fnpack /path/to/fnpack] [--work DIR]
# Expects DIR to contain cqgw-amd64, cqgw-arm64, rawgre-amd64, rawgre-arm64.
set -e
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../.." && pwd)
VER=2.0.0
BIN_DIR=""
KEY_FILE=""
OUT=""
FNPACK=${FNPACK:-fnpack}
WORK="$ROOT/build/fnos"

while [ $# -gt 0 ]; do
    case "$1" in
        --version) VER=$2; shift 2 ;;
        --bin-dir) BIN_DIR=$2; shift 2 ;;
        --key-file) KEY_FILE=$2; shift 2 ;;
        --out) OUT=$2; shift 2 ;;
        --fnpack) FNPACK=$2; shift 2 ;;
        --work) WORK=$2; shift 2 ;;
        -h|--help) sed -n '2,8p' "$0"; exit 0 ;;
        *) echo "unknown argument: $1" >&2; exit 2 ;;
    esac
done
[ -n "$BIN_DIR" ] || { echo "--bin-dir required" >&2; exit 2; }
[ -n "$KEY_FILE" ] || { echo "--key-file required" >&2; exit 2; }
[ -n "$OUT" ] || { echo "--out required" >&2; exit 2; }
for b in cqgw-amd64 cqgw-arm64 rawgre-amd64 rawgre-arm64; do
    [ -f "$BIN_DIR/$b" ] || { echo "missing $BIN_DIR/$b" >&2; exit 1; }
done
KEY=$(head -n 1 "$KEY_FILE" | tr -d '[:space:]')
case "$KEY" in
    *[!0-9a-f]*) echo "invalid key (must be 64 hex)" >&2; exit 1 ;;
esac
[ ${#KEY} -eq 64 ] || { echo "invalid key length" >&2; exit 1; }

STAGE="$WORK/rawgrefnos"
rm -rf "$STAGE" "$WORK"/*.fpk
mkdir -p "$WORK"
cp -R "$HERE/src" "$STAGE"
sed -i "s/^version=.*/version=$VER/" "$STAGE/manifest"
cp "$BIN_DIR/cqgw-amd64" "$STAGE/app/bin/cqgw-amd64"
cp "$BIN_DIR/cqgw-arm64" "$STAGE/app/bin/cqgw-arm64"
cp "$BIN_DIR/rawgre-amd64" "$STAGE/app/bin/rawgre-amd64"
cp "$BIN_DIR/rawgre-arm64" "$STAGE/app/bin/rawgre-arm64"
printf '%s\n' "$KEY" > "$STAGE/app/key/rawgre.key"
chmod 755 "$STAGE/cmd/"* "$STAGE/app/bin/"*
chmod 600 "$STAGE/app/key/rawgre.key"
chmod 644 "$STAGE/manifest" "$STAGE/wizard/"* "$STAGE/config/"* "$STAGE/app/ui/config" "$STAGE/ICON.PNG" "$STAGE/ICON_256.PNG" "$STAGE/app/ui/images/"*

( cd "$WORK" && "$FNPACK" build -d "$STAGE" --nosign )
RAW="$STAGE.fpk"
[ -f "$RAW" ] || RAW=$(ls "$WORK"/*.fpk 2>/dev/null | head -n 1)
[ -f "$RAW" ] || { echo "fnpack did not produce an fpk" >&2; exit 1; }
mkdir -p "$(dirname "$OUT")"
# fix unix permission bits lost when fnpack runs on Windows
python "$HERE/fix_modes.py" "$RAW" "$OUT"
rm -f "$RAW"
echo "built $OUT"
