#!/bin/bash
# Shared config helpers for rawgrefnos (fnOS app, cqgw kernel)
# Wizard form -> $TRIM_PKGETC/config.conf (key=value) ; converted to config.json by cmd/main.

[[ "${_RG_LIB_LOADED:-}" == "1" ]] && return 0
_RG_LIB_LOADED=1

rg_conf_defaults() {
    CONF_INVITE="${CONF_INVITE:-}"
    CONF_PEER="${CONF_PEER:-198712161.xyz}"
    CONF_TUNNEL_IP="${CONF_TUNNEL_IP:-100.100.100.12/24}"
    CONF_LAN_CIDR="${CONF_LAN_CIDR:-192.168.201.0/24}"
    CONF_REMOTE_ROUTES="${CONF_REMOTE_ROUTES:-100.100.100.0/24 192.168.88.0/24 192.168.200.0/24 192.168.9.100/32}"
    CONF_SERVER_TUN_IP="${CONF_SERVER_TUN_IP:-100.100.100.1}"
    CONF_DNS_SERVER="${CONF_DNS_SERVER:-223.5.5.5}"
    CONF_PING_TARGETS="${CONF_PING_TARGETS:-100.100.100.1,192.168.88.61,192.168.9.100,192.168.200.254}"
    CONF_WAN_IF="${CONF_WAN_IF:-}"
    CONF_LAN_IF="${CONF_LAN_IF:-}"
    CONF_LAN_IP="${CONF_LAN_IP:-}"
    CONF_ALLOW_LAN="${CONF_ALLOW_LAN:-no}"
    CONF_KEY="${CONF_KEY:-}"
}

rg_conf_reload() {
    CONF_INVITE=""
    CONF_PEER=""
    CONF_TUNNEL_IP=""
    CONF_LAN_CIDR=""
    CONF_REMOTE_ROUTES=""
    CONF_SERVER_TUN_IP=""
    CONF_DNS_SERVER=""
    CONF_PING_TARGETS=""
    CONF_WAN_IF=""
    CONF_LAN_IF=""
    CONF_LAN_IP=""
    CONF_ALLOW_LAN=""
    CONF_KEY=""
    RG_CONF_FILE="${RG_CONF_FILE:-${ETC_DIR:-${TRIM_PKGETC:-}}/config.conf}"
    if [ -n "$RG_CONF_FILE" ] && [ -f "$RG_CONF_FILE" ]; then
        # shellcheck disable=SC1090
        . "$RG_CONF_FILE" 2>/dev/null || true
    fi
    if [ -z "${CONF_KEY:-}" ]; then
        local kf
        for kf in "${ETC_DIR:-${TRIM_PKGETC:-}}/rawgre.key" "${TRIM_APPDEST:-}/key/rawgre.key"; do
            if [ -s "$kf" ]; then
                CONF_KEY="$(head -n 1 "$kf" 2>/dev/null | tr -d '[:space:]')"
                break
            fi
        done
    fi
    rg_conf_defaults
}

rg_is_ipv4() {
    local ip="$1" o IFS=.
    [[ "$ip" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]] || return 1
    for o in $ip; do
        [ "$((10#$o))" -ge 0 ] 2>/dev/null && [ "$((10#$o))" -le 255 ] || return 1
    done
    return 0
}

rg_is_cidr() {
    local c="$1" ip pfx
    [[ "$c" == */* ]] || return 1
    ip="${c%/*}"
    pfx="${c#*/}"
    rg_is_ipv4 "$ip" || return 1
    [[ "$pfx" =~ ^[0-9]{1,2}$ ]] || return 1
    [ "$pfx" -ge 1 ] && [ "$pfx" -le 32 ] || return 1
    return 0
}

rg_parse_cidr_norm() {
    # normalizes IPv4/prefix and prints host-bits zeroed CIDR; returns 1 if invalid
    local c="$1" ip pfx
    rg_is_cidr "$c" || return 1
    ip="${c%/*}"; pfx="${c#*/}"
    awk -v ip="$ip" -v pfx="$pfx" 'BEGIN{
        split(ip,a,".");
        n=((a[1]+0)*16777216)+((a[2]+0)*65536)+((a[3]+0)*256)+(a[4]+0);
        step=2^(32-pfx);
        n=int(n/step)*step;
        a1=int(n/16777216)%256; n-=a1*16777216;
        a2=int(n/65536)%256; n-=a2*65536;
        a3=int(n/256)%256; n-=a3*256;
        printf "%d.%d.%d.%d/%d\n", a1,a2,a3,n,pfx;
    }'
}

