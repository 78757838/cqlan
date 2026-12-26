# 飞牛 fnOS 服务端应用（`cqlanserver`）

在飞牛 NAS 上以应用中心应用的形式运行 CQ-LAN 服务端：门户、管理后台、Karing 订阅、VLESS+REALITY 与网关隧道（GRE 47）全部在本机。

产物：`CQ-LAN-fnos-cqlanserver-<版本>.fpk`（约 63 MB，内含 `amd64` + `arm64` 的 `cqlan`、`rawgre`、`sing-box`）。
构建（不依赖 fnpack，纯 Python 打包，Linux/Windows 均可）：

```sh
packaging/fnos/build-server-fpk.sh --bin-dir <dir> --version 0.10.0 --out <out.fpk>
# <dir> 需含 cqlan-{amd64,arm64}、rawgre-{amd64,arm64}、sing-box-{amd64,arm64}
```

## 形态

- 应用名 `cqlanserver`，显示名「CQ-LAN 服务端」；`config/privilege` 声明 `run-as: root`（`install_type=root`），因为要创建 TUN、改路由/防火墙、监听 8088/18443 并运行三个进程。
- 无桌面入口（后台服务型应用）：装好后在「应用中心」查看状态、启停与「应用设置」；实际管理通过浏览器打开 `/portal` 与 `/admin`。
- 三个进程由 `cmd/main` 拉起，实际启停/重启由 `/var/apps/cqlanserver/var/control` 管理（也可 `cqlan-server-ctl`，安装时会软链到 `/usr/local/bin/`）：
  - `cqlan serve`：门户/后台/订阅/API（默认 `0.0.0.0:8088`）
  - `rawgre -mode server`：GRE/47 网关隧道
  - `sing-box run`：VLESS+REALITY（443 被飞牛 nginx 占用时自动用 18443）
- 二进制安装到 `/usr/local/bin/{cqlan,rawgre,sing-box}`（`cmd/main` 每次启动校验并更新）；配置在 `/var/apps/cqlanserver/etc/`（`@appconf/cqlanserver`）：`config.conf`（向导字段，0600）、`server.yaml`、`reality.key`、`keys/`、`rawgre-server.conf`、`rawgre-up.sh`、`rawgre-down.sh`、`sing-box.json`；运行数据在 `/var/apps/cqlanserver/var/`（`@appdata/cqlanserver`）：`state.json`、`downloads/`、`logs/`、`run/`、`control`。

## 安装

应用中心 → 手动安装 → 选择 `CQ-LAN-fnos-cqlanserver-0.10.0.fpk`（未签名提示未知来源时继续），按向导填写两页：

1. **公网访问与管理员口令**
   - 公网访问地址（域名或公网 IPv4，必填；只填主机，不带 `http://`）
   - 门户地址（可选，留空 = `http://<公网访问地址>:<门户端口>`）
   - 门户端口（默认 8088）
   - 管理后台/门户口令（至少 8 位，账号 `admin`）
2. **接入通道与端口**
   - 是否启用个人客户端（Karing / VLESS+REALITY，默认启用）
   - VLESS 端口（`auto` 默认：443 可用用 443，否则 18443；飞牛 nginx 占用 443，实际会用 18443）
   - 是否启用网关客户端隧道（rawgre / GRE 47，默认启用；若网络封 47 可关闭）
   - 本机所在局域网网段（可选）

也可用命令行安装（`--env` 文件里放 `wizard_*` 变量）：

```sh
appcenter-cli install-fpk /tmp/CQ-LAN-fnos-cqlanserver-0.10.0.fpk --env /tmp/cqlanserver.env
# /tmp/cqlanserver.env:
# wizard_domain=192.168.1.10
# wizard_portal_url=
# wizard_portal_password=强口令
# wizard_portal_port=8088
# wizard_vless_port=auto
# wizard_local_cidr=
# wizard_enable_vless=yes
# wizard_enable_rawgre=yes
appcenter-cli start cqlanserver
```

首次启动会保存向导配置、初始化 `server.yaml`、生成密钥、写入 rawgre/sing-box 配置、设置口令并启动三个服务；`/portal`、`/admin` 立即可用。

## 验证与日常

```sh
appcenter-cli list | grep cqlanserver          # running / stopped
appcenter-cli stop cqlanserver && appcenter-cli start cqlanserver
/usr/local/bin/cqlan doctor --config /var/apps/cqlanserver/etc/server.yaml
/var/apps/cqlanserver/var/control status
tail -n 30 /var/apps/cqlanserver/var/logs/setup.log   # 初始化/启动日志
```

