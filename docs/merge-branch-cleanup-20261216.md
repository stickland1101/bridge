# 合入后删源分支协议（2026-12-16，2026-12-22 修订）

状态：实现于 `internal/branchcleanup` + `bridge branch cleanup`，供所有
merge lane（beta / 集成分支合入）在合入提交推送成功后调用。本协议只处理
**远端源分支**；控制面本地旧分支/worktree 清理不在本工具范围，按结算报告
清单交 supervisor 处理。

## 强制流程

合入提交已推送到目标分支后，merge lane 必须执行：

```sh
bridge branch cleanup \
  -dir <merge-checkout> \
  -remote origin \
  -source <source-branch>[,<source-branch-2>...] \
  -merged-into beta \
  -record <cleanup-accounting.jsonl> \
  -dispatch-id <dispatch-id> -lane-id <lane-id> \
  -json
```

一次合并多个源分支时必须把所有源支都传给同一条 `-source`（可重复或逗号
分隔）；不能只删其中一支而把其余源支留在远端。多支输出为 `results[]` 批
对象，退出码按 `1 > 4 > 2 > 0` 聚合（有硬失败即 1，否则有 pending 即 4，
否则有拒绝即 2）。若有人绕过本工具直接 `git push --delete`，broker 403 不会
被分类、重视为 pending，且容易漏删，这是历史上「删除不干净」的直接原因。

等价的手工步骤（工具内部顺序，任一步失败都不得跳过后续复核）：

1. **保护分支检查**：`main` / `master` / `beta`、`crawl` / `crawl/*` /
   `crawl-*` / `crawl_*`、`backup` / `backup/*` / `backup-*` / `backup_*` /
   `*-backup` / `*-backup-*` / `*-backup.*`、`live` / `live/*` / `live-*` /
   `live_*`、`in-flight` / `inflight` 及其 `/*`/`-*`/`_*` 与
   `*/*in-flight*` 变体，以及 `-keep` 追加的名字/glob，还有 `-merged-into`
   目标本身，永不删除；命中时直接拒绝（exit 2），不调用 git。受保护清单与
   credbroker `protectedDeletePatterns` 保持一致。活跃在飞 lane 分支如果不含
   `in-flight` 字样，调用方必须用 `-keep` 显式列出；本工具只删显式 `-source`
   中的分支，不做全量扫支，因此不会误删未列出的在飞分支。
2. **预检**：`git ls-remote --heads <remote> refs/heads/<source>`；输出为空
   表示分支已不存在，记为 `already-absent`（exit 0，无需删除）。
3. **合入证明（实时远端）**：把源分支 tip 与 `-merged-into` 归一化成远端
   `refs/heads/<target>`（`refs/remotes/<remote>/<target>` 也会映射回远端），
   用 `git ls-remote --heads <remote> refs/heads/<target>` 读取目标分支**实时
   tip**，再执行 `git merge-base --is-ancestor <source-tip> <live-target-tip>`。
   绝不使用可能陈旧的本地 `refs/heads/<target>` / remote-tracking ref 作为
   合入判据。若本地缺少实时 tip 对象（浅克隆或另一 checkout 推送了合入），
   执行一次 `git fetch --no-tags <remote> refs/heads/<target>
   refs/heads/<source>`（只取对象、不改本地分支）后重试祖先检查；未合入
   （exit 1）拒绝删除（exit 2），fetch/检查基础设施失败显式报 `error`。
   **祖先核的流程约束**：源支与目标冲突时，必须先在目标上 merge 源支
   （`--no-ff`）并在 merge commit 中解决冲突，使源支 tip 保持为 beta 的
   祖先；不要把源支 rebase 到 beta 后只合入 rebased 副本，否则原始源支不再是
   beta 的祖先，broker 祖先门会继续 403，`bridge branch cleanup` 会以
   `skipped-not-merged` 拒绝删除并登记 `branch-delete-refused`。此时不得绕过
   祖先门强删，而应保留源支为已合入的等价证明交控制面人工复核，或在后续
   合入中用 merge commit 把原始源支 tip 接入 beta。
