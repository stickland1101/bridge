# lifecycle-registry-env-b: F1/F2 continuation (2026-12-22)

- 任务：`fix/lifecycle-registry-env-b-20261222`，marker `LIFECYCLE-REGISTRY-ENV-B-DONE`
- 仓：`bridge`；工作树 `/work/bridge`
- 续跑：7735 `lifecycle-registry-env`（`migration_exhausted` cancelled），
  checkpoint `fix/lifecycle-registry-env-20261222@28c14f5a8ab3`
- 本支提交：
  - `28c14f5a` lifecycle-registry: correct reconciler-owner five-table real writes and register three env escapes
  - `2122c53f` lifecycle-registry: close F1 exit/reference staleness for owner and pi-acp rows
- 只推本支；不合 main/beta、不部署。beta `176a35c` 冻结。

## 1. F1 / F2 收口

来源：7721 审计的两个 finding，7714-7720 审计报告 §6 再次确认
（`reports/audit-next-train-7714-7720-20261222.md` on
`fix/audit-next-train-7714-7720-20261222@e338c1f5`）。

### F1 - reconciler-owner 行过期（stale）

`docs/lifecycle-registry.md:33` 原写 "single writer for lanes/lane_events/dynconc_*;
observation only"，与运行时五表写入矛盾。现在该行：

- Status：五表真实写入（lanes/lane_events/lane_queue/lane_bindings +
  dynconc_ticks/dynconc_state），`BRIDGE_OWNER_MATERIALIZE` 默认 ON、`0` 为 escape，
  never dispatches/kills/resumes。
- Owner：`reconciler`（非 keeper）。
- Exit：`BRIDGE_OWNER_MATERIALIZE=0` 只停 lane_queue/lane_bindings；
  `BRIDGE_RECONCILER_ENABLED=0` 停 loop；否则 stop/remove compose service + systemd unit。
- Evidence：`cmd/bridge/reconciler_owner.go:96-99`,
  `internal/lanelledger/materialize.go:32`, entrypoint/systemd 实文件行。

同一轮把所有登记行的 `file:line` 逐条对照文件长度时，发现
`pi-acp-dist-manual-pin-sync` 的 Evidence 指向不存在的
`deploy/sync_pi_acp_dist.py`；实际脚本为 `scripts/sync_pi_acp_dist.py`
（`scripts/test_pi_acp_dist_sync.py` 同目录），已改为真实路径。修正后 194 条
`file:line` 引用中缺失文件 = 0。

### F2 - 三个 env escape 未登记

`BRIDGE_OWNER_MATERIALIZE`、`PIPELINE_ENABLED`、`BRIDGE_CRED_DELETE_MERGED`
（7721 审计时 registry 0 次提及）已由 checkpoint 登记为三行 kill-switch，均有
Owner、Exit、`每月演练`、file:line Evidence 与 touch/invocation signal：

| Name | Owner | Exit |
|---|---|---|
| `owner-materialize-queue-bindings-off` | reconciler | unset/set 1 后重启 owner（幂等）；cutover 后删 flag |
| `deploy-pipeline-enabled-off` | deploy | unset/set 1；显式 truthy 才恢复 auto-claim |
| `cred-delete-merged-off` | cred-broker | unset/set 1；batch-1 trains wiring 取代 auto-deny |

## 2. 整树门（原始 rc）

```text
$ python3 scripts/validate-lifecycle-registry.py docs/lifecycle-registry.md
GREEN registry=docs/lifecycle-registry.md rows=95 cap=41 dead-code=7 dual-write=10 kill-switch=16 shadow=13 workaround=8
validator_rc=0

$ python3 scripts/validate-lifecycle-registry.py --self-test
RED  missing-field: line 4: expected 9 fields, got 8
RED  expired-over-14d: mini-cap: Expires 2027-01-05 is 15d after 2026-12-21, max for cap is 14d
RED  no-owner: mini-cap: missing Owner (use keeper when unowned)
RED  cap-no-source: mini-cap: cap Evidence missing source=<estimate|external|measured|none|taskbook|user>
GREEN positive fixture: 3 rows valid
selftest_rc=0

$ go build ./...
build_rc=0            # no output

$ go vet ./...
vet_rc=0              # no output
```

