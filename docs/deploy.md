# 部署方式与平台支持

CQ-LAN 服务端由三个进程组成（都可单机同机运行，资源占用很低，1 核 1G 内存 / 4G 磁盘足够）：

| 进程 | 作用 | 依赖 |
|---|---|---|
| `cqlan` | 管理 CLI + Web 门户 `/portal`、管理后台 `/admin`、订阅 `/sub`、路由接口 `/api/routes` | 纯 Go 静态二进制 |
| `rawgre` | 网关客户端（路由器 / NAS / 飞牛 / Windows）隧道服务端，GRE/47 + AES-256-GCM + Ed25519 设备绑定 | Linux、TUN、raw socket、iptables 或 nftables |
| `sing-box` | 个人客户端（Karing）VLESS+REALITY 入口 | 官方二进制 |

## 支持矩阵

| 形态 | 安装方式 | 状态 | 说明 |
|---|---|---|---|
| Debian / Ubuntu 裸机或 VM（systemd） | `scripts/install-server.sh` | ✅ 支持 | x86_64 / arm64 / armv7 / armv6 / mipsle / mips |
| Proxmox LXC 容器（CT） | 在 CT 内跑同一安装脚本 | ✅ 支持（现网 CT127） | 需给 CT 挂载 `/dev/net/tun`，见下 |
| 公网云服务器 / VPS | 同一安装脚本 | ✅ 支持 | 需放行 TCP + GRE 协议 47；仅 VLESS 时用 `--skip-rawgre` |
| Docker / Compose | `packaging/docker/` | ✅ 提供（未在真实 Docker 宿主机实测） | `network_mode: host` + `/dev/net/tun` + `NET_ADMIN/NET_RAW`；容器内需自备/映射配置卷 |
| OpenWrt 路由器作服务端 | `packaging/openwrt/install-openwrt.sh` | ✅ 已实测（25.12.7 x86_64 VM，procd + fw4） | 需 `kmod-tun`、`ip-full`、nftables；自动加 WAN 放行规则；VLESS 需约 110MB 空间 |
| 群晖 DSM 7.x（套件中心安装 `cqlan-server` SPK） | `packaging/synology/build-server-spk.sh` + `cqlan-server-setup.sh` | ✅ 已实测（DSM 7.2.2 x86_64 实机） | 未签名套件需 SSH 以 root 执行一次 setup 初始化并提权；详见 [synology-server.md](synology-server.md) |
| 飞牛 fnOS（应用中心安装 `cqlanserver` fpk） | `packaging/fnos/build-server-fpk.sh`（`pack-server`，纯 Python 打包） | ✅ 已实测（fnOS aarch64 实机） | 应用以 root 运行；向导填写域名/口令；443 被飞牛 nginx 占用时自动用 18443；详见 [fnos-server.md](fnos-server.md) |
| Windows / macOS 作服务端 | — | ❌ 不支持 | `rawgre` 仅 Linux；客户端另说 |

支持的 CPU 架构：`amd64`、`arm64`、`armv7`、`armv6`、`mipsle`、`mips`（Release 提供对应 `cqlan-<tag>-linux-<arch>.tar.gz`，sing-box 另支持 mips64le 等见官方发布）。

## 网络前提（重要）

| 通道 | 需要的入站 | 备注 |
|---|---|---|
| 个人客户端 Karing（VLESS+REALITY） | TCP 443（或 `vless.listen` 端口；经路由器映射时是 `vless.public_port`） | 只要 TCP，云服务器/VPS 最省事 |
| 网关客户端（rawgre） | **IP 协议 47（GRE）** | 很多云厂商、部分宽带会拦 proto 47；被拦时只能用 `--skip-rawgre`（只提供 Karing 接入） |
| 门户 / 管理后台 | TCP 8088（可映射成其他公网端口） | 可选；手机 Karing 外网刷新订阅需要 |

