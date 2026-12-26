# 客户端方案与待办（2026-12-26 定稿）

> 目标：**所有网关客户端都以安装包为主、命令行安装为辅；所有网关客户端都有状态页，并支持手动配置**；各平台共用同一个网关内核（`cqgw`），平台层只做薄壳。

## 1. 总体架构

```
                 CQ-LAN 服务端 (cqlan)
                 ├─ /api/activate        一次性设备激活（Ed25519 公钥绑定）
                 ├─ /api/routes/<token>  站点路由同步（含在邀请 routes_url 中）
                 └─ rawgre 服务端         GRE/47 + AES-GCM + RGW2/RGK2 会话标签
                           ▲
         ┌─────────────────┴──────────────────┐
         │           网关内核 cqgw             │  统一 Go 程序（Linux：amd64/arm64/armv7/mipsle）
         │  - 守护 rawgre 客户端（激活/重连）   │
         │  - TUN 配置 / 路由 / route-sync     │
         │  - allow_lan 规则（iptables/nft/fw4）│
         │  - 探测、状态 JSON、状态页 HTTP      │
         └───┬───────┬────────┬───────┬───────┘
     fnOS fpk   群晖 spk   OpenWrt  Linux 通用     Windows 客户端（独立 Go 实现，复用相同配置/状态 schema）
```

- 身份字段（邀请导入写定）：`server`、`key`、`tunnel_ip`、`activation_url`、`activation_token`、`device_key`。
- 行为字段（可手动配置）：`allow_lan`、`lan_cidrs`、`routes`、`routes_url`、`dns_resolver`、`probe_targets`、`srcif`、`lan_if`、`lan_ip`、`web.*`。
- 重新导入邀请：若带 `activation_token`，删除 `<device_key>.activated` 以便重新激活；绑定后手改身份字段服务端会拒绝（页面给出警告，需管理员解绑+新邀请）。

## 2. 统一配置文件（`config.json`，0600）

```json
{
  "version": 1,
  "name": "home",
  "server": "198712161.xyz",
  "key": "<64 hex PSK>",
  "tunnel_ip": "100.100.100.10/24",
  "hub_tun": "100.100.100.1",
  "routes": ["192.168.88.0/24", "192.168.9.100/32"],
  "routes_url": "http://198712161.xyz:18088/api/routes/<site-token>",
  "activation_url": "http://198712161.xyz:18088/api/activate",
  "activation_token": "<one-time>",
  "allow_lan": false,
  "lan_cidrs": ["192.168.200.0/24"],
  "dns_resolver": "223.5.5.5",
  "mtu": 1400,
  "keepalive": "10s",
  "iface": "rawgre0",
  "srcif": "",
  "lan_if": "",
  "lan_ip": "",
  "probe_targets": ["100.100.100.1"],
  "web": { "listen": "127.0.0.1:8099", "password": "" },
  "rawgre_bin": "",
  "device_key": ""
}
```

默认路径：配置 `/etc/cqlan-gateway/config.json`，密钥 `/etc/cqlan-gateway/rawgre.key`（0600），设备密钥 `/etc/cqlan-gateway/device.key`，路由状态 `routes.state.json`，状态 `status.json`，日志 `gateway.log`。平台包可用 `--config` 指向自己的目录（飞牛用 `$TRIM_PKGETC`）。

## 3. cqgw 命令（所有 Linux 平台共用）

```bash
cqgw run --config FILE            # 守护进程（systemd/procd/fpk 调用）
cqgw import FILE.cqlan|--link URL [--config FILE] [--site-token TOKEN]
cqgw status [--json]              # 读取 status.json；无守护进程时从配置给出摘要
cqgw show [--json]                # 当前配置（密钥脱敏）
cqgw set --config FILE key=value ...   # 改行为字段（改完自动通知守护进程重载）
cqgw cleanup --config FILE        # 停止隧道并清理路由/规则（卸载或排障用）
cqgw version
```

## 4. 状态页（统一内嵌，所有平台同一套）

- `GET /`：单页（中文），显示：连接状态（已连接/连接中/未连接）、站点名、服务端、隧道 IP、外层网卡、已同步路由与版本、allow_lan 与本地网段、激活状态（已激活/待激活/旧版未绑定）、探测延迟、运行时长、版本、最近日志。
- `GET /api/status`（JSON，供 CLI/平台 UI/排障）。
- `POST /api/config`（JSON，保存并应用；跨站请求拒绝，自定义头 `X-CQGW-Request: 1`；若设置了 `web.password` 则全站 Basic 鉴权）。
- `POST /api/resync` 立即拉取路由；`POST /api/restart` 重启隧道；`GET /api/diagnostics` 下载脱敏诊断包（状态+配置脱敏+日志+探测+路由表摘要）。
- 安全：默认只监听 `127.0.0.1:8099`；平台安装脚本可设为 `0.0.0.0:8099` 或 LAN IP；页面/诊断包不显示 PSK/私钥，只显示设备公钥指纹。