整树 `go test` **未绿**，原样记录：

```text
$ go test ./...
go_test_rc=1
--- FAIL: TestEnvPairsForSessionTmpFallback (0.00s)
    sessiontmp_test.go:18: 回退环境 = []string{"A=1", "TMPDIR=/tmp/.pi/agent/sessions/tmp", "BRIDGE_SESSION_TMP=/tmp/.pi/agent/sessions/tmp"}, want []string{"A=1", "TMPDIR=/tmp"}
--- FAIL: TestDestroyDryRunSparesEscaped (0.01s)
    destroy_test.go:93: 应恰有 1 个逃逸进程，实际 []
FAIL github.com/stickland1101/bridge/cmd/acp-remote 97.491s
FAIL github.com/stickland1101/bridge/internal/server 29.451s

$ env -u TMPDIR -u BRIDGE_SESSION_TMP go test -p 1 -count=1 ./...
# run 1
go_test_serial_clean_rc=1
--- FAIL: TestMigrationProbeTransientThenRecovers (1.13s)
    migrate_probe_transient_20261221_test.go:362: missing log "MIGRATE-PRESERVE-ISO-UNREACHABLE"
FAIL github.com/stickland1101/bridge/cmd/acp-remote 92.406s

# run 2
go_test_serial2_rc=1
--- FAIL: TestDeferredInitializeFrameIsSingleLineNDJSON (0.06s)
    testing.go:1619: TempDir RemoveAll cleanup: unlinkat /tmp/TestDeferredInitializeFrameIsSingleLineNDJSON1493751342: directory not empty
FAIL github.com/stickland1101/bridge/cmd/acp-remote 92.085s
```

隔离复跑（同一环境、同一二进制）：

```text
$ env -u TMPDIR -u BRIDGE_SESSION_TMP go test ./cmd/acp-remote -run TestEnvPairsForSessionTmpFallback -count=1 -v
--- PASS: TestEnvPairsForSessionTmpFallback (0.00s)
acp_clean_rc=0

$ go test ./cmd/acp-remote -run TestEnvPairsForSessionTmpFallback -count=1
--- FAIL: TestEnvPairsForSessionTmpFallback (0.00s)   # harness 注入了 TMPDIR/BRIDGE_SESSION_TMP
acp_asis_rc=1

$ go test ./internal/server -run TestDestroyDryRunSparesEscaped -count=3 -v
--- PASS x3
rc=0

$ env -u TMPDIR -u BRIDGE_SESSION_TMP go test ./cmd/acp-remote -run TestMigrationProbeTransientThenRecovers -count=3
rc=0   # 3/3 PASS

$ env -u TMPDIR -u BRIDGE_SESSION_TMP go test ./cmd/acp-remote -run TestDeferredInitializeFrameIsSingleLineNDJSON -count=5
rc=0   # 5/5 PASS, ok ... 0.422s

$ go test ./internal/server -count=1
ok github.com/stickland1101/bridge/internal/server 29.798s
server_rc=0
```

结论：整树门不能算 PASS（UNKNOWN 不等于 PASS）。失败均为既存 flaky /
harness 环境注入；本支相对 `176a35c` 只有 docs 改动（`git diff --stat
176a35c..HEAD` 只含 `docs/lifecycle-registry.md` 与报告），不可能改变 Go
行为。flaky 本身留作 PLAN 欠账，不在本 lane 顺手改无关测试。

## 3. 冷启冒烟（原始 rc）

