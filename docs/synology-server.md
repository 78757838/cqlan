# 群晖 DSM 服务端套件（`cqlan-server`）

在群晖 NAS（DSM 7.x）上直接运行 CQ-LAN 服务端：门户 `/portal`、管理后台 `/admin`、Karing 订阅 `/sub`、VLESS+REALITY 入口与网关隧道（rawgre/GRE 47）全部落在一台 24 小时开机的 NAS 上。

产物：`cqlan-server-<版本>.spk`（noarch，内含 `amd64` + `arm64` 的 `cqlan`、`rawgre`、`sing-box`，约 64 MB）。
构建：`sh packaging/synology/build-server-spk.sh --version 0.10.0 --amd64-dir <dir> --arm64-dir <dir> --out <out.spk>`（每个目录需有 `cqlan`、`rawgre`、`sing-box`）。

## 与网关客户端套件的区别

| | `cqlan-gateway`（网关客户端） | `cqlan-server`（服务端） |
|---|---|---|
| 角色 | 把 NAS 所在局域网接入现有服务端 | NAS 本身就是服务端 |
| 进程 | `cqgw`（内含 rawgre 客户端） | `cqlan serve` + `rawgre -mode server` + `sing-box` |
| 首次初始化 | `cqgw-setup.sh --invite ...` | `cqlan-server-setup.sh --domain ... --portal-password ...` |
| 数据目录 | `/usr/local/etc/cqlan-gateway` | `/usr/local/etc/cqlan-server` |
| 服务脚本 | `/usr/local/etc/init.d/S99cqlan-gateway` | `/usr/local/etc/init.d/S99cqlan-server` |
| 占用的二进制 | `/usr/local/bin/{cqgw,rawgre}` | `/usr/local/bin/{cqlan,rawgre,sing-box}` |

> 同一台 NAS 不建议同时装两个套件（都会占用 `/usr/local/bin/rawgre`）。如果之前装过网关客户端套件，请先按其文档卸载。

## 前提

- DSM 7.0+（x86_64 或 arm64），已开启 SSH（控制面板 → 终端和 SNMP → 启用 SSH；端口以面板为准）。
- 这台 NAS **要有公网入口**，或路由器能把以下入站映射到 NAS：`TCP 门户端口(8088)`、`TCP VLESS 端口(443 或 18443)`、**IP 协议 47（GRE）**。若 47 进不来只能关闭网关通道，只做 Karing 个人客户端（`--skip-rawgre`）。
- 端口：DSM 自带 nginx 占用 TCP 443，安装脚本会自动把 VLESS 改到 **18443**（`auto` 模式）；门户默认 **8088**。可用参数覆盖。

## 1. 安装套件

套件中心 → 手动安装 → 选择 `cqlan-server-<版本>.spk`（未签名提示未知来源时确认继续）；SSH 下也可以：

```sh
sudo /usr/syno/bin/synopkg install /volume1/downloads/cqlan-server-0.10.0.spk
```

装完后套件处于「已停止」属正常，等待一次 SSH 初始化。SPK 只能以 `run-as: package` 运行（DSM 7 不允许未签名套件以 root 运行），因此需要下面一次 SSH 提权初始化（与网关客户端套件相同模式）。

## 2. SSH 执行一次初始化

```sh
sudo sh /var/packages/cqlan-server/target/bin/cqlan-server-setup.sh \
     --domain vpn.example.com \
     --portal-password '换成强口令'
```

常用参数：

```text
--domain HOST            客户端访问本服务端用的域名或公网 IP（必填）
--portal-password PW     管理后台/门户口令（至少 8 位，账号 admin）
--portal-url URL         门户地址，默认 http://<domain>:<门户端口>
--portal-port PORT       门户端口，默认 8088
--vless-port auto|PORT   VLESS 端口：auto（默认，443 被占则 18443）/ 指定端口
--local-cidr CIDR        服务器直连的局域网网段（可选，加入个人客户端可访问范围）
--skip-vless             不启用 Karing/VLESS（只跑网关隧道）
--skip-rawgre            不启用 GRE 网关隧道（只做 Karing 个人客户端）
--name NAME              订阅/门户显示名称（默认 CQ-LAN）
```