## 5. 各平台形态与权限

| 平台 | 安装包（主入口） | 命令行安装（保留） | 权限/说明 |
|---|---|---|---|
| **飞牛 fnOS** | `CQ-LAN-fnos-rawgrefnos-2.x.fpk`（升级现有 fpk：换 cqgw 内核 + 状态页/配置；默认 `allow_lan=no`，安装向导问一次） | fpk 内 `cqgw` CLI | 应用以 root 运行（TUN/路由/iptables）；配置在 `$TRIM_PKGETC/config.json`，保留旧 config.conf 自动迁移 |
| **群晖 DSM** | `CQ-LAN-gateway-x.x.x.spk`：套件装 `cqgw`/`rawgre`，`start-stop-status` 调 `cqgw run`，配置 `/var/packages/cqlan-gateway/etc/`；DSM 7 第三方套件权限受限时用 `preinst/postinst` + 文档 SSH 提权步骤（见 §6） | SSH `install-gateway.sh` 一键安装（脚本形式与包共用） | 需 root：套件安装后执行一次 `sudo /var/packages/cqlan-gateway/target/bin/cqgw-setup`（或 SSH 里给 TUN/路由权限）；状态页默认 `http://<NAS>:8099` |
| **OpenWrt** | `cqgw` ipk/apk（内含 `install-gateway-openwrt.sh` 逻辑，自动装 `kmod-tun`/`ip-full`；fw4 用独立 zone `cqlan_gw` + forwardings，不改默认策略） | `sh install-gateway-openwrt.sh --invite ...` | root；状态页 `http://<路由器LAN>:8099`；小闪存设备可只装内核+CLI（`--no-web` 可选，后续） |
| **Linux 通用**（Debian/Ubuntu/VM/麒麟/UOS） | `.deb`（amd64/arm64）+ `install-gateway.sh` | 同脚本 | systemd `cqgw.service`；`allow_lan` 用 iptables（无则 nft）独立链/表；状态页可设 LAN 监听 |
| **Windows 网关（S3）** | 单文件 `CQ-LAN.exe`（内嵌 wintun/wintun.dll、raw socket GRE、WinNAT allow_lan、托盘窗口=状态页界面、导入 `.cqlan` 或内嵌邀请） | `CQ-LAN.exe --import/--status/--cleanup` | requireAdministrator；开机自启走计划任务；复用同一 config/status 语义；单独 Go 实现 |
| **个人客户端** | Karing（Android/Windows/macOS/Linux/iOS），订阅/二维码/一次性领取 | — | 旧 `CQ-LAN-Windows-x64.zip`（sing-box 壳+写死配置）下架 |

## 6. 群晖套件（spk）说明与 SSH 提权步骤

- 允许做套件，但 DSM 7 对第三方套件限制较多（可信来源提示、脚本运行身份）；**安装包 + 文档化的 SSH 提权**即可交付：
  1. DSM 套件中心 → 手动安装 `CQ-LAN-gateway-*.spk`（提示未知来源时确认继续）。
  2. SSH 登录 DSM（需在控制面板开启 SSH）：执行文档给出的 `sudo cqlan-gateway-setup`（脚本内部依次：确认 `/dev/net/tun` 存在、把 `cqgw`/`rawgre` 设为 root 所有且带 cap、安装 `/usr/local/etc/cqlan-gateway/config.json`、写入 `/usr/local/etc/init.d/cqlan-gateway` 或用套件 `start-stop-status`、启动服务）。
  3. 打开 `http://<NAS_IP>:8099` 状态页或套件中心查看运行状态；后续升级直接覆盖安装 spk 并保留配置。
- 若套件脚本本身可拿到 root（部分 DSM 版本允许 `preinst`/`postinst` 以 root 执行），则安装后自动完成，SSH 步骤仅作为备用；文档同时给出两种路径。

## 7. 行为细则

