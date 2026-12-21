MERGE-BRIDGE-BATCH-BC-DONE

# Bridge beta 合批 BC（6384 / 6370 / 6391）

- 任务分支：`fix/merge-bridge-batch-bc-20261219`
- 目标：`beta`（merge 批语义合入；`beta` 仅普通 push 一次）
- 合前远端 `beta`：`95b494cc158822791b099e09eadf4b9b0e362818`（任务所述 `787e1d6` 已被在飞 BB 批推进到 `95b494c`，以 merge 前最新 `ls-remote` 为基）
- 合后远端 `beta`：`65737f22d263830f3bee2408843ae22e5ca938f7`
- 结论：**PASS**。6384 代码+报告已干净合入；6391 纯报告已干净合入；6370 报告提交已是 `beta` 祖先（no-op）。`beta` 推送一次 rc=0；合后构建、受改包测试、laneq deploy-owner 真启动与 dash 真启动冒烟全部 PASS。

## Gate0 与隔离环境

| 检查 | 结果 |
|---|---|
| hostname | `b28bc286a7ab`（12 位 hex，不单独作为沙箱证据；正面以下列 `/work` 条件核验） |
| `/work` 与目标仓 | `/work` 存在且可写；`git -C /work/bridge rev-parse --is-inside-work-tree` -> `true`；`git -C /work/bridge rev-parse --show-toplevel` -> `/work/bridge` |
| remote.origin.url | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（broker） |
| url.*.insteadOf | `https://code.stickland.top/v1/cred/v1/git/git/github/` ← `https://github.com/`、`git@github.com:`；cnb 同形 |
| credential.helper | `!cred-git-helper`（凭据走 broker，未匿名直连 github 私仓，未回显凭据） |
| 磁盘 | `df -h /work`：overlay 108G，Avail **106G** ≥ 20G |
| 隔离目录 | clone `/tmp/lane-merge-bridge-batch-bc-20261219/repo`（lane 专属唯一目录；未用共享 checkout `/work/bridge` 改动）；会话临时目录 `/tmp/lane-merge-bridge-batch-bc-20261219/` |
| clone 方式 | 先查 `insteadOf`/`credential.helper`，经 broker URL `git clone`；未用 `--no-filter`/`--unshallow`/`--find-object` |

结论：Gate0 PASS。

## 合前核验（fresh ls-remote）

| # | 任务/源支 | 清单头 | ls-remote 实际头 | 一致 | 祖先/独有 | 冒烟查收 |
|---|---|---|---|---|---|---|
| 6384 | `fix/laneq-shadow-fix-20261219` | `ca2b17b` | `ca2b17b6c886cebe9521be5c0109e392d7aa8e49` | 是 | 非 `beta` 祖先（merge-base `f0058d6`）；独有 5 commit：`afd52b5`、`2e76226`、`a61844e`、`ea0603b`、`ca2b17b` | `ca2b17b:reports/laneq-shadow-fix-20261219.md` 含 G1-G4、FAIL 4→0、真实 entrypoint/serve/sink/healthcheck 冒烟 `SMOKE_OK`、验收 `pass=35 fail=0 unknown=2`（仅环境 UNKNOWN） |
| 6370 | `dash-session-count-verify@3059c48` 报告 | `3059c48` | commit `3059c480c99bd2c9f765764fd5b3a82b1524c244`（无同名远端 source ref） | 是（对象/已合） | 已是合前 `beta` 祖先（经 `853370b merge(beta): batch AZ dash-session-count-verify report`）；`beta` 树含 `reports/dash-session-count-verify-20261219.md` | 纯报告；报告记录真实 `bridge dash` + `GET /api/state` 复核 |
| 6391 | `fix/epoch-fencing-align-rebase-20261219` | `4f32c0f` | `4f32c0f1a78bf7e8ded388969ece46a8ea12af1f` | 是 | 非 `beta` 祖先（merge-base `787e1d6`）；独有 1 commit `4f32c0f`（仅新增 `reports/epoch-fencing-align-rebase-20261219.md`） | 纯报告/no-op；报告注明旧源支 `fix/epoch-fencing-align-beta-20261217@058ef4b` 已是 `beta` 祖先、无运行时代码修改 |

## 逐支合入结果

