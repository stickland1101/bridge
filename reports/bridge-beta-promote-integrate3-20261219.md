# Bridge promote integrate3 结算报告（BRIDGE-PROMOTE-INTEGRATE3-DONE）

- 任务分支：`fix/bridge-promote-integrate3-20261219`
- 隔离 clone：`/work/bridge-int3-1219-4ddb`（共享 `/work/bridge` 未改）
- 性质：修复 checkout 预探测误隔离 + 集成已 DONE 的 five-piece manifest lane + 同步 `origin/beta`；未部署、未改生产配置、未推 `main`/`beta`、未删分支、未预先运行 canary。
- 代码头（本报告提交前）：`4ad4397877983ab2b042e1659c0356c47b2ce7dd`
- 基线：`main=9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06`，初始 `beta=a0b3d4c0e29ee9743375ac705f71052037fa6f1f`
- 更新后远端：`beta=348f7e557f2931a72166959622d8254ad35eb319`，`main` 未变
- 回滚参考：`7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a`
- Marker：`BRIDGE-PROMOTE-INTEGRATE3-DONE`

## 1. 生产阻塞修复（checkout 预探测误隔离）

现网背景：`/work/newapi` 的放置前 origin 探测发生在 capability 签发之前，探测不带 lane 凭据。缺凭据、缺 `insteadOf` 改写、broker 403 `repo-not-allowed` 等错误此前被当作“checkout 损坏”，导致 `6476 newapi` 在飞时四个后端被隔离/派发被挡。

最小修复：

- `internal/sched/checkout_origin.go`：新增 `repo-not-allowed` 分型与 `OriginFailureIndeterminate` / `OriginFailureReasonIndeterminate`。`auth`、`no-insteadof`、`repo-not-allowed`、`unknown`、`http-401`、`http-403` 为 UNKNOWN（不可证实损坏）；保留 DNS、HTTP 404、空载、超时、exec/真不可达为硬失败。补充真实 git 404 输出 `fatal: repository '...' not found` 的硬失败识别（提交 `4ad4397`）。
- `internal/sched/checkout.go`：`CheckoutProbe.OriginIndeterminate()`；UNKNOWN 不再构成 `ConfirmedDamageReason()`；旧版 UNKNOWN 原因的遗留隔离记录不再阻塞准入。
- `cmd/acp-remote/main.go`：两条放置前探测路径对 UNKNOWN 清掉旧隔离、记录 `DISPATCH-CHECKOUT-ALLOW-UNKNOWN` 并放行派发；真正 capability clone 仍是授权门。
- 测试：`cmd/acp-remote/checkout_origin_unknown_test.go` 及更新后的 `checkout_gate_test.go`、`checkout_quarantine_reprobe_test.go`、`internal/sched/checkout_origin_test.go`。缺凭据/缺 insteadOf/403 放行且不隔离；DNS/404/空载/真不可达仍隔离；就绪仓放行；遗留 UNKNOWN 隔离不挡派发。

## 2. 6470 five-piece lane 与集成关系

- 确认 `origin/fix/deploy-manifest-fivepiece-20261219` 为 DONE，头 `3ba91432fe6b5469f352c45a13847d27d715ef1a`，报告 `reports/deploy-manifest-fivepiece-20261219.md` 含 `DEPLOY-MANIFEST-FIVEPIECE-DONE`；已以 `git merge --no-ff` 集成到本支。
- 同步最新 `origin/beta=348f7e557f2931a72166959622d8254ad35eb319`，无冲突（`git merge-tree --write-tree origin/beta HEAD` rc=0）。
- 祖先关系：`main` 是 `beta` 祖先（rc=0），`beta` 是 HEAD 祖先（rc=0），five-piece DONE 头是 HEAD 祖先（rc=0）。
- 本支相对 `origin/beta` 独有提交：`cb5881c`、`ca71d4a`、`dbde2b8`、`4ad4397` 及本报告提交。
- 403 记录：本 lane 未尝试删除分支，推送未遇 403；无新增 403 发现。
- Laneq：维持**未切流 / shadow NO-GO**。`deploy/systemd/bridge-laneq-sink.service` 固定 `-sink-mode shadow`，`cmd/bridge/laneq.go` 默认 shadow；real 必须显式 `-sink-mode real` 且具备 token/隔离开关（部署包装还需 `BRIDGE_LANE_ALLOW_REAL=1`）。默认不构成真实派发。

