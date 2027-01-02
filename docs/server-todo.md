# 服务端待办（2026-12-26 记录）

> 服务端核心（CLI / 订阅 / 门户 / 管理后台 / 路由接口 / 迁移 / 准入加固 / 一次性设备绑定 / 一键部署）已在 CT127 生产运行（v0.7.2），以下为后续改进清单，按优先级排列。

## P0 安全 / 可用性

- [ ] **HTTPS 门户与后台**：当前 `http://198712161.xyz:18088` 为明文（Basic 口令、登录 Cookie、订阅 token 可被嗅探）；443 已被 sing-box REALITY 占用。方案：Caddy/Nginx 在 8443 反代并自动签发 Let's Encrypt（或 Cloudflare 代理），`portal_url` 改为 https；同时把 admin 口令换强口令、`/admin/login` 加失败限速/防爆破。
- [ ] **三台旧网关客户端升级并启用设备绑定**：home 已于 2026-12-30 升级 cqgw 0.10.0 并绑定（见 docs/openwrt-gateway.md）；nas / fnos 仍为 legacy PSK 未绑定。
- [ ] **站点路由同步（S2）落地**：home 由 cqgw 内置路由同步（`routes_url`）取代脚本 + cron，2026-12-30 实测 `来源 sync, rev 29` 正常；88/NAS/飞牛 仍待部署；状态页显示同步状态已有（`routes_source/routes_rev`）。
- [ ] **state.json 落盘一致性与服务端 NAT/conntrack 中断恢复**（2026-12-30 家用 OpenWrt 实测）：① 新激活的设备绑定/新路由 token 不在磁盘 state.json 上 → `/api/routes` 403、rawgre 服务端读不到绑定而静默丢包；「轮换路由 token」强制落盘后恢复（待改 state 落盘一致性）。② 家用网关重启后客户端自启/配置/fw4/路由同步全自动正常，但服务端 rawgre 重启后约 10 分钟收不到 home 的 GRE（CT127 `stats home=0.0.0.0`，之后自行恢复；服务端看到 home 外层源为 88 侧 OpenWrt NAT 地址 192.168.88.254），疑似 88 侧 proto 47 的 conntrack/NAT 旧条目超时，建议 proto 47 notrack/无状态转发或重启时清 conntrack。详见 docs/openwrt-gateway.md。
- [ ] **备份 / 恢复 / 升级命令**：`cqlan backup [--out]`、`cqlan restore`、`cqlan upgrade`；备份内容含 `server.yaml`、keys、`state.json`、sing-box config；备份同步一份到 NAS/异地。

## P1 管理后台 / 运维体验

- [ ] **流量统计与配额执行**：`quota_bytes` 现仅写进订阅响应头，未计数、不拦截；接 sing-box 统计 API 或流量计数，后台展示用量，超额断网/限速。
- [ ] **在线状态与活动**：后台显示站点在线/离线、最后心跳、公网 IP/endpoint、延迟；用户订阅最后刷新时间（state 已记 `LastSeen/Hits` 但未展示）；可加 `/api/status` 字段与后台卡片。
- [ ] **后台编辑能力**：用户改到期/配额/备注/routes；站点启用/停用、`allow_lan` 开关；审计日志查看页；登录限速；多管理员/角色（可选）。
- [ ] **每用户最小权限**：VLESS 目的地址 ACL 现为全局（所有用户一致），`user.routes` 仅客户端分流；改为服务端按用户授权网段执行。
- [ ] **`cqlan doctor` Web 化**：后台首页展示体检结果（服务/端口/隧道/路由）。
- [ ] **小修**：`cqlan apply --write --reload` 在 OpenWrt 仍走 `systemctl`（应复用 `RestartService` 的 `/etc/init.d` 回退）；`--uninstall` 漏清 `rawgre-up.sh.bak-*`。

## P2 部署与生态

