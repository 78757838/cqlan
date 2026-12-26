#!/bin/sh
# CQ-LAN server setup for Synology DSM (run as root over SSH).
#
# First install:
#   sudo sh /var/packages/cqlan-server/target/bin/cqlan-server-setup.sh \
#        --domain vpn.example.com --portal-password '强口令' \
#        [--portal-url http://vpn.example.com:8088] [--vless-port auto|443|18443] \
#        [--portal-port 8088] [--local-cidr 192.168.1.0/24] [--skip-vless|--skip-rawgre]
#
# Upgrade (after installing a newer SPK): re-run with no config flags (keeps server.yaml):
#   sudo sh /var/packages/cqlan-server/target/bin/cqlan-server-setup.sh
#
# Change settings:
#   sudo sh .../cqlan-server-setup.sh --update --domain ... --portal-password ... ...
#
# Remove binaries/rules/init script (before uninstalling the package):
#   sudo sh .../cqlan-server-setup.sh --uninstall [--purge]
set -u

PKG_DIR="$(cd "$(dirname "$0")/.." && pwd)"
ETC=/usr/local/etc/cqlan-server
BIN_DIR=/usr/local/bin
INIT=/usr/local/etc/init.d/S99cqlan-server
SUDO_LINE='cqlan-server ALL=(root) NOPASSWD: /usr/local/etc/init.d/S99cqlan-server'
PKG_USER=cqlan-server
ARCH=""
UNINSTALL=0
PURGE=0
NO_START=0
CORE_ARGS=""
UPDATE_ONLY=0
REINIT=0

say() { printf '%s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

while [ $# -gt 0 ]; do
  case "$1" in
    --domain|--portal-url|--portal-password|--portal-port|--vless-port|--local-cidr|--name)
      [ $# -ge 2 ] || die "missing value for $1"
      CORE_ARGS="$CORE_ARGS $1 $(printf '%s' "$2" | sed "s/'/'\\\\''/g; s/^/'/; s/\$/'/")"
      shift 2;;
    --skip-vless|--skip-rawgre)
      CORE_ARGS="$CORE_ARGS $1"; shift;;
    --uninstall) UNINSTALL=1; shift;;
    --purge) PURGE=1; shift;;
    --no-start) NO_START=1; shift;;
    --update) UPDATE_ONLY=1; shift;;
    --reinit) REINIT=1; shift;;
    -h|--help) sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//'; exit 0;;
    *) die "unknown option: $1";;
  esac
done

[ "$(id -u)" = "0" ] || die "run as root (sudo sh $0 ...)"

if [ "$UNINSTALL" = "1" ]; then
  if [ -x "$ETC/control" ]; then
    "$ETC/control" stop >/dev/null 2>&1 || true
    "$ETC/control" cleanup-firewall >/dev/null 2>&1 || true
  fi
  if [ -x "$INIT" ]; then "$INIT" stop >/dev/null 2>&1 || true; fi
  [ -f "$ETC/rawgre-down.sh" ] && sh "$ETC/rawgre-down.sh" >/dev/null 2>&1 || true
  rm -f "$INIT" "$BIN_DIR/cqlan-server-ctl"
  rm -f "$BIN_DIR/cqlan" "$BIN_DIR/rawgre" "$BIN_DIR/sing-box"
  if grep -qF "$SUDO_LINE" /etc/sudoers 2>/dev/null; then
    grep -vF -e "$SUDO_LINE" -e "# CQ-LAN server package control" /etc/sudoers > /etc/sudoers.cqlan-tmp && cat /etc/sudoers.cqlan-tmp > /etc/sudoers && rm -f /etc/sudoers.cqlan-tmp
  fi
  if [ "$PURGE" = "1" ]; then
    rm -rf "$ETC"
    say "purged $ETC (config, keys, state)"
  else
    say "kept $ETC (config, keys, state; remove manually or re-run with --purge)"
  fi
  say "removed CQ-LAN server binaries, init script and sudoers rule"
  exit 0
fi

case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) die "unsupported Synology CPU arch $(uname -m)" ;;
esac

SRC_CQLAN="$PKG_DIR/bin/cqlan-$ARCH"
SRC_RAWGRE="$PKG_DIR/bin/rawgre-$ARCH"
SRC_SINGBOX="$PKG_DIR/bin/sing-box-$ARCH"
[ -f "$SRC_CQLAN" ] || die "cqlan binary missing: $SRC_CQLAN"
[ -f "$SRC_RAWGRE" ] || die "rawgre binary missing: $SRC_RAWGRE"
[ -f "$SRC_SINGBOX" ] || die "sing-box binary missing: $SRC_SINGBOX"