脚本会：

1. 按架构（`x86_64→amd64` / `aarch64→arm64`）把内嵌的 `cqlan`、`rawgre`、`sing-box` 复制到 `/usr/local/bin/`；
2. 在 `/usr/local/etc/cqlan-server/` 生成 `server.yaml`、REALITY 密钥、`keys/`、`state.json`、`downloads/`、`logs/`、`run/`（0700/0600）；
3. 渲染 `rawgre-server.conf`、`rawgre-up.sh`、`rawgre-down.sh`、`sing-box.json`；自动探测默认路由网卡作为 `rawgre.srcif`（如 `ovs_eth0`）；
4. 安装 root 服务控制器 `/usr/local/etc/cqlan-server/control` 与 `/usr/local/etc/init.d/S99cqlan-server`；在 `/etc/sudoers` 追加一条受限免密规则（仅允许套件用户 `cqlan-server` 执行该 init 脚本，备份 `/etc/sudoers.cqlan-server-bak`）；
5. 启动三个进程，并在 iptables 放行门户端口、VLESS 端口、协议 47（见下节说明），开启 `ip_forward`。

> DSM 的 `/usr/bin/iptables` 是 Synology 包装脚本：`INPUT/FORWARD` 规则会落到 `DEFAULT_INPUT` / `DEFAULT_FORWARD` 链。DSM 防火墙定期重建这些链时可能清掉脚本添加的放行规则；**DSM 防火墙关闭时 INPUT/FORWARD 默认策略均为 ACCEPT，服务不受影响**。若你在控制面板启用了 DSM 防火墙，请在「控制面板 → 安全性 → 防火墙」里自行放行：门户 TCP、VLESS TCP、GRE（自定义协议 47），并允许 NAS 自己发出 GRE/访问外网。
>
> NAT 规则（`DEFAULT_POSTROUTING` 的 MASQUERADE）用于网关客户端经隧道访问该 NAS 的局域网；服务停止/卸载时由 `rawgre-down.sh` 清理。

## 3. 验证

```sh
sudo /usr/local/bin/cqlan doctor --config /usr/local/etc/cqlan-server/server.yaml
```

浏览器打开：

- 门户：`http://<NAS-IP或域名>:8088/portal`
- 后台：`http://<NAS-IP或域名>:8088/admin`（用户名 `admin` + 上面的口令）
- 添加「个人客户端」→ Karing 订阅；添加「网关客户端」→ 邀请文件/链接。
- 状态：`/usr/local/etc/cqlan-server/control status`（或 `sudo /usr/local/bin/cqlan status --config /usr/local/etc/cqlan-server/server.yaml`）。

套件中心可以正常「停止 / 启动」套件（通过 sudoers 规则调用 root init 脚本，状态码 0 运行 / 非 0 停止）。

## 4. 日常操作

```sh
# 查看/启停全部或单个进程
sudo /usr/local/etc/cqlan-server/control status
sudo /usr/local/etc/cqlan-server/control restart rawgre

# 修改设置（保留数据）：重新执行 setup 并带 --update 与要改的参数
sudo sh /var/packages/cqlan-server/target/bin/cqlan-server-setup.sh --update \
     --domain 新域名 --portal-password '新口令' --vless-port 18443 --local-cidr 192.168.1.0/24

# 升级：套件中心手动安装新版 SPK 后，重新执行一次 setup（不带配置参数即保留 server.yaml）
sudo sh /var/packages/cqlan-server/target/bin/cqlan-server-setup.sh
```