```text
$ bash scripts/queue-bindings-realrows-coldstart-smoke.sh
queue_bindings_coldstart_rc=0
owner_round_1_rc=0
count lanes=1
count lane_events=1
count dynconc_ticks=1
count lane_queue=1
count lane_bindings=1
owner_round_2_rc=0
count lanes=1
count lane_events=1
count dynconc_ticks=2
count lane_queue=1
count lane_bindings=1
row lane_bindings_after_restart=('lane-queue-realrows-20261222', 'reconciler-owner:lane-queue-realrows-20261222', 1, '')
RESULT=PASS queue_bindings_realrows_coldstart

$ bash scripts/reconciler-owner-coldstart-smoke.sh
reconciler_owner_coldstart_rc=0
entrypoint_default_resident_pid=63330
resident_alive_after_tick=YES
healthcheck_rc=0
entrypoint_terminated_rc=0
count lanes=1
count lane_events=1
count dynconc_ticks=1
count dynconc_state=1
count dynconc_metrics=4
row lanes=('lane-coldstart-smoke-20261221', 'dispatching', 'external')
row dynconc_ticks=('dyn-1797893177076-ac44ab959c9d', 'shadow', 9, 9)
row dynconc_state(id,target,breaker_level)=(1, 9, 9)
```

两个冒烟都是真启动：真实 `deploy/docker/entrypoint-reconciler-owner.sh`
+ 真编译的 bridge 二进制 + 空 DB 冷启 + 真 SQLite 行查询；不是 mock/unit。
queue-bindings 冒烟还验证第二轮重启幂等（queue/binding 行数不增、epoch 不变）。

## 4. 模块冒烟汇总

| 模块 | 确切命令 | rc | 结果 |
|---|---|---:|---|
| lifecycle registry | `python3 scripts/validate-lifecycle-registry.py docs/lifecycle-registry.md` | 0 | GREEN rows=95 |
| lifecycle validator 自检 | `python3 scripts/validate-lifecycle-registry.py --self-test` | 0 | 4 RED 负例 + 1 GREEN 正例 |
| owner materialize | `go test ./cmd/bridge -run 'TestReconcilerOwnerMaterialize' -count=1` | 0 | ok 4.337s |
| cred delete-merged | `go test ./internal/credbroker -run 'TestDeleteMerged' -count=1` | 0 | ok 1.553s |
| deploy agent env | `python3 deploy/test_deploy_agent.py` | 0 | Ran 19 tests, OK |
| reconciler deploy wiring | `python3 deploy/test_reconciler_owner_deploy.py` | 0 | Ran 11 tests, OK |
| owner entrypoint race | `python3 deploy/test_owner_entrypoint_race_a.py` | 0 | Ran 8 tests, OK |
| queue/bindings 冷启 | `bash scripts/queue-bindings-realrows-coldstart-smoke.sh` | 0 | `RESULT=PASS queue_bindings_realrows_coldstart` |
| owner 冷启 | `bash scripts/reconciler-owner-coldstart-smoke.sh` | 0 | healthcheck_rc=0, 五表真行 |

## 5. 全流程：碰的资源 / 不存在怎么办 / PLAN 欠账

| 资源 | 阶段/改动 | 不存在/缺失怎么办 | 欠账 -> PLAN |
|---|---|---|---|
| `docs/lifecycle-registry.md` | 单一真相源；F1 行 Exit/Signal 与 pi-acp Evidence 路径 | 文件缺失时 validator rc=2 RED；本 lane 不创建替代表 | 无 |
| `scripts/validate-lifecycle-registry.py` | 复用现成校验器，真跑 + 自检 | 缺失则无法登记验收，应先从仓恢复 | 可考虑增加 `file:line` 存在性检查（本次为人工核对发现 1 条过期路径） |
| `reports/lifecycle-registry-env-b-20261222.md` | 本结算报告 | 缺失即结算不完整 | 无 |
| `cmd/bridge/reconciler_owner.go` / `internal/lanelledger/materialize.go` | 只读核对 + 冷启冒烟，不改代码 | 缺失则冷启冒烟直接失败，不伪造 PASS | 无 |
| `deploy/deploy_agent.py` / `internal/credbroker/delete_merged.go` | 只读核对 + 目标测试 | 缺失则对应测试/冒烟失败 | 无 |
| `scripts/queue-bindings-realrows-coldstart-smoke.sh` | 真启动冒烟 | 缺失则冷启证据 UNKNOWN，不能算 DONE | 无 |
| `scripts/reconciler-owner-coldstart-smoke.sh` | 真启动冒烟 | 同上 | 无 |

