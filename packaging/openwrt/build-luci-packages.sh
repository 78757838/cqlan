#!/bin/sh
# Build both installable LuCI app packages for the CQ-LAN gateway client:
#
#   luci-app-cqlan_<VER>_all.ipk   opkg (older OpenWrt)
#   luci-app-cqlan-<VER>.apk       apk-tools 3, RSA-SHA256 signed (OpenWrt 24.10+/25.12)
#   cqlan.rsa.pub                  matching public key, copied next to the packages
#
# The .apk must be signed with the private key that matches
# packaging/openwrt/dist/cqlan.rsa.pub, otherwise routers reject it as UNTRUSTED.
# The private key is NEVER stored in the repository: CI reads it from the
# CQLAN_APK_SIGN_KEY repository secret and writes it to $RUNNER_TEMP.
#
# apk-tools 3 only reads the v3 ADB container, so the .apk is produced by the
# official `apk mkpkg` applet. This script finds one of, in order:
#   1. --apk-bin PATH                 explicit apk binary with the mkpkg applet
#   2. local `apk mkpkg`              e.g. Alpine edge / OpenWrt SDK host
#   3. docker                        `alpine:edge` container with apk-tools-static
#
# Usage:
#   sh packaging/openwrt/build-luci-packages.sh \
#       --version 0.10.0-r1 --key /path/to/cqlan-apk-sign.key --out-dir dist
#
# Options:
#   --version VER      package version-revision (default 0.10.0-r1)
#   --key FILE         RSA private key in PEM (or env CQLAN_APK_SIGN_KEY_FILE)
#   --out-dir DIR      output directory (default packaging/openwrt/dist)
#   --apk-bin PATH     apk binary with mkpkg applet
#   --docker-image IMG container image used as fallback (default alpine:edge)
#   --skip-ipk         only build the .apk
#   --skip-apk         only build the .ipk (no key required)
#   -h|--help          show this help
set -eu

SRC="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
# Windows (Git Bash / MSYS): Windows-native python, openssl and docker need
# drive-letter paths, while sh builtins use POSIX paths. On Linux this is a no-op.
native() {
	if command -v cygpath >/dev/null 2>&1; then cygpath -m "$1"; else printf '%s\n' "$1"; fi
}
APP="$SRC/luci-app-cqlan"
PUBKEY="$SRC/dist/cqlan.rsa.pub"
VER="0.10.0-r1"
OUT="$SRC/dist"
KEY="${CQLAN_APK_SIGN_KEY_FILE:-}"
APK_BIN=""
DOCKER_IMAGE="alpine:edge"
SKIP_IPK=0
SKIP_APK=0

while [ $# -gt 0 ]; do
	case "$1" in
		--version) VER="$2"; shift 2 ;;
		--key) KEY="$2"; shift 2 ;;
		--out-dir) OUT="$2"; shift 2 ;;
		--apk-bin) APK_BIN="$2"; shift 2 ;;
		--docker-image) DOCKER_IMAGE="$2"; shift 2 ;;
		--skip-ipk) SKIP_IPK=1; shift ;;
		--skip-apk) SKIP_APK=1; shift ;;
		-h|--help) sed -n '2,31p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
		*) echo "unknown option: $1" >&2; exit 2 ;;
	esac
done

mkdir -p "$OUT"
OUT="$(CDPATH= cd -- "$OUT" && pwd)"
APK_OUT="$OUT/luci-app-cqlan-${VER}.apk"
IPK_OUT="$OUT/luci-app-cqlan_${VER}_all.ipk"

if [ "$SKIP_IPK" -eq 0 ]; then
	python3 "$(native "$SRC/build_packages.py")" --version "$VER" --output "$(native "$IPK_OUT")"
fi

if [ "$SKIP_APK" -eq 0 ]; then
	[ -n "$KEY" ] || { echo "error: --key <private signing key> is required to build the .apk" >&2; exit 1; }
	[ -f "$KEY" ] || { echo "error: key not found: $KEY" >&2; exit 1; }
	[ -f "$PUBKEY" ] || { echo "error: public key not found: $PUBKEY" >&2; exit 1; }
	KEY="$(CDPATH= cd -- "$(dirname -- "$KEY")" && pwd)/$(basename -- "$KEY")"

	# Refuse to publish a package signed by a key the routers do not trust.
	tmp="$(mktemp -d)" || exit 1
	trap 'rm -rf "$tmp"' EXIT HUP INT TERM
	openssl pkey -in "$(native "$KEY")" -pubout -out "$(native "$tmp/pub.pem")"
	if ! cmp -s "$tmp/pub.pem" "$PUBKEY"; then
		echo "error: signing key does not match $PUBKEY" >&2
		echo "       routers have the old public key in /etc/apk/keys/cqlan.rsa.pub" >&2
		exit 1
	fi

	if [ -n "$APK_BIN" ]; then
		echo "== apk mkpkg via $APK_BIN"
		sh "$APP/mkpkg-apk.sh" --apk-bin "$APK_BIN" --key "$KEY" \
			--version "$VER" --output "$APK_OUT"
	elif command -v apk >/dev/null 2>&1 && apk mkpkg --help >/dev/null 2>&1; then
		echo "== apk mkpkg via local apk"
		sh "$APP/mkpkg-apk.sh" --apk-bin apk --key "$KEY" \
			--version "$VER" --output "$APK_OUT"
	elif command -v docker >/dev/null 2>&1; then
		echo "== apk mkpkg via docker $DOCKER_IMAGE"
		docker run --rm \
			-v "$(native "$SRC/../..")":/work:ro \
			-v "$(native "$OUT")":/out \
			-v "$(native "$(dirname -- "$KEY")")":/keys:ro \
			-v "$(native "$PUBKEY")":/etc/apk/keys/cqlan.rsa.pub:ro \
			-w /work "$DOCKER_IMAGE" sh -c '
				set -eu
				apk add --no-cache apk-tools-static >/dev/null
				sh /work/packaging/openwrt/luci-app-cqlan/mkpkg-apk.sh \
					--apk-bin /sbin/apk.static \
					--key "/keys/'"$(basename -- "$KEY")"'" \
					--version "'"$VER"'" \
					--output "/out/luci-app-cqlan-'"$VER"'.apk"
				/sbin/apk.static verify "/out/luci-app-cqlan-'"$VER"'.apk"
				/sbin/apk.static adbdump "/out/luci-app-cqlan-'"$VER"'.apk" | head -14
			'
	else
		echo "error: no apk mkpkg available; use --apk-bin PATH or install docker" >&2
		exit 1
	fi
fi

cp "$PUBKEY" "$OUT/cqlan.rsa.pub"
echo "== built in $OUT"
ls -la "$OUT"/luci-app-cqlan-* "$OUT/cqlan.rsa.pub" 2>/dev/null || true