rg_conf_validate() {
    local r
    RGERr=""
    if [ -n "$CONF_INVITE" ]; then
        case "$CONF_INVITE" in
            cqlan://v1/*) ;;
            *) RGERr="邀请链接格式不正确（应以 cqlan://v1/ 开头，整段粘贴；不要换行）"; return 1 ;;
        esac
    else
        [ -n "$CONF_PEER" ] || { RGERr="服务器地址不能为空"; return 1; }
        [[ "$CONF_PEER" =~ ^[A-Za-z0-9._:-]+$ ]] || { RGERr="服务器地址格式不正确（域名或 IPv4）"; return 1; }
        [[ "${CONF_KEY:-}" =~ ^[0-9a-fA-F]{64}$ ]] || { RGERr="站点密钥必须是 64 位十六进制字符"; return 1; }
    fi
    rg_is_cidr "$CONF_TUNNEL_IP" || { RGERr="本机隧道 IP 需为 IPv4/掩码 格式，例如 100.100.100.12/24"; return 1; }
    rg_is_cidr "$CONF_LAN_CIDR" || { RGERr="飞牛 LAN 网段需为 CIDR，例如 192.168.201.0/24"; return 1; }
    rg_is_ipv4 "$CONF_SERVER_TUN_IP" || { RGERr="服务端隧道 IP 需为 IPv4，例如 100.100.100.1"; return 1; }
    rg_is_ipv4 "$CONF_DNS_SERVER" || { RGERr="DNS 服务器需为 IPv4，例如 223.5.5.5"; return 1; }
    for r in $CONF_REMOTE_ROUTES; do
        rg_is_cidr "$r" || { RGERr="需经隧道访问的网段格式错误: $r"; return 1; }
    done
    [ -n "${CONF_REMOTE_ROUTES// /}" ] || { RGERr="需经隧道访问的网段不能为空（例如 100.100.100.0/24）"; return 1; }
    local p
    for p in ${CONF_PING_TARGETS//,/ }; do
        rg_is_ipv4 "$p" || { RGERr="状态页探测目标格式错误: $p"; return 1; }
    done
    if [ -n "$CONF_LAN_IP" ]; then
        rg_is_ipv4 "$CONF_LAN_IP" || { RGERr="LAN IP 覆盖值需为 IPv4，或留空自动检测"; return 1; }
    fi
    [ -z "$CONF_WAN_IF" ] || [[ "$CONF_WAN_IF" =~ ^[A-Za-z0-9_.:@-]+$ ]] || { RGERr="上行网卡名不合法（留空自动检测）"; return 1; }
    [ -z "$CONF_LAN_IF" ] || [[ "$CONF_LAN_IF" =~ ^[A-Za-z0-9_.:@-]+$ ]] || { RGERr="LAN 网卡名不合法（留空自动检测）"; return 1; }
    case "$CONF_ALLOW_LAN" in yes|no) ;; *) RGERr="“允许访问本地局域网”只能是 yes 或 no"; return 1 ;; esac
    return 0
}

