#!/bin/sh
# Pre-deinstall hook shipped inside luci-app-cqlan.ipk / .apk.
rm -rf /tmp/luci-modulecache /tmp/luci-indexcache* 2>/dev/null || true
exit 0