4. **删除**：`git push <remote> --delete refs/heads/<source>`；绝不使用
   `--force` / `-f` / `+refspec`。
5. **复核**：删除命令成功后再跑一次
   `git ls-remote --heads <remote> refs/heads/<source>`；必须为空才记
   `deleted` 且 `verified_absent=true`。`push` 返回 0 不等于删除成功，缺少
   复核不得宣称已清理。

## 状态、退出码与上报路径

| 状态 | 退出码 | 含义 | 必须动作 |
|---|---:|---|---|
| `deleted` | 0 | 删除成功且 `ls-remote` 复核为空 | 在结算报告记录分支、删除命令、复核输出（空） |
| `already-absent` | 0 | 预检 `ls-remote` 已不存在 | 在结算报告记录复核输出（空） |
| `skipped-protected` | 2 | 受保护分支或源=合入目标 | 不删除；报告说明拒绝原因 |
| `skipped-not-merged` | 2 | `merge-base --is-ancestor` 未通过（含 rebase 合入后原始源支非祖先） | 先合入/恢复 merge 祖先关系；不得强删；`-record` 登记 `branch-delete-refused` |
| `pending-delete-denied` | 4 | 删除被拒：源namespace不符/受保护/未合入beta/无法证明（`delete-denied` / `protected-ref` / HTTP 403 / `delete-disabled`） | **不 force、不绕过策略**；按下面「删除被拒处置/上报路径」处理 |
| `delete-failed` | 1 | 非权限类删除失败（协议/网络/钩子等） | 立即 `lane_notify blocked`（marker `BRANCH-DELETE-FAILED ...`），不得标 done |
| `verify-failed` | 1 | 删除后 `ls-remote` 仍显示该分支，或复核命令失败 | 立即 `lane_notify blocked`（marker `BRANCH-DELETE-FAILED ... code=verify-failed`），不得标 done |
| `error` | 1 | 参数/预检/目标 ls-remote/祖先检查（含 fetch 重试）基础设施失败 | 修复后重跑；持续失败则 `lane_notify blocked` |

`-json` 输出字段包含 `status`、`source_ref`、`integration_ref`、
`integration_tip`、`pre_delete_tip`、`post_delete_tip`、`deleted`、
`verified_absent`、`denial_code`、`delete_output`、`report_marker`、
`report_action`；CLI 基础设施错误也保留 `status` / `ok` / `error` 与同一组
结果字段（不会丢弃 marker），人类可读输出同样打印 marker/action/删除输出。
失败输出中的 URL userinfo 与 token 形状已脱敏。`-record PATH` 会把非成功
清理结果追加到 JSONL 账本（`record_path` 回显在结果里），见下一节。

## 失败登记（JSONL，2026-12-22）

「合入即删」与「失败登记」是同一个闭环：只要本次合入的源支没有被证明删除
（`delete-denied`/403、未合入/非祖先、删除失败、删除后仍存在、检查基础设
施失败），merge lane 就不得把结果静默丢掉或只写一句口头说明，必须在调用
`bridge branch cleanup` 时传 `-record`，由工具追加一行 JSONL：

```sh
bridge branch cleanup -dir <checkout> -source fix/a,fix/b -merged-into beta \
  -record reports/cleanup-ledger.jsonl -dispatch-id <id> -lane-id <id> -json
```

记录类型（`kind`）：

| 状态 | kind | exit_code | 说明 |
|---|---|---:|---|
| `pending-delete-denied` | `branch-delete-pending` | 4 | broker 拒绝，分支保留；含 `denial_code`、`post_delete_tip`、脱敏删除输出 |
| `skipped-not-merged` | `branch-delete-refused` | 2 | 源支不是实时目标祖先（含 rebase 合入），拒绝删除 |
| `delete-failed` / `verify-failed` / `error` | `branch-delete-failed` | 1 | 硬失败或复核失败，必须 `lane_notify blocked` |

