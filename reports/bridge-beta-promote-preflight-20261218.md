# Bridge beta 提升部署 preflight 审计（BRIDGE-BETA-PROMOTE-PREFLIGHT-DONE）

> **历史快照 / STALE（随后续任务 6209 更新）**：本报告基于 `beta=1353794`、`main=b4ce142`（分叉 218/14，8 个冲突文件）。beta 已前进到 `78d64cf` 后，`main b4ce142` 已成为 `beta` 祖先、main-only=0、merge-tree 冲突 0；最新审计与提升建议见同分支 `reports/bridge-beta-promote-preflight2-20261218.md`（`BRIDGE-BETA-PROMOTE-PREFLIGHT2-DONE`）。

- 任务：`fix/bridge-beta-promote-preflight-20261218`
- 分支：`fix/bridge-beta-promote-preflight-20261218`（仅本支；不推 `main`、不推 `beta`）
- 性质：**纯报告支 / 只读审计**；未部署、未重启、未改生产配置、未合并/强推 `main` 或 `beta`、未删任何远端分支
- 隔离工作区：`/work/bridge-lane-ght-20261218`（fresh full clone）
- 会话临时目录：`/tmp/lane-ght-20261218/`
- Marker：`BRIDGE-BETA-PROMOTE-PREFLIGHT-DONE`
- 基线采样时间：`2026-12-18T14:30:03Z`（写报告前 `14:36:24Z` 复核未变）

## 结论（先看）

**本次不提部署 / 直接提升：HOLD（NO-GO until 批次 0 完成）。**

1. fresh `ls-remote` 与只读祖先审计一致：`beta` 与 `main` **已经分叉**，互不为祖先。
   - `beta-only = 218`（137 non-merge + 81 merge）
   - `main-only = 14`（9 non-merge + 5 PR merge：#32–#36）
   - `merge-base = 52f48a7396f44f800e7e127d0809660bf98a06e5`
2. `git merge-tree --write-tree origin/main origin/beta` 退出码 `1`，存在 **8 个冲突文件**。因此禁止任何直接把 `beta` 快进/合并到 `main`、禁止 force push、禁止据此部署；否则会丢失 `main-only` 14 个提交或把冲突带进发布。
3. 既有 `reports/beta-ancestor-audit-20261218.md` 基于旧头（`beta=b08e759`、`main=4c29f40`）断言“`beta` 是 `main` 祖先、`beta-only=0`”；该结论**已过时（STALE）**，与 fresh 基线相反，不能作为本次提升/部署依据（见“新问题”）。
4. 只读部署 preflight 在当前隔离 fixture 上真实运行结果为 **`UNKNOWN`（rc=2）**：5 个组件缺少真实 tag/version/sha256；未伪造 PASS。实际 canary gate / rollback 未对生产执行（无真实已部署 tag+64hex sha 且会写状态/DB/探针），仅运行了脚本测试与 dry-run 测试作为替代证据。
5. 关键待合支中：`fix/dash-envelope-missing-pool2-20261218`、`fix/relay-hotload-backends-20261218`、`fix/canary-pool-20261218-1600` 均**非 beta 祖先且与 beta 合并冲突**，不纳入本次提升；另有若干非祖先但 merge-tree clean 的支，是否纳入为 **UNKNOWN**，需单独评审，不在本报告默认放行。

---

## Gate0 与只读边界

- `hostname = 8b6c0c0cbb27`（非拦截主机名 `hcss-ecs-47d5`；12 位 hex 本身不单独作为沙箱证明）。
- 正面核对：
  - `/work` 存在且可写空间充足（overlay 约 108G，可用约 104G，≥20G）。
  - `/work/bridge` 是有效 git 仓；`origin` 经 broker 指向 `.../stickland1101/bridge.git`；共享 checkout 未改动。
  - `git config` 存在 GitHub/CNB → `code.stickland.top` broker rewrite（`url.*.insteadOf`），`credential.helper=!cred-git-helper`；未回显、未写入任何凭据值。
