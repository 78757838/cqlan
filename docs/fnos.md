# 飞牛 fnOS 网关客户端（CQ-LAN 组网 2.0，cqgw 内核）

安装包：`CQ-LAN-fnos-rawgrefnos-2.0.0.fpk`（约 9.3 MB，未签名，含当前 fnos 站点默认密钥，请勿外传）
构建：`packaging/fnos/build-fpk.sh`（源码在 `packaging/fnos/src/`，含 cqgw + rawgre 双架构）

## 形态

- 网关内核为与 OpenWrt / 群晖 / Linux 通用的 `cqgw`：激活绑定、路由同步、allow_lan 规则、探测、状态页完全一致。
- 飞牛桌面图标「CQ-LAN 组网」打开的就是 cqgw 状态页（经飞牛统一网关 unix socket `app.sock` + 前缀 `/app/rawgrefnos`，FN Connect 远程也能打开）。
- 状态页可：查看连接/激活/路由/探测/日志；粘贴 `cqlan://` 邀请或 `.cqlan` 内容一键导入；手动修改全部配置并应用；开关 allow_lan；立即同步路由/重启隧道/下载脱敏诊断包。

## 安装（飞牛应用中心 → 手动安装）

1. 选择 `CQ-LAN-fnos-rawgrefnos-2.0.0.fpk`（来源未知提示确认继续）。
2. 向导第 1 页「连接信息」：
   - **推荐**：把管理后台为这台飞牛生成的邀请链接（`cqlan://v1/…`，整段）粘贴到「邀请链接」。安装后自动导入 → 设备密钥自动激活绑定（一次性，绑定后该连接信息仅本机可用）→ 自动同步服务端路由。
   - 没有邀请：留空即可，第 2、3 页默认值已按当前 CQ-LAN 服务端填好（旧版 PSK 方式，可正常连通，无设备绑定/路由同步）。
3. 第 2 页手动参数（使用邀请时可不动）：服务端 `198712161.xyz`、站点密钥、隧道 IP `100.100.100.12/24`、飞牛 LAN `192.168.201.0/24`。
4. 第 3 页行为设置：
   - **允许访问本地局域网默认「关闭」**（仅虚拟局域网内设备可访问飞牛本机）；要让家/88 等设备访问飞牛所在局域网（192.168.201.0/24）的其他主机，选「开启」（飞牛自动做地址转换）。
   - 远端路由：使用邀请时由服务端自动同步；无邀请时按默认值。
5. 安装完成应用启用后，打开飞牛桌面「CQ-LAN 组网」：应显示「已连接」、激活「已绑定设备」、路由来源「服务端同步 rN」、探测可达。

## 从 1.0.x 升级

- 直接手动安装 2.0.0 覆盖升级；原 `config.conf`、`rawgre.key` 保留，首次启动自动转换为 `config.json`。
- ⚠️ 2.0.0 起 allow_lan 默认改为「关闭」。如果之前依赖家/88 访问 192.168.201.0/24 的其他主机：在安装向导第 3 页选「开启」，或安装后在状态页把「允许虚拟局域网访问本机所在局域网」勾上保存。
- 升级后建议在管理后台给 fnos 站点「解绑设备 / 重发邀请」，把新邀请链接粘贴到状态页「导入邀请」，即可启用设备绑定 + 路由自动同步。

## 配置文件（安装后）

- 应用配置：`$TRIM_PKGETC/config.json`（0600，cqgw 原生格式）；`config.conf` 为向导字段（升级时迁移来源）
- 设备密钥 / 激活标记：同目录 `device.key`、`device.key.activated`
- 状态 / 路由缓存 / 日志：同目录 `status.json`、`routes.state.json`、`gateway.log`（共享文件夹 `rawgrefnos/logs` 下另有 `setup.log`、`cqgw.out`）
- 手动命令行（可选）：`/var/apps/rawgrefnos/data/runtime/cqgw status --config <TRIM_PKGETC>/config.json`，或 `cqgw show / set / import --link ... / cleanup`

## 注意

- 飞牛需可正常上网，且所在网络放行 GRE（IP 协议 47）。
- 关闭 allow_lan 时 cqgw 会对 `rawgre0` ↔ LAN 口双向丢弃转发（仅允许访问飞牛本机），这是隔离策略不是故障。
- 修改身份字段（server/key/tunnel_ip）后若站点已绑定设备，服务端会拒绝；需管理员在后台「解绑设备」并重新导入新邀请。状态页顶部有对应提示。

## 实测记录（2026-12-26，Debian 12 容器模拟 fnOS 环境）

- 安装回调保存向导（默认密钥回退）、手动模式启动：隧道 `100.100.100.55/24` 建立，ping 服务端隧道 IP 与其他站点正常。
- 向导粘贴邀请链接模式：自动 import → overlay 行为字段（web unix+prefix）→ 启动 → 自动激活绑定（`device.key.activated`）→ 路由同步 rev 更新为服务端下发列表。
- 状态页经 unix socket `app.sock` + 前缀 `/app/rawgrefnos` 访问：`/`、`/api/status`、`/api/config`、`/api/import` 正常，POST 缺 `X-CQGW-Request` 头返回 403。
- allow_lan 通过状态页开关：开启后 `nft` 建 `inet cqlan-gw` + `ip cqlan-gw-nat` 并 NAT；关闭后清 NAT 保留双向 DROP；`main stop` 后进程/隧道网卡/规则/socket 全部清理，`main start` 恢复后设备绑定与路由同步保持。
- 未在真实 fnOS 上安装本轮 2.0.0（沿用 1.0.x 已验证的 fnOS 应用目录布局与 `TRIM_*` 变量约定；状态页 socket 位置与旧版一致）。
