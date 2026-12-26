# OpenWrt 网关客户端安装脚本实测记录（2026-12-26）

环境：PVE 上临时 VM 190（OpenWrt 25.12.6 x86_64，imagebuilder 内置 `kmod-tun ip-full nftables firewall4 kmod-nft-nat`，单网卡 192.168.88.190/24，非 LAN 网关），临时站点 `owtest`（tunnel 100.100.100.56）。测试后 VM 与站点已销毁。

## 结果

- 安装：`sh install-gateway-openwrt.sh --invite /tmp/owtest.cqlan --local-dir /tmp/owdist --allow-lan --web-listen 0.0.0.0:8099`
  - 架构识别 amd64、安装 `/usr/bin/cqgw` `/usr/bin/rawgre`、写 `/etc/init.d/cqgw`（procd respawn）、启动并 enable。
  - 首次激活绑定成功（`设备激活：已绑定设备`），隧道建立（`rawgre0 100.100.100.56/24`，外层网卡 br-lan 自动探测），探测服务端 `100.100.100.0/24` 网关 2~3ms。
  - 路由同步：`来源 sync, rev 19`，仅同步与本机 LAN 不冲突的网段（`100.100.100.0/24/192.168.200.0/24/192.168.9.100/32/192.168.201.0/24`）。
- 发现并修复两个问题：
  1. **路由劫持本机 LAN**：服务端下发的路由列表包含 `192.168.88.0/24`（服务端本地网段），而测试 VM 自身正位于该网段，`ip route replace 192.168.88.0/24 dev rawgre0` 直接切断 VM 网络/SSH。修复：`cqgw` 过滤掉任何覆盖本机非隧道网卡 IP 的路由（日志 `ignored synced routes overlapping local LAN: ...`）。真实部署通常网段不重叠，但该保护可防止配置错误把网关自己锁死。
  2. **fw4 allow_lan 缺少 SNAT**：原实现只加 zone 与双向 forwarding，仅在 OpenWrt 本身是 LAN 默认网关时可用；旁路由/单臂/VM 场景下 LAN 主机回程找不到隧道网段。修复：`allow_lan` 开启时给 `firewall.cqlan_gw` 设 `masq=1`（fw4 生成 `srcnat_cqlan_gw: masquerade`），关闭时删除。实测 `nft list chain inet fw4 srcnat_cqlan_gw` 出现 masquerade，`forward_cqlan_gw` 跳到 accept_to_lan。
- allow_lan 切换：`cqgw set allow_lan=false` → 删除 forwarding 与 masq，保留 zone（仅允许访问路由器本机）；`true` → 恢复 forwarding + masq。
- 卸载：`sh install-gateway-openwrt.sh --uninstall --purge` → 停止服务、删除 `/etc/init.d/cqgw`、`/usr/bin/cqgw`、`/usr/bin/rawgre`、`/etc/cqlan-gateway`、`rawgre0` 网卡、`firewall.cqlan_gw*` UCI 及 nft 规则全部清除。
- 状态页：OpenWrt 镜像未含 curl 未在 VM 内用 curl 验证；状态 JSON/HTML 与 Linux/fnOS 同一实现（unix socket、前缀、CSRF 已在 Debian 12 容器由 `internal/gateway/web_test.go` 与 fnOS 模拟环境覆盖），`http://<路由器>:8099/` 由 cqgw 直接监听。
- 注意事项：
  - 重新导入邀请（`cqgw import` / 状态页导入）会按邀请里的 `allow_lan` 重置开关；需要共享 LAN 的网关导入后再 `cqgw set allow_lan=true` 或在状态页打开。
  - 激活码一次性：已绑定的站点要重新邀请需先在后台「解绑设备」；重装后的新机器使用旧邀请会得到 403（应验证行为，客户端会保持待激活并周期性重试）。