- **allow_lan**：默认 **关闭**；开启时对 `tunnel_cidr + routes` 的源，经 `lan_if` 出方向 MASQUERADE，FORWARD rawgre0↔lan_if 放行；关闭时 FORWARD 双向 DROP（只允许远端访问网关本机）。OpenWrt 上通过 fw4 zone `cqlan_gw` + forwardings 控制，不破坏原有防火墙。
- **route-sync**：有 `routes_url` 时每 30s（及链路建立后立即）拉取，按 rev 增删路由（`ip route replace/del ... dev rawgre0`），更新后重算 allow_lan 的 NAT 源列表；无 `routes_url` 时使用静态 `routes`。
- **探测**：`ping -c1 -W2 <target>`，默认 `hub_tun`（可达时）或 `100.100.100.1`；结果展示在状态页。
- **看门狗**：rawgre 子进程退出后退避重启（2s→30s）；配置先校验后应用；启动失败保留日志与 last_error，不影响系统原有网络。
- **清理**：停止/卸载时删除 cqgw 创建的路由、iptables 链或 nft 表/fw4 zone 配置、TUN 网卡由 rawgre 退出自动消失；不删除用户配置（除非 `--purge`）。

## 8. 待办（按顺序）

- [x] `cqgw` 网关内核（配置/邀请导入/route-sync/allow_lan/状态页/诊断/cleanup）+ 单测（2026-12-26：`internal/gateway` + `cmd/cqgw`；在干净 Debian CT 上实测：邀请导入→自动激活绑定→挑战握手→TUN→路由同步 rev 1→新增站点后 resync rev 2 自动加路由并更新 NAT→状态页/配置 API/CSRF/allow_lan 切换→诊断包脱敏；nft 规则清理与卸载通过）
- [x] 邀请带 `routes_url`（v0.8.0 起服务端生成邀请自动带上站点路由同步地址）
- [x] Linux 通用安装脚本 `scripts/install-gateway.sh`（systemd + 状态页 + allow_lan 开关；实测）
- [x] 飞牛 fpk 2.0.0（cqgw 内核、状态页经 unix socket/前缀、默认 allow_lan=no、向导可粘贴邀请或手动参数、自动激活绑定、路由同步；Debian 12 容器模拟 fnOS 环境实测，见 docs/fnos.md）
- [x] OpenWrt 网关安装脚本 `packaging/openwrt/install-gateway-openwrt.sh`（procd/fw4 zone/自动依赖）：OpenWrt 25.12.6 x86_64 VM 实测安装、激活绑定、路由同步、allow_lan 开关、卸载清理通过（见 docs/openwrt-gateway.md；修复 fw4 masq 与本地网段路由过滤）
- [x] 群晖 SPK（DSM 7.2.2 实机验证）：`packaging/synology/{build-spk.sh,cqgw-setup.sh}` + `docs/synology.md`；run-as package + 一次性 SSH root setup + 受限 sudoers 规则；安装/升级/状态页/allow_lan/套件中心启停/卸载全通过
- [ ] Linux `.deb` 打包（可选，脚本已可用）
- [x] Windows 单文件 `CQ-LAN.exe`（`cmd/cqlanwin` + `internal/winclient`，内嵌 wintun.dll）：raw socket GRE/47 + AES-GCM + RGA 设备绑定会话标签、wintun /32 + 显式路由、路由同步 + 本地重叠路由过滤、WinNAT allow_lan、状态页 Web UI/导入邀请/配置/诊断、cleanup；2026-12-26 真机实测（见 docs/windows-client.md；原生托盘未做，用本地状态页）
- [ ] 门户 `/portal` 更新：下载列表、安装说明、版本号；下架旧 Windows zip
- [ ] 旧站点（home/nas/fnos）升级并重新激活绑定；客户端版本上报到服务端后台

## 9. 2026-12-26 首轮落地记录

- 新增 `cmd/cqgw` + `internal/gateway`（config/applykv/rules/routes/web/daemon/web.html）；`cqgw import|run|status|show|set|cleanup`。
- 服务端：`invite` 增加 `routes_url`；`/admin`、`cqlan site invite` 自动带上；`rawgre` 客户端激活失败自动重试（开机网络未就绪）。
- 安装/分发：`scripts/install-gateway.sh`、`packaging/openwrt/install-gateway-openwrt.sh`、`packaging/synology/build-spk.sh`、`packaging/synology/cqgw-setup.sh`、`docs/synology.md`、Release/CI 增加 `cqgw` 构建（tar 内含 cqlan+rawgre+cqgw）。
- 实测环境：两台临时 Debian 12 CT（服务端 CT190 `--skip-vless` + 客户端 CT191，均已销毁）；验证覆盖见上。
