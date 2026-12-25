# 订阅 / 门户 / 路由同步 / LAN 上报协议

服务端 `cqlan serve` 默认监听 `127.0.0.1:8088`（或配置的内网地址；公网只暴露 VLESS 443 与 GRE proto47）。
`/portal`、`/sub/*` 仅内网 / 已接入 VPN 的设备可达；如需公网访问，前面加反代与认证。

## 1. 订阅 `GET /sub/<token>`

- 校验：token 必须存在且对应用户 `disabled=false`、未过期（`expires`）、未超配额（`quota_bytes`，可选）。失败返回 `403` + 简短文本（不泄露细节）。
- 内容格式按 `User-Agent`：
  - 默认 / 含 `sing-box`、`karing`、`SFI`、`SFA`：返回 **sing-box JSON**；
  - 含 `clash`/`ClashMeta` 时返回 Clash YAML（不含 VLESS+REALITY 的完整支持时自动回退 sing-box JSON；具体在实现时按 Karing 实测）。
- sing-box JSON 结构（关键片段）：

```json
{
  "log": {"level": "warn"},
  "inbounds": [
    {"type": "tun", "tag": "tun-in", "interface_name": "CQ-LAN", "address": ["172.19.0.1/30"], "mtu": 1400, "auto_route": true, "strict_route": false, "stack": "system"}
  ],
  "outbounds": [
    {"type": "vless", "tag": "proxy", "server": "<domain>", "server_port": 443,
     "uuid": "<uuid>", "flow": "xtls-rprx-vision",
     "tls": {"enabled": true, "server_name": "www.apple.com", "utls": {"enabled": true, "fingerprint": "chrome"},
             "reality": {"enabled": true, "public_key": "<pub>", "short_id": "<sid>"}}},
    {"type": "direct", "tag": "direct"}
  ],
  "route": {
    "auto_detect_interface": true,
    "rules": [
      {"ip_cidr": ["192.168.200.0/24", "192.168.88.0/24", "192.168.9.100/32", "192.168.201.0/24", "100.100.100.0/24", "<所有 sites lan_cidrs>"],
       "outbound": "proxy"}
    ],
    "final": "direct"
  }
}
```

- 规则动态生成：`routes` 默认 = 已登记固定内网基线 + 全部 sites 的 `lan_cidrs` + `tunnel_cidr`。
- 响应头（Karing 品牌化与流量显示）：

```
Content-Type: application/json; charset=utf-8
Cache-Control: no-store
isp-name: <urlencode(branding.name)>
isp-url: <branding.url>
isp-faq: <branding.faq>
Subscription-Userinfo: upload=<used>; download=0; total=<quota 或 0>; expire=<unix 秒或 0>
Profile-Update-Interval: 12
```

## 2. 一键导入链接（门户按钮 / 二维码）

```
karing://install-config?url=<urlencode(订阅URL)>&name=<urlencode(品牌名+用户名)>&isp-name=<urlencode(品牌名)>&isp-url=<urlencode(品牌链接)>&isp-faq=<urlencode(FAQ)>
```

门户 `/portal` 对每个用户生成：订阅 URL、二维码（二维码内容为 `karing://install-config?...`，扫一次完成导入）、复制按钮、Karing 官方下载入口（GPL 来源说明）。
门户可选用简单口令（`portal.password_hash`）保护；默认仅内网绑定。

## 3. 站内路由同步 `GET /api/routes/<site-token>`

给固定站点/Windows 的 `cqlan-route-sync` 使用，返回该 peer 需要写入本机路由表的网段：

```json
{"schema": "cqlan/routes/v1", "site": "home", "routes": ["192.168.88.0/24", "192.168.9.100/32", "192.168.201.0/24", "192.168.22.0/24", "100.100.100.0/24"], "rev": 12}
```

- `site-token`：每站点独立、可轮换，存 `/var/lib/cqlan/state.json`（不存明文密钥以外的东西）。
- 轮询：OpenWrt 每 60s（`curl`/`uclient-fetch`）、systemd 用 timer；收到后 `ip route replace <cidr> dev <tun> src <src>` 并写入持久化列表。
- `rev` 变化时才应用；删除的网段同步清理。

## 4. LAN 网段上报（Windows / 主机客户端，加密控制帧）

协议 v1 兼容方式：复用 `RGK1` 保活帧。原保活明文为 `PING`；扩展为 JSON/AEAD 保护的短文本：

```
RGK1 -> 明文: "PING"                                  （旧版兼容，仅保活）
RGK1 -> 明文: {"t":"ping","lan":["192.168.22.0/24"],"allow_lan":true}
```

- 需要服务端（新版 `cqlan-server` 内置 rawgre 实现）识别并校验：仅接受来自已认证 peer 的帧；`lan` 需为本机 LAN 私网 CIDR 且在服务端策略范围（默认 RFC1918，可配置拒绝），`allow_lan=true` 时才登记；
- 服务端处理：写入 `sites[].lan_cidrs`（state + 可选持久化）、`ip route replace <cidr> dev rawgre0`、刷新 `/sub` 动态规则与 `/api/routes` 输出；
- 旧版 rawgre 服务端/客户端忽略非 `PING` 明文（不解析）而保活照常；为避免旧服务端报解密错误，仅当邀请/配置 `allow_lan` 或上报开启时发送扩展帧，且服务端升级后才启用。
- 后续 v2 协议将增加独立控制帧与 ACK，不再依赖此兼容帧。

## 5. 门户与状态

- `GET /portal`：登录/口令（可选）→ 首页列出当前用户订阅二维码/链接、Karing 各平台下载镜像（官方 GitHub 链接 + 可选本地镜像文件，保留 GPL/来源说明）、Windows 客户端下载（通用 exe / 专属生成命令）、站点接入说明。
- `GET /api/status`（仅本机/内网）：服务状态（sing-box、rawgre、订阅数）、peer learned endpoint、路由表节选、订阅 token 最近访问时间。
- `GET /api/sites` 等管理接口不出现在公网监听；若启用门户口令则所有 `/portal`、`/sub` 都要求 token 或 cookie。
