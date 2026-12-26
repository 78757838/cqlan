# cqlan

CQ-LAN 通用异地组网：**服务端一键部署** + **Karing 终端订阅** + **rawgre 站点/Windows 高速通道**。

- 终端（Android / iOS / macOS / Linux 桌面）：使用 [Karing](https://github.com/KaringX/karing) 导入本服务端生成的订阅链接（VLESS+REALITY，内置分流规则、品牌响应头、一键导入深链）。
- Windows 10/11 x64：`CQ-LAN.exe` 单文件客户端（rawgre GRE/47 高速通道，支持“允许访问本地局域网”）。
- 固定站点（OpenWrt / fnOS / Synology DSM / Linux 网关）：沿用 rawgre 客户端与 `allow_lan`。

> 状态：**S0 完成**（规范/骨架 + Windows GRE/47 与 allow_lan 探针验证）；**S1 服务端已实现**（server.yaml / CLI / 订阅 / 门户 / 路由接口 / 迁移 / 安装脚本，含测试）。下一步：S2 站点 route-sync、S3 Windows 单文件客户端。

## 目录

```
cmd/cqlan/            服务端管理 CLI 与常驻进程（server init / serve / user / site / migrate-legacy / apply / status）
cmd/rawgre/           rawgre 多 peer 服务端（GRE/47 + AES-256-GCM，Linux）
internal/config/      server.yaml 配置模型、校验、默认值、密钥/Token 生成
internal/invite/      .cqlan 邀请、cqlan:// 链接、专属 exe 内嵌块
internal/sub/         sing-box 订阅 JSON + Karing 响应头 + 一键导入链接
internal/web/         /sub /portal /portal/qr /api/routes /api/status 服务与门户页面
internal/apply/       生成 rawgre-server.conf / rawgre-up.sh / sing-box config.json
internal/legacy/      解析旧 rawgre-server.conf 与 sing-box config.json（migrate-legacy）
internal/state/       /var/lib/cqlan/state.json（路由版本、站点 token、订阅统计）
internal/wintun/      wintun.dll 纯 Go 绑定（S3 客户端用）
docs/                 规范文档（服务端配置、邀请格式、订阅协议、Windows 客户端、迁移）
packaging/systemd/    systemd 单元（cqlan.service、rawgre.service）
scripts/              install-server.sh 服务端一键安装；cqlan-route-sync.sh 站点路由同步
probes/               S0 阶段 Windows GRE/allow_lan 验证程序
```

## 服务端快速开始（Debian / Ubuntu）

```bash
# 全新安装（从 GitHub Releases 下载二进制）
curl -fsSL https://raw.githubusercontent.com/78757838/cqlan/main/scripts/install-server.sh | sudo bash -s -- \
     --domain vpn.example.com --portal-url http://192.168.88.61:8088

# 已有 rawgre-server.conf + sing-box 配置的机器（零中断迁移，自动导入站点/UUID/密钥）
sudo ./scripts/install-server.sh --local-dir ./dist --domain 198712161.xyz \
     --portal-url http://192.168.88.61:8088 --local-cidr 192.168.88.0/24

cqlan user add alice                 # 新增终端用户（Karing 订阅）
cqlan site add win-zhang --kind windows --lan-cidr 192.168.1.0/24 --allow-lan
cqlan site invite win-zhang --out win-zhang.cqlan
cqlan apply --write --reload         # 写入 rawgre/sing-box 配置并平滑重启
```

- 订阅：`GET /sub/<token>`（sing-box JSON，Karing 直接导入；响应头 `isp-name` / `isp-url` / `Subscription-Userinfo`）
- 门户：`GET /portal`（各用户订阅链接、一键导入二维码、站点 `.cqlan` 邀请下载、快捷入口、站点路由同步命令）；可经路由器端口映射 + 动态域名公网访问，公网访问 `/portal*` 自动要求 Basic 认证（`cqlan portal set-password`），内网/VPN 免登录
- 路由同步：`GET /api/routes/<site-token>`；站点侧脚本 `scripts/cqlan-route-sync.sh`（OpenWrt / NAS / Debian 通用 POSIX sh，按 rev 增量增删路由）
- 管理后台：`/admin`（用户/站点增删、禁用、轮换凭证、生成邀请与二维码；变更自动同步到 sing-box/rawgre 并重启）
- 准入加固：VLESS 服务端目的地址白名单（默认仅内网网段，`vless.allow_internet` 可关）；rawgre 校验内层源地址属于该 peer 隧道 IP/LAN；禁用/轮换用户立即生效
- 状态：`GET /api/status`

详细字段与约定见 [docs/server-config.md](docs/server-config.md)、[docs/subscription-protocol.md](docs/subscription-protocol.md)。

## 文档

| 文档 | 内容 |
|---|---|
| [docs/server-config.md](docs/server-config.md) | `/etc/cqlan/server.yaml` 字段与 CLI |
| [docs/invite-format.md](docs/invite-format.md) | `.cqlan` 邀请、`cqlan://` 链接、专属 exe 内嵌块 |
| [docs/subscription-protocol.md](docs/subscription-protocol.md) | `/sub`、`/portal`、`/api/routes`、LAN 上报 |
| [docs/windows-client.md](docs/windows-client.md) | Windows 单文件客户端与 allow_lan 设计 |
| [docs/migration.md](docs/migration.md) | 现有 CT127 rawgre/sing-box 迁移映射 |

## 开发

需要 Go 1.22+。交叉编译示例：

```bash
go test ./...
GOOS=linux GOARCH=amd64 go build ./cmd/cqlan
GOOS=linux GOARCH=amd64 go build ./cmd/rawgre
GOOS=windows GOARCH=amd64 go build ./cmd/cqlan-win   # S3
```

## 许可证

[GPL-3.0](LICENSE)。Karing 为 GPL-3.0 项目，本项目仅引用其官方发行物（未修改）；分发时保留其许可证与来源。