每条记录含 `at`、`dispatch_id`、`lane_id`、`remote`、`source_ref`、
`integration_ref`、`integration_tip`、`pre_delete_tip`、`post_delete_tip`、
`status`、`denial_code`、`exit_code`、`report_marker`、`reason`、
`delete_output`（已脱敏）。成功删除、本来不存在、受保护拒绝不记账，账本只
保留未解决清理债；控制面按 `denial_code`/`source_ref` 复核后重跑删支或从
`post_delete_tip` 证明祖先关系后清理，清理成功后该条留作历史证据（不删行）。
账本追加使用 `O_APPEND`，并发 lane 不会写坏 JSON 行。

## 删除被拒（pending-delete-denied）时的处置/上报路径

cred broker 的常规 lane capability（lease/dispatch 发放）不含 Delete grant，
但删除merged源分支不以该 grant 为门：relay（及 bundle 面）允许删除
`fix/*`、`feat/*` 源分支（当前默认 lane 写范围），前提是其live tip被证明为
live `beta` tip的祖先（capability的ref_allow/受保护ref校验照常）。显式
Delete grant 不会放宽此边界。此时 `delete-denied` 只剩 fail-closed 的情形：
源namespace不符、受保护ref（`main`/`master`/`beta` 及与 branchcleanup 对齐的
`crawl*`/`backup*`/`*-backup*`/`live*`/`in-flight*` 模式）、未合入 beta 或合入无法证明（protected
ref在部分路径返回 `protected-ref`，HTTP层表现为403）。这不是 merge 失败，
处置如下：

1. **保留分支**：不要改用 force push、不要改走静态 PAT、不要要求放宽
   capability；`bridge branch cleanup` 已把 `status=pending-delete-denied`、
   `denial_code`、删除输出和 `post_delete_tip`（`ls-remote` 证据）写入 JSON。
2. **结算报告必填节**：在 merge 结算报告新增/填写 `## 合入后删源分支`，至少含：
   - `source_ref`、`integration_ref`、`integration_tip`、合入提交 SHA（目标分支头）；
   - `cleanup_status: pending-delete-denied`（或 `deleted` / `already-absent`）；
   - `denial_code`（如 `delete-denied` / `protected-ref`）与脱敏后的删除输出；
   - `ls-remote` 复核结果（仍存在时的 tip，或删除后的空输出）；
   - `pending_cleanup: <source_ref>（控制面清理清单）`。
3. **lane_notify**：立即发一条 `kind=milestone` 事件，`marker` 使用工具返回的
   `BRANCH-DELETE-PENDING <ref> code=<denial>`，`summary` 写明「删除被
   fail-closed 策略拒绝，分支保留，按上述边界处置/交控制面复核」。若该任务把
   「删源分支完成」列为 done 的硬门禁，则改发 `kind=blocked` 并在收到控制面
   清理确认前不写 done；否则 merge 本身可结算，但 pending 条目必须保留在报告中。
4. **控制面清理交接**：supervisor/控制面用具备删除权限的凭据（或 admin 流程）
   先复核源分支 tip 已是合入目标的祖先，再执行删除并用 `ls-remote --heads`
   复核不存在；受保护分支（`main`/`master`/`beta`/`crawl*`/`backup*`/`live*`/`in-flight*`）一律排除。
   本 lane 不直接操作控制面本地分支，只在结算报告列出待清理清单建议。

## merge 结算报告模板（必填节）

```markdown
## 合入后删源分支

- source_ref: refs/heads/fix/<topic>
- integration_ref: refs/heads/beta
- integration_tip: <ls-remote 实测目标分支实时头 SHA>
- merged_commit: <目标分支合入后头 SHA>
- cleanup_status: deleted | already-absent | pending-delete-denied
- delete_command: git push <remote> --delete refs/heads/fix/<topic>
- delete_result: <成功摘要，或 denial_code + 脱敏输出>
- ls-remote_verify: <空输出（已验证不存在），或仍存在的 tip>
- report_marker: BRANCH-DELETE-VERIFIED refs/heads/fix/<topic>
  # 或 BRANCH-DELETE-PENDING refs/heads/fix/<topic> code=delete-denied
- lane_notify: <kind=milestone/blocked 的时间与 marker；成功时可写 n/a>
- pending_cleanup: <无，或控制面待删分支清单>
```

