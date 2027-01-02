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


---

## 家用 OpenWrt 实机测试（2026-12-30，rtl9617c / OpenWrt 0.9.2-beta）

环境：重庆电信家用宽带后的主路由 `192.168.200.254`（`rtl9617c/generic`，aarch64_cortex-a55，kernel 6.18.55，apk 包管理，`OpenWrt 0.9.2-beta r0-79bc56c`，旁挂 OpenClash fake-ip），站点 `home-200.254`（tunnel `100.100.100.10/24`，服务端 CT127 v0.9.0，网关客户端 v0.10.0 arm64）。测试时间 2026-12-30 22:30–23:10（北京时间）。

### 迁移与安装（通过）

- 原环境是 legacy rawgre：`/usr/bin/rawgre` + `/etc/init.d/rawgre`（S96 自启 + 写死 3 条静态路由，无设备绑定）。
- 迁移清理：`/etc/init.d/rawgre stop && disable` 并移走脚本（旧脚本 `start()` 里有 `pkill rawgre`，会杀掉新 cqgw 的隧道进程）；删除 `firewall.rawgre` zone 与两条 forwarding；旧 route-sync cron 一并清掉（旧 token 已作废返回 403）。
- 离线安装：GitHub 直连约 12 KB/s，经 `gh-proxy.com` 镜像取回 `cqlan-v0.10.0-linux-arm64.tar.gz` 缓存到路由器后
  `sh install-openwrt.sh --local-dir /tmp/cqtest --invite home.cqlan --allow-lan`：
  - `apk --print-arch` = aarch64 → 映射 arm64，正确；脚本未用到本机缺失的 `base64`/`pkill`。
  - 生成 `/usr/bin/cqgw`、`/usr/bin/rawgre`、`/etc/init.d/cqgw`（S92 procd respawn + respawn 3600/5）、`/etc/cqlan-gateway/…`，`S92cqgw`/`K10cqgw` 自启链接正确。
  - 首次启动一次激活成功（`device.key.activated`，后台显示绑定于 2026-12-30T14:40:56Z），隧道建立后探测 `100.100.100.1` 5.8 ms，`rawgre0` 双向收发。
- 两处需补的配置（导入后 status 的 `lan_if`/`lan_ip` 为空，`firewall_backend` 为空，allow_lan 规则未落地）：
  - `cqgw set lan_if=br-lan lan_ip=192.168.200.254 srcif=pppoe-wan` 并重载后：`firewall_backend=fw4`，uci 生成 `cqlan_gw` zone（`masq=1`）+ `cqlan_gw→lan` forwarding，nft 出现 18 条 cqlan 规则。
  - `/etc/hosts` 固定 `27.10.95.55 198712161.xyz`（否则 cqgw 走系统 DNS 拿到 OpenClash fake-ip `198.18.3.30`，路由同步/激活偶发 10 s 超时）。
- 隧道恢复后从网关访问内网全部可达：`192.168.88.254:80` 200、`192.168.88.200:5001`(DSM) 200、`192.168.88.3:8006`(PVE) 301、`192.168.201.30:5666`(fnOS) 200；路由同步 `来源 sync, rev 29`。

### 发现的服务端问题（阻断在用的一环，已临时规避）

- 现象：网关激活绑定后 `/api/routes/<token>` 一律 403（新邀请里的 token 和之前的旧 token 都 403），后台页面显示 token 正常；同时网关 `rawgre0` RX 恒 0、服务端对 GRE 无任何回包。
- 原因：服务端 `state.json` 磁盘版落后于内存（`site_tokens` 与新 `site_devices` 绑定不在盘上 / 被旧数据覆盖）。
  - `Store.SiteByToken()` 每次都 `reloadLocked()` 读盘 → 找不到 token → 403；
  - rawgre 服务端每 3 s 读 `state.json` 的 `site_devices` → 看不到新绑定 → 绑定站点把新客户端的设备签名帧静默丢弃（未回挑战包）。
- 规避：后台对该站点点一次「轮换路由 token」（`RotateSiteToken` = reload + `saveLocked`，把内存整份写盘）→ 新 token 立即 200；约 3 s 内服务端 rawgre 加载到设备绑定，隧道随即建立。原因为服务端 `state.json` 多进程互写/落盘一致性，待修。

### 重启自恢复测试（未通过，阻断在服务端）

