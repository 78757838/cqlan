# cqlan

CQ-LAN 通用异地组网：**服务端一键部署** + **Karing 终端订阅** + **rawgre 站点/Windows 高速通道**。

- **个人客户端**（手机 / 平板 / 电脑）：使用 [Karing](https://github.com/KaringX/karing) 导入本服务端生成的订阅链接（VLESS+REALITY，内置分流规则、品牌响应头、一键导入深链）。
- **网关客户端**（把所在局域网共享进虚拟局域网，统一内核 `cqgw` + 状态页/手动配置/路由同步/一次性设备绑定）：
  - OpenWrt：`packaging/openwrt/install-gateway-openwrt.sh`；管理页从 [Releases](https://github.com/78757838/cqlan/releases) 下载 `luci-app-cqlan-*.apk`（apk 系统）或 `luci-app-cqlan_*_all.ipk`（opkg 系统，均由 CI 自动构建发布），在 LuCI「系统 → 软件包 → 上传软件包…」直接上传，装完走「服务 → CQ-LAN 网关」
  - 群晖 DSM：`cqlan-gateway-<ver>.spk` + SSH 一次性初始化（`packaging/synology/`）
  - 飞牛 fnOS：`CQ-LAN-fnos-rawgrefnos-2.0.0.fpk`（应用中心手动安装，`packaging/fnos/`）
  - Linux 通用：`scripts/install-gateway.sh`
  - Windows 10/11 x64：`CQ-LAN.exe` 单文件（`cmd/cqlanwin`，内嵌 wintun.dll，GRE/47 + WinNAT allow_lan + 本地状态页）

> 状态（2026-12-27）：服务端（v0.10.0，含门户/管理后台/设备绑定/路由同步/一键部署）与各平台客户端均已落地并实测；**服务端可直接以群晖 DSM 套件、飞牛 fnOS 应用的形式安装在 24 小时开机的 NAS 上**（群晖 DSM 7.2.2 x86_64、飞牛 fnOS aarch64 实机验证）。待办见 `docs/server-todo.md`（HTTPS、旧站点升级绑定、备份/升级、流量统计等）。

## 目录

```
cmd/cqlan/            服务端管理 CLI 与常驻进程（server init / serve / user / site / migrate-legacy / apply / status）
cmd/rawgre/           rawgre 多 peer 服务端（GRE/47 + AES-256-GCM，Linux）
internal/config/      server.yaml 配置模型、校验、默认值、密钥/Token 生成
internal/invite/      .cqlan 邀请、cqlan:// 链接、专属 exe 内嵌块
internal/sub/         sing-box 订阅 JSON + Karing 响应头 + 一键导入链接
cmd/cqlan/doctor.go    cqlan doctor 部署自检
internal/web/         /sub /portal /admin /claim /api/* 服务与页面
internal/apply/       生成 rawgre-server.conf / rawgre-up.sh / sing-box config.json
internal/legacy/      解析旧 rawgre-server.conf 与 sing-box config.json（migrate-legacy）
internal/state/       state.json（路由版本、站点 token、订阅统计、设备绑定、一次性领取）
internal/gateway/     网关内核 cqgw（隧道守护/激活/路由同步/allow_lan/状态页/邀请导入）
cmd/cqgw/             网关客户端 CLI（Linux 系各平台共用）
internal/winclient/   Windows 客户端（raw GRE/47 + wintun + WinNAT + 状态页，内嵌 wintun.dll）
cmd/cqlanwin/         Windows 单文件客户端入口（CQ-LAN.exe）
internal/wintun/      wintun.dll 纯 Go 绑定
docs/                 文档（部署方式、服务端配置、邀请格式、订阅协议、各平台客户端、迁移）
packaging/systemd/    systemd 单元（cqlan.service、rawgre.service）
packaging/docker/     Dockerfile + docker-compose.yml + entrypoint（host 网络 + TUN）
packaging/openwrt/    OpenWrt 服务端一键安装 + 网关客户端安装脚本（procd + fw4 + nftables）+ CI/本地打包器 build-luci-packages.sh、build_packages.py
packaging/openwrt/luci-app-cqlan/  OpenWrt 网关客户端 LuCI 管理页（服务 → CQ-LAN 网关；menu.d/acl.d/view + install.sh + mkpkg-apk.sh + 钩子脚本）
packaging/openwrt/dist/  LuCI 后台可直接上传安装的成品包：签名 .apk（apk-tools 3）、.ipk（opkg）、公钥 cqlan.rsa.pub
packaging/synology/   群晖 DSM SPK 构建脚本（网关 cqlan-gateway + 服务端 cqlan-server）+ setup 脚本
packaging/fnos/       飞牛 fnOS fpk 源码与构建脚本（网关客户端 + 纯 Python pack-fpk.py 打包器）
packaging/nas-server/ 群晖/飞牛 服务端共用：服务控制器模板（control）+ 配置初始化 core 脚本
packaging/fnos-server/ 飞牛 fnOS 服务端应用源码（cqlanserver）
scripts/              install-server.sh 服务端一键安装；install-gateway.sh Linux 网关客户端；cqlan-route-sync.sh
probes/               S0 阶段 Windows GRE/allow_lan 验证程序
.github/workflows/    ci.yml（测试+交叉编译含 Windows）、release.yml（打 tag 自动发布多架构包 + CQ-LAN.exe + SPK）
```

## 服务端一键部署

| 部署形态 | 命令 |
|---|---|
| Debian / Ubuntu（裸机、VM、LXC 容器） | `curl -fsSL https://raw.githubusercontent.com/78757838/cqlan/main/scripts/install-server.sh \| sudo bash -s -- --domain vpn.example.com --portal-password '强口令'` |
| 云服务器 / VPS 仅 VLESS（无需 GRE/47） | 同上加 `--skip-rawgre` |
| Docker | `docker compose -f packaging/docker/docker-compose.yml up -d --build` |
| OpenWrt 路由器作服务端 | `sh packaging/openwrt/install-openwrt.sh --domain vpn.example.com`（上传到路由器执行；支持 25.12 `apk` 与旧版 `opkg`，443 被 LuCI 占用时自动改用 18443） |

安装脚本会自动下载对应架构的 `cqlan` + `rawgre`（GitHub Releases）、安装 `sing-box`、探测网卡、生成 systemd（或 procd）服务、写配置、开防火墙并启动；已有旧配置自动迁移。详见 [docs/deploy.md](docs/deploy.md)。

```bash
cqlan doctor                          # 部署自检（依赖 / 服务 / 端口 / 隧道 / 配置）
cqlan user add alice                  # 新增 Karing 个人客户端（订阅）
cqlan site add win-zhang --kind windows --lan-cidr 192.168.1.0/24 --allow-lan
cqlan site invite win-zhang --out win-zhang.cqlan
```

- 订阅：`GET /sub/<token>`（sing-box JSON，Karing 直接导入；响应头 `isp-name` / `isp-url` / `Subscription-Userinfo`）
- 门户 `GET /portal`：公开的**客户端下载与接入指引页**（Karing 各平台下载 / 本站安装包 / 三步接入流程，不含任何连接信息或密钥）；内网/VPN 访问时额外显示快捷入口。下载列表自动扫描 `portal.downloads_dir`，该目录下的 `CHANGELOG.md` 会渲染成页面「最近更新」区块（进度随发布同步）。连接信息统一在登录后的 `/admin` 管理后台生成与下载。
- 路由同步：`GET /api/routes/<site-token>`；站点侧脚本 `scripts/cqlan-route-sync.sh`（OpenWrt / NAS / Debian 通用 POSIX sh，按 rev 增量增删路由）
- 管理后台：`/admin`（用户/站点增删、禁用、轮换凭证、生成邀请与二维码；变更自动同步到 sing-box/rawgre 并重启）
- 准入加固：VLESS 服务端目的地址白名单（默认仅内网网段，`vless.allow_internet` 可关）；rawgre 校验内层源地址属于该 peer 隧道 IP/LAN；禁用/轮换用户立即生效
- **一次性设备绑定**：
  - 网关客户端（rawgre）：邀请含一次性激活码；客户端首次运行在本机生成 Ed25519 设备密钥并向 `/api/activate` 激活，服务端绑定公钥；之后每次上线做挑战-签名认证，数据帧携带服务端签发的 16 字节会话标签。其他设备拿到同一份邀请/PSK 也无法激活或上线；后台可「解绑设备 / 重发邀请」。
  - 个人客户端（Karing）：后台可「生成一次性领取链接」（`/claim/<token>`，24h 有效），确认领取后只展示一次连接信息；原设备的订阅继续可更新。Karing 侧为第三方客户端，无法做协议级设备绑定。
- 状态：`GET /api/status`

详细字段与约定见 [docs/server-config.md](docs/server-config.md)、[docs/subscription-protocol.md](docs/subscription-protocol.md)。

## 文档

| 文档 | 内容 |
|---|---|
| [docs/CHANGELOG.md](docs/CHANGELOG.md) | **版本与进度台账**（每次新进度的第 1 处落点，同时是门户「最近更新」内容源） |
| [docs/release-sync.md](docs/release-sync.md) | **进度同步流程**：版本 / 文档 / 门户页面 / GitHub 四处同步，一键脚本与校验 |
| [docs/admin-overview.md](docs/admin-overview.md) | 管理后台状态面板：服务端状态、客户端在线/延迟/设备信息、手动重启（v0.10.2） |
| [docs/deploy.md](docs/deploy.md) | 部署方式（bare/VM/CT/Docker/OpenWrt/云主机）、端口要求、`cqlan doctor`、卸载 |
| [docs/server-todo.md](docs/server-todo.md) | 服务端后续待办（HTTPS、设备绑定、流量统计、后台编辑等） |
| [docs/client-plan.md](docs/client-plan.md) | 客户端方案与落地进度（cqgw 网关内核、各平台安装包、状态页） |
| [docs/synology.md](docs/synology.md) | 群晖 DSM 网关客户端（SPK + SSH 初始化步骤，DSM 7.2.2 实机已验证） |
| [docs/synology-server.md](docs/synology-server.md) | 群晖 DSM 服务端套件 `cqlan-server`（安装/初始化/升级/卸载，DSM 7.2.2 实机验证） |
| [docs/fnos-server.md](docs/fnos-server.md) | 飞牛 fnOS 服务端应用 `cqlanserver`（fpk 安装向导/热更新/卸载，fnOS aarch64 实机验证） |
| [docs/fnos.md](docs/fnos.md) | 飞牛 fnOS 网关客户端（2.0.0 fpk，cqgw 内核） |
| [docs/openwrt-gateway.md](docs/openwrt-gateway.md) | OpenWrt 网关客户端脚本实测记录 |
| [docs/server-config.md](docs/server-config.md) | `/etc/cqlan/server.yaml` 字段与 CLI |
| [docs/invite-format.md](docs/invite-format.md) | `.cqlan` 邀请、`cqlan://` 链接、专属 exe 内嵌块 |
| [docs/subscription-protocol.md](docs/subscription-protocol.md) | `/sub`、`/portal`、`/api/routes`、LAN 上报 |
| [docs/windows-client.md](docs/windows-client.md) | Windows 单文件客户端 `CQ-LAN.exe`（实现与实测记录） |
| [docs/migration.md](docs/migration.md) | 现有 CT127 rawgre/sing-box 迁移映射 |

## 开发

需要 Go 1.22+。交叉编译示例：

```bash
go test ./...
GOOS=linux GOARCH=amd64 go build ./cmd/cqlan
GOOS=linux GOARCH=amd64 go build ./cmd/rawgre
GOOS=linux GOARCH=amd64 go build ./cmd/cqgw
GOOS=windows GOARCH=amd64 go build -o CQ-LAN.exe ./cmd/cqlanwin
# 服务端 NAS 包（需先用 GOOS=linux 编译 cqlan/rawgre 双架构，并准备 sing-box-{amd64,arm64}）
sh packaging/synology/build-server-spk.sh --version 0.10.0 --amd64-dir <amd64目录> --arm64-dir <arm64目录> --out cqlan-server-0.10.0.spk
sh packaging/fnos/build-server-fpk.sh --bin-dir <含 cqlan/rawgre/sing-box-{amd64,arm64} 的目录> --version 0.10.0 --out CQ-LAN-fnos-cqlanserver-0.10.0.fpk
# Release 发布：推送 v* tag 即触发 GitHub Actions 构建 6 架构 Linux 包、CQ-LAN.exe、网关 SPK、服务端 SPK 与 fnOS fpk 并发布
```

## 许可证

[GPL-3.0](LICENSE)。Karing 为 GPL-3.0 项目，本项目仅引用其官方发行物（未修改）；分发时保留其许可证与来源。
