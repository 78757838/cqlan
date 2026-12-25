# Windows 单文件客户端 `CQ-LAN.exe`（设计）

## 1. 单文件形态

- 一个 `CQ-LAN.exe`（预计 4~8MB）：Go 单二进制，内嵌：
  - rawgre 客户端核心（GRE/47 + AES-256-GCM，协议 v1 兼容现网 rawgre 服务端）；
  - `wintun.dll`（418KB，原厂签名）与（如采用）WinDivert 的签名 DLL/SYS；
  - 托盘/状态窗口 UI、图标、版本资源、`requireAdministrator` manifest。
- 首次运行：将内嵌组件解压到 `%ProgramData%\CQ-LAN\`（`wintun.dll` 等，校验 sha256，已存在且一致则复用）。
- 运行时数据：`%APPDATA%\CQ-LAN\config.json`、`cq-lan.log`；若 exe 同目录存在 `CQ-LAN.json` 则便携模式优先。
- 卸载/清理：界面按钮或 `CQ-LAN.exe --cleanup`（删除 `CQ-LAN` 网卡、路由、NAT/防火墙规则、ProgramData 组件；不删用户配置/日志除非确认）。

## 2. 配置来源

1. 通用 exe：首次运行进入“导入邀请”，支持
   - 选择 `.cqlan` 文件；
   - 粘贴 `cqlan://v1/...` 链接；
   - 把 `.cqlan`/exe 拖到窗口；
   - 读取程序尾部内嵌邀请块（`--embed` 专属 exe，见 `docs/invite-format.md`）；
   - `--import <file>` 命令行导入。
2. 专属 exe：`cqlan site invite <name> --kind windows --embed --template CQ-LAN.exe` 生成；双击即连（仍可在设置中更换邀请）。

## 3. 连接行为

- 建立 wintun 网卡 `CQ-LAN`，配置 `tunnel_ip`（如 `100.100.100.13/24`），MTU 1400。
- 路由：仅 `routes` 列表（+ 可选 `tunnel_cidr`）走 `CQ-LAN`；其余直连；接口跃点低于物理网卡（exact metric 由实现控制）。
  退出/断开时移除全部添加的路由。
- rawgre：外发源地址取当前活跃物理网卡 IPv4（监听路由/网卡变化，DHCP 变更后 3s 内刷新）；对端每 60s 重解析 `server` 域名（使用 `dns_resolver` 223.5.5.5）；
  keepalive 10s（`RGK1` + `PING`，若开启 allow_lan 则附带 LAN 上报 JSON）；服务端 learned-client 机制自动跟随本机公网 IP。
- 断线重连：连续 30s 未收到对端有效包则重建 socket/TUN 并重试；指数退避（2s→30s）；网络切换（Wi-Fi/有线）后立即重建。
- 单实例：命名互斥量；`--status` 查询运行中实例状态。

## 4. 允许访问本地局域网（allow_lan）

- 界面开关（默认关）；开启时：
  1. 自动检测当前活跃物理网卡 IPv4/掩码/网关，得到 LAN CIDR（如 `192.168.22.16/24 → 192.168.22.0/24`）并显示；可手工修改/多网卡选择；
  2. Windows 做子网路由器：对 `源 ∈ 隧道网段 + 对端站点网段` 且 `目的 ∈ 本机 LAN CIDR` 的转发流量做 MASQUERADE 为 Windows 本机 LAN IP；
     LAN 主机回包给该 IP，由 Windows 反向 NAT 回隧道；不改 LAN 路由器；
  3. 通过加密保活帧上报 `{"t":"ping","lan":["192.168.22.0/24"],"allow_lan":true}`；
     服务端登记后自动：加 `192.168.22.0/24 dev rawgre0` 路由、更新 Karing 订阅规则、供其他站点 `cqlan-route-sync` 拉取；
  4. 关闭开关：撤回上报（`allow_lan:false`）、停止转发/NAT、清理规则与 conntrack，服务端收到后撤销动态路由（需服务端 ACK 或手工 `site set-lan` 固定时除外）。
- 安全边界：仅限定目的为本机 LAN CIDR，不做通用 NAT/公网转发；服务端校验上报 CIDR 必须为 RFC1918 私网（可配置白名单）。

### 4.1 待 spike 的两个技术点（S0/S3）
1. **GRE/47 收发**：WinDivert（`ip.Protocol == 47` 捕获+注入）vs 管理员 raw socket（`IPPROTO_GRE` + `IP_HDRINCL`）→ 选型记录于本节下方。
2. **转发/NAT**：WinNAT + 接口转发 vs WinDivert 用户态 conntrack/NAT（可精确覆盖多源网段）→ 选型记录。

> Spike 结果（2026-12-25，本机 Windows 实测）见文末“Spike 记录”。

## 5. UI

- 托盘：图标状态（已连接/连接中/未连接/异常）、右键菜单（显示窗口、连接/断开、开机自启、允许访问本地局域网、退出）。
- 主窗口（原生窗口/单页）：状态卡片（peer、隧道 IP、延迟/速率、本机 LAN CIDR）、路由列表、本机日志（末尾）、
  按钮（导入/更换邀请、复制诊断信息、断开/连接、设置）。