- 服务端有**公网 IP**（云主机 / 公网 VPS）：在云安全组 / 防火墙上放行上述入站即可，**不需要端口映射**。
- 服务端在**路由器 / NAT 后面**（家庭宽带、机房内网）：需要在路由器把 `TCP 18443 → 服务器:443`、`协议 47 → 服务器`、`TCP 18088 → 服务器:8088` 映射过去（CT127 现网就是这样），并配置 DDNS。
- 目前没有 TCP/UDP 封装回退：proto 47 不通的环境，网关客户端无法上线。

## 1. Debian / Ubuntu 一键安装（裸机、VM、CT）

```bash
curl -fsSL https://raw.githubusercontent.com/78757838/cqlan/main/scripts/install-server.sh | sudo bash -s -- \
     --domain vpn.example.com --portal-url http://vpn.example.com:8088 --portal-password '换成强口令'
```

安装脚本会完成：

1. 按 CPU 架构从 GitHub Releases 下载并安装 `cqlan`、`rawgre`（`/usr/local/bin`）
2. 自动补齐缺失依赖（`iproute2`、`iptables` 或 `nftables`、`curl`、`ca-certificates`）
3. 下载安装 `sing-box`（VLESS 开启且缺失时，默认 1.14.9，可用 `--singbox-version`）
4. 初始化 `/etc/cqlan/server.yaml`（检测到旧 `rawgre-server.conf` + `sing-box/config.json` 时自动 `migrate-legacy`，保留 UUID/REALITY/站点密钥）；自动探测默认路由网卡作为 `rawgre.srcif`
5. 按配置生成 `/etc/systemd/system/{cqlan,rawgre,sing-box}.service`
6. `cqlan apply --write` 写出 peers 配置、`rawgre-up.sh`、sing-box 配置并启动服务
7. 若 `ufw` / `firewalld` 处于启用状态，自动放行门户端口、VLESS 端口、GRE 协议；否则给出提示
8. 检查 `/dev/net/tun`、iptables/nft；LXC 缺 tun 时给出需在宿主机添加的两行配置

常用参数：

```text
--skip-rawgre           只跑 VLESS（不需要 proto47 / TUN，适合云主机、纯 Karing 用户）
--skip-vless            只跑 rawgre 网关隧道（不装 sing-box）
--srcif IFACE           指定 rawgre 外网网卡（默认自动探测默认路由网卡）
--portal-password PW    安装时直接设置门户/后台口令
--local-dir DIR         离线安装：使用本地已编译的 cqlan / rawgre
--version VER           指定 Release 版本（默认 latest）
--uninstall [--purge]   卸载（--purge 同时删除 /etc/cqlan 与 /var/lib/cqlan）
```

安装完成后自检、配置口令与客户端：

```bash
cqlan doctor
cqlan portal set-password && systemctl restart cqlan
cqlan user add zhangsan
cqlan site add home --lan-cidr 192.168.1.0/24 --allow-lan
```

### Proxmox LXC（CT）额外配置

非特权 CT 需要把 `/dev/net/tun` 挂进来（`/etc/pve/lxc/<id>.conf`）：

```
features: nesting=1
lxc.cgroup2.devices.allow: c 10:200 rwm
lxc.mount.entry: /dev/net/tun dev/net/tun none bind,optional,create=file
```

然后重启 CT，在 CT 内执行上面的安装脚本即可（CT127 即此配置）。容器内天然拥有独立的网络命名空间，iptables / 路由 / TUN 都可用，无需 privileged。

## 2. 云服务器 / VPS 公网直连

```bash
# 只提供 Karing 个人客户端（最省事，只要 TCP 443 与门户端口）
curl -fsSL .../install-server.sh | sudo bash -s -- --domain vpn.example.com --skip-rawgre

# 同时提供网关客户端（需要在云安全组放行 IP 协议 47）
curl -fsSL .../install-server.sh | sudo bash -s -- --domain vpn.example.com --portal-url http://vpn.example.com:8088
```

