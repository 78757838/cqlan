#!/bin/sh
# Build an unsigned Synology DSM 7 SPK for the CQ-LAN gateway (noarch: bundles amd64 + arm64).
# Run on Linux (e.g. Proxmox host) from the repository root:
#   sh packaging/synology/build-spk.sh --version 0.8.0 \
#       --amd64-dir dist/amd64 --arm64-dir dist/arm64 --out dist/cqlan-gateway-0.8.0.spk
# Each --*-dir must contain cqgw and rawgre built for that architecture.
set -eu
VERSION=""
AMD64_DIR=""
ARM64_DIR=""
OUT="cqlan-gateway.spk"
while [ $# -gt 0 ]; do
  case "$1" in
    --version) VERSION="$2"; shift 2;;
    --amd64-dir) AMD64_DIR="$2"; shift 2;;
    --arm64-dir) ARM64_DIR="$2"; shift 2;;
    --out) OUT="$2"; shift 2;;
    -h|--help) sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'; exit 0;;
    *) echo "unknown option $1" >&2; exit 2;;
  esac
done
if [ -z "$VERSION" ] || [ ! -d "$AMD64_DIR" ]; then
  echo "usage: build-spk.sh --version X --amd64-dir D [--arm64-dir D] --out out.spk" >&2
  exit 2
fi
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
WORK="${SPK_WORK_DIR:-$ROOT/build/spk-work.$$}"
rm -rf "$WORK"
mkdir -p "$WORK"
trap 'rm -rf "$WORK"' EXIT
case "$OUT" in
  /*) ;;
  *) OUT="$(pwd)/$OUT" ;;
esac
PKG="$WORK/pkg"
mkdir -p "$PKG/bin" "$PKG/scripts" "$PKG/conf"

cp "$AMD64_DIR/cqgw" "$PKG/bin/cqgw-amd64"
cp "$AMD64_DIR/rawgre" "$PKG/bin/rawgre-amd64"
if [ -n "$ARM64_DIR" ] && [ -d "$ARM64_DIR" ]; then
  cp "$ARM64_DIR/cqgw" "$PKG/bin/cqgw-arm64"
  cp "$ARM64_DIR/rawgre" "$PKG/bin/rawgre-arm64"
fi
cp "$HERE/cqgw-setup.sh" "$PKG/bin/cqgw-setup.sh"
cp "$HERE/cqgw-setup.sh" "$PKG/bin/setup-privileges.sh"
chmod 755 "$PKG/bin/"*

{
  printf 'package="cqlan-gateway"\n'
  printf 'version="%s"\n' "$VERSION"
  printf 'os_min_ver="7.0-40000"\n'
  printf 'displayname="CQ-LAN 网关"\n'
  printf 'description="把群晖所在局域网共享进 CQ-LAN 虚拟局域网；隧道 GRE/47 + AES-GCM + 设备密钥绑定；支持状态页与手动配置。安装后需 SSH 执行一次 cqgw-setup.sh 完成提权与邀请导入（见 docs/synology.md）。"\n'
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
# Files are unpacked under /var/packages/cqlan-gateway/target. Root actions
# (TUN/routes/iptables, service start) are performed once over SSH by
# cqgw-setup.sh as documented in docs/synology.md.
if [ -n "${SYNOPKG_TEMP_LOGFILE:-}" ]; then
  echo "CQ-LAN 网关套件文件已安装。请通过 SSH 以 root 执行一次 target/bin/cqgw-setup.sh 导入邀请并启动（见 docs/synology.md）。" > "$SYNOPKG_TEMP_LOGFILE" 2>/dev/null || true
fi
exit 0
POSTEOF

for hook in preinst preuninst preupgrade postupgrade postuninst; do
  case "$hook" in
    preinst|postuninst)
      body='exit 0'
      ;;
    preuninst)
      body='if [ -x /usr/local/etc/init.d/S99cqlan-gateway ]; then if [ "$(id -u)" = "0" ]; then /usr/local/etc/init.d/S99cqlan-gateway stop >/dev/null 2>&1 || true; else sudo -n /usr/local/etc/init.d/S99cqlan-gateway stop >/dev/null 2>&1 || true; fi; fi
exit 0'
      ;;
    preupgrade)
      body='if [ -x /usr/local/etc/init.d/S99cqlan-gateway ]; then if [ "$(id -u)" = "0" ]; then /usr/local/etc/init.d/S99cqlan-gateway stop >/dev/null 2>&1 || true; else sudo -n /usr/local/etc/init.d/S99cqlan-gateway stop >/dev/null 2>&1 || true; fi; fi
exit 0'
      ;;
    postupgrade)
      body='if [ -x /usr/local/etc/init.d/S99cqlan-gateway ]; then if [ "$(id -u)" = "0" ]; then /usr/local/etc/init.d/S99cqlan-gateway start >/dev/null 2>&1 || true; else sudo -n /usr/local/etc/init.d/S99cqlan-gateway start >/dev/null 2>&1 || true; fi; fi
exit 0'
      ;;
  esac
  printf '#!/bin/sh\n%s\n' "$body" > "$PKG/scripts/$hook"
done

cat > "$PKG/scripts/start-stop-status" <<'SSEOF'
#!/bin/sh
# Package Center lifecycle hook. Runs as the unprivileged package user; the
# root-owned init script (installed by cqgw-setup.sh) is invoked via the
# single sudoers rule added by cqgw-setup.sh.
INIT=/usr/local/etc/init.d/S99cqlan-gateway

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
# Package Center icons (required by DSM 7: 64x64 and 256x256 PNG)
cp "$HERE/PACKAGE_ICON.PNG" "$WORK/PACKAGE_ICON.PNG"
cp "$HERE/PACKAGE_ICON_256.PNG" "$WORK/PACKAGE_ICON_256.PNG"
# SPK outer archive is an uncompressed tar (INFO first, no ./ prefixes)
( cd "$WORK" && tar --owner=0 --group=0 --format=ustar -cf "$OUT" INFO package.tgz scripts conf PACKAGE_ICON.PNG PACKAGE_ICON_256.PNG )
echo "built $OUT (version $VERSION)"