rg_conf_save_from_wizard() {
    # Reads wizard_* env vars (if present) overlaying current config; saves config.conf / rawgre.key
    local ETC="${TRIM_PKGETC:-${ETC_DIR:-}}"
    [ -n "$ETC" ] || { echo "找不到应用配置目录 TRIM_PKGETC" > "${TRIM_TEMP_LOGFILE:-/dev/stderr}"; return 1; }
    mkdir -p "$ETC" 2>/dev/null || true
    ETC_DIR="$ETC"
    RG_CONF_FILE="$ETC/config.conf"
    rg_conf_reload

    if [ "${wizard_invite+x}" = "x" ]; then
        CONF_INVITE="$(printf '%s' "$wizard_invite" | tr -d ' \t\r\n')"
    fi
    if [ "${wizard_peer+x}" = "x" ]; then CONF_PEER="$wizard_peer"; fi
    if [ "${wizard_tunnel_ip+x}" = "x" ]; then CONF_TUNNEL_IP="$wizard_tunnel_ip"; fi
    if [ "${wizard_lan_cidr+x}" = "x" ]; then CONF_LAN_CIDR="$wizard_lan_cidr"; fi
    if [ "${wizard_remote_routes+x}" = "x" ]; then CONF_REMOTE_ROUTES="$(printf '%s' "$wizard_remote_routes" | tr ',，;；' '    ' | tr -s ' \t' ' ' | sed 's/^ //; s/ $//')"; fi
    if [ "${wizard_server_tun_ip+x}" = "x" ]; then CONF_SERVER_TUN_IP="$wizard_server_tun_ip"; fi
    if [ "${wizard_dns_server+x}" = "x" ]; then CONF_DNS_SERVER="$wizard_dns_server"; fi
    if [ "${wizard_ping_targets+x}" = "x" ]; then CONF_PING_TARGETS="$(printf '%s' "$wizard_ping_targets" | tr ',， ' ',,,' | sed 's/,,*/,/g; s/^,//; s/,$//')"; fi
    if [ "${wizard_wan_if+x}" = "x" ]; then CONF_WAN_IF="$wizard_wan_if"; fi
    if [ "${wizard_lan_if+x}" = "x" ]; then CONF_LAN_IF="$wizard_lan_if"; fi
    if [ "${wizard_lan_ip+x}" = "x" ]; then CONF_LAN_IP="$wizard_lan_ip"; fi
    if [ "${wizard_allow_lan+x}" = "x" ]; then
        case "$(printf '%s' "${wizard_allow_lan:-}" | tr 'A-Z' 'a-z')" in
            yes|true|1|on|enable|enabled) CONF_ALLOW_LAN="yes" ;;
            no|false|0|off|disable|disabled) CONF_ALLOW_LAN="no" ;;
            *) CONF_ALLOW_LAN="$wizard_allow_lan" ;;
        esac
    fi

    # normalize CIDRs
    local nr="" r n
    for r in $CONF_REMOTE_ROUTES; do
        n=$(rg_parse_cidr_norm "$r" 2>/dev/null) || { echo "需经隧道访问的网段格式错误: $r" > "${TRIM_TEMP_LOGFILE:-/dev/stderr}"; return 1; }
        nr="${nr:+$nr }$n"
    done
    CONF_REMOTE_ROUTES="$nr"

    # validate key format first (write only after all validation passes)
    local new_key=""
    if [ "${wizard_key+x}" = "x" ] && [ -n "${wizard_key:-}" ]; then
        if [[ ! "${wizard_key}" =~ ^[0-9a-fA-F]{64}$ ]]; then
            echo "站点密钥必须是 64 位十六进制字符" > "${TRIM_TEMP_LOGFILE:-/dev/stderr}"
            return 1
        fi
        new_key="${wizard_key,,}"
        CONF_KEY="$new_key"
    fi
    # fallback: package-bundled default key when wizard_key is empty
    if [ -z "$CONF_KEY" ]; then
        local kf
        for kf in "$ETC/rawgre.key" "${TRIM_APPDEST:-}/key/rawgre.key" "${APP_DIR:-}/key/rawgre.key"; do
            if [ -s "$kf" ]; then
                CONF_KEY="$(head -n 1 "$kf" 2>/dev/null | tr -d '[:space:]')"
                break
            fi
        done
    fi
    if [ -n "$CONF_KEY" ] && [ "$(head -n 1 "$ETC/rawgre.key" 2>/dev/null | tr -d '[:space:]')" != "$CONF_KEY" ]; then
        new_key="$CONF_KEY"
    fi

    if ! rg_conf_validate; then
        echo "${RGERr:-配置校验失败}" > "${TRIM_TEMP_LOGFILE:-/dev/stderr}"
        return 1
    fi

    local tmp="$ETC/config.conf.tmp"
    {
        echo "# rawgrefnos config (generated; edit via fnOS app settings wizard)"
        printf "CONF_INVITE='%s'\n" "$CONF_INVITE"
        printf "CONF_PEER='%s'\n" "$CONF_PEER"
        printf "CONF_TUNNEL_IP='%s'\n" "$CONF_TUNNEL_IP"
        printf "CONF_LAN_CIDR='%s'\n" "$CONF_LAN_CIDR"
        printf "CONF_REMOTE_ROUTES='%s'\n" "$CONF_REMOTE_ROUTES"
        printf "CONF_SERVER_TUN_IP='%s'\n" "$CONF_SERVER_TUN_IP"
        printf "CONF_DNS_SERVER='%s'\n" "$CONF_DNS_SERVER"
        printf "CONF_PING_TARGETS='%s'\n" "$CONF_PING_TARGETS"
        printf "CONF_WAN_IF='%s'\n" "$CONF_WAN_IF"
        printf "CONF_LAN_IF='%s'\n" "$CONF_LAN_IF"
        printf "CONF_LAN_IP='%s'\n" "$CONF_LAN_IP"
        printf "CONF_ALLOW_LAN='%s'\n" "$CONF_ALLOW_LAN"
    } > "$tmp" || { echo "写入配置失败" > "${TRIM_TEMP_LOGFILE:-/dev/stderr}"; return 1; }
    chmod 644 "$tmp" 2>/dev/null || true
    if [ -n "$new_key" ]; then
        printf '%s\n' "$new_key" > "$ETC/rawgre.key.tmp" || { echo "无法写入站点密钥" > "${TRIM_TEMP_LOGFILE:-/dev/stderr}"; return 1; }
        chmod 600 "$ETC/rawgre.key.tmp" 2>/dev/null || true
        mv -f "$ETC/rawgre.key.tmp" "$ETC/rawgre.key"
    fi
    mv -f "$tmp" "$ETC/config.conf"
    # tell cmd/main to re-apply wizard fields to config.json on next start
    : > "$ETC/.apply-wizard" 2>/dev/null || true
    return 0
}
