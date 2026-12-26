#!/bin/sh
# CQ-LAN server service controller (installed by the NAS server package).
# Usage: control {start|stop|restart|status} [all|cqlan|rawgre|sing-box]
# Exit codes for status: 0 running, 3 not running.
ETC='@@ETC@@'
VAR='@@VAR@@'
BIN='@@BIN@@'
CFG='@@CFG@@'
RUN="${CQLAN_SERVER_RUN:-$VAR/run}"
LOG="${CQLAN_SERVER_LOG:-$VAR/logs}"
CQ="$BIN/cqlan"
PORTAL_PORT='@@PORTAL_PORT@@'
VLESS_PORT='@@VLESS_PORT@@'
VLESS_ENABLED='@@VLESS_ENABLED@@'
RAWGRE_ENABLED='@@RAWGRE_ENABLED@@'

export PATH="$BIN:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
mkdir -p "$RUN" "$LOG" 2>/dev/null || true

get() { "$CQ" config get "$1" --config "$CFG" 2>/dev/null || true; }

pid_alive() { # pidfile cmdpat -> prints pid
  [ -f "$1" ] || return 1
  p=$(head -n 1 "$1" 2>/dev/null | tr -dc '0-9')
  [ -n "$p" ] || return 1
  kill -0 "$p" 2>/dev/null || return 1
  if [ -r "/proc/$p/cmdline" ]; then
    tr '\0' ' ' < "/proc/$p/cmdline" 2>/dev/null | grep -q "$2" || return 1
  fi
  printf '%s' "$p"
  return 0
}

stop_pid() { # pidfile cmdpat
  p=$(pid_alive "$1" "$2" 2>/dev/null || true)
  if [ -n "$p" ]; then
    kill -TERM "$p" 2>/dev/null || true
    i=0
    while kill -0 "$p" 2>/dev/null && [ $i -lt 40 ]; do i=$((i+1)); sleep 0.25; done
    if kill -0 "$p" 2>/dev/null; then kill -KILL "$p" 2>/dev/null || true; sleep 0.3; fi
  fi
  rm -f "$1"
}

fw_ensure() {
  command -v iptables >/dev/null 2>&1 || return 0
  if [ -n "$PORTAL_PORT" ]; then
    iptables -C INPUT -p tcp --dport "$PORTAL_PORT" -j ACCEPT 2>/dev/null || \
      iptables -I INPUT 1 -p tcp --dport "$PORTAL_PORT" -j ACCEPT 2>/dev/null || true
  fi
  if [ "$VLESS_ENABLED" = "true" ] && [ -n "$VLESS_PORT" ]; then
    iptables -C INPUT -p tcp --dport "$VLESS_PORT" -j ACCEPT 2>/dev/null || \
      iptables -I INPUT 1 -p tcp --dport "$VLESS_PORT" -j ACCEPT 2>/dev/null || true
  fi
  if [ "$RAWGRE_ENABLED" = "true" ]; then
    iptables -C INPUT -p 47 -j ACCEPT 2>/dev/null || \
      iptables -I INPUT 1 -p 47 -j ACCEPT 2>/dev/null || true
  fi
}

fw_remove() {
  command -v iptables >/dev/null 2>&1 || return 0
  if [ "$RAWGRE_ENABLED" = "true" ]; then
    while iptables -C INPUT -p 47 -j ACCEPT 2>/dev/null; do
      iptables -D INPUT -p 47 -j ACCEPT 2>/dev/null || break
    done
  fi
  if [ -n "$PORTAL_PORT" ]; then
    while iptables -C INPUT -p tcp --dport "$PORTAL_PORT" -j ACCEPT 2>/dev/null; do
      iptables -D INPUT -p tcp --dport "$PORTAL_PORT" -j ACCEPT 2>/dev/null || break
    done
  fi
  if [ "$VLESS_ENABLED" = "true" ] && [ -n "$VLESS_PORT" ]; then
    while iptables -C INPUT -p tcp --dport "$VLESS_PORT" -j ACCEPT 2>/dev/null; do
      iptables -D INPUT -p tcp --dport "$VLESS_PORT" -j ACCEPT 2>/dev/null || break
    done
  fi
}

