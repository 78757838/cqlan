#!/bin/sh
# Post-install hook shipped inside luci-app-cqlan.ipk / .apk.
# Clears LuCI caches, moves the built-in :8099 status page to loopback and
# refreshes rpcd asynchronously (a synchronous restart would kill the very
# rpcd session that is running the LuCI "upload package" flow).
rm -rf /tmp/luci-modulecache /tmp/luci-indexcache* 2>/dev/null || true

if [ -x /usr/bin/cqgw ] && [ -f /etc/cqlan-gateway/config.json ]; then
	/usr/bin/cqgw set --config /etc/cqlan-gateway/config.json web_listen=127.0.0.1:8099 >/dev/null 2>&1 || true
	[ -x /etc/init.d/cqgw ] && /etc/init.d/cqgw restart >/dev/null 2>&1 || true
fi

if [ -x /etc/init.d/uhttpd ]; then
	/etc/init.d/uhttpd reload >/dev/null 2>&1 || /etc/init.d/uhttpd restart >/dev/null 2>&1 || true
fi

( sleep 3; /etc/init.d/rpcd restart >/dev/null 2>&1 ) >/dev/null 2>&1 &
echo "CQ-LAN LuCI app installed (Services > CQ-LAN)"
exit 0
