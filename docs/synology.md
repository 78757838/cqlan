# 群晖 Synology DSM 网关客户端（SPK + SSH）

> 群晖 DSM 7 对第三方套件的脚本权限有较多限制；本方案把「装文件」交给套件中心，把需要 root 权限的动作（TUN/路由/iptables、启动服务）交给一段文档化的 SSH 命令完成。只要按步骤执行一次即可，之后升级套件/改配置都在状态页或 CLI 完成。

## 1. 准备邀请

在服务端管理后台对「群晖网关客户端」站点（如 `nas`）生成邀请：
- 若站点未绑定：后台点「下载邀请文件 .cqlan」或复制 `cqlan://` 链接（含一次性激活码 + 路由同步地址）；
- 把 `.cqlan` 文件传到群晖（如 `/volume1/downloads/nas.cqlan`），或稍后直接用 `cqlan://` 链接。
- 站点已绑定旧设备：先在后台「解绑设备 / 重发邀请」。

## 2. 安装套件

1. 套件中心 → 手动安装 → 选择 `CQ-LAN-gateway-<版本>.spk`（未签名，提示未知来源时确认继续）。
2. 套件只把文件装到 `/var/packages/cqlan-gateway/target/`，此时服务尚未启动（套件中心可能显示「已停止」属正常）。

## 3. SSH 执行一次提权/初始化（关键步骤）

在 DSM 控制面板 → 终端和 SNMP 开启 SSH，然后电脑 SSH 登录群晖（`ssh 管理员账号@NAS_IP`，`sudo -i` 切 root），执行：

```bash
sudo sh /var/packages/cqlan-gateway/target/bin/cqgw-setup.sh \
     --invite /volume1/downloads/nas.cqlan \
     --allow-lan \
     --web-listen 0.0.0.0:8099 \
     --web-password '换成你的状态页口令'
```

或者用链接：

```bash
sudo sh /var/packages/cqlan-gateway/target/bin/cqgw-setup.sh \
     --link 'cqlan://v1/...' --allow-lan
```

`cqgw-setup.sh` 会做：
1. 按 CPU 架构（x86_64 / aarch64）把 `bin/cqgw-<arch>`、`bin/rawgre-<arch>` 安装到 `/usr/local/bin/` 并设 755；
2. 导入邀请到 `/usr/local/etc/cqlan-gateway/config.json`（权限 700 目录 / 600 配置），写入站点密钥、设备密钥路径、激活码、路由同步地址；
3. 应用 `--allow-lan`、`--web-listen`、`--web-password`；默认 `allow_lan=false`（只允许访问 NAS 本机），只有显式 `--allow-lan` 才共享 NAS 所在局域网；
4. 安装初始化脚本 `/usr/local/etc/init.d/S99cqlan-gateway`（start/stop/restart/status）并启动 `cqgw run`；
5. 首次启动自动调用 `/api/activate` 完成一次性设备绑定，并从服务端同步路由（`routes_url`）。

> 权限说明：DSM 7 套件脚本可能以 `package` 用户运行，无法直接建 TUN/改路由。上述 SSH 命令以 root 运行（`sudo`），一次性完成所需权限的文件安装与服务启动；后续 `cqgw` 自身以 root 运行子进程，无需再手工赋予额外 sudo 权限。

## 4. 验证

浏览器打开 `http://<NAS_IP>:8099/`（如设置了 `--web-password`，用账号 `admin` + 口令）：
- 状态应为「已连接」，设备激活显示「已绑定设备」；
- 路由显示服务端同步的站点网段（来源 sync，带版本号）；
- 探测延迟可见（默认探测服务端隧道 IP）。

命令行验证：

```bash
/usr/local/bin/cqgw status --config /usr/local/etc/cqlan-gateway/config.json
/usr/local/bin/cqgw show   --config /usr/local/etc/cqlan-gateway/config.json
```

从服务端 / 其他站点 ping NAS 的隧道 IP（如 `100.100.100.11`）应通；开启 `--allow-lan` 后，从 Karing 端访问 NAS 所在局域网的其他主机也应通。

## 5. 开机自启

`cqgw-setup.sh` 安装的 `/usr/local/etc/init.d/S99cqlan-gateway` 在多数 DSM 上会随启动执行；如发现重启后未启动，在 DSM **控制面板 → 任务计划 → 新增 → 触发的任务 → 开机**，运行命令填：

```sh
/usr/local/etc/init.d/S99cqlan-gateway start
```

## 6. 配置修改 / 升级 / 卸载

- 日常改配置：直接打开状态页「配置」表单保存（`allow_lan`、路由、局域网段、网卡、状态页监听/口令等），或
  `sudo /usr/local/bin/cqgw set --config /usr/local/etc/cqlan-gateway/config.json allow_lan=true`。
- 套件升级：套件中心手动安装新 spk 后，再执行一次 `cqgw-setup.sh`（不带 `--invite` 会保留现有配置，仅更新二进制并重启）。
- 重新绑定/换设备：服务端后台「解绑设备」→ 新邀请 → `cqgw-setup.sh --invite 新文件.cqlan`。
- 卸载：先执行 `sudo sh /var/packages/cqlan-gateway/target/bin/cqgw-setup.sh --uninstall [--purge]`，再在套件中心卸载套件。
- 排障：`/usr/local/etc/cqlan-gateway/gateway.log`、`gateway.console.log`，状态页可下载诊断包（已脱敏，不含 PSK/私钥）。

## 7. 说明与限制

- 套件包本身为未签名第三方 spk（`thirdparty=yes`，`arch=noarch`，内含 amd64 + arm64 两套二进制）；DSM 7 可能提示来源未知，确认即可；后续如要消除提示需要 Synology 开发者签名，不在当前范围。
- 群晖上 `allow_lan=true` 时由 `cqgw` 在 NAS 上做地址转换（MASQUERADE）与转发放行（iptables 独立链，不覆盖系统防火墙策略）；`allow_lan=false` 时仅允许远端访问 NAS 本机。
- 最低要求：DSM 7.0+、SSH 开启（仅初始化/排障时需要）、`/dev/net/tun` 可用（DSM 默认有）。
