# 邀请格式（v1）：`.cqlan` / `cqlan://` / 专属 exe 内嵌块

## 1. `.cqlan`（JSON，UTF-8）

```json
{
  "schema": "cqlan/invite/v1",
  "kind": "windows",
  "name": "win-zhang",
  "server": "198712161.xyz",
  "transport": "gre",
  "tunnel_ip": "100.100.100.13/24",
  "hub_tun": "100.100.100.1",
  "key": "<64 位 hex PSK>",
  "routes": ["192.168.200.0/24", "192.168.88.0/24", "192.168.9.100/32", "192.168.201.0/24", "100.100.100.0/24"],
  "dns_resolver": "223.5.5.5",
  "mtu": 1400,
  "keepalive": "10s",
  "allow_lan": true,
  "lan_cidrs": ["192.168.22.0/24"],
  "issued_at": "2026-12-25T23:59:00+08:00"
}
```

| 字段 | 说明 |
|---|---|
| `schema` | 固定 `cqlan/invite/v1` |
| `kind` | `windows` / `site`（影响客户端默认 UI 与行为） |
| `name` | peer 名（服务端 `sites[].name`） |
| `server` | rawgre 服务端域名或 IPv4（GRE 协议无端口；域名每 60s 重解析） |
| `transport` | 目前 `gre`；预留 `udp`、`vless` |
| `tunnel_ip` | 本 peer 的隧道地址/前缀（如 `100.100.100.13/24`） |
| `hub_tun` | 服务端隧道地址（探测/ping 用） |
| `key` | 站点 PSK（32 字节 hex）—— 敏感，勿写入日志/hub |
| `routes` | 需要走隧道的远端网段列表（其余直连） |
| `dns_resolver` | 解析服务端域名的 DNS（默认 `223.5.5.5`） |
| `mtu` / `keepalive` | TUN MTU（默认 1400）/ 保活间隔（默认 10s） |
| `allow_lan` | 允许虚拟局域网内其他设备访问本机所在 LAN |
| `lan_cidrs` | 本机 LAN 网段（可空，开启 allow_lan 时自动识别/上报） |
| `issued_at` | 签发时间（审计，不参与校验） |
| `activation_url` | 可选。一次性设备激活接口（如 `http://198712161.xyz:18088/api/activate`） |
| `activation_token` | 可选。一次性激活码；客户端首次启动时连同本机生成的 Ed25519 公钥提交，成功即绑定该设备，激活码作废 |

### 文本链接

`cqlan://v1/<base64url(无填充 JSON)>`，用于复制粘贴与二维码。解析时兼容末尾 `/` 与换行空白。
示例（仅供格式参考，密钥为假）：

```
cqlan://v1/eyJzY2hlbWEiOiJjcWxhbi9pbnZpdGUvdjEiLCJraW5kIjoid2luZG93cyIsIm5hbWUiOiJ3aW4temhhbmciLCJzZXJ2ZXIiOiIxOTg3MTIxNjEueHl6IiwidHJhbnNwb3J0IjoiZ3JlIiwidHVubmVsX2lwIjoiMTAwLjEwMC4xMDAuMTMvMjQiLCJodWJfdHVuIjoiMTAwLjEwMC4xMDAuMSIsImtleSI6IjAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAiLCJyb3V0ZXMiOlsiMTkyLjE2OC4yMDAuMC8yNCIsIjEwMC4xMDAuMTAwLjAvMjQiXX0
```

## 2. 专属 exe 内嵌邀请块（`--embed`）

通用 Windows 客户端为单 exe。服务端生成“专属 exe”时不改 PE，仅在文件末尾追加数据块：

```
[ original CQ-LAN.exe bytes ]
[ magic "CQLANEMB1"  9 bytes ]
[ payload            JSON bytes（与 .cqlan 相同） ]
[ payload_len        uint32 little-endian ]
[ sha256(payload)    32 bytes ]
total tail = 9 + len + 4 + 32
```

- 客户端启动时读取文件末尾：先读末尾 32B sha256、再读 4B 长度（位于 sha256 之前）、按长度定位倒数第 3 段的 payload、再校验其前的 9B magic；校验 magic、长度合理（≤64KB）且 sha256 一致后解析 JSON；失败则忽略并进入“导入邀请”界面。
- 服务端模板 exe 位于 `/var/lib/cqlan/templates/CQ-LAN.exe`（也可 `cqlan site invite --embed --template <path>` 指定）。
- 签名说明：追加数据会破坏 Authenticode 签名，当前发布为未签名绿色 exe（SmartScreen 提示“更多信息→仍要运行”）。若后续签名，则应先 embed 再签名，客户端读取签名后的文件末尾时不受影响（签名附加在尾部会改变块位置——需实际测试；暂按未签名实现）。

## 3. 校验

- `server` 非空、`key` 为 64 hex、`tunnel_ip` 为 IPv4/CIDR、`routes`/`lan_cidrs` 均为 IPv4 CIDR、`mtu` 1280~1500。
- 服务端生成邀请时 `routes` 已解析好（含 `tunnel_cidr`），客户端不再查询服务端即可建链。