## 3. 五件套 UNKNOWN 清单（不得报 PASS）

本机缺 docker/运行时、生产制品路径与 sidecar，按三态护栏诚实标 UNKNOWN：

| 组件 | 状态 | 缺口/依据 |
|---|---|---|
| `bridge_image` | **UNKNOWN** | 无容器运行时/镜像 inspect 证据，tag/sha 未观测 |
| `acp_remote` | **UNKNOWN** | 无生产发布版本/tag/sidecar；本地源码构建 sha 不能冒充生产版本 |
| `lease_bin` | **UNKNOWN** | 无 `/data/lease/bin/bridge` 或等价 lease 卷制品证据 |
| `local_bin` | **UNKNOWN** | 目标部署上下文 `~/.local/bin/bridge` 未观测 |
| `colab_harness` | **UNKNOWN** | 无正式 release tag/sidecar；目录/git 头不能冒充发布 tag |

实跑：`deploy/deploy-atomic.py preflight --manifest reports/bridge-beta-promote-integrate2-20261219-manifest.json --json` 返回 `status=UNKNOWN`、rc=2；`validate` 合法 rc=0、`precheck` rc=2。**部署/提升：NO-GO / HOLD**，补齐真实 manifest 五件套、known-good、rollback 和 preflight PASS 前不得推进。

## 4. Canary 覆盖方法（仅记录，未运行）

`deploy/deploy_canary_gate.py` 的部署后 canary 覆盖四个独立探针：

1. `spawn`：真实拉起验证；
2. `capability_exact_repo`：签发并验证精确仓库 capability，不得借另一仓库能力；
3. `four_repo_read`：对 `bridge`、`colab-lab`、`one-agent`、`newapi` 四仓分别用各自 capability 只读验证，不复用/串用；
4. `insteadof`：验证 broker `insteadOf` 改写与凭据路径。

任一提早失败触发一次回滚尝试并告警；退出 75/`EX_TEMPFAIL` 或证据形状不确定时整体记 UNKNOWN 并以 3 退出，不回滚/不推进；结果写入 `bridge db deploy-canary-record`。本 lane 未部署、未预先运行 canary。

## 5. 测试与真跑冒烟（逐字命令/结果）

### 5.1 Go / Python 测试

```text
$ go test ./cmd/acp-remote ./internal/sched ./internal/deploymanifest ./cmd/deploy-manifest ./cmd/bridge -count=1
ok  	github.com/stickland1101/bridge/cmd/acp-remote	115.039s
ok  	github.com/stickland1101/bridge/internal/sched	3.658s
ok  	github.com/stickland1101/bridge/internal/deploymanifest	0.156s
?   	github.com/stickland1101/bridge/cmd/deploy-manifest	[no test files]
ok  	github.com/stickland1101/bridge/cmd/bridge	72.164s
GO_TEST_RC=0
```

```text
$ python3 -m unittest deploy/test_deploy_manifest.py deploy/test_manifest_compare.py deploy/test_deploy_atomic.py deploy/test_promote_manifest_check.py
..................................s...........
Ran 46 tests in 14.715s
OK (skipped=1)
PY_UNITTEST_RC=0
```

### 5.2 真实 dash + manifest 三态验收脚本

