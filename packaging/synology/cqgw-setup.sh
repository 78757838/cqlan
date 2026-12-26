#!/bin/sh
# CQ-LAN gateway setup helper for Synology DSM (run as root over SSH).
#
# Usage:
#   sudo sh /var/packages/cqlan-gateway/target/bin/cqgw-setup.sh \
#        --invite /volume1/downloads/home.cqlan [--allow-lan] [--web-listen 0.0.0.0:8099] [--web-password PW]
#   sudo sh .../cqgw-setup.sh --link 'cqlan://v1/...'
#   sudo sh .../cqgw-setup.sh --uninstall [--purge]
#
# It copies the bundled cqgw/rawgre into /usr/local/bin, imports the invite into
# /usr/local/etc/cqlan-gateway/config.json, installs an init script and starts
# the gateway. Re-run after package upgrades (or pass --keep-config).
set -eu

PKG_DIR="$(cd "$(dirname "$0")/.." && pwd)"
ETC=/usr/local/etc/cqlan-gateway
CFG="$ETC/config.json"
BIN_DIR=/usr/local/bin
INIT=/usr/local/etc/init.d/S99cqlan-gateway
INVITE=""
LINK=""
ALLOW_LAN=""
WEB_LISTEN="0.0.0.0:8099"
WEB_PASSWORD=""
UNINSTALL=0
PURGE=0
SUDO_LINE='cqlan-gateway ALL=(root) NOPASSWD: /usr/local/etc/init.d/S99cqlan-gateway'
PKG_USER=cqlan-gateway

say() { printf '%s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
put_bin() { mkdir -p "$(dirname "$2")"; cp -f "$1" "$2"; chmod 755 "$2"; }

while [ $# -gt 0 ]; do
  case "$1" in
    --invite) INVITE="${2:-}"; shift 2;;
    --link) LINK="${2:-}"; shift 2;;
    --allow-lan) ALLOW_LAN=true; shift;;
    --no-allow-lan) ALLOW_LAN=false; shift;;
    --web-listen) WEB_LISTEN="${2:-}"; shift 2;;
    --web-password) WEB_PASSWORD="${2:-}"; shift 2;;
    --uninstall) UNINSTALL=1; shift;;
    --purge) PURGE=1; shift;;
    -h|--help) sed -n '2,18p' "$0" | sed 's/^# \{0,1\}//'; exit 0;;
    *) echo "unknown option: $1" >&2; exit 2;;
  esac
done

[ "$(id -u)" = "0" ] || { echo "error: run as root (sudo sh $0 ...)" >&2; exit 1; }
case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) echo "error: unsupported Synology CPU arch $(uname -m)" >&2; exit 1 ;;
esac

if [ "$UNINSTALL" = "1" ]; then
  if [ -x "$INIT" ]; then "$INIT" stop 2>/dev/null || true; fi
  [ -x "$BIN_DIR/cqgw" ] && [ -f "$CFG" ] && "$BIN_DIR/cqgw" cleanup --config "$CFG" >/dev/null 2>&1 || true
  rm -f "$INIT" "$BIN_DIR/cqgw" "$BIN_DIR/rawgre"
  if grep -qF "$SUDO_LINE" /etc/sudoers 2>/dev/null; then
    grep -vF -e "$SUDO_LINE" -e "# CQ-LAN gateway package control" /etc/sudoers > /etc/sudoers.cqlan-tmp && cat /etc/sudoers.cqlan-tmp > /etc/sudoers && rm -f /etc/sudoers.cqlan-tmp
  fi
  if [ "$PURGE" = "1" ]; then rm -rf "$ETC"; say "purged $ETC"; else say "kept $ETC"; fi
  say "removed CQ-LAN gateway binaries, rules and init script"
  exit 0
fi

CQGW_SRC="$PKG_DIR/bin/cqgw-$ARCH"
RAWGRE_SRC="$PKG_DIR/bin/rawgre-$ARCH"
if [ ! -f "$CQGW_SRC" ]; then
  # flat layout fallback (bin/cqgw + bin/rawgre)
  CQGW_SRC="$PKG_DIR/bin/cqgw"
  RAWGRE_SRC="$PKG_DIR/bin/rawgre"
fi
[ -f "$CQGW_SRC" ] || { echo "error: cqgw binary not found in $PKG_DIR/bin" >&2; exit 1; }
[ -f "$RAWGRE_SRC" ] || { echo "error: rawgre binary not found in $PKG_DIR/bin" >&2; exit 1; }

