# 进度同步流程（版本 / 文档 / 门户页面 / GitHub）

用户规则（2027-01-02）：**每次有新进度都要留好版本，相应的文档，`http://192.168.88.61:8088/portal` 页面，还有 GitHub 都要同步更新**。四处必须同批完成，不允许只改其中一两处。

## 四处落点

| # | 对象 | 落点 | 负责内容 |
|---|---|---|---|
| 1 | 版本 | [CHANGELOG.md](CHANGELOG.md) + `v*` tag | 版本台账条目（版本号 / 日期 / commit / 内容）；够格时打 tag 触发 GitHub Actions 自动 Release |
| 2 | 文档 | 仓库 `docs/*`、工作区 `H:\tools\cq-lan\README.md`、`.workbuddy\memory\<日期>.md` | 进度、实测结论、待办、状态块（README 内 `<!-- SYNC:STATUS-BEGIN/END -->`） |
| 3 | 页面 | `http://192.168.88.61:8088/portal`（CT127=192.168.88.61，公网映射 `http://198712161.xyz:18088/portal`） | 下载目录 `CT127:/var/lib/cqlan/downloads` 中的新成品与 `CHANGELOG.md`；模板/文案改动进 `internal/web/portal.go`、`portal.html` |
| 4 | GitHub | `github.com/78757838/cqlan` | `git add/commit/push`；Release 资产与说明；滚动预发布 `luci-app-latest` |

## 门户页面的同步机制

- `/portal` 由服务端内嵌模板 `internal/web/portal.html` 渲染，`internal/web/portal.go` 的 `buildPortalData` 扫描 `cfg.Portal.DownloadsDir`（生产为 `/var/lib/cqlan/downloads`）自动生成下载列表；页脚 `服务端版本 v{{.Version}}` 来自编译时 `-ldflags -X main.Version=...`。
- `downloadNote(name)` 推断每个文件的说明；`luci-app-cqlan-*.apk` / `.ipk`、`cqlan.rsa.pub`、`SHA256SUMS` 有专门文案。
- 下载目录中的 `CHANGELOG.md` 会被渲染成页面「最近更新」区块（最多 40 行，`html/template` 自动转义），且不会重复出现在下载列表里。**因此把台账同步到下载目录，就等于把进度发布到页面**，无需重新编译服务端。
- 只在下载目录放文件，不重启服务、不影响现网隧道；旧版服务端（v0.9.0）不会显示「最近更新」区块，但下载列表仍会立即刷新。
- 2027-01-02 已把生产 CT127 升级到 v0.10.1：页脚显示 `服务端版本 v0.10.1`，「最近更新」区块渲染本台账；升级过程见下「生产服务端升级」节。

## 一键同步

```bash
unset http_proxy https_proxy HTTP_PROXY HTTPS_PROXY   # 本机默认代理会拦 88 网段与 GitHub
python H:/tools/cq-lan/scripts/sync_progress.py \
  --version 0.10.1 \
  --note "门户页显示最近更新 + 四处同步流程" \
  --tag --from-release v0.10.1 --wait-release 600
```

脚本按 版本台账 → 文档 → GitHub（push/tag/Release）→ 页面 的顺序执行，最后打印 ✅/⚠️ 校验清单。常用参数：

| 参数 | 作用 |
|---|---|
| `--version` / `--note` | 必填，版本号与本次进度说明 |
| `--status` | 替换工作区 README 的状态块（多行文本） |
| `--tag` | 打 `v<version>` tag 并 push，触发 `release.yml` 自动构建全平台包 |
| `--from-release TAG` | 先把该 Release 的 `.apk` / `.ipk` / 公钥 / 校验和拉到 `packaging/openwrt/dist/`，再同步到门户 |
| `--assets FILE...` | 额外上传到 `v<version>` Release 并同步到门户下载目录 |
| `--wait-release N` | 轮询最多 N 秒等 Release 资产出现 |
| `--rolling` | 用 dist 里的资产直接刷新滚动预发布 `luci-app-latest`（4 资产 + 4 行 `SHA256SUMS` + 说明），用于 PAT 无 `workflow_dispatch` 权限时 |
| `--only-version VER` | 页面只同步 dist 中文件名含该版本的 `.apk` / `.ipk`，避免历史包混进下载目录 |
| `--no-docs` / `--no-portal` / `--no-github` | 只执行其中几步（排障用） |
| `--dry-run` | 打印动作不落盘 |

