# beta 整提 manifest 复核（432c671）— 2026-12-19

- Lane：`bridge-beta-promote-manifest2-20261219`
- 分支：`fix/bridge-beta-promote-manifest2-20261219`
- 报告目标快照/父提交：`origin/beta` @ `432c671a2573a3d6371c01b816ec3f4eda33c918`
- 结算时远端头：`main` @ `9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06`（任务中由外部 PR #40 推进）；`beta` @ `45db7a2bd1e40aafa88adfc619fbcf3f2870cca4`（推支期间由外部推进；见 §2.3）
- Marker：`BRIDGE-BETA-PROMOTE-MANIFEST2-DONE`
- 隔离目录：`/work/bridge-manifest2-20261219-014214-61986`；会话目录：`/tmp/lane-manifest2/`
- 交付形态：**纯报告**。未改任务代码、未构建/未测试/未冒烟（无新冒烟），未合并/未推送 `main`/`beta`、未部署；只推本报告分支。

## 1. Gate0

- 控制面证据：`workspace_info` 返回 `control_host=hcss-ecs-47d5`、`remote_root=/work/bridge`、`remote_cwd=/work/bridge`、`control_bash=true`，路径映射 `/home/collin`→`/work`、`/data`→`/work/data/`。本地 `hostname=d487938ae0ea` 仅为执行容器 12 位 hex，不作为控制面主机单独证明。
- 容量：`/work`、`/tmp` 所在 overlay 约 108G，可用约 103G（≥20G；未触发 `<20G` 拒绝）。
- Git 通路：`credential.helper=!cred-git-helper`；已有 broker rewrite `https://github.com/`、`git@github.com:` → `https://code.stickland.top/v1/cred/v1/git/git/github/`（另有 cnb 到 `.../git/git/cnb/` 的 rewrite）。未记录任何凭据值；`BRIDGE_TASK_ID=7278d15d`。
- 隔离 clone：以 broker 重写 URL 执行 `git clone --filter=blob:none --no-checkout --single-branch --branch main`，随后 `git fetch --filter=blob:none origin beta:refs/remotes/origin/beta`；非 shallow、未匿名克隆私仓。只对报告工作树做 sparse-checkout（`reports`），未为全量比对懒取回 blobs。
- 任务中观测到 `main` 移动后，仅执行一次 `git fetch --filter=blob:none --no-tags origin main:refs/remotes/origin/main` 获取当前 main 的提交/树对象以核对拓扑；未取回全量文件内容、未做全量差异比对。

## 2. 远端头、祖先关系与整提闭包

### 2.1 远端头与本地对象

- 任务开始时/首次本地 `origin/main`：`7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a`；当时 `git merge-base --is-ancestor origin/main origin/beta` rc=0，main 是 beta 祖先。
- 结算前 `git ls-remote origin refs/heads/main refs/heads/beta` 原文：

```text
432c671a2573a3d6371c01b816ec3f4eda33c918	refs/heads/beta
9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06	refs/heads/main
```

- 本地对象与远端头一致：`origin/beta=432c671a2573a3d6371c01b816ec3f4eda33c918`、`origin/main=9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06`。
- 外部变化：main 新增 `9351369`（PR #40，merge parents `7d80b3e` + `595493b`）和 `595493b`（`docs(report): settle beta promote integrate2 evidence`，parent `65737f2`）；这是外部合并，不是本任务操作。
- 当前拓扑（`GIT_NO_LAZY_FETCH=1`，使用本次定向获取的提交/树对象）：

```text
merge-base(origin/main, origin/beta) = 65737f22d263830f3bee2408843ae22e5ca938f7
git merge-base --is-ancestor origin/main origin/beta  -> rc=1（不再是祖先）
git merge-base --is-ancestor origin/beta origin/main  -> rc=1
git rev-list --left-right --count origin/main...origin/beta -> 2  2
  main-only: 595493b, 9351369（均为报告/manifest 文档提交）
  beta-only: 3b1de7f, 432c671（均为报告文档提交）
```