- 隔离 clone：`/work/bridge-lane-ght-20261218`；本地分支 `fix/bridge-beta-promote-preflight-20261218`（track `origin/beta`，起点 `1353794`）。
- 只读 git 对象查询均在 full clone 执行；未使用共享 shallow checkout 做祖先判定。
- 凭据只以变量名出现（`BRIDGE_CRED_*`），本报告与提交不含 token/secret 值。

## Fresh 远端基线

命令：`git ls-remote origin refs/heads/beta refs/heads/main`

```text
1353794fc7933b917f748bc4d3bcb988ea1e74e2	refs/heads/beta
b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0	refs/heads/main
```

- `beta` = `1353794fc7933b917f748bc4d3bcb988ea1e74e2`
- `main` = `b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0`
- `git merge-base --is-ancestor origin/beta origin/main` → 非 0（否）
- `git merge-base --is-ancestor origin/main origin/beta` → 非 0（否）
- `merge-base(main, beta)` = `52f48a7396f44f800e7e127d0809660bf98a06e5`
- `git rev-list --count origin/main..origin/beta` = `218`（其中 `--no-merges` = `137`，`--merges` = `81`）
- `git rev-list --count origin/beta..origin/main` = `14`
- 只读脚本实跑：`deploy/beta_ancestor_audit.py --repo . --main origin/main --beta origin/beta` → `state="not_ancestor"`、`beta_is_ancestor_of_main=false`、`beta_only_count=218`、`main_only_count=14`（rc=0）。

## main-only 14 与分叉冲突面

`main` 上有而 `beta` 上没有的 14 个提交：

| 类别 | 提交 | 说明 |
|---|---|---|
| PR merge | `aafccf6`、`0fbf895`、`ade3cff`、`3cc0ea3`、`b4ce142` | PR #32–#36；是上面/下面非 merge 提交的合并点 |
| sched 过期 quarantine | `688dd26` | expire stale checkout quarantine with read-only reprobe |
| acp-remote no-alt 迁移 | `4bd8e33` | wait for no-alt migration and surface structured blocked |
| quarantine instance+repo | `79ebf42`、`b4b0f72`、`5f3a820` | FAIL_TO_PASS fixture；按 instance+repo 键化；bak-1600 回归 fixture |
| pi provider cred-ref | `87a6b1a`、`66d3726`、`08e1a0a`、`0baca74` | cred:// 解析、0600 env 路由、文档/证据 |

- `git cherry -v origin/beta origin/main`：上述 9 个 non-merge 中 4 个有 patch-id 等价提交（`79ebf42`、`87a6b1a`、`08e1a0a`、`0baca74`），5 个无直接等价 patch（`688dd26`、`4bd8e33`、`b4b0f72`、`5f3a820`、`66d3726`）；但 beta 侧存在语义相近的独立提交，版本/差异不能等同。
- 两侧同时改动的文件共 30 个（`main-only ∩ beta-only`），集中在 `cmd/acp-remote/*`、`cmd/bridge/shim.go`、`internal/credbroker/{keystore,migrate_staged}.go`、`internal/dash/{creds,page}.go`、`internal/sched/checkout*.go|colab.go|decide.go`、`internal/piauth/credref*.go|piauth.go`、`internal/agents/config*.go`。
- **merge-tree 冲突（与 `origin/main` 合成 `origin/beta`）：rc=1，8 个文件**：
  - `cmd/acp-remote/fatal.go`
  - `cmd/acp-remote/main.go`
  - `cmd/acp-remote/migrate.go`
  - `cmd/acp-remote/migrate_inbox.go`
  - `internal/dash/page.go`
  - `internal/sched/checkout.go`
  - `internal/sched/colab.go`
  - `internal/sched/decide.go`
- 结论：**不能直接提升/快进**。前置必须先把 `main-only` 14 个提交合回 beta 侧并在隔离分支解决上述 8 个冲突、跑全量相关测试；在此之前任何部署 preflight 都不得视为合规。

## beta-only 提交族与风险

说明：以下为按路径/主题抽取的 beta-only representative 提交；路径计数可重叠，仅用于风险面，不等于严格归因。