批量上传由 `scripts/ct127_put_batch.py` 在**单个 PVE SSH 会话**里完成（`local|remote[|mode]` 参数）——PVE SSH 在短时间内连续登录会报 `Error reading SSH protocol banner`，逐文件建连接会失败。`sync_progress.py` 自动带上 `--gen-sha`：上传完成后在同一会话内用 `sha256sum` 重新生成 `/var/lib/cqlan/downloads/SHA256SUMS`（只列目录里真实存在的文件并 `sha256sum -c` 自检），因此页面上的校验和永远与实际可下载文件一致，不会出现 Release 全量 `SHA256SUMS` 在本地目录里大量 `FAILED open or read`。

## 手工分步（脚本不可用时）

```bash
# 1 版本：编辑 docs/CHANGELOG.md 追加条目；必要时打 tag
cd H:/tools/cq-lan/cqlan
git tag -a v0.10.1 -m "v0.10.1: <进度说明>" && git push origin v0.10.1

# 2 文档：更新 README 状态块、相关 docs、.workbuddy/memory/<日期>.md

# 3 页面：上传新成品与台账
python H:/tools/cq-lan/scripts/ct127_put.py H:/tools/cq-lan/cqlan/docs/CHANGELOG.md /var/lib/cqlan/downloads/CHANGELOG.md
python H:/tools/cq-lan/scripts/ct127_put.py <新包> /var/lib/cqlan/downloads/<新包>
curl -s http://192.168.88.61:8088/portal | grep '<新包>'

# 4 GitHub：提交并核对 Release 资产
git add -A && git commit -m "docs: <进度说明>" && git push origin main
python H:/tools/cq-lan/scripts/gh_release_upload.py v0.10.1 <额外资产...>
```

校验：`sha256sum -c SHA256SUMS`、页面出现新文件与「最近更新」、`git rev-list --left-right --count origin/main...HEAD` 为 `0	0`、Release 资产数与 `SHA256SUMS` 一致。

## 版本与发布约定

- 打 `v*` tag → `.github/workflows/release.yml` 构建 6 架构 Linux 包、`CQ-LAN.exe`、网关/服务端 SPK、fnOS fpk，以及签名的 LuCI `.apk` / `.ipk`（需 Secret `CQLAN_APK_SIGN_KEY`），用 `softprops/action-gh-release` 发布并生成 Release Notes。
- `packaging/openwrt/**` 变更 → `.github/workflows/luci-packages.yml` 构建 LuCI 包并刷新滚动预发布 `luci-app-latest`（4 资产 + `SHA256SUMS`）。
- 门户下载目录里的包应与 `v<最新版>` Release（或 `luci-app-latest`）一致；同步后 `SHA256SUMS` 也要一并更新，避免页面上的校验和对不上。

## 网络不稳时的兜底（2027-01-02 实测）

