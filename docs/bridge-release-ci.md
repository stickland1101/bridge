# Bridge 发布 CI：公开仓 release 同步与公开 GHCR 镜像

公开分发面（源码仓私有、匿名可下载）：

- 公开仓 `stickland1101/bridge-release` 的 GitHub Release（v0.1.0 已有
  `bridge-windows-amd64.exe` + `.exe.sha256` + `install-bridge.ps1`，匿名可下载）。
- 公开 GHCR 镜像 `ghcr.io/stickland1101/bridge-{control,relay,executor}`
  （匿名拉取已核实 200；`bridge-lane` 故意不推、保持私有，属部署动作）。
  P0 起 CNB 自动链路只构建/推送 `control`/`relay`；`executor` 仅作为 Dockerfile
  stage 供 `control` 复制 `acp-bun`，不再推新镜像（`bridge-executor` 现有包保留，
  GitHub Actions 手动兜底矩阵仍含 `executor`/`lane`）。

dash 与 onboard bootstrap 包生成的 Windows 安装命令指向公开仓
`stickland1101/bridge-release` 的 v0.1.0 Release（`install-bridge.ps1` + 显式固定
`bridge-windows-amd64.exe` 与同名 `.sha256`，含 `Set-ExecutionPolicy -Scope Process Bypass`
与 `-DownloadUrl/-Sha256`）；已验证镜像 `code.stickland.top/dl` 仍是仓库内安装器的
默认源/备用镜像（生成命令显式传公开仓 URL，不依赖该默认值）。

## 触发矩阵（现状核实后选型）

选型：**CNB 为自动主链路**（GitHub Actions 分钟数有限、不自动烧分钟），
**GitHub Actions 仅手动兜底**。两条链路共用同一同步脚本
`scripts/sync-bridge-release.sh` 与同一构建脚本 `scripts/build-windows.sh`。

| 事件 | CNB（`.cnb.yml`） | GitHub Actions |
| --- | --- | --- |
| `v*` tag 推送 | docker 推 GHCR（control/relay，tag=`<version>`/`latest`/`sha-<short7>`；executor 只作 stage 不推）+ windows 构建并同步公开仓 release | `docker.yml` 推 GHCR；`release-publish.yml` 不自动触发 |
| `windows-v*` tag 推送 | windows 构建并同步公开仓 release（归一为 `vX.Y.Z`）；不推 GHCR | `windows-build.yml` 仅构建存 artifact，不发布 |
| 提升到 `main`（beta 合入 main） | docker 推 GHCR（control/relay，`latest`/`sha-<short7>`；executor 只作 stage 不推）；windows 仅传 CNB OCI 内网制品（仅 Windows 相关路径变更时自动触发，可手动） | `docker.yml` 推 GHCR；`windows-build.yml` 仅构建 |
| 手动 | web/api_trigger windows 构建仅传 OCI 内网 | `release-publish.yml` 手动兜底（`dry_run` 默认 true） |

提升口径：镜像与资产都随「合入 `main`」和「打 tag」发布，beta 分支本身
不触发任何对外推送。

## 同步脚本

`scripts/sync-bridge-release.sh`：按 `TAG` 在公开仓找 release（无则创建，
非 draft，含 `-` 的版本标记为 prerelease），同名旧资产先删后传（幂等），
资产集与 v0.1.0 一致并附 `uninstall-bridge.ps1`/`SHA256SUMS`（构建存在才传）。
不传 arm64（镜像只提供 amd64）。本地先校验 `.sha256`/`SHA256SUMS` 与
`VERSION` 文件一致，失败在任何网络写操作前退出。

回测（不发布、不需要真 token）：

```sh
VERSION=<x.y.z> ARCHES=amd64 bash scripts/build-windows.sh
TAG=v<x.y.z> DRY_RUN=1 bash scripts/sync-bridge-release.sh   # 只打印计划
bash scripts/test-sync-bridge-release.sh                     # mock GitHub API 单元回测（本地，不发外网请求）
```