```text
$ bash scripts/acceptance-deploy-manifest-unknown5-resolve-20261219.sh
BUILD_DEPLOY_MANIFEST_RC=0
BUILD_BRIDGE_RC=0
PASS_VALIDATE_RC=0
PASS_PRECHECK_RC=0
UNKNOWN_VALIDATE_RC=0
UNKNOWN_PRECHECK_RC=2
UNKNOWN_PREFLIGHT_RC=2
DASH_UNAUTH_RC=0 DASH_UNAUTH_HTTP=401
HEALTHZ_GET_RC=0 HEALTHZ_HTTP=200 HEALTHZ_BODY={"ok":true}
STATE_GET_RC=0 STATE_HTTP=200 STATE_BYTES=26873
STATE_JSON_VALID=1 STATE_TOP_KEYS=backends,codeg_connections,data_sources,devices_on,events_err,exec_queue_on,exec_queue_status,failures,history_err,lane_queue,lane_queue_on,me
DASH_PROCESS_WAIT_RC=0
GO_TEST_RC=0
Ran 32 tests in 5.922s
OK
PY_TESTS_RC=0
ACCEPTANCE_DEPLOY_MANIFEST_UNKNOWN5_RESOLVE_RC=0
```

### 5.3 acp-remote / CLI 键调用

```text
$ go build -o "$W/bin/acp-remote" ./cmd/acp-remote   # rc=0
$ go build -o "$W/bin/bridge" ./cmd/bridge           # rc=0
$ "$W/bin/acp-remote" -h
ACP_REMOTE_HELP_RC=0 lines=0 stderr_bytes=3750       # flag 用法写 stderr，rc=0
$ "$W/bin/bridge" version
BRIDGE_VERSION_RC=0 OUTPUT=bridge dev
$ BRIDGE_DB= BRIDGE_DB_WRITE= BRIDGE_LANE_ALLOW_REAL= "$W/bin/bridge" laneq status -json
BRIDGE_LANEQ_STATUS_JSON_RC=1
"status": "no_data"（queue/dispatch_ledger/sink_ledger 均 no_data，隔离 HOME 下无真实队列；符合只读缺失报 no_data 非零语义）
```

### 5.4 真实 checkout fixture 实跑（真实 git，非仅 mock）

临时 Go 夹具在 `/work/.int3-smoke-checkout-*` 创建真实裸仓/检出，用本地 loopback HTTP 服务模拟 401 与 404，运行真实 `git ls-remote` 与探测脚本；执行后已清理临时夹具文件。

```text
REAL_READY_ALLOWED remote=/work/.int3-smoke-checkout-2729681583/ready git_head=9476c3252c3b96cf0e39170f857bdb00d2ac1d2b
DISPATCH-CHECKOUT-ALLOW-UNKNOWN ... reason=origin 不可达（缺凭据）: fatal: could not read Username for 'http://127.0.0.1:44025': terminal prompts disabled（预探测无 capability/缺凭据/403 属 UNKNOWN，不隔离；真实 capability clone 为门）
REAL_AUTH_UNKNOWN kind=auth indeterminate=true reason=origin 不可达（缺凭据）: fatal: could not read Username for 'http://127.0.0.1:44025': terminal prompts disabled allow_log=true
REAL_404_HARD kind=http-404 indeterminate=false confirmed_damage="origin 不可达（HTTP 404）: remote: not found | fatal: repository 'http://127.0.0.1:39051/org/missing.git/' not found"
PASS
ok  	github.com/stickland1101/bridge/cmd/acp-remote	0.333s
REAL_FIXTURE_SMOKE_RC=0
```

说明：真实 git 404 文案触发补充修正 `4ad4397`，随后真实夹具确认 404 仍为硬失败，auth 为 UNKNOWN 放行，就绪仓放行。

## 6. 判定与待办

- **PR 就绪：GO（待主会话合并）**。本 lane 只推 `fix/bridge-promote-integrate3-20261219`，不推 `main`/`beta`；合并动作待执行，合并前不得把本分支声明为已进入 `main`。
- **部署判定：NO-GO / HOLD**，五件套 UNKNOWN 与 known-good/rollback 缺口未补齐；不运行 canary、不改生产配置。
- 推送后以 `git ls-remote origin refs/heads/fix/bridge-promote-integrate3-20261219` 自核远端头与本地 HEAD 一致；最终精确 HEAD 见结算输出（报告提交会再前进一个 docs 提交）。

`BRIDGE-PROMOTE-INTEGRATE3-DONE`
