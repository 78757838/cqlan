# 管理后台状态面板（v0.10.2）

`http://192.168.88.61:8088/admin` 登录后，在原有客户端卡片之上新增三个区块：

| 区块 | 内容 |
|---|---|
| 服务端状态 | 版本、运行时长、路由版本、配置文件与修改时间、监听地址、门户/公网地址、主机与 Go 版本、协程数、系统负载、内存、磁盘、`cqlan`/`rawgre`/`sing-box` 服务状态、`rawgre0` 收发明细、已登记客户端数、检查时间；「立即刷新」与「重启服务端」按钮 |
| 客户端在线状态 | 网关客户端逐台：名称、类型、隧道地址、在线徽标、延迟（ms）、丢包、设备绑定、共享网段、最后活跃、最后 IP |
| 个人客户端活跃记录 | 名称、状态、订阅次数、已用流量、配额、到期、最后活跃、最后 IP、User-Agent |

页面加载后立即拉取一次，之后**每 10 秒自动刷新**，不需要重启服务或改配置。

## 接口

### `GET /admin/api/overview`

需要有效的 admin session cookie（未登录会 302 到 `/admin/login`）。返回 JSON：

```json
{
  "server": {"version": "0.10.2", "uptime": "1m2s", "rev": 32,
             "config_path": "/etc/cqlan/server.yaml", "services": {"cqlan": "active"},
             "iface": "rawgre0", "iface_rx": "2.3 GB / 4046007 包", "iface_tx": "..."},
  "sites": [{"name": "home-200.254", "tunnel_ip": "100.100.100.10",
             "online": true, "rtt_ms": 5.35, "loss_pct": 0, "bound": true,
             "lan_cidrs": ["192.168.200.0/24"], "last_seen": "", "last_ip": ""}],
  "users": [{"name": "admin", "hits": 6, "used": "0 B", "last_ua": "Karing/..."}],
  "probe_note": "在线状态与延迟由服务端对各客户端隧道地址发起 ICMP 探测，结果缓存 8 秒",
  "csrf": "<32 位 CSRF token>"
}
```

字段说明：
- `server.services` 来自 `systemctl is-active`；无 systemctl 的部署（群晖 / fnOS）显示「未知」或「未运行」，不影响其它指标。
- `server.iface_rx` / `iface_tx` 来自 `/proc/net/dev`（字节与包数），接口名取 `rawgre.iface`，默认 `rawgre0`。
- `server.load_avg` / `memory` 来自 `/proc/loadavg`、`/proc/meminfo`；`disk` 由 `statfs` 计算配置文件所在分区（Linux / Darwin），其它平台显示「—」。
- `sites[].hits` / `last_seen` / `last_ip` / `last_ua` 是 `state.json` 里该名称的订阅/激活记录；`bound` / `bound_at` 来自设备绑定信息，`has_token` 表示有路由同步 token，`key_missing` 表示 `key_file` 不存在。
- `sites[].online` / `rtt_ms` / `loss_pct` 由服务端**主动 ICMP 探测**该站点 `tunnel_ip` 得到，探测结果缓存 8 秒（并发执行，单次 2.5 秒超时）。GRE 是 proto 47 无连接隧道，内核没有逐客户端的会话表，所以这是唯一不需要改客户端就能拿到真实在线状态与 RTT 的办法。
- 主机没有 `ping` 命令时，`probe_note` 会说明延迟不可用，所有站点显示离线并带 `probe_err`，不会误报为在线。

### `POST /admin/api/restart`

- 需要 session + CSRF：请求头 `X-CSRF-Token`（或表单 `csrf`）必须等于 `/admin` 页面里的 `{{.CSRF}}`；不一致返回 403。
- 先返回 `{"ok":true,"message":"重启指令已提交，服务将在数秒内恢复"}` 并 flush，再延迟 800ms 在后台调用 `apply.RestartServiceFor(cfg, "cqlan")`：优先 `service.control`（NAS 套件），否则 `systemctl restart cqlan`。这样不会因为杀掉自身 HTTP 服务而丢掉响应。
- 页面按钮有 `confirm()` 二次确认，提示会短暂中断所有客户端隧道；提交后 6 秒自动重新拉取状态。
- ⚠️ **重启会中断现网所有客户端隧道数秒**；仅在确认没有正在进行的配置变更时使用。仅查看状态或刷新不会重启任何服务。

## 实现位置

| 文件 | 作用 |
|---|---|
| `internal/web/overview.go` | 数据模型、ICMP 探测与缓存、主机指标采集、两个 handler |
| `internal/web/admin.go` | `handleAdminSub` 分发 `api/overview` 与 `api/restart` |
| `internal/web/admin.html` | 状态面板 CSS / HTML / 10 秒轮询与重启交互 |
| `internal/web/disk_unix.go`、`disk_other.go` | 按平台提供 `statfsUsage` |
| `internal/web/overview_test.go` | ping 输出解析、鉴权、API 结构、CSRF 与重启派发单测 |

## 实测（2027-01-02，CT127 生产 v0.10.2）

- 登录后台后 17 项服务端指标与 3 行客户端表正常渲染，浏览器无脚本报错。
- `home-200.254`（100.100.100.10）5.35ms 在线、已绑定；`nas`（100.100.100.11）12.70ms 在线、未绑定；`fnos`（100.100.100.12）100% 丢包离线，与之前 `ping` 手工实测一致。
- `cqlan` / `rawgre` / `sing-box` 均 active，`rawgre0` 累计收发约 2.3 GB / 2.7 GB。
- 无 CSRF 的 `POST /admin/api/restart` 返回 403；成功路径由 `overview_test.go` 用注入的 no-op 重启函数覆盖，避免测试触碰真实服务管理器。
