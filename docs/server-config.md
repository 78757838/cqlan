# 服务端配置 `server.yaml` 规格（v1）

位置：`/etc/cqlan/server.yaml`，权限 `0600`，属主 root。由 `cqlan server init` 生成，`cqlan` 命令维护，也可手工编辑后再执行 `cqlan apply`。

## 字段

```yaml
version: 1

# rawgre 隧道网段（站点与 Windows peer 的隧道 IP 从此分配）
tunnel_cidr: 100.100.100.0/24

rawgre:
  enabled: true
  listen: 0.0.0.0          # 预留
  keepalive: 10s
  mtu: 1400
  # 旧版兼容：/etc/rawgre-server.conf 由 cqlan migrate-legacy 导入为 sites

vless:
  enabled: true
  listen: 0.0.0.0:443      # 对外端口（可经路由器 DNAT 到本机 443）
  public_port: 443         # 写入订阅的端口
  sni: www.apple.com
  fingerprint: chrome
  flow: xtls-rprx-vision
  # reality 私钥/公钥/short_id 由 cqlan server init 生成；文件位于 /etc/cqlan/reality.key

dns:                       # 写入订阅：远端域名解析直连；虚拟内网域名可选内部 DNS
  direct: 223.5.5.5
  # internal: 100.100.100.1   # 预留

branding:
  name: CQ-LAN 校园         # 写入订阅响应头 isp-name 与节点分组名
  url: https://cqiot.cc     # isp-url
  faq: https://cqiot.cc/cqlan/help   # isp-faq（可选）

users:                     # Karing/VLESS 终端用户
  - name: alice
    uuid: 00000000-0000-0000-0000-000000000000   # 自动生成
    token: <16~32 位 URL-safe>                   # 订阅 token，可轮换
    routes: []             # 覆盖默认：默认 = 现有内网 CIDR + 所有 sites lan_cidrs + tunnel_cidr
    expires: null          # RFC3339 或 null
    quota_bytes: 0         # 0=不限
    disabled: false
    remark: ""

sites:                     # rawgre peer：固定站点 + Windows 客户端
  - name: home
    kind: site             # site | windows
    tunnel_ip: 100.100.100.10
    key_file: /etc/cqlan/keys/home.key   # 64 位 hex PSK，0600
    allow_lan: true        # 是否允许它作为本地 LAN 网关（写入邀请/订阅）
    lan_cidrs: [192.168.200.0/24]
    routes: [192.168.88.0/24, 192.168.9.100/32, 192.168.201.0/24, 100.100.100.0/24]
    disabled: false
    remark: ""
  - name: win-zhang
    kind: windows
    tunnel_ip: 100.100.100.13
    key_file: /etc/cqlan/keys/win-zhang.key
    allow_lan: true
    lan_cidrs: [192.168.22.0/24]     # 可由客户端上报后自动写入
    routes: [192.168.200.0/24, 192.168.88.0/24, 192.168.9.100/32, 192.168.201.0/24, 100.100.100.0/24]
```

## 默认值 / 约定

- `tunnel_cidr` 默认 `100.100.100.0/24`，服务端占 `.1`；新 peer 从 `.10` 起顺序分配（`.
  10` 可能已被旧站点占用，分配时跳过已用地址）。
- 内建（固定）站点：`home`（192.168.200.0/24）、`nas`（192.168.9.100/32）、`88`/`site` 或其他 site 的 LAN 由 `lan_cidrs` 声明；
  `lan_cidrs` 也用于：服务端路由（`ip route replace <cidr> dev rawgre0`）、其他客户端邀请的 `routes`、Karing 订阅的分流规则。
- `routes` 是本 peer 需要访问的远端网段；服务端生成邀请时若为空，自动填入“除自身 `lan_cidrs` 外的全部已登记内网网段 + tunnel_cidr”。
- 状态/密钥文件：`/etc/cqlan/keys/<name>.key`（`0600`）、`/etc/cqlan/reality.key`（`0600`）、
  `/var/lib/cqlan/state.json`（运行态：learned endpoint、流量、订阅 token 统计等）。
- 禁止把真实 `server.yaml`、密钥、token 提交到仓库或写入日志。

## CLI