| 族 | 代表提交（beta-only） | 路径接触规模（non-merge） | 主要风险 | 必须门禁 |
|---|---|---|---|---|
| cred / 凭据与 capability | `d8821b5`（无 URL 时安装 broker rewrite）、`e30d841`（要求 JSON healthz）、`1d9321e`（broker 侧 lease watcher slot/epoch guard）、`7336e3c`（capability repo/ref_allow/delete 契约）、`97e5bfb`（empty-grant lease clamp）、`98987d3`（stale/unreadable shim fail-closed）、`59b2b49`/`9c0b350`（pi cred:// 走 0600 env） | 10 个提交 / 37 文件 | 凭据面误判、陈旧 shim 放行、lease 越权/重复写、broker 错路由可导致 git/credential 全面中断 | `bridge cred doctor`、credbroker/credtools/credgate 测试、无密钥泄漏检查；doctor 与 capability 探针不得以 UNKNOWN 计 PASS |
| dispatch / 派发与队列 | `66a5a25`、`11fd58e`、`4d431d9`、`7129572`、`86fdfce`、`058ef4b`（attempt-epoch receiver latch / unified admission / exactly-once settlement / bounded refill）、`1ce8d17`（dispatch decision + error_code）、`0af4e01`（lanequeue 缺 db 空态）、`9bb804c`、`7a8a8f1` | 32 个提交 / 72 文件 | 重复派发、漏结算、epoch fencing 失效、队列卡死/错误吞没 | sched/lanequeue/lanedger/dispatch 测试 + 并发/fencing 回归 + 真实 dash/queue 状态冒烟 |
| lease / 租约与恢复 | `00cf10f`（lane ledger + heartbeat + auto-settle）、`6c12d88`（bridgedb snapshot/watermark/unified lane view）、`98b1e2d`/`2f2c88d`（executor overflow 自适应降级）、`2484081`/`9488111`（quarantine stale reprobe/instance+repo 键）、`13388fc`/`683b616`（no-alt 迁移 structured blocked） | 24 个提交 / 45 文件 | 租约丢失/误回收、quarantine 作用域错配、迁移原因上报错误、DB 视图与真实状态分叉 | lease/lane-ledger/sched 测试 + 真实 `bridge sched`/`acp-remote`/迁移路径冒烟；DB 回滚兼容性见 UNKNOWN |
| dash / 观测面板 | `571f9fd`（collect-dash 循环）、`aa40dc6`（colab-only lease 文件视为 observed）、`6c12d88`（snapshot/watermark）、`7d61e07`（admission calibration 日志抑制）等 | 20 个提交 / 33 文件 | 缺池/缺数据源被显示成 0/OK、lease 观测误报导致调度错误 | dash `/api/state` 真启动冒烟（缺数据源必须 `no_data`/UNKNOWN 而非 0/OK）、dash/sched 测试 |
| relay / 中继与流 | `78d730d`（RST peer close_fin 分类）、`5f80401`（stale lease register 拒绝抑制与 rotation 失效）、`c7bf465`（mcp-relay pump 线程启动失败时保证 slot release） | 4 个提交 / 11 文件 | 连接/slot 泄漏、租约注册被陈旧拒绝、流断连分类错误 | relay/mcp-relay/conn-limit 回归测试 + 多仓/流 drop 冒烟；相关未合支先 rebase |
| deploy / manifest / canary / 运维 | `a1be662`（canary gate + rollback + DB）、`ae5ef7b`（整集 rollback hook dry-run）、`6b10d34`/`32de7b4`（canary gate v2 自动注入 insteadOf、fail-closed 复核）、`7d08295`（manifest 三态比较）、`8ff66db`（schema + 只读 precheck）、`d2171aa`（atomic manifest UNKNOWN park + rollback point）、`ec86c9a`/`7835c65`（session-backups 配额与 settled-session 迁移门）、`0977211`/`c93ab6b`（path selfcheck） | 涉及 deploy/scripts 多项 | 门禁误放行、回滚失效、备份误删、UNKNOWN 被当 PASS | 所有 deploy Python 测试、manifest preflight 真实运行、canary gate 真实 tag+sha256 运行、`--rollback-dry-run`；UNKNOWN 必须停 |

## 关键支祖先核对

