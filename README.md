# cqlan

CQ-LAN 通用异地组网：**服务端一键部署** + **Karing 终端订阅** + **rawgre 站点/Windows 高速通道**。

- 终端（Android / iOS / macOS / Linux 桌面）：使用 [Karing](https://github.com/KaringX/karing) 导入本服务端生成的订阅链接（VLESS+REALITY，内置分流规则、品牌响应头、一键导入深链）。
- Windows 10/11 x64：`CQ-LAN.exe` 单文件客户端（rawgre GRE/47 高速通道，支持“允许访问本地局域网”）。
- 固定站点（OpenWrt / fnOS / Synology DSM / Linux 网关）：沿用 rawgre 客户端与 `allow_lan`。

> 状态：**S0 完成**（规范/骨架 + Windows GRE/47 与 allow_lan 探针验证）；S1 服务端实现中。

## 目录

```
cmd/cqlan/            服务端管理 CLI 与守护进程（server init/user/site/invite/portal/...）
internal/             核心包：config / invite / rawgre / sub / portal / routes / status
docs/                 规范文档（服务端配置、邀请格式、订阅协议、Windows 客户端、迁移）
packaging/            打包脚本与产物清单（deb/rpm/ipk/apk/zip/tar）
scripts/              一键安装脚本（服务端、站点）
```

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
GOOS=linux GOARCH=amd64 go build ./cmd/cqlan
GOOS=windows GOARCH=amd64 go build ./cmd/cqlan-win   # S3
```

## 许可证

[GPL-3.0](LICENSE)。Karing 为 GPL-3.0 项目，本项目仅引用其官方发行物（未修改）；分发时保留其许可证与来源。
