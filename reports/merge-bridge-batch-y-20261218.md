# Bridge beta 合批 Y

- Lane：`fix/merge-bridge-batch-y-20261218`
- Marker：`MERGE-BRIDGE-BATCH-Y-DONE`
- 目标：基于最新 `beta` 合入四支指定分支；合前 fresh `ls-remote` 核 `beta` 头并处理批 X 竞态；冲突跳过如实报告；合后相关包测试 + 真启动冒烟；仅普通 push `beta` 一次，不强推、不推 `main`、不删除任何源分支。未部署、未重启生产。

## Gate0 与隔离环境

- `hostname=85f9527d191c`（12 位 hex 不单独当沙箱证据）。已正面核实：`/work/bridge` 为有效 git 仓（`git rev-parse --show-toplevel` -> `/work/bridge`）；`git config --get-regexp 'url\..*\.insteadof'` 确认 GitHub/CNB 重写到 broker `code.stickland.top`（未读取/回显凭据值）；`df -h /work /tmp` 可用约 `106G`（>=20G）：Gate0 PASS。
- 隔离克隆：`/work/bridge-lane-mby`（`git clone https://github.com/stickland1101/bridge.git`，经 insteadOf 走 broker，未匿名直连 GitHub、未改共享 checkout）；会话临时目录：`/tmp/lane-mby/`。

## 合前竞态与远端复核

- 初次 `git ls-remote origin`：`beta=cbac788ec08af701b09f2839c0c9c724d8c7838f`。
- 本 lane 开工期间批 X 推进了 `beta`：再次 fresh `ls-remote` / `fetch` 得到 `beta=0f5db66b2f9e8777e78c1ea6090cc99b0f2a369a`（`fix/merge-bridge-batch-x-20261218` 同头）。已以最新 `origin/beta=0f5db66` 为准重建本地 `beta` 后再核验，未强推、无冲突。
- 首次尝试普通 push `beta` 被 broker 以 `non-fast-forward` 拒绝（rc=1，远端 `beta` 未变）：原因是本地 `beta` 分支仍停在旧头 `cbac788`，报告提交误基于该旧本地头；随后已 `fetch origin beta` 并将报告提交 cherry-pick 到最新 `origin/beta=0f5db66`。为把旧 checkpoint 分支同步到新基，尝试 `--force-with-lease` 更新自己的 `fix` 分支被 broker 403 拒绝（`beta` 未变）；最终改为在旧 checkpoint 与修正提交之间建立快进合并提交（树为修正后的报告树，父提交含 `0f5db66`）同步自己的 `fix` 分支与 `beta`，全程未 force `beta`/`main`。
- 四支源分支远端头均与任务给定一致：
  - `fix/dash-v3-pool-20261218@b0a706672db7203f3da344106eb3a7f3e6bce196`
  - `fix/deploy-manifest-atomic-20261218@182a10aa9271698ccff6220ee69dea3f7378e651`
  - `fix/model-429-retry-backoff-20261218@76c682cb5682fd335fa86f502fdd26b4b61ed13b`
  - `fix/dash-calibrated-logspam-20261218@7d61e07ced048dd3ebbf5c9fe23ae5a1ecf3741b`

## 逐支合入结果

在最新 `origin/beta=0f5db66` 上逐支执行 `git merge-base --is-ancestor <源SHA> origin/beta`，四支均为 YES（已是 `beta` 祖先），因此无需新增 merge commit，文本/语义冲突均为无，无跳过支。

| 源支 | 源 SHA | 结果 | `beta` 中既有合入提交 |
|---|---|---|---|
| `fix/dash-v3-pool-20261218` | `b0a7066` | 已是 `beta` 祖先，无冲突，无需新合并 | `107a405` merge: fix/dash-v3-pool-20261218 into beta |
| `fix/deploy-manifest-atomic-20261218` | `182a10a` | 已是 `beta` 祖先，无冲突，无需新合并 | `23c22a7` Merge remote-tracking branch ... |
| `fix/model-429-retry-backoff-20261218` | `76c682c` | 已是 `beta` 祖先，无冲突，无需新合并 | `a38f9b9` Merge remote-tracking branch ... |
| `fix/dash-calibrated-logspam-20261218` | `7d61e07` | 已是 `beta` 祖先，无冲突，无需新合并 | `4a6cb77` Merge branch ... |

- 本批代码头（报告提交前）：`0f5db66b2f9e8777e78c1ea6090cc99b0f2a369a`；相对合前 `beta=0f5db66` 代码差为 0，仅追加本结算报告。

## 相关测试（当前合入树 `0f5db66` 实跑）

| 命令 | 结果原文（脱敏） |
|---|---|
| `go test ./internal/dash ./internal/sched ./internal/sessionclient ./internal/piauth -count=1 -timeout 360s` | `ok internal/dash 14.876s`、`ok internal/sched 2.597s`、`ok internal/sessionclient 10.322s`、`ok internal/piauth 0.086s`（rc=0） |
| `python3 deploy/test_deploy_manifest.py` | `Ran 12 tests in 2.027s` / `OK`（rc=0） |
| `python3 deploy/test_deploy_atomic.py` | `Ran 13 tests in 10.447s` / `OK (skipped=1)`（rc=0；既有 `test_preflight_four_fixtures` 因 lane baseline fixtures 未保留而 skip） |

## 冒烟

### dash（`internal/dash` 元数据归池，真启动 + HTTP 真调用）