| 源支 | 结果 | 说明 |
|---|---|---|
| `fix/laneq-shadow-fix-20261219@ca2b17b` | **已合入** merge commit `65737f2` | `git merge --no-ff` 无冲突；10 files changed, 555 insertions(+), 8 deletions(-)：`cmd/bridge/laneq.go`、`deploy/docker/entrypoint-laneq-owner.sh`、`deploy/docker/healthcheck-laneq.sh`、`deploy/test_laneq_deploy_owner.py`、`internal/laneqsink/{sink.go,health_test.go}`、`internal/lanequeue/{shadow_isolation.go,shadow_isolation_test.go}`、`scripts/laneq-deploy-owner-smoke.sh`、报告 |
| `dash-session-count-verify@3059c48` | **no-op（已合入）** | 3059c48 已在最新 `beta=95b494c` 祖先链中，报告文件已在树内；未重复 cherry-pick/merge |
| `fix/epoch-fencing-align-rebase-20261219@4f32c0f` | **已合入** merge commit `fdc67a0` | `git merge --no-ff` 无冲突；仅新增 `reports/epoch-fencing-align-rebase-20261219.md`（103 行） |

- 合入过程中无冲突，无强解（未用 `-X ours/theirs`，未 cherry-pick）。
- 合后代码树 = `65737f22d263830f3bee2408843ae22e5ca938f7`，包含 `ca2b17b`、`4f32c0f`、`3059c48` 祖先。

## 合后构建、测试与冒烟（最终合入树实跑）

### 构建与受改包测试

```text
$ go build ./...
BUILD_RC=0

$ go test ./internal/lanequeue ./internal/laneqsink ./cmd/bridge ./internal/dispatch -count=1 -timeout 600s
ok  	github.com/stickland1101/bridge/internal/lanequeue	22.970s
ok  	github.com/stickland1101/bridge/internal/laneqsink	1.046s
ok  	github.com/stickland1101/bridge/cmd/bridge	42.480s
ok  	github.com/stickland1101/bridge/internal/dispatch	0.082s
GOTEST_RC=0

$ python3 deploy/test_laneq_deploy_owner.py -v
Ran 10 tests in 1.368s
OK
PYTEST_RC=0
```

### 冒烟 1：laneq deploy-owner 真启动（修改模块：entrypoint / laneq sink / serve / healthcheck）

- 确切命令：
  ```bash
  cd /tmp/lane-merge-bridge-batch-bc-20261219/repo
  go build -o /tmp/lane-merge-bridge-batch-bc-20261219/bin/bridge ./cmd/bridge
  BRIDGE_BIN=/tmp/lane-merge-bridge-batch-bc-20261219/bin/bridge \
    bash scripts/laneq-deploy-owner-smoke.sh
  ```
- 结果原文（脱敏；`LANEQ_SMOKE_RC=0`）：
  ```text
  --- sink /healthz ---
  {"detail":"ok mode=shadow","mode":"shadow","paused":false}
  --- serve /healthz (initial) ---
  {"consecutive_errors":0,"degraded":false,...,"loop_started":true,"ok":true,"paused":false,"role":"laneq-serve","ticks":1,...}
  healthcheck-laneq: OK
  --- sink-ledger smoke-1 record ---
  {"seq": 1, "dispatch_id": "smoke-1", "mode": "shadow", "outcome": "shadow", "http_status": 200, "project": "bridge", "lock_result": "acquired", ...}
  paused: smoke-2 state=queued sink_records=0
  --- SIGTERM entrypoint; expect clean exit and no surviving children ---
  entrypoint rc=0 children_stopped=yes ports_closed=yes shutdown_markers=owner,serve,sink
  {"seq": 2, "dispatch_id": "smoke-2", "mode": "shadow", "outcome": "shadow", "http_status": 200, "project": "bridge", "lock_result": "acquired"}
  SMOKE_OK
  ```
- 判定：PASS（真实二进制 + 真实 entrypoint 子进程 + 真实 HTTP healthcheck + pause/resume + SIGTERM 收敛）。

### 冒烟 2：dash 真启动 + `/api/state`（任务要求）

