# 群晖 Synology DSM 网关客户端（SPK + SSH）

> 已在真实 DSM 7.2.2（DS3617xsII，x86_64）上完成整轮实测（安装、SSH setup、激活绑定、隧道/路由同步、状态页、allow_lan、套件中心启停、升级、卸载清理）。记录见文末。

## 0. 包形态与权限模型（为什么还要 SSH 一次）

DSM 7 规定：**未签名第三方套件不能以 root 运行**（`conf/privilege` 声明 `run-as: root` 会被直接拒绝，报「failed to revise file attributes / User root is reservered for system」）。因此：

- SPK 以 `run-as: package` 安装到 `/var/packages/cqlan-gateway/target/`（实际 `/volume1/@appstore/cqlan-gateway`），套件用户 `cqlan-gateway` 仅有文件与状态检查权限；
- 真正需要 root 的动作（创建 TUN、加路由、改 iptables、启动 `cqgw`）由管理员 SSH 登录后**以 root 执行一次** `cqgw-setup.sh` 完成；它在 `/etc/sudoers` 追加一条受限规则（仅允许套件用户运行那一个初始化脚本），这样套件中心里的「启动/停止/状态」也能工作；
- 初始化后 `cqgw` 以 root 运行，日常改配置（allow_lan、路由、状态页口令等）在状态页或 CLI 即可，不再需要 SSH。

## 1. 准备邀请

在服务端管理后台对「网关客户端」站点（如 `nas`）生成邀请：下载 `.cqlan` 文件或复制 `cqlan://v1/…` 链接（含一次性激活码 + 路由同步地址）。站点已绑定旧设备时先在后台「解绑设备 / 重发邀请」。

## 2. 安装套件

1. 套件中心 → 手动安装 → 选择 `cqlan-gateway-<版本>.spk`（未签名提示未知来源时确认继续）。
2. 装完套件处于「已停止」属正常：等待 SSH 一次初始化。
   - 也可把 SPK 传到一个共享文件夹，SSH 里 `sudo /usr/syno/bin/synopkg install /volume1/xxx/cqlan-gateway-<版本>.spk` 安装。

## 3. SSH 执行一次提权/初始化

在 DSM 控制面板 → 终端和 SNMP 开启 SSH（本机 SSH 端口以面板显示为准），电脑 SSH 登录群晖（管理员账号）后：

```bash
sudo sh /var/packages/cqlan-gateway/target/bin/cqgw-setup.sh \
     --invite /volume1/downloads/nas.cqlan \
     --allow-lan \
     --web-listen 0.0.0.0:8099 \
     --web-password '换成状态页口令'
```

或用链接：`sudo sh .../cqgw-setup.sh --link 'cqlan://v1/...' --allow-lan`。

脚本会：
1. 按架构（x86_64→amd64 / aarch64→arm64）复制 `cqgw`、`rawgre` 到 `/usr/local/bin/`；
2. 导入邀请到 `/usr/local/etc/cqlan-gateway/config.json`（目录 700、文件 600；密钥/设备密钥同目录）；
3. 应用 `--allow-lan`（默认关闭：只允许访问 NAS 本机；需要共享 NAS 所在局域网时显式加此参数或状态页打开）、`--web-listen`、`--web-password`；
4. 安装 root 初始化脚本 `/usr/local/etc/init.d/S99cqlan-gateway`；
5. 在 `/etc/sudoers` 追加一条受限免密规则（备份 `/etc/sudoers.cqlan-bak`），仅放行套件用户执行该初始化脚本 → 套件中心的启动/停止/状态生效；
6. 启动 `cqgw`：首次自动调用 `/api/activate` 完成一次性设备绑定，并同步服务端路由。

## 4. 验证

浏览器打开 `http://<NAS_IP>:8099/`（设了口令用账号 `admin` + 口令）：
- 「已连接」「已绑定设备」「路由来源：服务端同步 rN」；
- `sudo /usr/local/bin/cqgw status --config /usr/local/etc/cqlan-gateway/config.json`；
- 从服务端/其他站点 ping NAS 隧道 IP 应通；开启 allow_lan 后，从 Karing/其他站点访问 NAS 所在局域网其他主机应通；
- 套件中心 → CQ-LAN 网关：状态「运行中」，可启动/停止。