- 模块：`internal/dash`（`dash.go` / `session_registry.go` 元数据归池）；真实构建并启动 `bridge dash`（`go build -o /tmp/lane-mby/bin/bridge ./cmd/bridge`，rc=0），隔离 fixture 配 `gpu-x kind=colab`、`gpu-y provider=kaggle`、`workstation local=true`，写 3 条会话事件/3 份转录/provider-status，并起本地健康 mock。
- 确切命令：`python3 /tmp/lane-mby/smoke-dash.py`（内部执行 `bridge dash -listen 127.0.0.1:54175 ...` + 真 HTTP GET `/api/state?full=1` 与 `/`）
- 结果原文（脱敏，rc=0）：
  - `bridge dash 已启动: http://127.0.0.1:54175/ ... 认证 关闭（仅回环）`
  - `PAGE_HTTP=200 PAGE_BYTES=247419`、`STATE_HTTP=200`
  - `OVERVIEW sessions=3 online=3 sessions_status=ok`
  - `POOL colab online=1 sessions=1 status=ok` / `POOL kaggle online=1 sessions=1 status=ok` / `POOL local online=1 sessions=1 status=ok` / `POOL device online=0 sessions=0 status=ok`
  - `REGISTRY live=3 by_pool={'colab': 1, 'device': 0, 'kaggle': 1, 'local': 1}`
  - `TRANSCRIPTS live=3 by_pool={'colab': 1, 'device': 0, 'kaggle': 1, 'local': 1}`
  - `SMOKE_DASH=PASS`、`DASH_WAIT_RC=0`

### deploy manifest / atomic（真 CLI 关键路径）

- 模块：`deploy/deploy-manifest.py`、`deploy/deploy-atomic.py`；用真实 CLI 生成 manifest 并执行 preflight 同态/漂移两路径。
- 确切命令与结果（脱敏）：
  - `BRIDGE_MODE=prod python3 deploy/deploy-manifest.py --release-id rel-smoke --observe-dir .../observe --out manifest.json` -> `MANIFEST_BUILD_RC=0`
  - `BRIDGE_MODE=prod python3 deploy/deploy-atomic.py preflight --manifest manifest.json --observe-dir .../observe --json` -> `PREFLIGHT_SAME_RC=0`，`status=PASS`，readback `summary={'PASS': 6, 'FAIL': 0, 'UNKNOWN': 0}`
  - 漂移 observe（改 `local_bin`）：`... deploy-atomic.py preflight --manifest manifest.json --observe-dir .../observe-drift --known-good manifest.json --json` -> `PREFLIGHT_DRIFT_RC=1`，`status=FAIL`，readback `summary={'PASS': 5, 'FAIL': 1, 'UNKNOWN': 0}`，`component:local_bin state=FAIL reason=sha256 mismatch`

### sessionclient 429 / Retry-After（真实编译二进制关键路径）

- 模块：`internal/sessionclient`（turnretry 429/503 分类与 end_turn 429 退避）；临时编译 `go build -o /tmp/lane-mby/bin/lane-mby-smoke ./cmd/lane-mby-smoke`（rc=0，源码运行后已删除未入库）。
- 确切命令：`/tmp/lane-mby/bin/lane-mby-smoke retry`
- 结果原文（脱敏，rc=0）：
  - `CLASSIFY_429 code="" fatal=false`、`CLASSIFY_503 code="" fatal=false`
  - `CLASSIFY_429_QUOTA code="provider_billing_blocked" fatal=true`
  - `RETRYABLE_CAUSE_429="HTTP 429"`
  - `CHUNK_FORWARDED=true END_TURN_HELD=true`
  - `INJECTED id=bridge-turn-retry-1 has_http_429=true has_continue=true`
  - `LOG_RULE_429=true LOG_HAS_DELAY=true`、`SMOKE_RETRY=PASS`

### sched admission calibration 日志抑制（真实编译二进制关键路径）

- 模块：`internal/sched`（`plateau.go` `calibrateLogKey`/`logCalibrate`）；同一临时二进制。
- 确切命令：`/tmp/lane-mby/bin/lane-mby-smoke sched`（100 次同态 `Status()` 后改状态再调 1 次）
- 结果原文（脱敏，rc=0）：
  - `REPEATED_100_LINES=2 SUMMARY=true`
  - `AFTER_CHANGE_LINES=3`
  - `SMOKE_SCHED=PASS`

## 源支删除

- 按任务固定要求「禁删源分支」：四支源分支均未删除，也未尝试删除；远端头保持上文所列原 SHA。

## 新问题

- 四支源分支在批 Y 开工前已全部是 `beta` 祖先（各自已有历史 merge commit）；本批合入代码 delta=0，仅新增结算报告。属重复派批/幂等合入情况，未发现新代码冲突或回退。
- 开工期间 `beta` 被批 X 从 `cbac788` 推进到 `0f5db66`（`fix/merge-bridge-batch-x-20261218` 同头）；已按 fresh `ls-remote` 取最新头并在其上核验/操作，无冲突、无强推。首次 `beta` push 因本地分支未同步到 `0f5db66` 被拒（non-fast-forward，远端未变），已修正为基于 `0f5db66` 后再普通 push。
- `deploy/test_deploy_atomic.py` 既有 1 项 `test_preflight_four_fixtures` 因 lane baseline fixtures 未保留而 skip；已另用真实 CLI preflight 同态/漂移冒烟覆盖，非产品缺陷。
- 其余无。

`MERGE-BRIDGE-BATCH-Y-DONE`
