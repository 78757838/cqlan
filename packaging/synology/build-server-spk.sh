#!/bin/sh
# Build an unsigned Synology DSM 7 SPK for the CQ-LAN server (noarch: bundles amd64 + arm64).
# Run from the repository root:
#   sh packaging/synology/build-server-spk.sh --version 0.10.0 \
#       --amd64-dir dist/amd64 --arm64-dir dist/arm64 --out dist/cqlan-server-0.10.0.spk
# Each --*-dir must contain cqlan, rawgre and sing-box built/downloaded for that architecture.
set -eu
VERSION=""
AMD64_DIR=""
ARM64_DIR=""
OUT="cqlan-server.spk"
while [ $# -gt 0 ]; do
  case "$1" in
    --version) VERSION="$2"; shift 2;;
    --amd64-dir) AMD64_DIR="$2"; shift 2;;
    --arm64-dir) ARM64_DIR="$2"; shift 2;;
    --out) OUT="$2"; shift 2;;
    -h|--help) sed -n '2,9p' "$0" | sed 's/^# \{0,1\}//'; exit 0;;
    *) echo "unknown option $1" >&2; exit 2;;
  esac
done
if [ -z "$VERSION" ] || [ ! -d "$AMD64_DIR" ] || [ -z "$ARM64_DIR" ] || [ ! -d "$ARM64_DIR" ]; then
  echo "usage: build-server-spk.sh --version X --amd64-dir D --arm64-dir D --out out.spk" >&2
  exit 2