所有 tip 均来自 fresh `ls-remote`；`vs_beta` 为 `git merge-tree --write-tree origin/beta origin/<branch>` 的三态/冲突结果（不写 refs）。

| 分组 | 分支 | tip | in beta | in main | vs_beta | 结论 / 处理 |
|---|---|---|---|---|---|---|
| pool2 | `fix/dash-envelope-missing-pool2-20261218` | `791400b` | NO | NO | **conflict(9)** | 批 AE 已因 9 文件冲突跳过；本次不纳入，需 rebase 后重验 |
| pool | `fix/dash-envelope-missing-pool-20261218` | `7429fd4` | NO | NO | clean | 非祖先，未合入；是否纳入为 UNKNOWN |
| hotload | `fix/relay-hot-reload-backends-20261218` | `2c6a683` | YES | NO | clean | 已在 beta，属提升范围候选（随批次 4 评审） |
| hotload | `fix/relay-hotload-backends-20261218` | `98d4cd3` | NO | NO | **conflict(10)** | 冲突含 `cmd/bridge/relaygroups*` 等；不纳入 |
| streamdrop | `fix/relay-streamdrop-hotreload-20261216` | `f8201aa` | YES | YES | clean | 两侧均有，非本次分叉增量 |
| streamdrop | `fix/relay-stream-drop-20261217` | `78d730d` | YES | NO | clean | 在 beta，属提升范围候选（随批次 4 评审） |
| lease-relay | `fix/relay-lease-rotate-drain-20261218` | `b9558a1` | NO | NO | clean | 非祖先，未合入；纳入与否 UNKNOWN |
| lease-relay | `fix/relay-lease-register-reject-verify-20261218` | `2166914` | NO | NO | clean | 非祖先，未合入；纳入与否 UNKNOWN |
| manifest | `feat/deploy-manifest-schema-20261217` | `8ff66db` | YES | NO | clean | 在 beta（批次 2 候选） |
| manifest | `feat/deploy-manifest-order-20261217` | `55637e9` | NO | NO | clean | 非祖先，未合入；纳入与否 UNKNOWN |
| manifest | `feat/deploy-manifest-split-a-20261218` | `2f8c712` | YES | NO | clean | 在 beta（批次 2 候选） |
| manifest | `feat/deploy-manifest-split-b-20261218` | `7d08295` | YES | NO | clean | 在 beta（批次 2 候选） |
| manifest | `fix/deploy-manifest-atomic-20261218` | `182a10a` | YES | NO | clean | 在 beta（批次 2 候选） |
| manifest | `fix/deploy-manifest-unknown-20261218` | `e6af281` | NO | NO | clean | 非祖先，未合入；纳入与否 UNKNOWN |
| canary | `feat/deploy-canary-gate-20261217` | `a1be662` | YES | NO | clean | 在 beta（批次 2 候选） |
| canary | `fix/deploy-canary-gate-20261218b` | `ae5ef7b` | YES | NO | clean | 在 beta（批次 2 候选） |
| canary | `fix/deploy-canary-gate-v2-20261218` | `32de7b4` | YES | NO | clean | 在 beta（批次 2 候选，实际代码见 `6b10d34`） |
| canary | `fix/canary-pool-20261218-1600` | `75bb9f5` | NO | NO | **conflict(6)** | 非祖先且冲突；不纳入 |

## 冒烟（用户令：真跑只读 deploy preflight / doctor，附命令与结果原文）

执行环境：隔离 clone `/work/bridge-lane-ght-20261218`，二进制与 manifest 只写会话目录 `/tmp/lane-ght-20261218/`；未触碰生产状态/服务。

### 1) beta 祖先只读审计脚本

```text
$ python3 deploy/beta_ancestor_audit.py --repo . --main origin/main --beta origin/beta
rc=0
beta: 1353794fc7933b917f748bc4d3bcb988ea1e74e2
main: b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0
state: not_ancestor
beta_is_ancestor_of_main: False
beta_only_count: 218
main_only_count: 14
merge_base: 52f48a7396f44f800e7e127d0809660bf98a06e5
```

```text
$ python3 deploy/test_beta_ancestor_audit.py
Ran 5 tests in 0.760s
OK
```

