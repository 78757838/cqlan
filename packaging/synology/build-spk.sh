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
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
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
    "run-as": "root"
  },
  "username": "root",
  "groupname": "root"
}
PRIVEOF

cat > "$PKG/scripts/postinst" <<'POSTEOF'
#!/bin/sh
mkdir -p /usr/local/etc/cqlan-gateway
chmod 700 /usr/local/etc/cqlan-gateway
if [ -n "${SYNOPKG_TEMP_LOGFILE:-}" ]; then
  echo "CQ-LAN 网关套件文件已安装。请通过 SSH 以 root 执行一次 cqgw-setup.sh 导入邀请并启动（见 docs/synology.md）。" > "$SYNOPKG_TEMP_LOGFILE" 2>/dev/null || true
fi
exit 0
POSTEOF

cat > "$PKG/scripts/start-stop-status" <<'SSEOF'
#!/bin/sh
INIT=/usr/local/etc/init.d/S99cqlan-gateway
case "$1" in
  start) [ -x "$INIT" ] && "$INIT" start ; exit 0 ;;
  stop) [ -x "$INIT" ] && "$INIT" stop ; exit 0 ;;
  status)
    [ -f /usr/local/etc/cqlan-gateway/config.json ] || exit 1
    [ -x "$INIT" ] && "$INIT" status >/dev/null 2>&1 && exit 0
    exit 1
    ;;
  *) exit 0 ;;
esac
SSEOF

chmod 755 "$PKG/scripts/"*

# package.tgz contains the target directory layout
tar -czf "$WORK/package.tgz" -C "$PKG" bin
cp "$PKG/INFO" "$WORK/INFO"
mkdir -p "$WORK/scripts" "$WORK/conf"
cp "$PKG/scripts/"* "$WORK/scripts/"
cp "$PKG/conf/"* "$WORK/conf/"
# SPK is a plain tar archive with INFO, package.tgz, scripts/ and conf/
( cd "$WORK" && tar -cf "$OUT" INFO package.tgz scripts conf )
echo "built $OUT (version $VERSION)"
