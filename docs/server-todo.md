# 服务端待办（2026-12-26 记录）

> 服务端核心（CLI / 订阅 / 门户 / 管理后台 / 路由接口 / 迁移 / 准入加固 / 一次性设备绑定 / 一键部署）已在 CT127 生产运行（v0.7.2），以下为后续改进清单，按优先级排列。

## P0 安全 / 可用性

- [ ] **HTTPS 门户与后台**：当前 `http://198712161.xyz:18088` 为明文（Basic 口令、登录 Cookie、订阅 token 可被嗅探）；443 已被 sing-box REALITY 占用。方案：Caddy/Nginx 在 8443 反代并自动签发 Let's Encrypt（或 Cloudflare 代理），`portal_url` 改为 https；同时把 admin 口令换强口令、`/admin/login` 加失败限速/防爆破。
- [ ] **三台旧网关客户端升级并启用设备绑定**：home / nas / fnos 目前仍为 legacy PSK 模式（未绑定 Ed25519 设备密钥）。需升级站点 rawgre 客户端 → 后台「解绑设备/重发邀请」→ 首次启动自动激活。
- [ ] **站点路由同步（S2）落地**：`scripts/cqlan-route-sync.sh` 尚未部署到家/88/NAS/飞牛；新增站点时旧站点需手动补路由。各站点加 cron/启动任务 + 状态页显示同步状态。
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
- [ ] **OpenWrt 打包**：除 `install-openwrt.sh` 外提供 ipk/apk 包与 LuCI 状态页；VLESS 需约 110MB 空间（sing-box 93MB），小闪存设备只能 `--skip-vless`。
- [ ] **sing-box 版本管理**：固定 1.14.9，下载默认 GitHub（国内需 `SINGBOX_URL`/代理）；增加版本检查/升级命令；评估精简构建。
- [ ] **IPv6**：隧道、ACL、路由、订阅分流目前仅 IPv4。
- [ ] **监控告警**：`/metrics`、站点掉线 / 证书到期 / 磁盘 / 备份失败告警；日志保留策略与轮转。
- [ ] **订阅与邀请细节**：`portal_url` 改 https 后重新生成二维码/链接；旧订阅兼容；一次性领取链接有效期/使用记录审计优化。

## 已完成（供对照）

- 服务端：CLI（server init/serve/status/user/site/invite/apply/migrate-legacy/doctor/config/portal）、subscription JSON + Karing 响应头、`/portal` 公开下载页、`/admin` 会话+CSRF 管理后台、`/api/routes`、`/api/status`、`/api/activate`、`/claim/<token>`。
- 准入：VLESS 目的地址白名单、rawgre `-verify-src` 内层源校验、网关客户端一次性设备绑定（Ed25519 激活 + 挑战应答 + RGW2/RGK2 会话标签）、Karing 一次性领取链接。
- 部署：Release 自动构建（6 架构）、Debian/Ubuntu/CT 一键安装脚本（干净 CT 实测）、OpenWrt 服务端脚本（25.12.7 VM 实测）、Docker 文件（待实跑）、`cqlan doctor`。