### 2) credential doctor（只读，真实环境；未回显密钥值）

命令：

```text
$ /tmp/lane-ght-20261218/bin/bridge cred doctor -capability-only -no-broker
DOCTOR_RC=0
bridge dev credential plane mode=full (ready=true)
  features: dispatch-env,git-helper,lease
  [ok  ] env        7/7 keys (required)
  [ok  ] helpers    helper+lease present (required)
  [ok  ] gitconfig  credential.helper = capability helper (required)
  [ok  ] broker-remote url.<broker>/v1/git/git/github/insteadOf -> https://github.com/ present (required)
  [ok  ] staged-pat no staged PAT on disk
  [ok  ] static-token-env no static token variables
  [ok  ] version    unversioned (dev) build
  [ok  ] broker     skipped
```

- 说明：`-no-broker` 跳过 broker health 探针（保持只读/离线），因此 broker 端点实时可用性为 **UNKNOWN**，未计为 PASS。doctor 只检查键名/配置形状，不输出凭据值。

### 3) deploy manifest 生成 + 只读 preflight / compare

```text
$ BRIDGE_MODE=prod python3 deploy/deploy-manifest.py \
    --release-id rel-preflight-smoke \
    --observe-dir /tmp/lane-ght-20261218/smoke-deploy/observe \
    --out /tmp/lane-ght-20261218/smoke-deploy/manifest.json
GEN_RC=0
```

```text
$ python3 deploy/deploy-atomic.py preflight \
    --manifest /tmp/lane-ght-20261218/smoke-deploy/manifest.json \
    --observe-dir /tmp/lane-ght-20261218/smoke-deploy/observe \
    --known-good /tmp/lane-ght-20261218/smoke-deploy/manifest.json --json
PREFLIGHT_RC=2
```

结果原文（截取关键字段，完整 JSON 已保存在会话临时目录）：

```json
{
  "status": "UNKNOWN",
  "release_id": "rel-preflight-smoke",
  "manifest_sha256": "2dcea528a8e82524124ce656ba571d521c2e90882f74279a46ec9fb5ba7ee18f",
  "reason": "component bridge_image: tag missing or UNKNOWN; ... component colab_harness: sha256 missing or UNKNOWN",
  "readback": {"status": "UNKNOWN", "summary": {"PASS": 0, "FAIL": 0, "UNKNOWN": 5}},
  "drift": {"status": "UNKNOWN", "summary": {"PASS": 0, "FAIL": 0, "UNKNOWN": 5}}
}
```

- 这是真实只读 preflight 的 fail-closed 结果：隔离 fixture 未提供已发布组件的真实 tag/version/sha256，所以按设计返回 `UNKNOWN`/rc=2，**未伪造 PASS，也不能据此部署**。
- `python3 deploy/manifest_compare.py manifest.json manifest.json` 同样 rc=2、`status UNKNOWN`、`summary {'PASS':0,'FAIL':0,'UNKNOWN':5}`，验证三态不把缺失字段算通过。

### 4) 部署工具测试（替代证据；因为生产 canary/rollback 不可只读实跑）

| 命令 | 结果原文 |
|---|---|
| `python3 deploy/test_deploy_manifest.py` | `Ran 12 tests in 1.325s` / `OK`（rc=0） |
| `python3 deploy/test_manifest_compare.py` | `Ran 12 tests in 0.900s` / `OK`（rc=0） |
| `python3 deploy/test_deploy_canary_gate.py` | `Ran 19 tests in 14.843s` / `OK`（rc=0）；输出含真实 gate 的 `UNKNOWN stop no-advance no-rollback`、`DB db record ok` 路径 |
| `python3 deploy/test_canary_gate_rollback_dryrun.py` | `Ran 2 tests in 1.855s` / `OK`（rc=0） |
| `python3 deploy/test_deploy_atomic.py` | `Ran 13 tests in 6.831s` / `OK (skipped=1)`（skip 原因为 lane baseline preflight fixture 不在） |