```
cqlan server init [--domain <公网域名/IP>]        # 生成配置、密钥、目录
cqlan apply                                       # 校验并热应用配置（重载订阅/路由/rawgre）
cqlan status [--json]                             # 服务、peer、endpoint、路由、订阅统计
cqlan user add <name> [--expires 2026-12-31] [--quota 0]
cqlan user sub <name>                             # 打印订阅 URL / cqlan:// 及二维码（终端 ASCII 或 PNG）
cqlan user disable|enable <name>
cqlan user rotate <name>                          # 轮换 UUID 与 token
cqlan user rm <name>
cqlan site add <name> --lan-cidr 192.168.22.0/24 --kind windows|site [--tunnel-ip .13] [--allow-lan=true]
cqlan site rm <name>
cqlan site list
cqlan site set-lan <name> <cidr[,cidr...]>        # 客户端上报/手工固定 LAN 网段
cqlan site invite <name> [--kind windows|site] [--embed] [--qr]
cqlan migrate-legacy [--rawgre /etc/rawgre-server.conf] [--singbox /etc/sing-box/config.json]
cqlan portal set-password [--user admin] [--password pw]   # 公网访问门户口令（Basic auth）；省略 --password 自动生成
cqlan portal clear-password                                # 清除口令（恢复仅内网/VPN 可访问）
cqlan portal set-links --link "群晖 NAS=https://192.168.9.100:5001" [--link ...]   # 门户快捷入口
cqlan portal show                                          # 显示门户 URL、口令状态与快捷入口
```

### portal 配置字段

```yaml
portal:
  listen: 0.0.0.0:8088
  downloads_dir: /var/lib/cqlan/downloads    # 挂载到 /downloads/（Karing APK、客户端 zip 等）
  username: admin                            # 公网访问 Basic auth 用户名
  password_sha256: <hex>                     # 口令 sha256；为空则仅内网/VPN 可访问门户
  quick_links:                               # 门户「快捷入口」卡片
    - {name: "群晖 NAS", url: "https://192.168.9.100:5001"}
```

- `/portal` 门户是对外公开的**客户端下载与接入指引页**（不显示任何订阅/二维码/邀请等连接信息）；`/api/status` 对非内网来源仍要求 Basic 认证。
- `/api/activate`（公开，token 保护）：网关客户端一次性设备激活，`POST {"token":"<activation_token>","pubkey":"<base64url Ed25519 公钥>"}`；每个激活码只能用一次，成功后站点绑定该设备公钥；rawgre 服务端对已绑定站点强制挑战-签名认证 + 会话标签数据帧（`-state /var/lib/cqlan/state.json`，默认已开启）。
- `/claim/<token>`（公开，一次性）：个人客户端领取链接；GET 只显示确认页，POST 才消耗并展示订阅链接/二维码，之后链接返回 410；有效期 24h，后台可重新生成。
- `/admin` 网页管理后台：管理员用门户口令登录（会话 Cookie，12 小时），支持个人客户端（Karing）与网关客户端（路由器/NAS/飞牛/Windows）的增删/禁用/轮换/删除、邀请与二维码生成、路由 token 轮换；写操作带 CSRF 校验，成功后自动 `apply` 并重启对应服务。`/admin` 不受内网来源限制（任何来源都必须登录）。
- `cqlan serve` 为常驻进程，提供 `/sub/*`、`/portal`、`/api/*`、`/admin`。默认监听 `0.0.0.0:8088`；如经路由器端口映射暴露到公网（如 `198712161.xyz:18088 -> 88.61:8088`），
  `/portal*`、`/api/status` 对非内网来源强制要求 HTTP Basic 认证（`portal.username` + `portal.password_sha256`，用 `cqlan portal set-password` 设置）；
  未设置口令时公网只能访问 `/sub/<token>`、`/api/routes/<site-token>`、`/healthz`、`/downloads/*`。
- 修改配置可用 `cqlan apply`：热更新订阅与路由；需要重启 sing-box/rawgre 时会自行平滑重启。

### 运行状态文件

- `state_path`（顶层字段，可选）：`state.json` 位置。默认 `/var/lib/cqlan/state.json`（或与配置文件同目录当 `--config` 指向非默认路径时）。
- OpenWrt 的 `/var` 是 tmpfs，安装脚本会写入 `state_path: /etc/cqlan/state.json`，保证站点 token、一次性领取、设备绑定在重启后不丢；`rawgre -state` 与 `cqlan` 均读取该路径。
- 可用 `cqlan config get state_path` / `cqlan config set state_path /path/state.json` 查看与修改。
