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
cqlan portal [--listen 127.0.0.1:8088]            # 可选：门户服务（或由 cqlan serve 内置）
```

- `cqlan serve` 为常驻进程，提供 `/sub/*`、`/portal`、`/api/*`（仅监听内网地址，公网仅暴露 VLESS 443/rawgre 47）。
- 修改配置可用 `cqlan apply`：热更新订阅与路由；需要重启 sing-box/rawgre 时会自行平滑重启。