mkdir -p "$ETC" /usr/local/etc/init.d "$BIN_DIR" || die "mkdir failed"
chmod 700 "$ETC" 2>/dev/null || true

# install/refresh binaries and scripts
cp -f "$SRC_CQLAN" "$BIN_DIR/cqlan" && chmod 755 "$BIN_DIR/cqlan" || die "install cqlan failed"
cp -f "$SRC_RAWGRE" "$BIN_DIR/rawgre" && chmod 755 "$BIN_DIR/rawgre" || die "install rawgre failed"
cp -f "$SRC_SINGBOX" "$BIN_DIR/sing-box" && chmod 755 "$BIN_DIR/sing-box" || die "install sing-box failed"
cp -f "$PKG_DIR/bin/cqlan-server-setup-core.sh" "$ETC/cqlan-server-setup-core.sh" || die "install setup core failed"
cp -f "$PKG_DIR/bin/cqlan-server-ctl.tpl.sh" "$ETC/cqlan-server-ctl.tpl.sh" || die "install control template failed"
chmod 600 "$ETC/cqlan-server-setup-core.sh" "$ETC/cqlan-server-ctl.tpl.sh" 2>/dev/null || true

CORE="$ETC/cqlan-server-setup-core.sh"
case "$UPDATE_ONLY" in
  1) CORE_ARGS="$CORE_ARGS --update";;
  0) if [ -f "$ETC/server.yaml" ]; then :; fi;;
esac
if [ "$REINIT" = "1" ]; then CORE_ARGS="$CORE_ARGS --reinit"; fi
if [ "$NO_START" = "1" ]; then :; fi

say "+ installed cqlan/rawgre/sing-box ($ARCH) into $BIN_DIR"
# shellcheck disable=SC2086
eval "set -- --etcdir \"$ETC\" --vardir \"$ETC\" --bindir \"$BIN_DIR\" --ctl-tpl \"$ETC/cqlan-server-ctl.tpl.sh\" --ctl-out \"$ETC/control\" $CORE_ARGS"
sh "$CORE" "$@" || die "server setup core failed"

# root init script + limited sudoers rule so Package Center can control the service
cat > "$INIT" <<EOS
#!/bin/sh
# CQ-LAN server control wrapper (managed by cqlan-server-setup.sh)
exec /usr/local/etc/cqlan-server/control "\$@"
EOS
chmod 755 "$INIT" || die "install init script failed"

if [ "$(id -u "$PKG_USER" 2>/dev/null || echo 0)" != "0" ]; then
  if ! grep -qF "$SUDO_LINE" /etc/sudoers 2>/dev/null; then
    [ -f /etc/sudoers.cqlan-server-bak ] || cp -a /etc/sudoers /etc/sudoers.cqlan-server-bak 2>/dev/null || true
    [ -n "$(tail -c 1 /etc/sudoers 2>/dev/null)" ] && printf '\n' >> /etc/sudoers
    printf '# CQ-LAN server package control\n%s\n' "$SUDO_LINE" >> /etc/sudoers
    chmod 440 /etc/sudoers
    say "+ added sudoers rule for $PKG_USER (backup: /etc/sudoers.cqlan-server-bak)"
  fi
else
  say "= package user $PKG_USER not found yet; run this setup again after the package is installed"
fi

if [ "$NO_START" = "0" ]; then
  "$ETC/control" stop >/dev/null 2>&1 || true
  "$ETC/control" start || die "failed to start services (see $ETC/logs)"
  sleep 2
fi

say ""
say "CQ-LAN server setup finished."
say "  config : $ETC/server.yaml"
say "  portal : $(sed -n 's/^portal_url: *//p' "$ETC/server.yaml" 2>/dev/null | head -n 1)"
say "  admin  : <portal>/admin"
say "  status : $BIN_DIR/cqlan doctor --config $ETC/server.yaml"
say "  ctl    : $ETC/control {start|stop|restart|status} [all|cqlan|rawgre|sing-box]"
say "  boot   : if services do not start after reboot, add a DSM Task Scheduler boot task:"
say "           /usr/local/etc/init.d/S99cqlan-server start"
say "  upgrade: after installing a newer SPK, re-run this setup script (keeps server.yaml)"
exit 0