## 5. 开机自启

`/usr/local/etc/init.d/S99cqlan-gateway` 已随初始化安装；如 NAS 重启后未自动拉起，在 DSM **控制面板 → 任务计划 → 新增 → 触发的任务 → 开机**，运行命令填：

```sh
/usr/local/etc/init.d/S99cqlan-gateway start
```

（套件中心里停止/启动随时可用。）

## 6. 配置修改 / 升级 / 换绑 / 卸载

- 改配置：状态页表单（`allow_lan`、局域网段、网卡、监听/口令、路由等）保存即应用；或 `sudo /usr/local/bin/cqgw set --config /usr/local/etc/cqlan-gateway/config.json allow_lan=true`。
- 升级：套件中心手动安装新 SPK（或在 SSH 用 `synopkg install`）；装上后 `preupgrade/postupgrade` 会自动停/起服务；然后重新执行一次 `cqgw-setup.sh`（不带 `--invite` 保留现有配置，只更新二进制/脚本）。
- 换绑/换设备：后台「解绑设备」→ 新邀请 → `cqgw-setup.sh --invite 新文件 --allow-lan`。
- 卸载：先 `sudo sh /var/packages/cqlan-gateway/target/bin/cqgw-setup.sh --uninstall --purge`（停服务、删二进制/初始化脚本、`cqgw cleanup` 清路由与 iptables、从 `/etc/sudoers` 移除本套件规则、删 `/usr/local/etc/cqlan-gateway`），再到套件中心卸载「CQ-LAN 网关」。

## 7. 实测记录（2026-12-26，DSM 7.2.2-72806 Update 4，DS3617xsII x86_64，临时站点 `dsmtest`）

- SPK 制作踩坑（构建脚本已固化）：
  1. SPK 外层必须是**非压缩 tar**（`tar -cf`，`INFO` 为首个成员、无 `./` 前缀、ustar 格式），gzip 外层会报 `Failed to extract package INFO`；
  2. 必须带 `PACKAGE_ICON.PNG`（64×64）与 `PACKAGE_ICON_256.PNG`（256×256）；
  3. `conf/privilege` 只能 `{"defaults":{"run-as":"package"}}`；写 root 会报 313；
  4. 升级需要 `preupgrade/postupgrade`（及 `preinst/preuninst/postuninst`），否则报 261。
- 安装：`synopkg install` 成功（`stage=installed_and_stopped`），`/var/packages/cqlan-gateway/target/bin/{cqgw,rawgre}-{amd64,arm64}` 与 `cqgw-setup.sh` 就位。
- 初始化：`cqgw-setup.sh --invite ... --web-listen 0.0.0.0:8099` → 自动激活绑定成功（`设备激活：已绑定设备`）、隧道 `rawgre0 100.100.100.57/24`、外层网卡自动探测 `ovs_eth0`、路由同步 `来源 sync, rev 21`（自动忽略与服务端同网段的 `192.168.88.0/24`，避免劫持本机 LAN）；CT127 ping 隧道 IP 2ms；`http://192.168.88.200:8099/` 返回 200。
- allow_lan：开启后 `iptables` 出现 `CQLAN_GW_NAT`（对隧道网段+远端网段 `-o ovs_eth0 MASQUERADE`）与 `CQLAN_GW_FWD` 双向 ACCEPT；关闭后清 NAT、保留双向 DROP 隔离。
- 套件中心：`synopkg status` running；`synopkg stop/start` 通过 sudoers 受限规则正常停/起 `cqgw`。
- 升级（同版本重装/修复）：`preupgrade/postinst/postupgrade` 全部 code 0，`installed_and_started`。
- 卸载：`cqgw-setup.sh --uninstall --purge` + `synopkg uninstall` 后：`/var/packages/cqlan-gateway` 消失、`/usr/local/bin/cqgw*`、初始化脚本、配置目录、`rawgre0`、iptables 链全部清理，`/etc/sudoers` 恢复为备份内容。
- 备注：SSH 端口为面板自定义端口（本机 14567，不是 22）；DSM 上 `getent` 不存在，脚本已避免依赖。