- 云安全组 / 防火墙放行入站：`TCP 443`（或你改的 `vless.listen`）、`TCP 8088`（门户）、`协议 47`（仅启用 rawgre 时）。
- 公网直接暴露 8088 时，请务必 `--portal-password` 或安装后立刻 `cqlan portal set-password`。
- 建议给域名配 HTTPS 反向代理（Caddy/Nginx）后再对外暴露门户。
- 下载缓慢/受限时：脚本支持通过环境变量使用代理（`HTTPS_PROXY=...`），或 `SINGBOX_URL=<自建镜像地址>` 覆盖 sing-box 下载地址；离线部署可把 `cqlan`、`rawgre`、`sing-box` 放进同一目录后用 `--local-dir`。
- 443 被其他服务（nginx 等）占用时安装会失败在 sing-box 启动；可用 `cqlan config set vless.listen 0.0.0.0:18443 && cqlan config set vless.public_port 18443` 后重跑安装脚本。

## 3. Docker

```bash
# 仓库根目录
docker compose -f packaging/docker/docker-compose.yml up -d --build
```

要求：

- `network_mode: host`（sing-box 443、cqlan 8088、rawgre proto 47 都直接用宿主机网络）
- `cap_add: NET_ADMIN, NET_RAW`
- `devices: /dev/net/tun:/dev/net/tun`（`CQLAN_SKIP_RAWGRE=1` 时不需要）
- 持久化卷：`/etc/cqlan`（配置/密钥）、`/var/lib/cqlan`（state/下载）、`/etc/sing-box`

首次启动可用环境变量初始化：`CQLAN_DOMAIN`、`CQLAN_PORTAL_URL`、`CQLAN_SRCIF`、`CQLAN_LOCAL_CIDR`、`CQLAN_PORTAL_PASSWORD`、`CQLAN_SKIP_RAWGRE`、`CQLAN_SKIP_VLESS`。也可以挂载已有 `/etc/cqlan/server.yaml` 直接启动。

容器内管理命令：`docker exec cqlan-server cqlan status`、`docker exec cqlan-server cqlan user add ...`。

## 4. OpenWrt 路由器作服务端

适用于 x86 软路由或带 USB/足够闪存的 ARM 路由器（OpenWrt 23.05+ / 25.x，fw4 + procd）。

```bash
# 把 packaging/openwrt/install-openwrt.sh 和（可选）本地编译的 cqlan/rawgre/sing-box(musl) 上传到路由器 /tmp/dist
scp packaging/openwrt/install-openwrt.sh root@192.168.1.1:/tmp/
sh /tmp/install-openwrt.sh --domain vpn.example.com --portal-url http://vpn.example.com:8088
# 或离线：sh /tmp/install-openwrt.sh --domain ... --local-dir /tmp/dist
```

脚本会：

1. 识别架构（`opkg print-architecture` 或 OpenWrt 25.12+ 的 `apk --print-arch`：amd64 / arm64 / armv7 / mipsle / mips）
2. 安装 `kmod-tun`、`ip-full`（自动适配 opkg 与 25.12 起的 apk），按需下载 `sing-box`（musl 静态版）
3. 自动探测 WAN 接口（默认路由网卡）与 LAN 网段，生成 `/etc/cqlan/server.yaml`（state 在 `/etc/cqlan/state.json`，下载目录 `/etc/cqlan/downloads`，不受 `/var` tmpfs 影响）
4. 写入 procd 服务 `/etc/init.d/{rawgre,singbox,cqlan}` 并设为开机自启
5. `rawgre-up.sh` 使用 **nftables 独立表**（`ip cqlan-nat` / `inet cqlan-fwd`）做 SNAT 与转发放行，不依赖 iptables，也不改 fw4 主表
6. 通过 uci 在 `wan` 区域自动放行：门户 TCP、VLESS TCP、GRE 协议
7. `cqlan apply --write` 并启动全部服务；之后 `cqlan user/site` 变更会自动通过 `/etc/init.d/* restart` 生效
8. **443 端口避让**：OpenWrt 的 LuCI/uhttpd 默认占用 TCP 443，脚本检测到被占用会自动把 VLESS 改到 **18443**（`vless.listen` / `vless.public_port` 与防火墙规则同步更新）；也可用 `--vless-port` 指定端口

注意：