## 派发前源支预检（2026-12-20）

merge lane 入队前必须先证明源分支存在于 `origin`。预检只执行
`git ls-remote --heads <remote> refs/heads/<source>`，不 fetch、不改本地 ref：

```sh
bridge branch precheck -dir <checkout> -source fix/topic[,fix/other] \
  -record <dispatch-accounting.jsonl> -dispatch-id <id> -json
# 或在入队时串联：
bridge laneq enqueue ... -merge-source fix/topic \
  -merge-source-record <dispatch-accounting.jsonl>
```

- 源支存在：exit 0，可派发。
- 源支不存在：exit 3，**不得派发 merge lane**；`-record` 追加一条
  `merge-source-blocked` JSONL（含 `dispatch_id`、`lane_id`、`source_ref`、
  `status`、`exit_code`），且不会创建队列票据。远端缺失时再只读执行
  `git rev-parse --verify --quiet refs/heads/<source>` 做未推支判定：
  - 本地存在 → `status=unpushed`、`unpushed=true`、记录 `local_head`，
    明确是「本地有提交但未推到远端」，不是匿名缺失；
  - 本地也不存在 → `status=missing`。
  两种情况都拒绝派发，判定结果写入 JSON 的 `sources[]`/`unpushed[]`。
- `ls-remote` 失败：exit 1，记为 `merge-source-error`，绝不当作 missing。
- 结算侧同样 fail-closed：未显式 `-allow-unpushed` 时，分支不在远端会以
  `branch_unpushed` 拒绝结算，而不是把本地提交当作已合入。

## 与 lanequeue / dispatch 的边界

- `internal/lanequeue` 只保存/派发任务规格（`queued` → `granted` →
  `dispatched` → `completed`），不持有 git 工作区，也不应尝试在派发完成时
  自动删分支；`internal/dispatch` 是派发幂等 ledger/receipt，同样不感知远端
  ref。合入后清理由 merge lane 在合入推送成功后显式调用本工具完成，结果写入
  结算报告并走 `lane_notify`，避免队列/收据层越权改 git 历史。
- 审计确认两处现有代码没有删源分支逻辑；本分支只新增
  `internal/branchcleanup`、`cmd/bridge/branch.go` 与文档/测试，不改
  lanequeue/dispatch 状态机，也不放宽 credbroker 的删除策略。

## 验收与回归

```sh
go test ./internal/branchcleanup ./cmd/bridge -count=1
go test ./internal/lanequeue ./internal/dispatch ./internal/credbroker -count=1
CGO_ENABLED=0 go build ./cmd/bridge
```

单测覆盖：成功删除 + `ls-remote` 复核、分支本来不存在、保护分支
（main/master/beta/crawl/backup/`*-backup-*`/live/in-flight/自定义 keep）、
多源支批删除与失败登记 JSONL、源=合入目标、
未合入拒绝、`delete-denied`/`protected-ref`/403/`delete-disabled` 归类为
可上报 pending、其他删除失败、删除后仍存在、复核命令失败、预检/祖先检查
失败、非法分支名、输出脱敏，以及真实 git 裸仓端到端删除：本地目标 ref
陈旧仍按远端实时 tip 删除、另一 checkout 合入后本地缺少实时 tip 对象时
fetch 重试后删除；真实 CLI 批删除成功复核为空，混合批中 pending/refused 写入
账本且受保护支不记账。

2026-12-22 冒烟脚本：`scripts/acceptance-merge-lane-delete-branch-20261222.sh`
（真实 git bare remote + `git merge --no-ff` + 构建出的 `bridge branch cleanup`
二进制；验证合入后源支真删、`ls-remote` 空、403 钩子拒绝登记 pending、
未合入/受保护支保留）。