mock 回测（`scripts/test-sync-bridge-release.sh`，假 token + 假 dist，
`GITHUB_API_BASE` 指向 127.0.0.1 mock）覆盖：dry-run 无 token 零请求、
无 secret 非 dry-run fail-closed 明确报错且零请求、只有 `GHCR_PAT` 而缺
`BRIDGE_RELEASE_PAT` 时同样 fail-closed 且零请求（不回退）、sha256 不符网络前
退出、release 不存在时创建并上传（字节逐一核对）、同名旧资产先删后传。

GitHub 手动兜底（`release-publish.yml`）两条口径：checkout 固定为输入
tag 本身（tag 须已存在于本仓，保证构建代码即被发布代码）；非 dry-run
时第一步校验仓库 secret `BRIDGE_RELEASE_PAT`，缺失即 `::error::`
退出（fail-closed），dry-run 只打印提示不要求 secret。CNB 主链路在
`windows-release-tag-push` / `windows-release-tag-push-win` 的**第一步**
显式校验 `BRIDGE_RELEASE_PAT`，缺失即在构建前 fail-closed 报错退出，
不再回退 `GHCR_PAT`；同步脚本自身也会在非 dry-run 且缺 `BRIDGE_RELEASE_PAT`
时明确报错退出（双重 fail-loud）。

## 密钥（只引用名字，值不入仓）

| 变量名 | 用途 | 注入位置 |
| --- | --- | --- |
| `BRIDGE_RELEASE_PAT` | 对 `bridge-release` 有 Contents 写权限的 PAT（release 同步唯一使用） | CNB：须先加入 cnb-keys 的 `envs.yaml` 允许名单；GHA：repo secret |
| `GHCR_PAT` | 仅 GHCR 镜像推送（CNB 既有）；**不用于** release 同步 | CNB cnb-keys `envs.yaml`（已有） |

注意：CNB 的 `envs.yaml` 历史允许名单只有 `GHCR_PAT`/`CLOUDFLARE_*`，
`BRIDGE_RELEASE_PAT` 若未加入，CNB 流水线里该变量为空；此时流水线首步与
同步脚本都会明确报错退出（fail-loud，不静默回退 `GHCR_PAT`）。正式发布前
需由用户/executor 将 `BRIDGE_RELEASE_PAT` 加入 cnb-keys 的 `envs.yaml`
允许名单（或配置为 GHA repo secret），本仓只引用变量名、不写值、不代办。

## GHCR 公开可见性（一次性包级设置，CI 配置改不了）

推送配置（`docker.yml` 与 CNB docker 流水线）决定「推不推、推成什么
tag」，包的公开/私有是 GHCR 包设置，无法由 workflow 字段表达。对每个
已推送包（`bridge-control`/`bridge-relay`/`bridge-executor`）在 GitHub
上确认一次：Package settings → Visibility 改为 Public（或建包时随
公开仓关联）。`bridge-lane` 保持不推、不公开。匿名核实方法：
`GET https://ghcr.io/token?service=ghcr.io&scope=repository:stickland1101/<pkg>:pull`
拿匿名 token 后 `GET /v2/stickland1101/<pkg>/manifests/latest` 应为 200。

## 未核实项

- CNB Runner 出网到 `api.github.com`/`uploads.github.com` 与
  `BRIDGE_RELEASE_PAT` 对公开仓的实际写权限：未实测（且该 secret 尚未由
  用户配置，流水线会在首步 fail-loud），第一次真实 tag 发布即是验证；
  失败只影响该次同步（资产构建产物仍在 runner/OCI vm 中），重推 tag 或用
  GHA 手动兜底可补发。
- CNB 对 `"windows-v*"` 顶层 pattern 的匹配语义按既有 `"v*"`/`"feat/**"`
  同口径假定，未实测；不匹配时改用 `v*` tag 即可（两条流水线等价）。