- 门户：`http://<飞牛IP或域名>:8088/portal`；后台：`/admin`（`admin` + 向导口令）。
- 应用设置（`wizard/config`）保存后由 `config_callback` 写入 `config.conf`，执行 `core --update` 更新 `server.yaml` 并重启服务（瞬断数秒）；非法输入（口令过短、同时关闭两条通道、端口非法等）会被拒绝并写回应用错误提示。
- 防火墙：在 iptables 的 INPUT 放行门户 TCP、VLESS TCP、协议 47，FORWARD/NAT 放行隧道（`rawgre-up.sh` 写入 `POSTROUTING MASQUERADE`）；`ip_forward=1` 并写入 `/etc/sysctl.d/99-cqlan.conf`。飞牛如启用了自己的防火墙策略，请同时确认放行这些端口/协议。
- 升级：应用中心手动安装新版 fpk 覆盖安装（保留 `config.conf`/`server.yaml`/密钥/设备绑定），再确认应用运行。
- 卸载：`appcenter-cli uninstall cqlanserver`（或应用中心卸载）。`uninstall_init` 会停服务、移除 iptables 放行规则、删除 `/usr/local/bin/{cqlan,rawgre,sing-box,cqlan-server-ctl}`、`/etc/sysctl.d/99-cqlan.conf` 以及本应用 `@appconf/@appdata` 里的配置、密钥和状态数据。

## 实测记录（2026-12-27，飞牛 fnOS aarch64，内核 6.18.18，主机 `192.168.200.213`）

- 安装：`appcenter-cli install-fpk ... --env cqlanserver.env` 成功，应用中心显示「CQ-LAN 服务端 0.10.0」；启动后 `cqlan serve` / `rawgre -mode server -srcif lan3` / `sing-box run` 三进程运行，自动选 `vless.listen=0.0.0.0:18443`（443 被飞牛 nginx 占用）、门户 8088。
- `cqlan doctor` 全部 ✅；`/portal`、`/healthz`、`/sub/<token>`（`Isp-Name: CQ-LAN` 等响应头）正常；`server.yaml`、`reality.key`、`keys/` 在 `@appconf/cqlanserver`，状态/下载/日志在 `@appdata/cqlanserver`。
- 网关客户端：Windows 本机 `CQ-LAN.exe` 通过邀请接入（同网段直连 `192.168.200.213`）→ 自动激活绑定（`site_devices.fnwin.pubkey` 入库）→ 会话认证通过 → 状态「已连接 / 已绑定设备 / 路由来源 sync rev 2」；客户端 ping `100.100.100.1`（2ms），服务端 ping 客户端隧道 IP `100.100.100.10`（2ms）；服务端 `iptables` 出现 INPUT gre/18443/8088、FORWARD 隧道与站点网段规则，`POSTROUTING -s 100.100.100.0/24 -o lan3 MASQUERADE`。
- 应用中心启停：`appcenter-cli stop cqlanserver` → 三进程退出、端口关闭、`rawgre0` 删除、应用状态 stopped；`start` → 三进程恢复、用户/站点/设备绑定保留、`cqlan doctor` 全绿，Windows 客户端自动重连（`session_tagged: true`，ping 2ms）。
- 应用设置：模拟 `config_callback` 修改 `wizard_local_cidr=10.200.0.0/24` → `server.yaml` 更新并自动重启；改回空值生效；口令过短时返回失败并写回「管理后台口令至少 8 位」，原配置未被破坏。
- 卸载：`appcenter-cli uninstall cqlanserver` 后应用消失，进程/二进制/`rawgre0`/iptables 规则/`/etc/sysctl.d/99-cqlan.conf` 全部清除，`@appconf/@appdata` 目录清空。
- 打包：最初用 `fnpack --nosign` 构建；本次已改为仓库内 `packaging/fnos/pack-fpk.py` 纯 Python 打包并与 `fnpack` 结构逐项对照，另在真机重装验证通过（安装、启动、doctor 全绿、卸载干净），CI 无需下载 fnpack。
- 注意：
  - 飞牛自带 nginx 占用 80/443/5666/5667，因此 VLESS 默认落到 18443，外部映射请映射该端口。
  - 飞牛防火墙如启用，请放行门户 TCP、VLESS TCP、GRE 47；`iptables` 规则在默认策略为 ACCEPT 时已实测生效。
  - 未在 x86_64 飞牛上实机验证（包内已含 amd64 二进制，逻辑与 arm64 相同）。
  - 无桌面入口；通过应用中心查看运行状态，通过浏览器访问门户/后台。