- 2026-12-30 22:56 重启路由器（`reboot`）。
- 重启后客户端侧全部正常：`cqgw`（S92）与 `rawgre` 自启、配置/设备密钥/激活状态保留、`lan_if=br-lan` 与 fw4 规则自动重放、路由同步成功（`来源 sync, rev 29`，4 条路由均下表）。
- 但隧道未重建：`rawgre0` RX 恒 0；客户端每 10 s 发设备认证请求，`tcpdump -i pppoe-wan "host 27.10.95.55"` 只有出向 GRE（`123.145.x.x → 27.10.95.55`），服务端零回包；`ping 100.100.100.1` / `192.168.88.254` 全丢包。
- 已排除：
  - PPPoE 重拨换 IP（`123.145.227.193` → `123.145.208.138` → `123.145.81.60`）无效；
  - 后台触发服务端 rawgre 重启（改 LAN 网段使 `rawgre-server.conf` 变化，后台回显「rawgre: 已更新站点并重启（隧道瞬断数秒）」）无效；
  - `/api/routes` 始终 200（该 token 落盘正常）。
- 初步结论（23:15）：OpenWrt 网关端自启、配置持久化、fw4 规则重放、路由同步均已通过；重启后隧道重建失败。

### 后续排查与恢复（23:18，补充）

- 登录服务端宿主：PVE 主机 `r720xd`（`192.168.88.3`）→ CT 127（hostname `speedtest`，`192.168.88.61`，网关 `192.168.88.254`）内运行 `rawgre.service`（`/usr/local/bin/rawgre -mode server -iface rawgre0 -srcif eth0 -peers-config /etc/rawgre-server.conf -keepalive 10s -v`）、`cqlan serve`、`sing-box`。
- 服务端日志：
  - `15:08:28 UTC` 服务端 rawgre 被后台操作重启，`outer src 0.0.0.0 -> 192.168.88.61`，`peers=3`；
  - `15:09–15:17` `stats ... home-200.254=0.0.0.0`（**服务端完全没收到 home 的 GRE 包**）；
  - `15:18:03` 起开始收到：先一条 `peer home-200.254: drop frame with bad session tag from 192.168.88.254`，随后每约 10 s `server peer home-200.254 device authenticated from 192.168.88.254`，`15:18:28` `stats in=2 out=2`，隧道恢复。
- 服务端看到的 home 外层源地址是 **192.168.88.254**（88 侧 OpenWrt 网关对发往 CT 127 的 proto 47 做了 NAT/masquerade）；`/api/routes` 请求来源同样是 192.168.88.254。
- 23:18 恢复后复测：家庭网关 `探测 100.100.100.1 = 6.1 ms`、`路由 sync rev 32`；从路由器访问 `88.254:80=200`、`88.200:5001=200`、`88.3:8006=301`、`201.30:5666=200`；`rawgre0` RX 持续增长（20 s +942 B），稳定。
- 修正后的结论：
  - OpenWrt 网关端重启自恢复能力本身 OK（自启、配置/密钥保持、fw4 规则重放、路由同步全自动）；
  - 重启后约 21 分钟不通分两段：① 服务端 `state.json` 落盘不一致导致绑定/token 失效（已在上文记录，待服务端修复）；② 服务端 rawgre 重启后的约 10 分钟里收不到 home 的 GRE（`15:08:28`→`15:18:03`），疑似 88 侧 OpenWrt（`192.168.88.254`）对 proto 47 的 conntrack/NAT 旧条目未失效（generic protocol 超时），建议对 proto 47 做 `notrack`/无状态转发，或服务端 rawgre 重启时清相关 conntrack 条目；此条未最终证实，待服务端继续验证。

---

## LuCI 管理页面（2027-01-02，家用 OpenWrt 0.9.2-beta 实机）

`packaging/openwrt/luci-app-cqlan/` 给 OpenWrt 网关客户端加一个原生 LuCI 页（菜单「服务 → CQ-LAN 网关」），替代独立的 `http://<路由器>:8099` 端口入口。页面用 LuCI 现代 JS 视图，经 rpcd `file.exec` 调 `cqgw` CLI（不新增守护进程、不新开端口）。

### 安装

把 `packaging/openwrt/luci-app-cqlan/` 整个目录拷到路由器（如 `/tmp/luci-app-cqlan`），登录后执行：

```sh
sh /tmp/luci-app-cqlan/install.sh              # 安装/更新
sh /tmp/luci-app-cqlan/install.sh --uninstall  # 卸载（保留 cqgw 与配置）
sh /tmp/luci-app-cqlan/install.sh --keep-web   # 不改内置状态页监听
```

安装脚本会：
1. 复制 3 个文件：`/usr/share/luci/menu.d/luci-app-cqlan.json`、`/usr/share/rpcd/acl.d/luci-app-cqlan.json`、`/www/luci-static/resources/view/cqlan/index.js`；
2. 清 `/tmp/luci-modulecache` 与 `/tmp/luci-indexcache*`，重启 rpcd、reload uhttpd；
3. 默认把 `web.listen` 改成 `127.0.0.1:8099` 并重启 cqgw —— 8099 不再对局域网开放，统一从 LuCI（80/443）进入。

### 安装包（LuCI 后台直接上传）