fi
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
NAS="$ROOT/packaging/nas-server"
WORK="${SPK_WORK_DIR:-$ROOT/build/spk-server-work.$$}"
rm -rf "$WORK"
mkdir -p "$WORK"
trap 'rm -rf "$WORK"' EXIT
case "$OUT" in
  /*) ;;
  *) OUT="$(pwd)/$OUT" ;;
esac
PKG="$WORK/pkg"
mkdir -p "$PKG/bin" "$PKG/scripts" "$PKG/conf"

for a in amd64 arm64; do
  if [ "$a" = "amd64" ]; then D="$AMD64_DIR"; else D="$ARM64_DIR"; fi
  for b in cqlan rawgre sing-box; do
    [ -f "$D/$b" ] || { echo "error: $D/$b missing" >&2; exit 1; }
    cp "$D/$b" "$PKG/bin/$b-$a"
  done
done
cp "$HERE/cqlan-server-setup.sh" "$PKG/bin/cqlan-server-setup.sh"
cp "$HERE/cqlan-server-setup.sh" "$PKG/bin/setup-privileges.sh"
cp "$NAS/cqlan-server-setup-core.sh" "$PKG/bin/cqlan-server-setup-core.sh"
cp "$NAS/cqlan-server-ctl.tpl.sh" "$PKG/bin/cqlan-server-ctl.tpl.sh"
chmod 755 "$PKG/bin/cqlan-server-setup.sh" "$PKG/bin/setup-privileges.sh" "$PKG/bin/cqlan-server-setup-core.sh"
chmod 644 "$PKG/bin/cqlan-server-ctl.tpl.sh"
chmod 755 "$PKG/bin/"*-amd64 "$PKG/bin/"*-arm64

{
  printf 'package="cqlan-server"\n'
  printf 'version="%s"\n' "$VERSION"
  printf 'os_min_ver="7.0-40000"\n'
  printf 'displayname="CQ-LAN 服务端"\n'
  printf 'description="在群晖 NAS 上部署 CQ-LAN 服务端（门户/管理后台/Karing 订阅/VLESS+REALITY 入口/网关隧道）。安装后需 SSH 以 root 执行一次 cqlan-server-setup.sh 完成初始化并启动（见 docs/synology-server.md）。"\n'
  printf 'maintainer="周修雲"\n'
  printf 'maintainer_url="https://cqiot.cc"\n'
  printf 'distributor="重庆景辰锐联信息技术服务有限公司"\n'
  printf 'distributor_url="https://cqiot.cc"\n'
  printf 'arch="noarch"\n'
  printf 'thirdparty="yes"\n'
  printf 'dsmappname=""\n'
  printf 'reloadui="no"\n'
} > "$PKG/INFO"

cat > "$PKG/conf/privilege" <<'PRIVEOF'
{
  "defaults": {
    "run-as": "package"
  }
}
PRIVEOF

cat > "$PKG/scripts/postinst" <<'POSTEOF'
#!/bin/sh
# Files are unpacked under /var/packages/cqlan-server/target. Root actions
# (TUN/routes/iptables, listening services) are performed once over SSH by
# cqlan-server-setup.sh as documented in docs/synology-server.md.
if [ -n "${SYNOPKG_TEMP_LOGFILE:-}" ]; then
  echo "CQ-LAN 服务端文件已安装。请通过 SSH 以 root 执行一次：sudo sh /var/packages/cqlan-server/target/bin/cqlan-server-setup.sh --domain <域名或公网IP> --portal-password '<强口令>' （见 docs/synology-server.md）。" > "$SYNOPKG_TEMP_LOGFILE" 2>/dev/null || true
fi
exit 0
POSTEOF

for hook in preinst preuninst preupgrade postupgrade postuninst; do
  case "$hook" in
    preinst|postuninst)
      body='exit 0'
      ;;
    preuninst)
      body='if [ -x /usr/local/etc/init.d/S99cqlan-server ]; then if [ "$(id -u)" = "0" ]; then /usr/local/etc/init.d/S99cqlan-server stop >/dev/null 2>&1 || true; else sudo -n /usr/local/etc/init.d/S99cqlan-server stop >/dev/null 2>&1 || true; fi; fi
exit 0'
      ;;
    preupgrade)
      body='if [ -x /usr/local/etc/init.d/S99cqlan-server ]; then if [ "$(id -u)" = "0" ]; then /usr/local/etc/init.d/S99cqlan-server stop >/dev/null 2>&1 || true; else sudo -n /usr/local/etc/init.d/S99cqlan-server stop >/dev/null 2>&1 || true; fi; fi
exit 0'
      ;;
    postupgrade)
      body='if [ -x /usr/local/etc/init.d/S99cqlan-server ]; then if [ "$(id -u)" = "0" ]; then /usr/local/etc/init.d/S99cqlan-server start >/dev/null 2>&1 || true; else sudo -n /usr/local/etc/init.d/S99cqlan-server start >/dev/null 2>&1 || true; fi; fi
exit 0'
      ;;
  esac
  printf '#!/bin/sh\n%s\n' "$body" > "$PKG/scripts/$hook"
done

cat > "$PKG/scripts/start-stop-status" <<'SSEOF'
#!/bin/sh
# Package Center lifecycle hook. Runs as the unprivileged package user; the
# root-owned init script (installed by cqlan-server-setup.sh) is invoked via
# the single sudoers rule added by cqlan-server-setup.sh.
INIT=/usr/local/etc/init.d/S99cqlan-server

ctl() {
  [ -x "$INIT" ] || return 1
  if [ "$(id -u)" = "0" ]; then "$INIT" "$1"; return $?; fi
  if command -v sudo >/dev/null 2>&1; then sudo -n "$INIT" "$1"; return $?; fi
  return 1
}

case "$1" in
  start) ctl start >/dev/null 2>&1 || true; exit 0 ;;
  stop) ctl stop >/dev/null 2>&1 || true; exit 0 ;;
  status)
    ctl status >/dev/null 2>&1 && exit 0
    exit 1
    ;;
  *) exit 0 ;;
esac
SSEOF

chmod 755 "$PKG/scripts/"*

# package.tgz contains the target directory layout
tar --owner=0 --group=0 -czf "$WORK/package.tgz" -C "$PKG" bin
cp "$PKG/INFO" "$WORK/INFO"
mkdir -p "$WORK/scripts" "$WORK/conf"
cp "$PKG/scripts/"* "$WORK/scripts/"
cp "$PKG/conf/"* "$WORK/conf/"
cp "$HERE/PACKAGE_ICON.PNG" "$WORK/PACKAGE_ICON.PNG"
cp "$HERE/PACKAGE_ICON_256.PNG" "$WORK/PACKAGE_ICON_256.PNG"
# SPK outer archive is an uncompressed ustar (INFO first, no ./ prefixes)
( cd "$WORK" && tar --owner=0 --group=0 --format=ustar -cf "$OUT" INFO package.tgz scripts conf PACKAGE_ICON.PNG PACKAGE_ICON_256.PNG )
echo "built $OUT (version $VERSION)"