- 开机自启：`S99cqlan-server` 已安装，DSM 重启后一般会自动拉起；若未自动启动，在「控制面板 → 任务计划 → 新增 → 触发的任务 → 开机」添加任务运行 `/usr/local/etc/init.d/S99cqlan-server start`。
- 配置修改（后台增删用户/站点、轮换 token 等）通过后台自动重启对应进程，不需要 SSH；`server.yaml` 位于 `/usr/local/etc/cqlan-server/server.yaml`。

## 5. 卸载

先以 root 清理二进制、防火墙规则、init 脚本和 sudoers 规则（保留配置除非加 `--purge`）：

```sh
sudo sh /var/packages/cqlan-server/target/bin/cqlan-server-setup.sh --uninstall --purge
```

再到套件中心卸载「CQ-LAN 服务端」（或 `sudo /usr/syno/bin/synopkg uninstall cqlan-server`）。卸载后台服务已停止、`rawgre0` 删除、`/usr/local/bin/{cqlan,rawgre,sing-box}` 与 init 脚本移除、sudoers 恢复、`/usr/local/etc/cqlan-server` 删除。

## 6. 实测记录（2026-12-27，DSM 7.2.2-72806 Update 4，DS3617xsII x86_64，临时域名 `192.168.88.200`）

- 安装：`synopkg install` 生成套件用户 `cqlan-server`；`cqlan-server-setup.sh --domain 192.168.88.200 --portal-password ...` 成功：
  - 自动选 VLESS 端口 **18443**（443 被 DSM nginx 占用），门户 **8088**，`srcif=ovs_eth0`；
  - `cqlan doctor` 全部 ✅（含 sing-box check、rawgre0=100.100.100.1、vless 18443 可连接、downloads）；
  - `/portal`、`/admin`（`admin` + 口令登录返回 303 + 会话 Cookie）、`/healthz` 正常；`/sub/<token>` 返回 Karing 订阅（`Isp-Name: CQ-LAN` 等响应头正常）；
  - 后台/CLI 增删用户与站点时通过 `service.control` 自动重启 `sing-box`/`rawgre`（`auto-apply: 已更新用户并重启`），无需 systemd；
  - iptables：`DEFAULT_INPUT` 出现 `-p gre`、`-p tcp --dport 18443/8088` ACCEPT，`DEFAULT_POSTROUTING` 出现 `-s 100.100.100.0/24 -o ovs_eth0 MASQUERADE`，`DEFAULT_FORWARD` 放行隧道与站点网段；rawgre 重启后重新添加。
- 网关客户端接入：临时 CT（192.168.88.193）运行 `cqgw` 导入邀请 → 首次上线自动激活绑定（`site_devices` 存在公钥）→ 会话认证（`device authenticated`）→ 状态「已连接 / 已绑定设备 / 路由来源 sync, rev 3」；`ping 100.100.100.1`（5.4ms）与服务端 `ping 100.100.100.11`（1.7ms）互通；服务端 `ip route` 出现站点网段。
- 套件中心：`synopkg stop cqlan-server` 后进程全部停止、状态 stop；`synopkg start cqlan-server` 后 status 恢复 running、`/healthz` 200。
- 卸载：`cqlan-server-setup.sh --uninstall --purge` + `synopkg uninstall cqlan-server` 后：二进制/配置/init 脚本/`rawgre0`/iptables 规则全部清理，`/etc/sudoers` 与备份逐字节一致，套件消失。
- 已知限制 / 注意：
  - **未签名套件必须 SSH 初始化一次**（DSM 7 不允许 root 运行第三方套件），无法做到纯套件中心点击即用。
  - DSM 防火墙各版本策略可能不同；本机实测防火墙关闭时规则生效；启用 DSM 防火墙的用户需在面板中放行对应端口/协议。
  - 本次未验证 DSM 重启后的自动启动（`S99` 已安装，若未自启按上面用任务计划兜底）。
  - 本次测试网络里 `192.168.9.200` 那台群晖不可达，未在其上重复测试。