- 不做系统代理劫持，不修改全局默认路由；退出恢复网络（除非进程被强杀，下次启动会先清理残留 `CQ-LAN` 适配器/路由）。
- 开机自启：`HKCU\Software\Microsoft\Windows\CurrentVersion\Run`（可关）；启动参数 `--minimized`。

## 6. 打包与发布

- 单文件 exe（未签名）；`CQ-LAN.exe --selftest` 用于 CI/发布前校验（配置模板、组件哈希、wintun 可加载性）。
- 门户 `/portal` 提供通用 exe 下载与专属 exe 生成命令；版本号写入 exe 资源与 `cqlan 版本`。

## 7. Spike 记录（2026-12-25 实测，Windows 10 Pro 22H2 19045）

### 7.1 GRE/47 传输：管理员 raw socket 可用（无需 WinDivert）
- 创建 `socket(AF_INET, SOCK_RAW, 47)` + `IP_HDRINCL`，发送自构造 IPv4 proto47 包、接收绑定协议 47：
  - 本机回环发送/接收成功（37 字节 payload 原样返回）。
  - 经真实网卡转发：本机 `192.168.200.161` 发 proto47 到 `192.168.88.61`（经现有 rawgre 隧道到 CT127 探针回显器），
    CT127 收到并回显，Windows raw socket 收到 `CQLAN-PROBE-ECHO:...`（sent 42B / recv 39B，一次成功）。
- 结论：Windows 客户端外层传输直接使用 raw socket（管理员权限），仅需内嵌 `wintun.dll`，不需要 WinDivert。
  脚本见 `probes/win-gre/local_test.py`、`remote_test.py`。

### 7.2 allow_lan：WinNAT + 接口转发可行（需 /32 隧道地址）
- wintun 纯 Go 绑定可用（`internal/wintun`，加载 `wintun.dll` 0.14 / driver 0xE；创建/会话收/发均验证）。
- 关键配置：
  1. wintun 网卡隧道地址必须配置为 **/32**（`netsh ... set address ... address=100.100.100.13/32 gateway=none`），
     再显式加路由：`netsh interface ipv4 add route prefix=<cidr> interface=CQ-LAN nexthop=0.0.0.0 metric=5 store=active`
     （含 `routes` 全部网段 + `tunnel_cidr`）。
     > 用 /24 时其直连子网与 WinNAT 内部前缀冲突，网卡会变 `Disconnected`、地址 `Tentative`、路由消失，NAT 回程被误路由到默认网关。
  2. 对 `CQ-LAN` 与物理 LAN 网卡：`forwarding=enabled`、`weakhostreceive=enabled`、`weakhostsend=enabled`（netsh ipv4 set interface）。
  3. 对每个源网段（`tunnel_cidr` + 邀请 `routes` 中的各网段）创建一个 WinNAT：
     `New-NetNat -Name CQLAN-<n> -InternalIPInterfaceAddressPrefix <cidr>`（多实例并存工作正常）。
- 实测结果：
  - 注入（视为隧道来包）`100.100.100.1 → 192.168.200.254`（LAN 网关）：WinNAT 转成 `192.168.200.161 → .254`
    发出，网关回包，WinNAT 反向转回并进入 wintun 会话读取到 `192.168.200.254 → 100.100.100.1 icmp echo reply` ✓。
  - 第二个源前缀 `192.168.88.0/24`：注入 `192.168.88.50 → 192.168.200.254`（并加 `192.168.88.0/24` 走 wintun 的路由），
    同样收到回程 `192.168.200.254 → 192.168.88.50` ✓。
  - 本地投递：`/32` + weakhost 后，注入 `100.100.100.1 → 192.168.200.161`（Windows 的 LAN IP）能收到 Windows 的
    ICMP echo reply（经 wintun 回到会话）✓；注入到隧道地址 `100.100.100.13` 本身未见本机回应，因此对外应通过
    **LAN IP / LAN CIDR** 访问 Windows（`allow_lan` 登记 `lan_cidrs` 即覆盖），隧道 IP 仅作路由/对端标识。
- 未验证/待处理：测试机三个防火墙配置档当前为关闭；正式客户端需加 Windows 防火墙放行规则（转发 + 本机服务）并在
  防火墙开启状态下回归；WinNAT 创建/删除需管理员（exe manifest 已要求）。
- 结论：allow_lan 采用 **WinNAT + 接口转发 + /32 隧道地址 + 显式路由**，无需自研 WinDivert NAT。
  清理：按名前缀 `CQLAN-*` 删除 NetNat，恢复 forwarding/weakhost，移除路由（退出/关闭开关时执行）。

### 7.3 探针产物
- `probes/win-gre/`：raw socket proto47 本机/远端测试脚本。
- `probes/win-lan/main.go`：wintun + WinNAT + 转发综合探针（-mode inject/hold/forward；环境变量 PROBE_32/PROBE_SRC/PROBE_ROUTES/PROBE_SLEEP 等）。
- 本次 spike 的 NAT/防火墙/转发/注册表设置均已还原（IPEnableRouter 回 0，无 CQLAN-PROBE* NetNat，无 CQ-TEST 网卡）。
