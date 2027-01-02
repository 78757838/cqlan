# CQ-LAN 版本与进度台账

用户要求（2027-01-02）：**每次有新进度都要留好版本，相应的文档、`http://192.168.88.61:8088/portal` 页面、GitHub 都要同步更新**。本文件是第 1 处（版本），其余三处见 [release-sync.md](release-sync.md)。

- 条目由 `H:/tools/cq-lan/scripts/sync_progress.py` 自动追加，最新在最上；`<!-- SYNC:ENTRIES -->` 为插入锚点，勿删（脚本只匹配独立成行的锚点）。
- 版本号规则：正式版本 `vX.Y.Z`（打 tag 触发 `.github/workflows/release.yml` 自动出包）；LuCI 包构建版本 `<版本>-r1`；滚动预发布 `luci-app-latest` 始终对应 main 最新构建。
- 门户页面的「最近更新」区块直接渲染本文件（`CHANGELOG.md` 同步到 `CT127:/var/lib/cqlan/downloads/`），因此本文件同时是页面内容源。

<!-- SYNC:ENTRIES -->

## v0.10.2（2027-01-02）

- 进度：管理后台 `http://192.168.88.61:8088/admin` 新增「服务端状态」「客户端在线状态」「个人客户端活跃记录」三个区块，并支持**手动重启服务端**。
- 实现：`internal/web/overview.go` 新增 `GET /admin/api/overview`（服务端运行指标 + 各客户端在线/延迟/设备信息）与 `POST /admin/api/restart`（session + CSRF 保护，先响应后异步重启）；`admin.html` 状态面板 10 秒自动轮询；`disk_unix.go` / `disk_other.go` 跨平台磁盘统计；`overview_test.go` 覆盖 ping 解析、鉴权、API 与重启派发。
- 数据来源：在线状态与 RTT 由服务端对各站点隧道 IP 发起 ICMP 探测（GRE 无连接状态表可读），结果缓存 8 秒；指标取 `/proc`、`systemctl is-active`、`statfs` 与 `state.json`。
- 实机：`go test ./...` / `gofmt` / `go vet` 全通过；CT127 部署 v0.10.2（备份 `cqlan.v0101.bak`），页面 17 项指标、3 行站点表，实测 `home-200.254` 5.35ms、`nas` 12.70ms 在线，`fnos` 离线 100% 丢包；无 CSRF 的重启请求返回 403。
- 文档：[admin-overview.md](admin-overview.md)。
- 同步：文档 / 门户页面 / GitHub Release。

## v0.10.1（2027-01-02）

- 进度：门户页显示最近更新 + 版本/文档/页面/GitHub 四处同步机制
- 提交：`4da7a31`（tag `v0.10.1`，基线 `5ee3be6`）；收尾文档同步提交 `2496d448`
- 同步：文档 / 门户页面 / GitHub Release（14 资产）/ 滚动预发布 `luci-app-latest`
- 更新（2027-01-02）：生产 CT127 服务端由 **v0.9.0 升级到 v0.10.1**（`/usr/local/bin/cqlan`，备份 `cqlan.v090.bak`），门户页脚显示 `v0.10.1` 且「最近更新」区块生效；新增 `scripts/ct127_upgrade.py`（预检断言 → 原子替换 → 重启验证 → 失败自动回滚）；`healthz`、`rawgre`、`rawgre0` 流量均正常。

## v0.10.0-r1（2027-01-02，LuCI 包构建版，非独立 tag）

- 提交：`67a769c` LuCI 管理页（服务 → CQ-LAN 网关）、`3849ef5` 签名 `.apk` / `.ipk` 成品包、`5ee3be6` CI 自动打包并发布到 Releases。
- 包：`luci-app-cqlan-0.10.0-r1.apk`（apk-tools 3 v3 ADB，RSA-SHA256 签名，noarch，依赖 luci-base）、`luci-app-cqlan_0.10.0-r1_all.ipk`（opkg）、`cqlan.rsa.pub`、`SHA256SUMS`。
- GitHub：`v0.10.0` Release 补传 4 个资产（共 14）；滚动预发布 `luci-app-latest` 由 CI 维护（4 资产）；Secret `CQLAN_APK_SIGN_KEY` 已配置，run `53289246176` attempt 2 通过。
- 实机：家用 OpenWrt（200.254）经 LuCI「系统 → 软件包 → 上传软件包…」安装成功，`apk verify OK`、`apk del` 干净卸载；`web.listen=127.0.0.1:8099`，`cqgw status` connected。
- 文档：[openwrt-gateway.md](openwrt-gateway.md)「LuCI 管理页面」节。

## v0.10.0（2026-12-27，tag `a2063d1`）

- 服务端能力：订阅门户 `/portal` + 管理后台 `/admin` + 一次性设备绑定 + 路由同步 + `cqlan doctor`；可部署在群晖 DSM（`cqlan-server` SPK）与飞牛 fnOS（`cqlanserver` fpk）上。
- Release 资产：6 架构 Linux tar.gz、`CQ-LAN.exe`、`cqlan-gateway-0.10.0.spk`、`cqlan-server-0.10.0.spk`、`CQ-LAN-fnos-cqlanserver-0.10.0.fpk`、`SHA256SUMS`；2027-01-02 追加 LuCI 包与公钥后共 14 个。
- 实机：群晖 DSM 7.2.2（88.200 x86_64）与飞牛 fnOS（200.213 aarch64）安装/引导/激活绑定/订阅/隧道/启停/卸载通过，文档 [synology-server.md](synology-server.md)、[fnos-server.md](fnos-server.md)。

## v0.9.0（2026-12-26，tag `0144f32`）

- Windows 单文件客户端 `CQ-LAN.exe`（wintun + raw GRE/47 + WinNAT allow_lan + 本地状态页）、fnOS 2.0 fpk、群晖 SPK 0.9.0 构建产物；release workflow 开始构建 CQ-LAN.exe 与 SPK。

## v0.8.0（2026-12-26，tag `2e6914d`）

- 网关内核 `cqgw`（激活绑定、路由同步、allow_lan、状态/配置页）、邀请 `routes_url`、rawgre 激活重试；Linux / OpenWrt / Synology 打包与文档。

## v0.7.x（2026-12-26）

- `v0.7.2` `0eabfab`：doctor 匹配 /32 主机路由。
- `v0.7.1` `21ec7dd`：OpenWrt 服务端 apk/opkg、443→18443、state_path 持久化、nft 幂等修复、doctor 监听者检查。
- `v0.7.0` `352f465`：部署体系（release workflow、systemd 安装脚本重写、doctor/config、Docker、OpenWrt 服务端、可移植 rawgre-up）。