- 路由器本身作为服务端时，**不需要**再做端口映射；但如果路由器上游还有光猫/ISP NAT，仍需在上游把对应端口/协议 47 放过来。
- 持久化：OpenWrt 的 `/var` 是 tmpfs，脚本会把 `state_path` 设为 `/etc/cqlan/state.json`，下载目录设为 `/etc/cqlan/downloads`，重启不丢站点 token / 设备绑定。
- 资源：三个进程常驻约 40–80MB 内存；**磁盘**方面 sing-box 官方二进制约 93MB，加上 cqlan + rawgre 约 14MB，根分区至少需要约 110MB 可用空间。OpenWrt 官方 x86 ext4 镜像默认根分区仅 104MB（放不下 VLESS），需扩容或改用 `--skip-vless` 只跑 rawgre 网关隧道；16MB/128MB 闪存的路由器不适合同时跑 VLESS，建议旁路 CT/小主机。
- 卸载：`sh /tmp/install-openwrt.sh --uninstall [--purge]`（会停止并移除服务、二进制与 `cqlan_*` 防火墙规则）。

**已在 OpenWrt 25.12.7 x86_64（VM，fw4 + nftables + procd）实测**：安装脚本自动装 `kmod-tun`/`ip-full`、识别 443 被 uhttpd 占用改 18443、生成 `/etc/init.d/{rawgre,singbox,cqlan}` 与 nft 表 `ip cqlan-nat` / `inet cqlan-fwd`、fw4 放行 8088/18443/gre；`cqlan doctor` 全绿；Karing 订阅经 VLESS 访问服务器本机门户与 88 网段成功、外网被拒；rawgre 客户端（CT）与 OpenWrt 服务端建立 GRE 隧道，服务端 ping 客户端隧道 IP 100.100.100.10 成功。

## 4.5 NAS 套件（群晖 DSM / 飞牛 fnOS）

服务端可以直接装在一台 24 小时开机的 NAS 上（NAS 有公网入口，或路由器可映射门户 TCP、VLESS TCP 与 **协议 47**）：

- **群晖 DSM 7+**：`cqlan-server-<版本>.spk`（套件中心手动安装）→ SSH 以 root 执行
  `sudo sh /var/packages/cqlan-server/target/bin/cqlan-server-setup.sh --domain vpn.example.com --portal-password '强口令'`。
  DSM 7 不允许未签名套件以 root 运行，故与网关客户端套件一样需要这一次 SSH 提权初始化（脚本会安装受限 sudoers 规则，之后套件中心可正常启停）。详见 [synology-server.md](synology-server.md)。
- **飞牛 fnOS**：`CQ-LAN-fnos-cqlanserver-<版本>.fpk`（应用中心手动安装），向导填写公网访问地址、门户端口、管理员口令、是否启用 VLESS / 网关隧道与可选局域网网段；装好即启动，`/portal`、`/admin` 可用。应用中心可启停，应用设置可改配置（自动重启生效）。详见 [fnos-server.md](fnos-server.md)。

两者都安装 `cqlan` + `rawgre`(server) + `sing-box` 三个进程；DSM 443 被系统 nginx 占用、飞牛 443 被其 nginx 占用，VLESS 会自动改用 **18443**，门户保持 **8088**。NAS 上的防火墙（DSM 控制面板防火墙 / 飞牛防火墙策略）需放行门户 TCP、VLESS TCP 与 GRE 47。

## 5. 安装后检查

```bash
cqlan doctor
```

输出逐项检查（✅ 正常 / ⚠️ 提示 / ❌ 失败）：

- 配置校验
- `cqlan` 进程与门户 `/healthz`
- `rawgre` 二进制、进程、`/dev/net/tun`、`ip_forward`、NAT 后端（iptables 或 nft）、peers 配置、up 脚本、隧道网卡与 IP、站点路由
- `sing-box` 二进制、配置、`sing-box check` 语法、进程、监听端口
- 下载目录

`cqlan doctor --json` 可供脚本消费；有任何 ❌ 时退出码非 0。

## 6. 卸载

```bash
# Debian / Ubuntu
curl -fsSL .../install-server.sh | sudo bash -s -- --uninstall          # 保留 /etc/cqlan 与 state
curl -fsSL .../install-server.sh | sudo bash -s -- --uninstall --purge  # 一并删除配置/密钥/状态
```