put_bin "$CQGW_SRC" "$BIN_DIR/cqgw"
put_bin "$RAWGRE_SRC" "$BIN_DIR/rawgre"
say "+ installed $BIN_DIR/cqgw, $BIN_DIR/rawgre ($ARCH)"

mkdir -p "$ETC" /usr/local/etc/init.d
chmod 700 "$ETC"
if [ -n "$LINK" ]; then
  "$BIN_DIR/cqgw" import --link "$LINK" --config "$CFG"
elif [ -n "$INVITE" ]; then
  [ -f "$INVITE" ] || { echo "error: invite file not found: $INVITE" >&2; exit 1; }
  "$BIN_DIR/cqgw" import "$INVITE" --config "$CFG"
elif [ ! -f "$CFG" ]; then
  echo "error: no existing $CFG; pass --invite FILE or --link cqlan://..." >&2
  exit 1
else
  say "= keeping existing $CFG"
fi

SET_ARGS=""
if [ -n "$WEB_LISTEN" ]; then SET_ARGS="$SET_ARGS web_listen=$WEB_LISTEN"; fi
if [ -n "$WEB_PASSWORD" ]; then SET_ARGS="$SET_ARGS web_password=$WEB_PASSWORD"; fi
if [ -n "$ALLOW_LAN" ]; then SET_ARGS="$SET_ARGS allow_lan=$ALLOW_LAN"; fi
if [ -n "$SET_ARGS" ]; then
  # shellcheck disable=SC2086
  "$BIN_DIR/cqgw" set --config "$CFG" $SET_ARGS
fi

cat > "$INIT" <<EOS
#!/bin/sh
# CQ-LAN gateway client (managed by cqgw-setup.sh)
NAME=cqgw
BIN=/usr/local/bin/cqgw
CFG=$CFG
PIDFILE=$ETC/cqgw.pid
case "\$1" in
  start)
    if [ -f "\$PIDFILE" ] && kill -0 "\$(cat "\$PIDFILE" 2>/dev/null)" 2>/dev/null; then exit 0; fi
    nohup "\$BIN" run --config "\$CFG" >> /usr/local/etc/cqlan-gateway/gateway.console.log 2>&1 &
    sleep 2
    ;;
  stop)
    if [ -f "\$PIDFILE" ]; then kill -TERM "\$(cat "\$PIDFILE" 2>/dev/null)" 2>/dev/null || true; sleep 2; fi
    "\$BIN" cleanup --config "\$CFG" >/dev/null 2>&1 || true
    ;;
  restart) "\$0" stop; "\$0" start ;;
  status)
    if [ -f "\$PIDFILE" ] && kill -0 "\$(cat "\$PIDFILE" 2>/dev/null)" 2>/dev/null; then echo running; exit 0; fi
    echo "not running"; exit 1
    ;;
  *) echo "usage: \$0 start|stop|restart|status"; exit 2 ;;
esac
EOS
chmod 755 "$INIT"

# Allow the unprivileged package user (Package Center start/stop/status) to
# control the root-owned service through this single init script.
if [ "$(id -u "$PKG_USER" 2>/dev/null || echo 0)" != "0" ]; then
  if ! grep -qF "$SUDO_LINE" /etc/sudoers 2>/dev/null; then
    [ -f /etc/sudoers.cqlan-bak ] || cp -a /etc/sudoers /etc/sudoers.cqlan-bak 2>/dev/null || true
    printf '\n# CQ-LAN gateway package control\n%s\n' "$SUDO_LINE" >> /etc/sudoers
    chmod 440 /etc/sudoers
    say "+ added sudoers rule for $PKG_USER (backup: /etc/sudoers.cqlan-bak)"
  fi
fi

# Best-effort boot hook: run the service at NAS startup (ln -sf under /usr/local/etc/rc.d? no,
# DSM uses Task Scheduler or /usr/local/etc/init.d with Synology rc; keep S99 + Task Scheduler doc).
"$INIT" restart
sleep 2
say ""
say "CQ-LAN gateway setup finished."
"$BIN_DIR/cqgw" status --config "$CFG" || true
say ""
say "Status page : http://<NAS-IP>:${WEB_LISTEN##*:}/   (user admin if password set)"
say "Boot start  : if the gateway does not auto-start after reboot, add a DSM Task Scheduler"
say "              boot-up task running:  /usr/local/etc/init.d/S99cqlan-gateway start"
say "CLI         : /usr/local/bin/cqgw set --config $CFG allow_lan=true   # or use the status page"
