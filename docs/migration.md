# 现有 CT127 组网迁移映射（migrate-legacy）

迁移目标：不中断现有节点（家 200.254、88.254、NAS 9.100、飞牛 fnOS、手机/Windows Karing），
把手工配置纳入 `cqlan` 管理；旧脚本/站点管理备份保留。

## 1. 现有资产 → cqlan 模型

| 现网 | 位置 | cqlan 模型 |
|---|---|---|
| rawgre 多 peer 服务端 `rawgre.service` + `/etc/rawgre-server.conf` + `/etc/rawgre.key`、`/etc/rawgre-nas.key` | CT127 | `sites[]`: `home`、`nas`（按 `rawgre-server.conf` 的 `<name> <keyfile> <cidr,...>` 导入；`lan_cidrs` 取目的网段；密钥文件迁移到 `/etc/cqlan/keys/`） |
| 站点 `fnos`（`/etc/rawgre-site-fnos.key`，`100.100.100.12/24`，`192.168.201.0/24`） | CT127 | `sites[]`: `fnos` |
| 新建站点 `88` 等（当前无独立 peer；88 LAN 为本地） | CT127 | 如需独立 peer 再 `site add`；当前 88 只是路由直连 |
| `rawgre-up.sh`：TUN `100.100.100.1/24`、路由 `192.168.200.0/24`、`192.168.9.100/32`、`192.168.201.0/24`、NAT/forward | CT127 | `cqlan` 自动生成（`tunnel_cidr` + 全部 `lan_cidrs` 路由 + NAT/FORWARD）；旧脚本存档 |
| `sing-box` VLESS+REALITY :443（SNI www.apple.com，flow xtls-rprx-vision，uuid/公钥/short_id） | CT127 `/etc/sing-box/config.json` | `vless` 配置 + `users[]` 第一个用户（保留现有 UUID/REALITY 参数，使现有客户端继续可用） |
| Karing 手工节点（`vless-88-uri.txt`、`vless-88-qr.png`、`vless-88-client.json`） | 本地/门户 | 迁为 `/sub/<token>` 订阅 + 门户二维码/一键导入 |
| `site_manager.py`（SSH 到 88/家/NAS 改路由，内嵌凭据） | CT127 | 废弃：`cqlan-route-sync` 各端主动拉取 `/api/routes/<site-token>`；服务端不保存他站 SSH 密码 |
| `vpn_status_server.py` / `portal` / `sites.html` | CT127 | 由 `cqlan serve` 的 `/portal`、`/api/status` 替代；旧服务停用并备份 |
| fnOS 应用 `CQ-LAN 组网` 1.0.1 | 飞牛 | 继续使用；新增 route-sync 可后置或在 fpk 更新时集成；`allow_lan` 语义不变 |
| 家/88 OpenWrt `/etc/init.d/rawgre`、`/etc/rawgre-extra-routes`；NAS `rawgre-nas.service/up.sh` | 各站 | 保留；`cqlan-route-sync` 接管 `extra-routes` / up 脚本文本段；安装脚本 `cqlan site install-script` 可生成同样配置 |

## 2. 迁移步骤（CT127）

1. 备份：`/etc/rawgre-server.conf`、`/etc/rawgre*.key`、`/etc/systemd/system/rawgre.service`、`/etc/systemd/system/rawgre-nas.service`、
   `/etc/sing-box/config.json`、`/usr/local/bin/rawgre-up.sh`、`/opt/vpn-status/` 到 `/root/cqlan-migration-backup/`。
2. `cqlan migrate-legacy --rawgre /etc/rawgre-server.conf --singbox /etc/sing-box/config.json` 生成 `/etc/cqlan/server.yaml`（0600）与 `/etc/cqlan/keys/*`。
3. 校验：`cqlan status` 确认端口 443 与 proto47 仍由原服务或新服务持有；切换时按“先建新监听→停旧服务”或复用 sing-box 配置路径的方式，避免中断。
   （实现时优先：新 `cqlan serve` 只做订阅/管理 HTTP 与 rawgre 兼容管理，`sing-box` 仍由原 systemd 托管；后续再合并管理。）
4. 启动 `cqlan serve`（127.0.0.1:8088），验证 `/portal`、`/sub/<token>`、`/api/status`。
5. 逐个站点部署 `cqlan-route-sync`（OpenWrt/NAS/fnOS），验证路由一致；停用 `site_manager.py` 调度；备份旧状态页服务。
6. 回滚：停 `cqlan serve`，恢复备份文件与旧服务即可。

## 3. 兼容注意

- rawgre v1 协议（`RGW1`/`RGK1` 报文头）不变；现有家/88/NAS/fnOS 客户端无需升级。
- 家到 88/NAS 的源 NAT/路由现状保持；新增仅 `cqlan` 自身路由。
- 所有站点凭据只存在于 CT127 `/etc/cqlan/`（0600）与站点本地；仓库、hub、日志不含真实值。