- 修改模块：本批 `cmd/bridge` 已重建并真实启动；dash 无本批专有代码改动，按任务做真启动回归。
- 确切命令（隔离 fixture，合成 Basic auth 0600，仅 loopback）：
  ```bash
  cd /tmp/lane-merge-bridge-batch-bc-20261219/repo
  go build -o /tmp/lane-merge-bridge-batch-bc-20261219/bin/bridge ./cmd/bridge
  HOME=$SM/home BRIDGE_STATE_DIR=$SM/state \
    /tmp/lane-merge-bridge-batch-bc-20261219/bin/bridge dash \
    -listen 127.0.0.1:<port> -interval 1 -auth-file $SM/auth \
    -config $SM/backends.json -state "" -tasks "" -queue-state "" -events-file "" \
    -placement "" -sched "" -leases "" -colab-lease "" -kaggle-lease "" -modelscope-lease ""
  curl -s -o $SM/state.json -w '%{http_code}' -u admin:pw \
    "http://127.0.0.1:<port>/api/state?full=1"
  ```
- 结果原文（脱敏；`BUILD_RC=0`）：
  ```text
  HTTP 200
  PASS: /api/state json rc=0 status=200 keys=['backends', 'codeg_connections', 'data_sources', 'devices_on', 'events_err', 'exec_queue_on', 'exec_queue_status', 'failures', 'history_err', 'lane_queue', 'lane_queue_on', 'me', 'overview', 'queue', 'registry', 'relay', 'rev', 'session_reconcile', 'session_transcripts', 'sessions', 'three_pool', 'ts', 'version'] rev=1 backends=1
  DASH_SMOKE_RC=0
  ```
- 判定：PASS（真二进制、真监听、真认证访问 `/api/state` 返回 200 合法 JSON；进程正常停止）。

### 冒烟/判定总账

| 项 | 判定 | 依据 |
|---|---|---|
| `go build ./...` | PASS | rc=0 |
| 受改包测试（lanequeue/laneqsink/cmd/bridge/dispatch） | PASS | GOTEST_RC=0 |
| deploy Python 单测 | PASS | 10 tests OK, rc=0 |
| laneq deploy-owner 真启动冒烟 | PASS | `SMOKE_OK`, rc=0 |
| dash 真启动冒烟 | PASS | HTTP 200 + JSON keys 校验, rc=0 |
| 纯报告项 6370 / 6391（无运行时模块） | 无冒烟（按规则注明） | 6370 已祖先 no-op；6391 仅新增报告；其余已由本批构建/测试/冒烟覆盖 |

## 推送与 beta 唯一一次 push

- 合前 `beta` 复核：`95b494cc158822791b099e09eadf4b9b0e362818`（未再变化）。
- `beta` 普通 push 一次：
  ```text
  $ git push origin HEAD:refs/heads/beta
  To https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git
     95b494c..65737f2  HEAD -> beta
  PUSH_BETA_RC=0
  ```
- 推送未被拒（无 force，无需重试）。
- 推送后 `git ls-remote origin refs/heads/beta` -> `65737f22d263830f3bee2408843ae22e5ca938f7`，与本地合入头一致。
- 本 lane 结算报告分支 `fix/merge-bridge-batch-bc-20261219` 另行推送；未推 `main`，未 force，未触碰其他分支。

## 源支删除尝试

| 源支 | 尝试结果 |
|---|---|
| `fix/laneq-shadow-fix-20261219` | `git push origin --delete` -> `- [deleted]`, rc=0；随后 `ls-remote` 无该 ref |
| `fix/epoch-fencing-align-rebase-20261219` | `git push origin --delete` -> `- [deleted]`, rc=0；随后 `ls-remote` 无该 ref |
| `fix/dash-session-count-verify-20261219` | 远端本就不存在该 ref；删除尝试 rc=1：`remote ref does not exist`（非 403） |

- 403 清单：**无**。
- 受保护 `main` / `beta` 未被删除；仅按 merge 批任务对 `beta` 做一次普通前进 push。
- `fix/epoch-fencing-align-beta-20261217@058ef4b` 未在本批删除（6391 报告已记录其为 `beta` 祖先并建议进入删支清单，本批源支为 `fix/epoch-fencing-align-rebase-20261219`）。

## 新问题

- 无新增代码缺陷/阻塞问题。
- 观察 1：任务给定 `beta=787e1d6`，实际开工时已在飞 BB 批推进到 `95b494c`；已 fetch 最新 `beta` 为基合并，合前再次 `ls-remote` 复核一致。
- 观察 2：6370 的报告提交 `3059c48` 在合前已是 `beta` 祖先（经 AZ 批 `853370b`），且远端无同名 source 分支 ref；本批按 no-op 记账，未重复合入。
- 观察 3：`beta` 推送成功一次；本批无 403 删除回执、无 push 拒绝重试。
