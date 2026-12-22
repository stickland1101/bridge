# pipeline-train-rows-check-20261223

- lane: `pipeline-train-rows-check-20261223`
- branch: `fix/pipeline-train-rows-check-20261223`
- marker: `PIPELINE-TRAIN-ROWS-CHECK-DONE`
- base: `main` @ `493e724` (Merge PR #68 from beta)
- status: DONE

## Gate0

- host: `84c27942c464`（12-hex 仅记录，不当作沙箱唯一证明）；user=root
- `/work`: overlay 108G，起检时可用约 106G（>=20G）
- `/work/bridge`: git repo，`main` @ `493e724`；remote 经 `insteadOf` 重写到 `code.stickland.top` broker；`credential.helper=!cred-git-helper`
- 凭据：只使用能力代理租约（`BRIDGE_CRED_LEASE` / `BRIDGE_CRED_URL` 的变量名可记录）；token 未写入日志、报告或命令。
- 隔离：独立 clone `/work/bridge-trainrows-20261222-231623-21384`；本次会话临时目录 `/tmp/bridge-trainrows-20261222-231623-21384`。未把共享 checkout 当比较来源。

## 固定口径与上下文

- 任务簿上下文：真实 `trains` 行 2832、`pipeline_events` 12169，07:06 的检查；本机没有生产 `bridge.db`，因此这两个数字**未被独立复测**，只作为上下文引用。
- 只核一个切面：`trains`/`train_changes` 真实关系行 + `DEPLOY_READY` 认领前置条件。
- auto-claim 默认策略未改；生产开关未打开。只在一次性 SQLite 数据库和一次性临时目录里跑两态测试。
- 本 lane 只推自己的 fix 分支；未 push `main`/`beta`，未删分支，未 force。

## fail-first 证据（修复前）

### A. trains/train_changes 关系缺失不会被 owner 修复

```
$ go test ./internal/lanelledger -run TestMaterializePipelineRepairsMissingTrainChange -count=1 -v
--- FAIL: TestMaterializePipelineRepairsMissingTrainChange
    pipeline_repair_test.go:47: materialize pipeline errors: [materialize pipeline reconcile lanes=0 changes=1 trains=1 train_changes=0 events=2 ... missing_train_changes=1 ...]
FAIL
```

生产形状：`changes`/`trains`/`pipeline_events` 有真行，`train_changes` 关系行缺失（旧 trains 或丢行）。修复前 reconcile 只报红，owner tick 不会补。

### B. DEPLOY_READY 先被标 CLAIMED，之后才发现版本不满足

```
$ python3 deploy/test_pipeline_enabled_wiring.py PipelineEnabledWiringTest.test_min_agent_version_is_checked_before_claim
AssertionError: 'CLAIMED' != 'REFUSED'
```

用真实 `deploy_agent.py serve --once` + 一次性 DB，request `min_agent_version=999.0.0`：deploy 报告 REFUSED，但 request 状态已经是 CLAIMED。

## 修复

1. `internal/bridgedb/pipeline.go`
   - 新增 `RepairPipelineTrainChanges(ctx)`：从权威 `trains`/`changes` 投影回填缺失的 `train_changes` 关系行，单事务、幂等。
   - 只回填 `change` 行存在的 train；不为 orphan train 编造关系。
   - 复用既有 `writePipelineTrainChangeTx`，没有第二个 writer。
2. `internal/lanelledger/pipeline.go`
   - owner 物化 pipeline 时先做一次有界修复，再 reconcile；无法修复的 orphan 仍然报红。
3. `deploy/deploy_agent.py`
   - 把 `min_agent_version` / `ROLLED_BACK` 两个不可逃逸前置条件移到 `CLAIMED` 状态迁移之前。
   - 拒绝时把 request 标为终态 `REFUSED` 并记录 `code`，不再看起来像在飞。
4. 测试：
   - `internal/lanelledger/pipeline_repair_test.go`（关系修复、幂等、不为 orphan 编造关系）
   - `deploy/test_pipeline_enabled_wiring.py`（认领前置回归）

## 修改文件

- `deploy/deploy_agent.py`
- `deploy/test_pipeline_enabled_wiring.py`
- `internal/bridgedb/pipeline.go`
- `internal/lanelledger/pipeline.go`
- `internal/lanelledger/pipeline_repair_test.go`
- `reports/pipeline-train-rows-check-20261223.md`

## 冒烟 / 验证

| 模块 | 精确命令 | 结果 |
|---|---|---|
| bridgedb + lanelledger | `go test ./internal/lanelledger ./internal/bridgedb -count=1` | `ok` |
| cmd/bridge | `go test ./cmd/bridge -count=1` | `ok` |
| deploy | `python3 -m unittest deploy.test_deploy_agent deploy.test_pipeline_enabled_wiring deploy.test_deploy_agent_wiring` | `Ran 30 tests ... OK` |
| pipeline real rows | `bash scripts/pipeline-tables-realrows-coldstart-smoke.sh`（`BRIDGE_BIN` 为本分支构建） | `RESULT=PASS`; `train_changes: 1`; `healthcheck_rc=0` |
| owner coldstart | `bash scripts/reconciler-owner-coldstart-smoke.sh` | rc=0；changes=1 trains=1 pipeline_events=2 |
| train_changes 生产形状 | `bash scripts/train-changes-rootfix-repro-20261222.sh` | `REPRO_RESULT=PASS`；prodshape `real=1 linked=1 orphan=0` |
| 真实二进制修复路径 | 见下 | 删除关系行后，下一 owner tick 恢复 |

真实二进制修复路径（一次性目录，desensitized）：

```
owner_first_rc=0
before_delete_train_changes=1
after_delete_train_changes=0
# 清空 inbox 后再跑一次 owner（没有新的 observation 可依赖）
owner_second_rc=0
after_second_train_changes=1 linked=1 payload_has_ids=True
status_rc=0 train_changes=1
errors=0
```

即：关系行被删掉后，第二次 owner tick 由 `RepairPipelineTrainChanges` 从 `trains` 回填，而不是靠再次观察 lane；`reconciler-owner status -json` 也能读到。

## 注册面（必填）

- registry：**none**。没有新增环境变量、flag、命令或后台服务；沿用 `BRIDGE_OWNER_PIPELINE` 和既有 pipeline 表。
- env：**none**。auto-claim 默认值未改。
- dual-write：**none**。修复复用 reconciler-owner 的单写者事务 `writePipelineTrainChangeTx`，没有新增旁路写。
- conflict surface：只动本 lane 分支。已知在飞 lane：`fix/pipeline-autodeploy-wiring-check-20261223`（healthcheck/冷启 smoke 的 train_changes 断言）、`fix/pipeline-deploy-drill-r2-20261223`（autoclaim/drill 脚本）。本 lane **没有**改它们的 healthcheck/smoke 文件，也没有开 auto-claim 真开关；`deploy_agent.py` 只改认领状态顺序，不改默认开关。
- schema：**none**。没有新 migration/DDL；使用现有 v15 `train_changes`。

## 新问题

1. `main` 上的 `deploy/docker/healthcheck-reconciler-owner.sh` 与冷启 smoke 没有把 `train_changes` 列入必需断言；关系为空时 healthcheck 仍可能绿。已在 `fix/pipeline-autodeploy-wiring-check-20261223` 看到在飞修法，本 lane 不双修，只记录。
2. 生产 `trains=2832` / `pipeline_events=12169` 无法在本机独立复测（没有生产 DB）；因此不声称生产计数已核。本修复对生产形状的缺失关系行是幂等回填，下一次 owner tick 生效。
3. 认领被拒绝时，`serve_tick` 的输出字段 `claimed` 仍显示“尝试处理”的 request（最终状态已是 `REFUSED`）；这是输出语义的小瑕疵，不影响状态机，本 lane 未扩大修改。

## 边界

- 未 push `main`/`beta`；未删除任何分支；未 force push。
- 未打开生产 auto-claim；未改 `pipeline_enabled()` / `auto_claim_enabled()` 默认策略。
- 未输出凭据、token 或租约密文。
- 未做 full-tree comparison，未使用 `--no-filter` / `--unshallow` / `--find-object`。

## 结算

- 分支：`fix/pipeline-train-rows-check-20261223`
- 远端自检：`git ls-remote --heads origin fix/pipeline-train-rows-check-20261223`（最终 head 见 lane 回执）
- marker：`PIPELINE-TRAIN-ROWS-CHECK-DONE`