成品包可直接从 [GitHub Releases](https://github.com/78757838/cqlan/releases) 下载（v0.10.0 及其后每个版本 tag 都附带），另有滚动预发布 `luci-app-latest` 始终提供 main 分支最新构建；仓库内 `packaging/openwrt/dist/` 是本地重新构建的输出目录。装完即在「服务」菜单出现 CQ-LAN 网关，不需要 SSH、不需要记 `:8099` 端口：

| 文件 | 适用固件 | 格式 |
|---|---|---|
| `luci-app-cqlan-0.10.0-r1.apk` | OpenWrt 24.10+/25.12（`apk` 包管理器，apk-tools 3） | v3 ADB 容器，RSA-SHA256 签名，`arch=noarch`，依赖 `luci-base` |
| `luci-app-cqlan_0.10.0-r1_all.ipk` | 旧版 OpenWrt（`opkg`） | ar 归档（debian-binary / control.tar.gz / data.tar.gz），`Architecture=all` |
| `cqlan.rsa.pub` | apk 系统 | CQ-LAN 包签名公钥（可公开） |

**安装步骤**：LuCI →「系统 → 软件包」→「上传软件包…」→ 选对应文件 →「上传」→「安装」→「关闭」。实测（家用 OpenWrt 0.9.2-beta / apk 3.0.5）后台输出：

```
apk add /tmp/upload.apk
(1/1) Installing luci-app-cqlan (0.10.0-r1)
Executing luci-app-cqlan-0.10.0-r1.post-install
* CQ-LAN LuCI app installed (Services > CQ-LAN)
OK: 94.3 MiB in 385 packages
```

**一次性前提**：apk 会校验签名，`cqlan.rsa.pub` 必须放在路由器 `/etc/apk/keys/`（文件名随意）；`packaging/openwrt/install-gateway-openwrt.sh` 在 apk 系统上会自动写入。没有公钥时后台上传会报 `UNTRUSTED signature`。旧版 opkg 不校验签名，`.ipk` 可直接上传安装。

包内即上述 3 个文件 + post-install / pre-deinstall 钩子（清 LuCI 缓存、把 `web.listen` 收回环、reload uhttpd、异步重启 rpcd——同步重启会杀掉正在执行安装命令的 rpcd 会话）。

**自动构建（GitHub Actions）**

| Workflow | 触发 | 产物去向 |
|---|---|---|
| `.github/workflows/luci-packages.yml` | `main` 上 `packaging/openwrt/**` 变动、PR、`workflow_dispatch` | Actions artifact `luci-app-cqlan-packages`；`main`/手动触发时同步更新滚动预发布 `luci-app-latest` |
| `.github/workflows/release.yml` | push `v*` tag | `.apk` / `.ipk` / `cqlan.rsa.pub` 连同 `SHA256SUMS` 一起进该版本 Release |

两个 workflow 都调用 `packaging/openwrt/build-luci-packages.sh`：

```sh
sh packaging/openwrt/build-luci-packages.sh \
  --version 0.10.0-r1 --key /path/to/cqlan-apk-sign.key --out-dir dist
```

脚本做三件事：`build_packages.py` 生成 `.ipk`；用 `apk mkpkg`（优先 `--apk-bin`/本机 `apk`，否则 `alpine:edge` 容器里的 `apk-tools-static`）生成签名 `.apk`；在容器内用 `packaging/openwrt/dist/cqlan.rsa.pub` 执行 `apk verify`，并核对私钥与公钥是否匹配，不匹配直接失败，避免发布路由器不信任的包。

一次性前提：仓库 Secret `CQLAN_APK_SIGN_KEY`（Settings → Secrets and variables → Actions → Repository secrets → New repository secret）存放与 `packaging/openwrt/dist/cqlan.rsa.pub` 对应的 RSA 私钥 PEM 全文；私钥只在 CI 运行时写入 `$RUNNER_TEMP`，用完即删，绝不进仓库。缺失时 workflow 直接报错退出。

**手动重新打包**（等价命令）：

```sh
# 只要 .ipk（纯本地，不需 SDK）
python packaging/openwrt/build_packages.py --version 0.10.0-r1

# .apk（需要带 mkpkg applet 的 apk-tools 3，例如 Alpine 的 apk-tools-static 或 OpenWrt SDK 的 apk）
sh packaging/openwrt/luci-app-cqlan/mkpkg-apk.sh \
  --apk-bin /path/to/apk --key /path/to/cqlan-apk-sign.key \
  --version 0.10.0-r1 --output packaging/openwrt/dist/luci-app-cqlan-0.10.0-r1.apk
```

坑位记录：apk-tools 3 只吃 v3 ADB 容器（老式 `control.tar.gz + data.tar.gz` 拼接的 v2 包会报 `unexpected end of file` / `v2 package format error`）；`arch` 必须是 `noarch` 或 `/etc/apk/arch` 中列出的架构，写 `all` 会 `uninstallable`；`apk mkpkg` 的 `--info` 字段是单字母风格的长名（`name/version/arch/description/depends/...`），脚本用 `--script 'post-install:文件'` 传入。

### 页面内容

| 分区 | 内容 |
|---|---|
| 连接状态 | 状态徽标（已连接/连接中/未连接/已停止）、站点、服务端、隧道 IP、外层网卡、本机 LAN、allow_lan、设备激活、密钥指纹、防火墙后端、rawgre PID/重启次数、运行时长、最近错误；每 8 秒轮询 |
| 路由 | `routes_source` / rev / 同步时间、路由 chips、路由错误 |
| 连通性探测 | 目标 / 可达 / RTT / 时间 |
| 共享与网络设置 | allow_lan、lan_cidrs、srcif、lan_if、lan_ip、probe_targets、dns_resolver、mtu、keepalive、routes；保存走 `cqgw set`（差量）→ SIGHUP 重载；按钮：保存并应用、重启网关服务、重新读取 |
| 导入新邀请 | 粘贴 `cqlan://` 链接或 `.cqlan` JSON（JSON 写入 `/tmp/cqlan-invite.json`）→ `cqgw import` → `/etc/init.d/cqgw restart` |

ACL（`acl.d/luci-app-cqlan.json`）：`/usr/bin/cqgw` exec（read/write）、`/etc/init.d/cqgw` exec（write）、`/tmp/cqlan-invite.json` write（write）。

### 实测记录（2027-01-02）

- 页面渲染（Argon 主题，Edge 无头）：菜单「服务 → CQ-LAN 网关」出现，状态/路由/探测/表单正常，无 JS 报错；未登录时页面 403 属正常；
- 保存：keepalive 10s→12s（`config.json` 落盘、daemon 重载、rawgre PID 变化、状态回到已连接）→ 10s 复原；无改动时提示「没有改动」；
- 8099：改 `127.0.0.1:8099` 后 `netstat` 仅 127.0.0.1 监听，LAN 访问 `http://192.168.200.254:8099/` 失败（curl 000），LuCI 页面不受影响；
- 安装包（2027-01-02）：`apk` 签名包经 LuCI「系统 → 软件包 → 上传软件包…」实机安装成功（`apk verify` 返回 OK、`apk info --contents` 列出 3 个文件、无 JS 报错），安装后「服务 → CQ-LAN 网关」页面显示已连接；`apk del luci-app-cqlan` 可干净卸载；`.ipk` 结构已用 Python 校验（ar + control/data tar）。
- 已知缺口：cqgw 的运行日志只在内存 ring（`/api/logs`）不进 syslog，LuCI 页暂不展示日志（保留 `last_error` 与探测结果）。

## CI 自动打包 / Releases / 进度同步（2027-01-02）

- 工作流：`luci-packages.yml`（`packaging/openwrt/**` 变更、PR、`workflow_dispatch`）构建并上传 artifact，再刷新滚动预发布 `luci-app-latest`；`release.yml` 在 `v*` tag 时把 `${GITHUB_REF_NAME#v}-r1` 版本的签名 `.apk` / `.ipk` / 公钥 / `SHA256SUMS` 一起发布；`ci.yml` 扩展了 `packaging/openwrt/luci-app-cqlan/*.sh` 的 shell 语法检查。签名私钥来自 GitHub Secret `CQLAN_APK_SIGN_KEY`（用户已配置）。
- 校验结果：run `53289246176` attempt 2 成功；`luci-app-latest` 4 资产（`cqlan.rsa.pub` 451B、CI 新 `.apk` 6805B、`.ipk` 6720B、`SHA256SUMS` 274B），`sha256sum -c` 全 OK；`apk verify OK`，`apk adbdump` 显示 `arch=noarch`、`depends=luci-base`、真实 url；`v0.10.0` Release 已补传同名 4 资产（共 14 个），下载均 200。
- 真机回归（家用 OpenWrt 200.254）：先 `apk del luci-app-cqlan` 卸载本地包，再从 `luci-app-latest` 取 CI 包，经 LuCI「系统 → 软件包 → 上传软件包…」上传安装成功；安装后 `web.listen` 仍为 `127.0.0.1:8099`、`cqgw status` connected（rawgre pid 28502），LuCI 六区块正常，截图存于工作区 `_ci_luci_install.png` / `_ci_luci_page.png`。
- 进度同步规则：每次新进度需同时更新 [CHANGELOG.md](CHANGELOG.md)（版本）、本文档与工作区 README、门户 `http://192.168.88.61:8088/portal`（下载目录 + `CHANGELOG.md`「最近更新」区块）、GitHub（push + Release）。流程与一键脚本见 [release-sync.md](release-sync.md)。