PLAN 欠账（带入下一班，不在本 lane 修）：

1. 整树 `go test` flaky：`cmd/acp-remote` 的
   `TestEnvPairsForSessionTmpFallback`（harness TMPDIR 污染）、
   `TestMigrationProbeTransientThenRecovers`、`TestDeferredInitializeFrameIsSingleLineNDJSON`
   （TempDir cleanup race），以及 `internal/server` 的
   `TestDestroyDryRunSparesEscaped`（并发负载下逃逸进程不可见）。均需独立修
   hermetic/时序，不可用重跑掩盖。
2. `BRIDGE_RECONCILER_ENABLED` 是真实 loop kill switch，但 F2 审计只列三 env；
   目前只在 F1 行 Exit 里出现，尚未作为独立 kill-switch 行登记。下一轮
   registry 审计应决定是否补行。
3. keeper 的“过期行自动入账派 lane”仍是规格，未有实现；Expires 到期后的
   清理 owner/出口靠行内 Owner/Exit 人工执行。
4. Docker daemon 不在本沙箱：容器级冷启/部署冒烟仍是 UNKNOWN（本 lane 的两个
   冒烟不依赖 Docker，已真跑）。

## 6. UNKNOWN（不等于 PASS）

- 整树 `go test` 全绿：UNKNOWN；多次全量跑各命中不同 flaky，隔离复跑均 PASS。
- Docker/podman 容器内冷启：UNKNOWN（无 docker binary）。
- 生产环境三个 env 的实际取值：UNKNOWN（控制面 env 不可见）。
- 过期 keeper 自动派 lane：未实现，UNKNOWN。
- `BRIDGE_RECONCILER_ENABLED` 的正式登记：UNKNOWN/待下一轮。

## 7. 新问题

1. 全量测试 flaky 集合（见 §5 PLAN 1），非本支引入。
2. `cmd/acp-remote` 测试对 harness 注入的 `TMPDIR`/`BRIDGE_SESSION_TMP`
   不隔离：同一测试在净环境下 PASS、在 agent 环境下 FAIL。
3. registry Evidence 存在性目前无机器门；本次人工核对发现并修复 1 条
   不存在路径（`deploy/sync_pi_acp_dist.py` -> `scripts/sync_pi_acp_dist.py`）。

## 8. 全流程自核

- Gate0：hostname `15b630883951`，不是控制面 `hcss-ecs-47d5`；`/work` 存在；
  `/work/bridge` 是 git 仓；remote 经 `insteadOf` 指向
  `code.stickland.top` broker；`df` 可用 107G。继续。
- Checkout：已有 `/work/bridge`；`git fetch origin
  fix/lifecycle-registry-env-20261222` 成功，checkpoint `28c14f5a` 可用。
- 写入：只改 `docs/lifecycle-registry.md` 并新增本报告；无生产代码、无 DB、
  无部署、无凭据写入。
- 凭据：只用现有 broker remote；未打印/复制任何 token 值。
- 禁止项：未用 `--no-filter`/`--unshallow`/`--find-object`/批量 blob 比对；
  未整读大文件或整仓。
- 推送：`fix/lifecycle-registry-env-b-20261222` 已推；不碰 main/beta。
- 未 self-limit：整树门真跑并保留红色原文；冷启冒烟真跑；失败分类为既存
  flaky/harness 环境，而不是“跳过”。