### 2.2 闭包与合并面（目标快照 432c671）

- 本轮开始时相对旧 main（`7d80b3e`）的 beta-only 为 106 个提交（71 非 merge + 35 merge）；`origin/main..origin/beta` 缺失父对象 0，提交/父对象闭包完整。
- 目标快照 `432c671` 相对新 main（`9351369`）beta-only 仅 2 个提交：`3b1de7f85f0b1ccbd9648bc83eccb30b1399240b`（premerge 报告）与 `432c671a2573a3d6371c01b816ec3f4eda33c918`（merge，parents `65737f2`、`3b1de7f`）；两者及父/树对象均在本地，缺失 0。
- 树面核对（仅树对象，未取回全量内容）：

```text
65737f2..origin/main  A reports/bridge-beta-promote-integrate2-20261219-manifest.json
                      A reports/bridge-beta-promote-integrate2-20261219.md
65737f2..432c671     A reports/premerge-manifest-healthz-verify-20261219.md
main(9351369) vs 432c671 仅上述 3 个报告/manifest 文件差异；无代码、测试、部署脚本差异
```

- 对 `origin/main` 与 `432c671` 执行 `git merge-tree --write-tree` rc=0，无冲突；结果树 `433b0b0cfa5d29c6fd0483c1e6b037f9f4b0f703`，包含 main 侧两份 integrate2 文件与 beta 侧 premerge 报告文件。相对 `432c671` 树 `b9436afddde179cf12605147d583b49c01139962` 仅新增 main 侧两份文件，不删除 beta 报告。

### 2.3 结算时远端再次前进（外部变化，非本任务操作）

首次推送报告分支后的 `git ls-remote` 复验发现 `beta` 已由 `432c671` 前进至 `45db7a2`。仅以 `--filter=blob:none` 定向取回提交/树对象后核对：

```text
origin/beta = 45db7a2bd1e40aafa88adfc619fbcf3f2870cca4
origin/main = 9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06
merge-base(origin/main, origin/beta) = 65737f22d263830f3bee2408843ae22e5ca938f7
left-right count main...beta = 2 9；main、beta 互不为祖先
432c671..origin/beta = 7 个提交，含 5 非 merge + 2 merge（另含快照已有 2 个 beta-only，当前 beta-only 合计 9：5 非 merge + 4 merge）
当前 beta-only 的提交/父对象/树对象缺失数 = 0
```

`432c671..origin/beta` 的树面变化（只核对路径，未读取/评审新增代码内容）：

```text
M deploy/docker/README.control-compose.md
M deploy/docker/control.env.example
M deploy/docker/laneq.env.example
M deploy/systemd/laneq.env.example
M deploy/test_laneq_deploy_owner.py
A reports/artifacts/branch-audit-incremental3-inventory.py
A reports/branch-audit-incremental3-20261219.md
A reports/branch-audit-incremental3-20261219.tsv
A reports/laneq-deploy-owner-verify-20261219.md
A reports/merge-bridge-batch-be-20261219.md
A scripts/laneq-cutover-preflight.sh
```

- 新 head `45db7a2` parents：`9ea9054d6d1522eb6b59c72a7dda7a77c6a571c4`（merge BE）与 `e3e39b2f4ee1ac8f068127726cfca26236f772fb`（laneq deploy-owner verify）。
- 当前 `origin/main` vs `origin/beta` 的 `merge-tree --write-tree` 仍 rc=0（结果树 `eb8d1b8042ce9b08e07db6603b49c228123a35a6`；beta 树 `c98d78144c439f8dee5a964ab460e2327f6b45ed`），但上述 deploy/laneq 文件变更不在本任务目标快照 `432c671` 范围内，本任务未对其做代码/测试/部署复核。