- 本机 `http_proxy=127.0.0.1:52891` 会拦 88 网段与 GitHub，所有命令前先 `unset http_proxy https_proxy HTTP_PROXY HTTPS_PROXY`；GitHub 偶发 `Failed to connect to github.com:443`，用 `curl --retry 5 --retry-all-errors` 或稍后重试。
- `git push origin <tag>` 失败而 `api.github.com` 可用时，可用 REST API 创建 tag ref：`POST /repos/78757838/cqlan/git/refs`，body `{"ref":"refs/tags/v0.10.1","sha":"<commit>"}`，返回 201 即触发 `release.yml`（与 push tag 等价）。
- 细粒度 PAT 无 `actions:write` 时 `workflow_dispatch` 返回 `403 Resource not accessible by personal access token`，改用 `--rolling` 直接刷新 `luci-app-latest`。
- **`git push` 不可用时优先用 `scripts/gh_sync_tree.py`**：它用 Git Data API 把本地 HEAD 整棵树一次性建成 tree + commit，再 `PATCH /git/refs/heads/main`，只产生**一次 push 事件**。逐文件 `PUT /contents/<file>` 虽然也能同步，但每个文件都会触发一次 CI，中间态树（例如 `admin.go` 已引用新 handler 而 `overview.go` 还没上传）会让 `go vet ./...` 失败，出现一串红色 run（2027-01-02 v0.10.2 实测：9 个文件 → 5 个中间态 ci failure，最终 main 的 ci 与 release 均 success）。用法：
  ```bash
  python H:/tools/cq-lan/scripts/gh_sync_tree.py --message "feat: ..." --tag v0.10.3 --dry-run
  ```
- PVE SSH（`198712161.xyz:18022`）有间歇访问控制：banner 会返回 `Not allowed at this time`，连续登录报 `Error reading SSH protocol banner`。`ct127_put_batch.py` 与 `ct127_upgrade.py` 都用单会话 + 探测等待（`--wait N`）规避；不要拆成多个 SSH 连接。

## 生产服务端升级（2027-01-02 已执行，v0.9.0 → v0.10.1）

脚本 `H:/tools/cq-lan/scripts/ct127_upgrade.py`，把等待 SSH 窗口、预检、上传、替换、重启验证、失败自动回滚收进**单个 PVE SSH 会话**：

```bash
cd H:/tools/cq-lan && unset http_proxy https_proxy HTTP_PROXY HTTPS_PROXY
# 只读预检（打印 ExecStart 路径 / 当前版本 / 服务与健康 / rawgre / 磁盘 / 下载目录）
python scripts/ct127_upgrade.py --preflight-only
# 正式升级（--bin 默认 cqlan/build/cqlan-0.10.1-linux-amd64；--bak-suffix 指定备份名）
python scripts/ct127_upgrade.py --bin cqlan/build/cqlan-0.10.2-linux-amd64 --version 0.10.2 --bak-suffix v0101 --wait 600
```

关键约束（都已在脚本内实现）：
- 二进制路径由 `systemctl cat cqlan` 的 `ExecStart` 自动解析，不写死；升级前备份到 `<BIN>.v090.bak`，已存在则不覆盖。
- 替换用**同目录 `mv` 原子重命名**，不用 `cp` 覆盖正在运行的可执行文件（`ETXTBSY: Text file busy`）。
- 上传后先断言 staged 文件 sha256 与本地一致、`--version` 含目标版本，才动现网二进制。
- 重启后逐项验证：`systemctl is-active cqlan`、`/healthz`、`--version`、门户页脚版本、「最近更新」区块、`rawgre` 与 `rawgre0` 流量；**任一失败自动回滚备份并重启**，打印 `ROLLBACK_DONE`。
- `pct exec` 的非交互 bash 的 PATH 不含 `/usr/local/bin`，脚本内一律用绝对路径 `$BIN --version`。
- 日志落 `H:/tools/cq-lan/_check/ct127-upgrade.log`。

本次实测：`/usr/local/bin/cqlan` v0.9.0（8,646,808 B）→ v0.10.1（8,659,096 B，sha256 `1b36a0d55ad2020e47028ba59a85d4d2283e5757f489b6fb7595b8418c916774`），`HEALTH_OK=1`、`NEW_VERSION=cqlan 0.10.1`、`PORTAL_FOOTER=服务端版本 v0.10.1`、`PORTAL_RECENT=3`、`RAWGRE=active`、`UPGRADE_OK`。

## ⚠️ 影响面大的操作（先讲后果再执行）

- **生产 CT127 服务端升级 / 门户模板逻辑改动**：替换二进制并 `systemctl restart cqlan` 会短暂中断现网三站点隧道；模板改动需 `go test ./...` → `GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.Version=<ver>" -o build/<bin> ./cmd/cqlan` → 走上面的升级脚本。仅同步下载目录不需要重启服务。
