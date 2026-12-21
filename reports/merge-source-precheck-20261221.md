# merge 源支预检结算报告（MERGE-SOURCE-PRECHECK-DONE）

- 任务分支：`fix/merge-source-precheck-20261221`
- 仓库：`bridge`（`stickland1101/bridge`）
- 隔离目录：`/work/bridge-precheck0205`（独立 clone，未使用共享 checkout；`/work/bridge` 未修改）
- 会话临时目录：`/tmp/lane-0205-precheck/`（fixture、二进制、JSONL 记账）、`/tmp/lane-0205-tests/`（Go 测试 TMPDIR）
- 合入目标：`beta`（本 lane 只推本分支与报告；未推 `beta`/`main`，未删任何分支）
- 代码基线：`origin/beta = 4dfc4903de7b7ceb963d6b6aa4a361fbe542fe45`
- 代码 checkpoint：`5ef69af`（会话迁移前已推送）
- Marker：`MERGE-SOURCE-PRECHECK-DONE`

## 0. Gate0 与隔离环境

- `hostname=e5fa5adc2be9`。12 位 hex 主机名不能单独证明沙箱，因此做正面核对：
  - `/work` 存在且可写；`/work/bridge-precheck0205` 是独立 git 工作树；
  - `origin` 指向 broker 通路 `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；
  - `~/.gitconfig` 存在 `https://github.com/` → `https://code.stickland.top/v1/cred/v1/git/git/github/` 的 `insteadOf` rewrite，`credential.helper=!cred-git-helper`；凭据值未进入日志/报告；
  - 磁盘预检：`/work` overlay 108G，可用约 106G（≥20G）。
- 未匿名克隆私仓；未使用共享 checkout。

## 1. 背景与本次实际增量

基线 `beta` 已含派发前源支预检（`internal/branchcleanup/precheck.go`，提交 `5c36a06`；`main` 经 PR #48 在 `d7847e4` 合入）。原任务描述的「源支不在 origin」问题已有基础实现，本 lane 不重复造轮子，补的是缺失的**未推支判定**与**真实 git fixture 覆盖**：

1. 远端 `ls-remote` 缺失源支时，只读执行
   `git rev-parse --verify --quiet refs/heads/<source>`：
   - 本地存在 → `status=unpushed`、`unpushed=true`、输出 `local_head`；
   - 本地不存在 → `status=missing`。
   两种情况都 `dispatchable=false`，绝不空转放行。
2. JSONL 派发记账新增 `local_head`，`reason` 明确写「unpushed branch」，便于 merge 批审计。
3. 新增真实裸仓 fixture 测试：unpushed → push 后可派发 → 只删远端仍判 unpushed → 删本地 ref 后判 missing。
4. 新增 CLI 真调用测试：`bridge branch precheck` 对 unpushed 退出 3、写记账；push 后退出 0 且不再追加记账。
5. 文档/用法同步说明 unpushed 与 missing 的区别。

修改文件：

- `internal/branchcleanup/precheck.go`
- `internal/branchcleanup/precheck_test.go`
- `internal/branchcleanup/precheck_git_test.go`（新增，真实 git fixture）
- `cmd/bridge/branch_precheck_test.go`（新增，CLI 真调用）
- `cmd/bridge/branch.go`、`cmd/bridge/laneq.go`（用法/flag 文案）
- `docs/merge-branch-cleanup-20261216.md`

## 2. 相关测试（模块 + 确切命令 + 结果原文）

```text
$ cd /work/bridge-precheck0205
$ TMPDIR=/tmp/lane-0205-tests go test ./internal/branchcleanup ./internal/lanelledger ./internal/lanequeue ./internal/dispatch -count=1
ok  github.com/stickland1101/bridge/internal/branchcleanup  6.995s
ok  github.com/stickland1101/bridge/internal/lanelledger    4.122s
ok  github.com/stickland1101/bridge/internal/lanequeue      35.647s
ok  github.com/stickland1101/bridge/internal/dispatch       0.213s

$ TMPDIR=/tmp/lane-0205-tests go test ./cmd/bridge -count=1
ok  github.com/stickland1101/bridge/cmd/bridge  62.787s

$ TMPDIR=/tmp/lane-0205-tests go vet ./internal/branchcleanup ./cmd/bridge
（无输出，exit 0）
```