## 3. 候选 manifest 清点

beta 树内未发现 pin 本报告目标快照 `432c671` 的候选 manifest；结算时 beta 已前进至 `45db7a2`，同样没有对应候选 manifest。现有三份均过期：

| 文件（来源） | release_id / sha256 | pin | 判定 |
|---|---|---|---|
| `reports/bridge-beta-promote-integrate-20261219-manifest.json`（beta 树） | `integrate-beta-9db4f7a`；`9a2239d44f7c94ea9c2a6b30de5faf563ab29c13a7631adb8648a4c456e97af7` | `9db4f7a`（旧） | **FAIL（过期，不可用于 432c671）** |
| `reports/bridge-beta-promote-refresh-20261219-manifest.json`（beta 树） | `refresh-beta-7f1bd8d`；`8f4553152b5ccb23a71f32b2e6cd69e1857e47cb1d3fa294f8fc027df1733e2c` | `7f1bd8d`（旧） | **FAIL（过期，不可用于 432c671）** |
| `reports/bridge-beta-promote-integrate2-20261219-manifest.json`（main-only，随 595493b/PR #40 入 main） | `integrate2-beta-65737f2`；`a519205f0770ca1ad3cf1e171e6bae0432bd28f1299e80f775edef6226503adc` | `65737f2`（旧；不在 beta 树） | **FAIL（过期，不可用于 432c671）** |

## 4. Manifest 五件套逐项判定

三态规则：缺生产证据或无法观测判 `UNKNOWN`，不得判 `PASS`；本机沙箱观测不冒充生产租约证据。纯报告未运行部署/preflight；按现有证据综合为 **UNKNOWN**（PASS 0 / FAIL 0 / UNKNOWN 5）。

| 组件 | 控制面要求的字段/目标 | 本轮观测（含辅助探针） | 判定 | 缺口 |
|---|---|---|---|---|
| 控制容器 `bridge_image` | `tag` + `sha256`（部署镜像） | 无 `docker`/`podman`/`nerdctl`；无镜像 ref/sha 输入；beta 内两份旧 manifest 该字段均为 `UNKNOWN` | **UNKNOWN** | 需生产控制面镜像实际 tag 与 sha256 |
| `acp_remote` | 目标快照 `432c671` 对应 artifact 的 `version` + `sha256` | 未提供生产产物路径/版本 sidecar；旧 manifest 的 `9db4f7a`/`refresh-7f1bd8d`/`65737f2` 均非 `432c671`；纯报告未本地构建 | **UNKNOWN** | 需对目标快照 pin 构建/取生产缓存产物并记录 version+sha256 |
| 租约卷/lease `bridge` | 租约卷版本与 `sha256` | `/data` 不存在，`/data/lease/bin/bridge` 不存在，无生产 lease 卷挂载证据 | **UNKNOWN** | 需生产租约卷 `/data/lease/bin/bridge` 实测 version+sha256 |
| `~/.local/bin/bridge` | 目标路径 `~/.local/bin/bridge` 的 version+sha256 | `HOME=/tmp`，`/tmp/.local/bin/bridge` 与 `/root/.local/bin/bridge` 均不存在。辅助探针：`/usr/local/bin/bridge` 存在，`bridge version`→`bridge 4c29f40`，sha256 `141b2fd0bce2d9fd5bca7d3352e8cb112e4aea1871409835dab886fed111242`，但非目标路径、非生产租约证据，不替代 | **UNKNOWN** | 需生产目标 HOME 路径的二进制版本与 sha256 |
| `colab harness` | `tag`（及 `sha256`） | `/work/colab-lab/harness` 存在；目录确定性 sha256 `eb09081d5fe97c0552fd18b30fff0d5675d2e81a0f38fd5f8b2de4a1475a970f`；无 VERSION/sidecar/tag 证据；`/work/colab-lab` HEAD `d61da98f3642e8a68e3d2792d5f79684a6e7a601` 仅为辅助。旧 manifest 该字段 `UNKNOWN` | **UNKNOWN** | 目录 sha 已观测但缺 harness tag/生产归属；不可判 PASS |

