# Windows 单文件客户端 `CQ-LAN.exe`

单文件 Go 程序（`cmd/cqlanwin` + `internal/winclient`，amd64，约 6.6 MB），内嵌 `wintun.dll`（0.14，纯 Go 绑定 `internal/wintun`）与可选的「专属 exe」邀请块（`CQLANEMB1` 尾部结构，见 `docs/invite-format.md`）。无需安装、无外部依赖；需要管理员权限（原始套接字 GRE/47、Wintun 网卡、netsh/WinNAT）。

## 1. 形态

- **连接方式**：管理员 `socket(AF_INET, SOCK_RAW, 47)` + `IP_HDRINCL` 直接收发 GRE（协议 47），AES-256-GCM（与 rawgre / 其它网关客户端同一协议：RGW1/RGK1、RGA0–RGA3 设备绑定挑战、RGW2/RGK2 会话标签）；不依赖 WinDivert/系统代理。
- **虚拟网卡**：Wintun 网卡 `CQ-LAN`，地址为 **/32**（`tunnel_ip` 的主机地址），显式路由（`routes` + `tunnel_cidr`，metric 5）走 `CQ-LAN`；退出/cleanup 时移除。
- **自动跳过本机局域网重叠路由**：服务端下发或静态配置中任何覆盖本机非隧道网卡 IP 的网段（例如服务端/其他站点的同网段 LAN）不会安装，避免劫持本机网络。
- **设备绑定**：首次启动自动生成 Ed25519 设备密钥（`device.key`），用邀请里的激活码调用 `/api/activate` 绑定；随后自动完成 RGA 挑战应答并启用 RGW2/RGK2 会话标签。解绑后重新导入新邀请即可。
- **路由同步**：邀请带 `routes_url` 时每 30 秒（及启动、手动 resync）拉取服务端路由列表并增量应用到 `CQ-LAN`。
- **allow_lan（默认关闭）**：开启后检测本机局域网网卡/IP（或 `lan_if`/`lan_ip` 指定），用 **WinNAT**（每个源网段一条 `New-NetNat`，源=隧道网段+已下发路由）+ 接口 `forwarding/weakhostreceive/weakhostsend` + `IPEnableRouter=1` 实现局域网共享；关闭/cleanup 时全部撤销。
- **状态页（Web UI）**：守护进程内置 `http://127.0.0.1:8099/`（可配 `web.listen` / `web.password`，仅本机/内网来源可访问），`run` 默认自动打开浏览器；页面提供连接状态、激活/会话标签、路由/探测/日志、**导入邀请**、手动修改全部配置并应用、重新同步路由、下载脱敏诊断包。Windows 原生托盘图标尚未实现（当前用本地状态页代替）。
- **专属 exe**：`cqlan site invite <name> --embed --template CQ-LAN.exe` 生成的带邀请 exe 首次运行且无配置时自动导入内嵌邀请。

## 2. 用法

```text
CQ-LAN.exe import FILE.cqlan | --link cqlan://v1/... [--config FILE]
CQ-LAN.exe run    [--config FILE] [--no-browser]     # 前台运行（连接 + 状态页）
CQ-LAN.exe status [--json] [--config FILE]
CQ-LAN.exe show   [--json] [--config FILE]
CQ-LAN.exe set    [--config FILE] key=value ...
CQ-LAN.exe cleanup [--config FILE]
CQ-LAN.exe selftest
CQ-LAN.exe version
```

默认配置目录 `%ProgramData%\CQ-LAN\`（`config.json`、`device.key`、`device.key.activated`、`rawgre.key`、`status.json`、`routes.state.json`、`gateway.log`、解压出的 `wintun.dll`）；可用 `--config` 或环境变量 `CQLANWIN_CONFIG` 覆盖。`config.json` 字段与 Linux 网关内核 `cqgw` 兼容。

## 3. 实测记录（2026-12-26，Windows 10 Pro 22H2，管理员权限，临时站点 `wintest`）

- 构建：`GOOS=windows GOARCH=amd64 go build ./cmd/cqlanwin` → 6.6 MB 单文件（内嵌 wintun.dll，sha256 `e5da8447…dafce`）；`selftest` 正常。
- 邀请导入（`.cqlan`）→ `run`：内嵌 DLL 释放并加载 wintun；`CQ-LAN` 网卡 `/32` 地址与显式路由生效；自动激活（`device.key.activated`，服务端 `site_devices.wintest.pubkey` 已绑定）；RGA 挑战应答通过（`session_tagged: true`）；路由同步 `来源 sync, rev 23`，自动忽略覆盖本机 LAN 的 `192.168.200.0/24`。
- 数据面：Windows 经隧道 ping `192.168.9.100`、`192.168.88.61`、`192.168.201.30` 全部通（16ms/7ms/12ms 级），`curl http://192.168.88.61:8088/healthz` 返回正常；状态页探测 `100.100.100.1` 6ms；状态页 `http://127.0.0.1:8099/` 正常。
- allow_lan：通过状态页 API 开启（`lan_cidrs=192.168.200.0/24`）→ 自动识别网卡「以太网」/`192.168.200.161`，`Get-NetNat` 出现 `CQLAN-100_100_100_0_24`、`CQLAN-192_168_88_0_24`、`CQLAN-192_168_9_100_32` 等对象；关闭后 `Get-NetNat` 数量归 0，`lan_if/lan_ip` 清空。
- 清理：`cleanup` 移除全部 `CQ-LAN` 路由、WinNAT、接口转发、注册表 `IPEnableRouter` 与防火墙规则；临时站点已删除。
- 已知限制/注意：
  - 无原生托盘/桌面窗口（用本地状态页代替；`run` 默认打开浏览器）。
  - 网络中存在 DNS 拦截/假 IP（198.18/15）时，域名解析可能得到假 IP；客户端优先用自带 UDP A 查询（`dns_resolver`，默认 223.5.5.5），若仍被拦截可把 `server` 直接填为服务端公网 IP。
  - 系统若启用第三方 TUN 代理且会劫持 198.18/15，请对该代理放行服务端 IP 的 proto 47；家用路由器对 GRE/47 的 NAT 透传会影响「外网服务器 + NAT 后 Windows」场景（本次实测经可达 192.168.88.61 的路径验证数据面）。
  - 修改 `server/key/tunnel_ip/mtu/keepalive` 等身份字段后需重启客户端生效（状态页会提示）。