未执行项及原因：
- 未运行生产 `deploy/deploy_canary_gate.py` 全流程：需要真实已部署 `--tag` 与 64 位 hex `--sha256`，且会写 run/state、调用探针/回滚/告警/DB；当前只读审计且无已发布产物，故不执行，标 **UNKNOWN / NOT RUN**。
- 未执行生产 `deploy-atomic.py run` / `rollback`：会改状态/执行回滚，超出只读边界；仅测试了 rollback dry-run 逻辑。
- 未执行真实 broker health 探针：doctor 使用 `-no-broker`，broker 可用性 **UNKNOWN**。

## 建议的分批提升序与每批 canary / 回滚点

前置原则：**先解决分叉冲突与真实产物 pin，再谈任何提升或部署；任何 UNKNOWN 一律不放行。**

| 批次 | 内容 | 合入/提升前提 | Canary 门禁 | 回滚点 |
|---|---|---|---|---|
| **批次 0（前置，不部署）** | 把 `main-only` 14 个提交（#32–#36 及相关非 merge）合回 beta 集成分支，解决 8 个冲突文件（`cmd/acp-remote/{fatal,main,migrate,migrate_inbox}.go`、`internal/dash/page.go`、`internal/sched/{checkout,colab,decide}.go`）；禁止 force push | 在隔离分支上 `git merge-tree`/实际合并 clean；`go test ./cmd/acp-remote ./internal/sched ./internal/dash ./internal/piauth ./internal/agents ./internal/credbroker ./internal/credtools` 通过；`git diff` 确认无重复语义/无丢提交 | 只跑测试与只读审计；`deploy/beta_ancestor_audit.py` 结果作为状态证据；**0 生产写** | 不推进 `main`/`beta`，不产生生产回滚点；冲突未决则整单 NO-GO |
| **批次 1（低风险文档/只读观测）** | `reports/**`、`docs/**` 与只读 audit/probe 脚本（如路径自检只读部分、manifest 只读比较工具的非状态变更部分）；不含 timer/deploy 状态写入 | 批次 0 完成；对应 Python/Go 测试通过；脚本 `--help`/只读输出核验；无生产配置变更 | 测试套件 + 只读命令实跑；不重启服务 | 记录提升前 `main` SHA；回滚 = revert 本批合并提交即可，无运行时状态回滚 |
| **批次 2（部署/回滚门禁与备份治理）** | manifest schema/split/atomic/compare、canary gate v1/v2 + 自动 insteadOf、整集 rollback hook、session-backups 配额/迁移门、发布前 preflight | 批次 0 完成；所有 deploy Python 测试通过；提供真实构建的 `tag` + `sha256`（64hex）与 observe/known-good manifest，preflight 必须 `PASS`（当前为 UNKNOWN→停） | 先用真实 tag+sha 跑 `deploy_canary_gate.py` 四探针；要求 `verdict=PASS`；同时验证 `--rollback-dry-run` 与 alarm/DB 记录路径；UNKNOWN/FAIL 自动不推进；**本审计因无真实 pin 不执行** | 部署前捕获 `--previous-manifest` + rollback point JSON（`deploy-manifest.py --previous-manifest ... --rollback-point-json ...`）；保留上一 known-good manifest；回滚用 `deploy-atomic.py rollback --dry-run` 验证后执行；若 gate 报 UNKNOWN 按 no-advance/no-rollback 停放，人工确认 |
| **批次 3（cred / lease / relay 安全面）** | cred：`d8821b5`、`e30d841`、`1d9321e`、`7336e3c`、`97e5bfb`、`98987d3`、`59b2b49`、`9c0b350`；relay：`78d730d`、`5f80401`、`c7bf465`（以及经 rebase 复核的 hot-reload/streamdrop 相关） | 批次 0/2 完成；凭据变量齐备且无泄漏；`bridge cred doctor` 7/7 keys、helper/gitconfig/broker rewrite/staged-pat 全 ok；broker health 探针真实结果纳入（不能跳）；relay/cred/credtools 测试通过 | doctor（含 broker 或明确只读探针）+ credbroker/credtools/relay 测试 + 四探针 canary gate PASS；capability `UNKNOWN` 必须停 | 回滚到部署前 known-good manifest/镜像（`previous-manifest` / rollback point）；cred 环境配置变更的回滚点为上一份已审批 env/gitconfig 快照（broker 热状态、lease/epoch schema 回滚能力 **UNKNOWN**，需先确认或禁止变更） |
| **批次 4（dispatch / lane ledger / dash / sched / overflow）** | `66a5a25`、`11fd58e`、`4d431d9`、`7129572`、`86fdfce`、`058ef4b`、`1ce8d17`、`9bb804c`、`0af4e01`、`7a8a8f1`、`00cf10f`、`6c12d88`、`98b1e2d`、`2f2c88d`、`571f9fd`、`aa40dc6`、`7d61e07`、`2484081`、`9488111`、`13388fc`、`683b616`（按依赖拆分小批合并） | 批次 0 的 acp-remote/sched 冲突已解决并通过回归；DB 迁移前有备份；dash/lane/db 测试通过；缺数据源仍 no_data/UNKNOWN | sched/lanequeue/lanedger/bridgedb/dash/acp-remote 测试 + 真实 `bridge dash` `/api/state` 缺池/缺源冒烟 + `bridge sched`/quarantine/迁移关键路径；随后 canary gate 四探针 PASS；executor overflow 需预检降级路径验证 | 回滚点 = 上一 known-good manifest/镜像；DB 表结构/数据迁移的降级回滚路径 **UNKNOWN**（应用回滚不等于 DB 回滚），必须部署前快照并演练或维持 NO-GO |
| **暂不纳入（待评审）** | `fix/dash-envelope-missing-pool2-20261218`、`fix/relay-hotload-backends-20261218`、`fix/canary-pool-20261218-1600`（均冲突）；`fix/relay-lease-rotate-drain-20261218`、`fix/relay-lease-register-reject-verify-20261218`、`feat/deploy-manifest-order-20261217`、`fix/deploy-manifest-unknown-20261218`（非祖先，clean 但未评审） | 冲突支必须先 rebase；clean 支也需 owner 评审/验收；本次不纳入提升，是否纳入为 UNKNOWN | 合前仅 `merge-tree` 三态；不得因 clean 直接放行 | 不部署、不动 refs |