start_rawgre() {
  [ "$(get rawgre.enabled)" = "true" ] || return 0
  pid_alive "$RUN/rawgre.pid" rawgre >/dev/null 2>&1 && return 0
  if [ ! -c /dev/net/tun ]; then modprobe tun >/dev/null 2>&1 || true; fi
  if [ ! -c /dev/net/tun ]; then echo "cqlan-server: /dev/net/tun missing" >&2; return 1; fi
  iface=$(get rawgre.iface); [ -n "$iface" ] || iface=rawgre0
  srcif=$(get rawgre.srcif)
  peers=$(get rawgre.peers_conf)
  ka=$(get rawgre.keepalive); [ -n "$ka" ] || ka=10s
  state=$(get state_path)
  fw_ensure
  nohup "$BIN/rawgre" -mode server -iface "$iface" -srcif "$srcif" -peers-config "$peers" -keepalive "$ka" -state "$state" </dev/null >>"$LOG/rawgre.log" 2>&1 &
  echo $! > "$RUN/rawgre.pid"
  i=0
  while [ $i -lt 80 ]; do i=$((i+1)); [ -e "/sys/class/net/$iface" ] && break; sleep 0.1; done
  up=$(get rawgre.up_script)
  if [ -n "$up" ] && [ -x "$up" ]; then "$up" >>"$LOG/rawgre-up.log" 2>&1 || true; fi
  return 0
}

stop_rawgre() {
  stop_pid "$RUN/rawgre.pid" rawgre
  if [ -f "$CFG" ]; then
    down=$(get rawgre.down_script)
    if [ -n "$down" ] && [ -x "$down" ]; then "$down" >>"$LOG/rawgre-up.log" 2>&1 || true; fi
  fi
}

start_singbox() {
  [ "$(get vless.enabled)" = "true" ] || return 0
  pid_alive "$RUN/sing-box.pid" sing-box >/dev/null 2>&1 && return 0
  cfg=$(get vless.config_path); [ -n "$cfg" ] || cfg=/etc/sing-box/config.json
  fw_ensure
  nohup "$BIN/sing-box" run -c "$cfg" </dev/null >>"$LOG/sing-box.log" 2>&1 &
  echo $! > "$RUN/sing-box.pid"
  sleep 0.3
  return 0
}

stop_singbox() {
  stop_pid "$RUN/sing-box.pid" sing-box
}

start_cqlan() {
  pid_alive "$RUN/cqlan.pid" "cqlan serve" >/dev/null 2>&1 && return 0
  fw_ensure
  state=$(get state_path)
  if [ -n "$state" ]; then export CQLAN_STATE="$state"; fi
  nohup "$CQ" serve --config "$CFG" </dev/null >>"$LOG/cqlan.log" 2>&1 &
  echo $! > "$RUN/cqlan.pid"
  sleep 0.5
  return 0
}

stop_cqlan() {
  stop_pid "$RUN/cqlan.pid" "cqlan serve"
}

is_running() {
  case "$1" in
    rawgre)
      [ "$(get rawgre.enabled)" = "true" ] || return 0
      pid_alive "$RUN/rawgre.pid" rawgre >/dev/null 2>&1 ;;
    sing-box)
      [ "$(get vless.enabled)" = "true" ] || return 0
      pid_alive "$RUN/sing-box.pid" sing-box >/dev/null 2>&1 ;;
    cqlan)
      pid_alive "$RUN/cqlan.pid" "cqlan serve" >/dev/null 2>&1 ;;
    *) return 1 ;;
  esac
}

act() { # verb unit
  case "$2" in
    cqlan|rawgre|sing-box) "$1_$(echo "$2" | tr -d '-')" ;;
    *) return 2 ;;
  esac
}

ACTION="${1:-status}"
UNIT="${2:-all}"
if [ -z "$BIN" ] || [ "$BIN" = "@@BIN@@" ]; then BIN=/usr/local/bin; fi
case "$ACTION" in
  start)
    if [ "$UNIT" = "all" ]; then
      start_rawgre; start_singbox; start_cqlan
    else
      act start "$UNIT"
    fi
    ;;
  stop)
    if [ "$UNIT" = "all" ]; then
      stop_cqlan; stop_singbox; stop_rawgre
    else
      act stop "$UNIT"
    fi
    ;;
  restart)
    if [ "$UNIT" = "all" ]; then
      stop_cqlan; stop_singbox; stop_rawgre
      start_rawgre; start_singbox; start_cqlan
    else
      act stop "$UNIT"; act start "$UNIT"
    fi
    ;;
  status)
    if [ "$UNIT" = "all" ]; then
      ok=0
      for u in cqlan sing-box rawgre; do
        if is_running "$u"; then printf '%s: running\n' "$u"; else printf '%s: stopped\n' "$u"; ok=3; fi
      done
      exit $ok
    fi
    is_running "$UNIT" && exit 0 || exit 3
    ;;
  cleanup-firewall)
    fw_remove
    ;;
  *)
    echo "usage: $0 {start|stop|restart|status} [all|cqlan|rawgre|sing-box]" >&2
    exit 2
    ;;
esac
exit 0