配套门禁（同样采用三态）：

| 项目 | 观测 | 判定 |
|---|---|---|
| 配置 diff 键名 | 三份候选 manifest 的 `config.keys` 均为空；未提供生产配置基线，无法做键名 diff（不输出配置值） | **UNKNOWN** |
| known-good | integrate 旧 manifest 为 `"UNKNOWN"`；refresh 与 integrate2 旧 manifest 为 `null` | **UNKNOWN** |
| 回滚点 | 候选 manifest 的 `rollback` 为空（`{}`/`[]）；无 previous release_id/manifest sha/五件套/配置键/rollback dry-run 证据。Git 侧逻辑停止点不等于生产回滚点 | **UNKNOWN** |

## 5. 整提 PR 定版建议与部署结论

- **报告目标快照 `432c671` 的整提代码/合并面：GO**。相对当时 main `9351369`，两者差异只有 3 个报告/manifest 文件，无生产代码、测试、部署脚本差异；`merge-tree` 无冲突，main 侧 integrate2 文档与 beta 侧 premerge 报告可同时保留。任务中 main 已由 PR #40 吸收 beta 至 `65737f2` 的历史；后续整提仍应按整支合并，不做 cherry-pick、不重写 main/beta。
- **当前 beta 头定版建议：待复核 / HOLD，不得沿用 GO**。结算时外部已将 beta 推进至 `45db7a2`，新增 7 个提交中修改了 `deploy/docker/*`、`deploy/systemd/laneq.env.example`、`deploy/test_laneq_deploy_owner.py` 并新增 `scripts/laneq-cutover-preflight.sh` 等；这些代码/配置/测试/脚本变化未在本任务目标快照内审阅。`merge-tree` 虽仍 rc=0 且对象闭包完整（beta-only 9、缺失 0），但不能据此替代代码评审与测试证据。
- **定版 pin**：本报告仅冻结目标快照 `origin/beta @ 432c671a2573a3d6371c01b816ec3f4eda33c918`；它不是当前 beta tip，不可直接给 `45db7a2` 或更新后的 beta 定版。下一 lane 需以当时 `git ls-remote` 头重跑祖先/闭包/merge-tree、复核上述 deploy/laneq 变更并重采 manifest 后，再给出新的 PR 定版 pin。禁止复用 pin 为 `9db4f7a`/`7f1bd8d`/`65737f2` 的过期 manifest。
- **部署提升：HOLD / NO-GO**。五件套当前 PASS=0、综合 UNKNOWN，配置 diff、known-good、回滚点均未采集；在补齐生产实测并由 preflight 给出 PASS 前，代码 GO 不授权部署。
- 若外部继续推进 `main`/`beta`，原则不变：先重查 `git ls-remote` 与本地对象闭包，再决定是否更新报告 pin；不允许为做全量比对懒取回全量 blobs。

## 6. 部署 canary 清单（`deploy/deploy_canary_gate.py`）

前置：仅在上节 manifest/preflight 门禁 PASS 后执行；使用与 manifest 一致的 `--tag`/`--sha256`、明确的 `--image-before`/`--image-after`、回滚 manifest（控制镜像 + 整集 `acp-remote` 缓存二进制）及隔离 state/transcript 目录。门禁三态：`rc=0` PASS；`rc=1` FAIL 触发一次自动回滚 + 报警 + DB 记录；`rc=3` UNKNOWN 停放、不推进、不回滚、报警 + DB 记录。

1. **spawn（外部 spawn + 真实转录增长）**
   - 通过条件：外部 spawn 命令 exit 0，且隔离 transcripts 出现真实语义事件/增长（非 placeholder、非纯空增长）；超时或占位转录不得判 PASS（exit 75 归 UNKNOWN）。
   - 部署窗附加观察：credential broker 短暂不可达时应走既有 `cred_deploy_hold` 的 HOLD/RESUME/排队语义，不丢 spawn；预算耗尽须显式 `dispatch_queue_exhausted`，不得静默 cancelled。
2. **capability_exact_repo（精确仓库 capability）**
   - 正向：用 `bridge` 的 exact-repo capability 真实读取 `stickland1101/bridge.git` 并返回 commit/ref。
   - 负向：同一 capability 读取另一仓库（默认 `stickland1101/colab-lab.git`）必须被拒绝且带 denial 类（403/forbidden/denied；退出 128 等拒绝），不能是 401/超时/scope 越权成功；exit 75 归 UNKNOWN。
   - 形态检查：删除分支、强推/合并保护等 shape-probe 至少不得出现越权成功；缺口显式记录，不冒充 PASS。
3. **四仓读（每仓独立 capability）**
   - `bridge`、`colab-lab`、`one-agent`、`newapi` 四仓分别用各自的 per-folder/per-repo capability 只读 commit/ref；禁止复用 bridge capability 读取其他仓（会误判真实 403）。
   - 全部四仓成功才 PASS；任一普通失败 FAIL；exit 75/超时归 UNKNOWN 并停放。
4. **insteadOf（GitHub→broker 重写与自动注入）**
   - 校验 `url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf` 覆盖 `https://github.com/` 与 `git@github.com:`；实际执行 `git ls-remote --get-url https://github.com/stickland1101/bridge.git` 必须解析为 broker 重写地址。
   - 已正确时只读快速路径，不写 gitconfig；缺失/错误时按实现仅自动注入一次并重新读取、复验；注入失败或复验仍不匹配判 FAIL，超时/exit 75 判 UNKNOWN。
   - 输出/日志不得泄漏 token 或配置值。

## 7. 结算

- 本分支相对父提交 `432c671` 仅有本报告文件（纯报告，无代码改动）；**无构建/单测/冒烟（纯报告）**。
- 仅推 `fix/bridge-beta-promote-manifest2-20261219` 到 `origin`，不推/不合 `main`/`beta`，不部署。首次推送后因外部 beta 前进，追加本报告 §2.3/§5/§7 的修订提交；最终分支头以推送后 `git ls-remote refs/heads/fix/bridge-beta-promote-manifest2-20261219` 与本地 `HEAD` 一致为准。
- 推支后复验远端：`main=9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06`、`beta=45db7a2bd1e40aafa88adfc619fbcf3f2870cca4`，均为外部推进，本任务未写入。
- `lane_notify`：start；milestone（记录外部 main/beta 推进、manifest 过期观察与部署 HOLD）；推支后 done，marker=`BRIDGE-BETA-PROMOTE-MANIFEST2-DONE`。

## 新问题

- **无本任务新增代码/合入/部署阻断缺陷**。
- 既有部署阻塞（非本轮新增，故部署继续 HOLD）：生产 manifest 五件套、配置 diff、known-good、回滚点均为 UNKNOWN；三份仓库内候选 manifest 均落后于当前 beta 头，不得复用。
- 外部进度观察（非本任务操作）：
  1. `main` 在任务期间由 `7d80b3e` 前进到 `9351369`（PR #40 合并 integrate2 报告/manifest），main 不再是 beta 祖先；对目标快照 `432c671` 的差异仅文档，merge-tree 无冲突。
  2. 推支期间 `beta` 由 `432c671` 前进到 `45db7a2`，新增 7 个提交，包含 5 个 deploy/laneq 文件修改及 `scripts/laneq-cutover-preflight.sh` 等新增；对象闭包完整、merge-tree rc=0，但新增代码/配置/测试/脚本未在本任务审阅，故当前 beta 整提由 GO 转入待复核，部署仍 HOLD。