## 新问题 / UNKNOWN 清单

1. **STALE 报告**：`reports/beta-ancestor-audit-20261218.md` 基于旧头（`beta=b08e759`、`main=4c29f40`）断言 beta 是 main 祖先、beta-only=0；fresh 实测 `state=not_ancestor`、beta-only=218、main-only=14。该报告已过期，建议后续由 owner 更新或标注历史快照；不得据此做提升/回滚决策。
2. **main/beta 分叉冲突**：14 个 main-only 提交 vs 218 个 beta-only 提交，8 个文件 merge-tree 冲突；直接提升/合并/force push 均禁止。
3. **关键待合支冲突**：pool2（9 文件）、hotload（10 文件）、canary-pool（6 文件）非祖先且冲突；另有 4 支非祖先但 clean，纳入与否 UNKNOWN。
4. **生产部署前置为 UNKNOWN**：真实产物 `tag`/`version`/`sha256` 未提供，`deploy-atomic.py preflight` 返回 `UNKNOWN`（rc=2）；生产 canary gate 与 rollback 未执行；broker 健康探针未执行（doctor `-no-broker`），不能用测试 PASS 代替生产探针 PASS。
5. **DB / broker 回滚兼容性 UNKNOWN**：批次 3/4 涉及 broker 租约/epoch、lane ledger、bridgedb snapshot 与迁移；应用镜像/manifest 回滚点可准备，但数据库与 broker 侧 schema/状态回滚路径未验证，需先快照/演练或维持 NO-GO。
6. 既有 deploy 测试中 1 个 skip（`test_deploy_atomic.py::test_preflight_four_fixtures`，原因为 lane baseline fixture 不在）；未算 PASS，仅如实记录。

## 推送与边界声明

- 本提交仅新增本报告到 `fix/bridge-beta-promote-preflight-20261218` 并推该分支，不推 `main`/`beta`。
- 未部署、未重启、未改控制面或生产状态；未删除任何分支；未复述/落盘凭据值。