- [x] **NAS 服务端套件（群晖 SPK / 飞牛 fpk）**：`cqlan-server-<ver>.spk` + `CQ-LAN-fnos-cqlanserver-<ver>.fpk`（内嵌双架构 cqlan/rawgre/sing-box；统一服务控制器 `service.control`、`rawgre.down_script`；DSM 7.2.2 x86_64、fnOS aarch64 实机安装/激活/隧道/订阅/启停/卸载通过，见 docs/synology-server.md、docs/fnos-server.md）
- [ ] **NAS 服务端后续**：DSM 启用防火墙时自动写入 synofirewall 放行规则（当前由用户面板放行）；验证 DSM 重启后 `S99cqlan-server` 自启；x86_64 飞牛实机验证；套件/应用签名（避免未签名提示与一次 SSH 初始化）；NAS 上 HTTPS。
- [x] **可插拔服务控制**：`server.yaml` 的 `service.control` 让 `cqlan apply`/后台变更在非 systemd 环境调用自定义控制器重启 sing-box/rawgre；修复 `cqlan apply` 忽略 `vless.config_path` 的问题。
- [ ] **Docker 实跑 + 预构建镜像**：Dockerfile/compose 已有但未在真实 Docker 宿主验证；Release 流程增加推送 ghcr（或国内镜像）。
- [x] **OpenWrt 网关 LuCI 管理页**：`packaging/openwrt/luci-app-cqlan/`（服务 → CQ-LAN 网关；状态/路由/探测/共享设置/导入邀请，2027-01-02 家用 OpenWrt 0.9.2-beta 实机验证，见 docs/openwrt-gateway.md）
- [x] **OpenWrt 打包（LuCI 页 ipk/apk）**：`packaging/openwrt/dist/` 提供 `luci-app-cqlan-0.10.0-r1.apk`（apk-tools 3 v3 ADB，签名，公钥 `cqlan.rsa.pub`）与 `luci-app-cqlan_0.10.0-r1_all.ipk`（opkg）；LuCI「系统 → 软件包 → 上传软件包…」直接装，2027-01-02 家用 OpenWrt 实机通过；`install-gateway-openwrt.sh` 自动写入 apk 公钥；复现脚本 `luci-app-cqlan/mkpkg-apk.sh` + `build_packages.py`，见 docs/openwrt-gateway.md
- [x] **LuCI 安装包自动化**：`.github/workflows/luci-packages.yml`（main 变动/PR/手动 → artifact + 滚动预发布 `luci-app-latest`）与 `release.yml`（`v*` tag → 随版本 Release 附带 apk/ipk/公钥/SHA256SUMS）均调 `packaging/openwrt/build-luci-packages.sh`；需仓库 Secret `CQLAN_APK_SIGN_KEY` 存放与 `dist/cqlan.rsa.pub` 对应的 RSA 私钥 PEM，见 docs/openwrt-gateway.md
- [ ] **服务端 LuCI 状态页**：`install-openwrt.sh` 装的服务端仍无 LuCI 管理页（仅网关客户端有）；VLESS 需约 110MB 空间（sing-box 93MB），小闪存设备只能 `--skip-vless`。
- [ ] **网关日志进 syslog**：cqgw 运行日志目前在内存 ring（仅 `/api/logs`），LuCI 页与 `logread` 看不到；加 syslog 输出后可在 LuCI 页展示日志
- [ ] **sing-box 版本管理**：固定 1.14.9，下载默认 GitHub（国内需 `SINGBOX_URL`/代理）；增加版本检查/升级命令；评估精简构建。
- [ ] **IPv6**：隧道、ACL、路由、订阅分流目前仅 IPv4。
- [ ] **监控告警**：`/metrics`、站点掉线 / 证书到期 / 磁盘 / 备份失败告警；日志保留策略与轮转。
- [ ] **订阅与邀请细节**：`portal_url` 改 https 后重新生成二维码/链接；旧订阅兼容；一次性领取链接有效期/使用记录审计优化。

## 已完成（供对照）

- 服务端：CLI（server init/serve/status/user/site/invite/apply/migrate-legacy/doctor/config/portal）、subscription JSON + Karing 响应头、`/portal` 公开下载页、`/admin` 会话+CSRF 管理后台、`/api/routes`、`/api/status`、`/api/activate`、`/claim/<token>`。
- 准入：VLESS 目的地址白名单、rawgre `-verify-src` 内层源校验、网关客户端一次性设备绑定（Ed25519 激活 + 挑战应答 + RGW2/RGK2 会话标签）、Karing 一次性领取链接。
- 部署：Release 自动构建（6 架构）、Debian/Ubuntu/CT 一键安装脚本（干净 CT 实测）、OpenWrt 服务端脚本（25.12.7 VM 实测）、Docker 文件（待实跑）、`cqlan doctor`。