## 3. 冒烟（真启动 / 关键路径 / 接口真调用）

模块：`internal/branchcleanup` + `internal/lanelledger` + `cmd/bridge`（真实 `bridge` 二进制 + 真实 bare git remote，非仅 unit）。

确切命令：

```text
$ bash /tmp/lane-0205-precheck-smoke.sh
```

结果原文（脱敏：仅本地临时路径与 fixture SHA，无凭据）：

```text
fixture: local-only branch fix/smoke-local head=8e6c3943fbd6d397dcce088ee21e3ca38ca92324 (not pushed)

== smoke 1: branch precheck, remote missing but local exists => block + unpushed ==
  "status": "blocked",
  "dispatchable": false,
  "sources": [ { "source_ref": "refs/heads/fix/smoke-local", "status": "unpushed",
                 "exists": false, "local_head": "8e6c3943fbd6d397dcce088ee21e3ca38ca92324",
                 "unpushed": true } ],
  "blocked": [ "refs/heads/fix/smoke-local" ],
  "unpushed": [ "refs/heads/fix/smoke-local" ]
exit=3
{"kind":"merge-source-blocked","dispatch_id":"smoke-precheck-1","lane_id":"lane-0205",
 "source_ref":"refs/heads/fix/smoke-local","status":"unpushed",
 "reason":"source branch exists locally but was never pushed to the remote (unpushed branch); push it or do not dispatch a merge lane",
 "exit_code":3,"local_head":"8e6c3943fbd6d397dcce088ee21e3ca38ca92324"}

== smoke 2: laneq enqueue merge batch => blocked before queue open, no ticket ==
  "dispatchable": false,
  "precheck": { "status": "blocked", "unpushed": [ "refs/heads/fix/smoke-local" ] },
  "status": "blocked"
exit=3
queue.db absent: OK (no ticket created)

== smoke 3: settlement of unpushed lane => branch_unpushed, not settled ==
  "settled": false,
  "reason": "branch_unpushed",
  "evidence": { "branch_pushed": false, "branch_push_known": true, "reason": "branch_unpushed" }

== smoke 4: push the branch => precheck dispatchable, settlement settles ==
  "status": "dispatchable", "dispatchable": true,
  "sources": [ { "status": "exists", "exists": true,
                 "head": "8e6c3943fbd6d397dcce088ee21e3ca38ca92324" } ]
exit=0
  "settled": true, "reason": "settled",
  "evidence": { "branch_pushed": true, "remote_verified": true,
                "remote_head": "8e6c3943fbd6d397dcce088ee21e3ca38ca92324" }
```

冒烟结论：源支远端不存在时明确拒绝并给出 unpushed/missing 判定；被拦的 merge enqueue 不创建队列票据；结算侧同样以 `branch_unpushed` 拒绝，推送后才可结算。无空转。

## 4. 新问题 / 边界

1. **任务与已合入实现重叠**：基线 beta 已含 `5c36a06` 的 precheck，main 经 PR #48 合入 `d7847e4`。本 lane 的实际增量是未推支判定与真实 fixture/CLI 覆盖，不是重写已有工具。
2. **会话迁移**：上一 turn 网关错误后，迁移快照的 `/work/bridge-precheck0205` 曾无 `.git`，`.bridge-preserve/3e82b44a` 的 `work.patch`/`untracked.txt` 为空。因 checkpoint `5ef69af` 已推送，本次从 origin 重新 fetch/checkout 恢复，无未提交内容丢失；`.bridge-preserve/` 保持未跟踪、未提交。
3. **边界（非阻塞）**：源支核查发生在 merge 入队前；队列票据目前不持久化 merge 源支，因此入队后、真正 dispatch 前若源支被删，无法在 `laneq serve` 派发瞬间再次 ls-remote。若需要 dispatch 时复核，需扩展票据 schema；本 lane 未改 lanequeue 状态机。

## 5. 结算

- 本分支只包含上述代码、测试、文档与报告；未直推 `main`，未推 `beta`，未删除他人分支。
- 验收：相关测试全绿 + 真实二进制/真实 git 冒烟通过。
- Marker：`MERGE-SOURCE-PRECHECK-DONE`（本报告所在提交即分支 tip，由 lane_notify done 携带确切 SHA）。
