# Bridge beta 提升预演报告（BRIDGE-BETA-PROMOTE-REHEARSAL-DONE）

- 任务：`fix/bridge-beta-promote-rehearsal-20261218`
- 分支：`fix/bridge-beta-promote-rehearsal-20261218`（仅本报告支；不推 `main`、不推 `beta`）
- 性质：**纯报告 + 隔离预演/构建/测试/真实启动冒烟证据**；未部署、未重启生产、未改生产配置、未 push `main`/`beta`、未删任何远端分支
- 基线：任务书写 `preflight2@69cdf68`、`beta=5decf0c`（以 `ls-remote` 为准）；本 lane 采样时远端 `beta` 已前进到 `3e8719767f8272d539b041a4833aba5bfd3d2161`，`main=b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0`
- 隔离 clone：`/tmp/bridge-beta-promote-rehearsal-20261218-keeper2333/repo`
- 会话临时目录：`/tmp/bridge-beta-promote-rehearsal-20261218-keeper2333/`
- Marker：`BRIDGE-BETA-PROMOTE-REHEARSAL-DONE`
- 采样时间：`2026-12-18T15:56Z`–`2026-12-18T16:08Z`（UTC）

## 结论（先看）

1. **beta -> main 隔离 merge 预演成功，0 冲突**：`main (b4ce142)` 是 `beta (3e87197)` 的严格祖先；`git merge --no-ff --no-commit origin/beta` 自动合并成功，产物树 `4fb066b6066b4210479adca54da7d025318d7aa8` 与 `origin/beta^{tree}` 完全一致；`merge-tree` 双向 rc=0、冲突文件 `[]`。任务书 pin 的 `5decf0c` 也仍是 beta 祖先且与 main merge-tree rc=0。
2. **构建与关键测试 PASS**：`go build ./...` + `bridge` 静态二进制构建 rc=0；12 个关键 Go 包 `go test -count=1` 全绿（含 `cmd/bridge`、`cmd/acp-remote`、`sched/lanequeue/lanelledger/credbroker/credgate/dash/deploymanifest/relay/archive/server`）；`deploy` Python 5 个脚本 58 tests OK（skipped=1）。
3. **真实启动冒烟已执行，但 `test/regress.sh` 有 2 项断言 FAIL（新问题）**：隔离端口真启动 `relay` + `serve` 及 `bridge exec/shim/sync` 路径，功能探活全部成功，`22 PASS / 2 FAIL`；2 个 FAIL 都是 beta 新增的 `[bridge] DISPATCH-DECISION ...` 诊断行写到 stderr 污染了脚本的精确输出断言（非启动/探活失败）。`bridge dash` 真启动成功：`/healthz` 返回 `{"ok":true}`，`/api/state` HTTP 200（20862 bytes，JSON 合法）。
4. **五件套回滚 manifest 已生成，但生产级 PASS 仍为 UNKNOWN**：回滚基线 manifest `known-good-main-b4ce142`、候选 manifest `rehearsal-beta-3e87197` 已生成并随报告提交；`local_bin`/`acp_remote`/`lease_bin` 使用隔离构建产物版本+sha256，`bridge_image`（无 Docker daemon/未构建控制面镜像）与 `colab_harness`（本执行端无对应产物）为 `UNKNOWN`；`deploy-atomic.py preflight` 如实返回 `status=UNKNOWN` rc=2，**不得按 PASS 放行**。
5. **提升建议**：当前为 **HOLD until follow-up gates**（修复/确认 `regress.sh` 断言问题；补真实 `bridge_image` tag+sha256、`colab_harness` tag+sha256、生产 known-good/rollback point 与配置键 hash；冻结头并复查未漂移后由授权 merge lane 执行）。本 lane 不执行提升、不 push `main`/`beta`。

---

## Gate0 与只读/隔离边界

- `hostname = 44dbc3604083`（12 位 hex 本身不单独作为沙箱证明；非控制面 `hcss-ecs-47d5`）。
- 正面核对：
  - `/work` 存在，`/work/bridge` 是有效 git 仓库（`git rev-parse --show-toplevel` -> `/work/bridge`）。
  - 磁盘：`df -h /work /tmp` 可用约 `104G`（≥20G）。
  - `git config` 存在 GitHub/CNB -> broker rewrite（`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadOf` 指向 `https://github.com/`、`git@github.com:`；另有 CNB rewrite）。
  - `credential.helper = !cred-git-helper`；环境存在 `BRIDGE_CRED_ID/TOKEN/URL/LEASE` 等变量名（仅记录变量名，未回显/记录任何值）。
  - 通过 broker URL 成功 clone/fetch（`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`），未匿名直连 github。共享 `/work/bridge` 未修改（仅原有未跟踪 `.pi/mcp.json`）。
- 隔离目录带唯一后缀：`/tmp/bridge-beta-promote-rehearsal-20261218-keeper2333/repo`；会话 `TMPDIR` 指向该会话目录。
- 本分支仅新增报告与 manifest JSON；未写生产、未 push `main`/`beta`、未强推、未删远端分支。

## Fresh 远端基线（ls-remote 原文）

```text
$ date -u +%FT%TZ
2026-12-18T15:57:08Z

$ git ls-remote origin refs/heads/main refs/heads/beta refs/heads/fix/bridge-beta-promote-preflight2-20261218
3e8719767f8272d539b041a4833aba5bfd3d2161	refs/heads/beta
69cdf68d6c51749590a184cac20e72e5d2e59a2b	refs/heads/fix/bridge-beta-promote-preflight2-20261218
b4ce14235c4ccf5d55d7bc975c3ad3aa5505afb0	refs/heads/main
```

- **头漂移（新问题）**：任务书写 `beta=5decf0c`，但 lane 首次采样时 `beta=5decf0c`，随后远端推进到 `3e87197`；`5decf0c..3e87197` 含 4 个提交（`00fdc40`、`b3415ea`、`4da99a2` merge、`3e87197`），`5decf0c` 仍在当前 beta 历史内。本预演基于实际 fresh head `3e87197`；若提升前 beta/main 再前进必须重跑。
- 祖先/计数（full clone，非 shallow）：

```text
$ git merge-base --is-ancestor origin/main origin/beta; echo main_in_beta=$?
main_in_beta=0
$ git merge-base --is-ancestor 5decf0c origin/beta; echo 5decf0c_in_beta=$?
5decf0c_in_beta=0
$ git rev-list --count origin/main..origin/beta
253
$ git rev-list --count --no-merges origin/main..origin/beta
159
$ git rev-list --count --merges origin/main..origin/beta
94
$ git rev-list --count origin/beta..origin/main
0
```

注：preflight2 报告 `69cdf68` 记录 `beta=78d64cf`、248/155；随后 beta 已推进到 `5decf0c` 再到 `3e87197`，该报告为历史快照（且其报告文件未在当前 beta 树内）。

## beta -> main merge 预演（隔离 clone，不 push）

```text
$ git merge-tree --write-tree origin/main origin/beta
4fb066b6066b4210479adca54da7d025318d7aa8
rc=0

$ git merge-tree --write-tree origin/main 5decf0c
65770c8a91d9d1e4a8e046ba697a7adc96f244c2
rc=0

$ git rev-parse origin/beta^{tree} 5decf0c^{tree}
4fb066b6066b4210479adca54da7d025318d7aa8
65770c8a91d9d1e4a8e046ba697a7adc96f244c2
```

隔离分支真实合并预演：

```text
$ git branch -f rehearsal/beta-to-main-20261218 origin/main
$ git checkout rehearsal/beta-to-main-20261218
$ git merge --no-ff --no-commit origin/beta
Automatic merge went well; stopped before committing as requested
$ git write-tree
4fb066b6066b4210479adca54da7d025318d7aa8
$ git rev-parse origin/beta^{tree}
4fb066b6066b4210479adca54da7d025318d7aa8
$ git commit -m "rehearsal: merge beta (3e87197) into main (b4ce142)"
# local only merge commit = 96d4630c8dfb20f6d62ed74b9eebce9719923e9b
$ git diff --stat origin/beta HEAD
# 空输出（合并树与 beta 树逐字节一致）
```

- 冲突文件：`[]`（0）。`main-only` 提交：0。
- 合并拓扑仍支持 fast-forward 语义（main 是 beta 祖先）；本预演使用 `--no-ff` 验证合并结果树，不写 `main`。

## 构建与关键包测试（真实执行）

```text
$ go build ./...
BUILD_OK

$ CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.Version=rehearsal-3e87197" -o .../bin/bridge ./cmd/bridge
$ .../bin/bridge --version
bridge rehearsal-3e87197
BUILD_OK
```

```text
$ go test -count=1 -timeout=300s ./cmd/bridge ./cmd/acp-remote ./internal/sched ./internal/lanequeue ./internal/lanelledger ./internal/credbroker ./internal/credgate ./internal/dash ./internal/deploymanifest ./internal/relay ./internal/archive ./internal/server
ok  	github.com/stickland1101/bridge/cmd/bridge	38.361s
ok  	github.com/stickland1101/bridge/cmd/acp-remote	85.566s
ok  	github.com/stickland1101/bridge/internal/sched	2.994s
ok  	github.com/stickland1101/bridge/internal/lanequeue	10.127s
ok  	github.com/stickland1101/bridge/internal/lanelledger	0.560s
ok  	github.com/stickland1101/bridge/internal/credbroker	64.607s
ok  	github.com/stickland1101/bridge/internal/credgate	0.254s
ok  	github.com/stickland1101/bridge/internal/dash	16.809s
ok  	github.com/stickland1101/bridge/internal/deploymanifest	0.127s
ok  	github.com/stickland1101/bridge/internal/relay	3.100s
ok  	github.com/stickland1101/bridge/internal/archive	0.055s
ok  	github.com/stickland1101/bridge/internal/server	29.006s
PIPE_RC=0
```

```text
$ python3 -m unittest deploy/test_deploy_manifest.py deploy/test_manifest_compare.py deploy/test_deploy_atomic.py deploy/test_deploy_canary_gate.py deploy/test_canary_gate_rollback_dryrun.py
Ran 58 tests in 28.772s
OK (skipped=1)
```

## 冒烟节（模块 + 确切命令 + 结果原文脱敏）

### 1) bridge/relay/serve 真实启动与关键路径（隔离端口 18991/19013）

命令：

```text
$ RELAY_PORT=18991 BACKEND_PORT=19013 TMPDIR=/tmp/bridge-beta-promote-rehearsal-20261218-keeper2333/tmp bash test/regress.sh /tmp/bridge-beta-promote-rehearsal-20261218-keeper2333/bin/bridge
```

结果原文（脱敏；完整摘要）：

```text
[0] 反向挂载注册
  ok   执行端已挂载
[1] 健康检查
  ok   health ok
[2] exec 基础 / 流分离 / 退出码
  FAIL echo  期望[hello] 实际[[bridge] DISPATCH-DECISION trace=87b73267 decision=selected backend=agent tier=resident reason="resident ready: relay 健康探活通过，slots 0/4 jobs，load1 1.55，mem_avail 11164MB" rejected="" overflow_state=none overflow_failures=0/2 overflow_evidence=-
hello]
  ok   stdout
  FAIL stderr  期望[E] 实际[[bridge] DISPATCH-DECISION trace=9efc4f92 decision=selected backend=agent tier=resident reason="resident ready: relay 健康探活通过，slots 0/4 jobs，load1 1.55，mem_avail 11164MB" rejected="" overflow_state=none overflow_failures=0/2 overflow_evidence=-
E]
  ok   exit=42
  ok   任务历史 start
  ok   任务历史 end
[3] 超时与输出上限
  ok   timeout=124
  ok   截断 1048576
[4] 安全边界
  ok   越权 cwd
  ok   未签名 401
  ok   错误签名 401
[5] 会话双工与路径映射
  ok   回显
  ok   自动推送
  ok   会话退出码
[6] 文件同步
  ok   pull 内容
  ok   pull 子目录
  ok   跳过 node_modules
[7] tar 穿越防护
  ok   穿越包被拒 (400)
  ok   未逃逸
[8] 断联空载即不生效，回落本地
  ok   断联后后端 503
  ok   空载时本地兜底
[9] 长静默会话保活（WS ping）
  ok   静默 4s 后仍可用

===== 通过 22 / 失败 2 =====
```

判定：`relay` 真启动、`serve` 反向注册、`/v1/agents`、`/v1/health`、exec/超时/鉴权/路径/同步/tar 安全/断联 503/本地兜底/WS 保活均真实调用成功；2 FAIL 为 `test/regress.sh` 用 `2>&1` 精确比对输出，而 beta 在 stderr 打印 `DISPATCH-DECISION`（新问题，见下）。

### 2) dash 真启动 + HTTP 探活（隔离端口 18765）

命令（隔离 HOME/TMPDIR 与空 backends 配置，关闭落盘采集）：

```text
$ HOME=$S/home TMPDIR=$S/tmp $S/bin/bridge dash -listen 127.0.0.1:18765 \
  -config $S/home/backends.json -interval 2 -state "" -queue-state "" -events-file "" \
  -placement "" -sched "" -leases "" -colab-lease "" -kaggle-lease "" -modelscope-lease "" \
  -colab-control "" -colab-health "" -relay-control "" -relay-status "" -executors "" \
  -executor-dead "" -proxy-status "" -tasks "" -exec-queue "" -lane-queue "" -bridge-db "" \
  -executor-telemetry-db "" -lane-ledger-db "" -bridge-db-socket "" -admin-file "" \
  -audit-file $S/home/audit.jsonl -logs-file $S/home/logs.json -agents=false \
  -enroll-store "" -creds-db "" -device-state $S/home/devices.json -snapshot-state-dir $S/home/snap
```

结果原文：

```text
health_rc=0
{"ok":true}

state_http=200 bytes=20862
json_keys= ['backends', 'codeg_connections', 'data_sources', 'events_err', 'failures', 'history_err', 'me', 'overview', 'queue', 'rev', 'session_reconcile', 'session_transcripts', 'sessions', 'three_pool', 'ts', 'version']
backends_len= 0
generated_at_present= True

dash_log:
bridge dash 已启动: http://127.0.0.1:18765/  采集 2s · 历史 90 点 · 认证 关闭（仅回环）
  日志源: 8 配置 · 0 自动发现
```

判定：dash 模块真实启动、`/healthz` 与 `/api/state` 真调用均成功（`/api/state` 合法 JSON，空后端返回 0 条，不缺字段）。

## 提升清单（本报告不执行提升）

| 步骤 | 内容 | 当前状态 / 证据 |
|---|---|---|
| 0 | 冻结并核对远端头：`beta=3e87197`、`main=b4ce142`（main 为 beta 祖先）；若仍要求 `5decf0c` 需先说明头漂移并重新冻结 | **需复核**：采样后若再前进必须重跑 merge-tree/count |
| 1 | 隔离 beta->main merge 预演 | **PASS**：0 冲突，merge 树 = beta 树 `4fb066b...` |
| 2 | go build + 关键包测试 | **PASS**：`go build ./...` rc0；12 关键包测试全绿；deploy Python 58 tests OK |
| 3 | 真实启动/接口冒烟（bridge/relay/dash） | bridge+relay 功能路径 22 PASS；dash 真启动/探活 PASS；`regress.sh` 2 断言因 stderr 日志 FAIL（见新问题） |
| 4 | 部署 manifest 五件套采集 + known-good/rollback | **UNKNOWN**：3/5 件有隔离构建版本+sha，`bridge_image`/`colab_harness` UNKNOWN；preflight rc=2 `UNKNOWN`（禁止按 PASS 放行） |
| 5 | 真实部署 canary / rollback / DB 兼容 | **UNKNOWN / 未执行**（纯报告不写生产；仅测试与隔离预演） |
| 6 | 最终提升执行（另行走授权 merge lane） | **未执行**：本 lane 不 push `main`/`beta`；需补齐 UNKNOWN 并复核头未漂移后执行；禁 force push |

## 回滚 Manifest（五件套版本 + known-good）

生成命令（隔离构建产物 + `deploy/deploy-manifest.py`；不写入任何凭据值）：

```text
$ python3 deploy/deploy-manifest.py --release-id known-good-main-b4ce142 --created-at 2026-12-18T16:08:19Z --observe-dir $S/obs-main --out $S/manifest-baseline.json
$ cp $S/manifest-baseline.json reports/bridge-beta-promote-rehearsal-20261218-known-good.json
$ python3 deploy/deploy-manifest.py --release-id rehearsal-beta-3e87197 --created-at 2026-12-18T16:08:19Z --known-good known-good-main-b4ce142 --previous-manifest $S/manifest-baseline.json --observe-dir $S/obs-beta --config-env-file /dev/null --out $S/manifest-candidate.json
$ cp $S/manifest-candidate.json reports/bridge-beta-promote-rehearsal-20261218-manifest.json
```

| 组件 | known-good（main b4ce142 隔离构建）版本 / sha256 | 候选（beta 3e87197 隔离构建）版本 / sha256 | 状态 |
|---|---|---|---|
| `bridge_image` | `UNKNOWN` / `UNKNOWN` | `UNKNOWN` / `UNKNOWN` | **UNKNOWN**（未构建/无 Docker daemon） |
| `acp_remote` | `b4ce142` / `66c785634aee3ceeb4cce1c47c30d624f223d43e42c1ef61c17aa9b29a552ccd` | `3e87197` / `9d714ee71c3a1c5b930f56a99a377967103e37e50d8050c8d8a9722a4ec002ca` | 实产物（隔离构建） |
| `lease_bin` | `b4ce142` / `e0840f1a0e94edc37129f0c77e4e50acc7e0f618e1c8e6ac95aa4fbb768edb50` | `3e87197` / `9be3c97c3d14df21df9977adbfc90382a80f0bf94b198ddecf10dd33d3020f63` | 实产物（隔离构建 `cmd/cred-lease`） |
| `local_bin` | `rehearsal-main-b4ce142` / `b7668ec3cf83cb9c52dde3ba9a45c0fbc0536b277de6af1e4ace102cc6c3fe8e` | `rehearsal-3e87197` / `03932b0a348539a4b4fd9cb9a114606dcaf0c25589b9bdf38fd624c2091b0126` | 实产物（隔离构建 `cmd/bridge`） |
| `colab_harness` | `UNKNOWN` / `UNKNOWN` | `UNKNOWN` / `UNKNOWN` | **UNKNOWN**（本执行端无对应产物/版本） |

- 候选 manifest `known_good = known-good-main-b4ce142`；内置 `rollback.point.status = UNKNOWN`（因两件缺失）。
- `deploy-atomic.py preflight` 实跑原文（脱敏摘要）：

```text
$ python3 deploy/deploy-atomic.py preflight --manifest .../manifest-candidate.json --observe-dir $S/obs-beta --json
status=UNKNOWN rc=2
manifest_sha256=88b7cc3e3715551d91817ec596b5038b91b68e64a92cb58b548ef0db502d2a57
reason=component bridge_image: tag missing or UNKNOWN; component bridge_image: sha256 missing or UNKNOWN; component colab_harness: tag missing or UNKNOWN; component colab_harness: sha256 missing or UNKNOWN
readback.summary: PASS=3 FAIL=0 UNKNOWN=2
```

- `manifest_compare.py candidate baseline`：`status=FAIL` rc=1，summary `PASS=0 FAIL=3 UNKNOWN=2`（3 件 beta 构建与 main 基线不同属预期 drift；2 件 UNKNOWN；无 PASS 误判）。

## UNKNOWN 清单

1. **`bridge_image` 真实 tag + 64hex sha256**：本执行端无 Docker daemon / 未构建控制面镜像，manifest 标 `UNKNOWN`；提升前必须补真实镜像 `tag`+`sha256`。
2. **`colab_harness` 真实 tag + 64hex sha256**：路径/产物在本执行端不可用，manifest 标 `UNKNOWN`；提升前必须补真实版本与 sha。
3. **生产 known-good / rollback point**：当前 baseline manifest 为 `main b4ce142` 的隔离构建产物，不是生产已部署 known-good；`rollback.point.status=UNKNOWN`，真实回滚需生产 pre-deploy manifest/上一版 manifest 补齐。
4. **生产配置键集合与 hash**：manifest `config.keys` 未采集生产配置键（避免读/回显凭据值）；需在控制面按 `--config-env-file`/`--config-key` 采集键名+来源+hash 后才能作为发布前基线。
5. **真实部署 canary / rollback / DB/broker schema 回滚兼容性**：未对生产执行、未真跑 canary gate/rollback（仅脚本测试与隔离 manifest/preflight）；DB schema 回滚仍为 UNKNOWN。
6. **`regress.sh` 2 项断言**：见新问题 2；需决定修测试脚本还是抑制/调整诊断行，否则该回归门禁会 FAIL。
7. **头漂移**：任务 pin `beta=5decf0c` 已变为 `3e87197`；若要求固定 `5decf0c` 或提升前再前进，需重新审计。

## 新问题

1. **beta 远端头在 lane 期间漂移（5decf0c -> 3e87197）**
   - 现象：任务书写 `beta=5decf0c 以 ls-remote 为准`；首次 `ls-remote` 返回 `5decf0c`，随后同一 origin fresh `ls-remote` 返回 `3e87197`，`5decf0c..3e87197` 新增 4 提交（`00fdc40`、`b3415ea`、`4da99a2` merge、`3e87197`）。
   - 证据：`git ls-remote origin refs/heads/beta` -> `3e8719767f8272d539b041a4833aba5bfd3d2161`；`git rev-list 5decf0c..origin/beta` 4 条；`merge-base --is-ancestor 5decf0c origin/beta` rc=0。
   - 影响：任何按固定 commit 的预演/提升清单可能立即过时；`reports/bridge-beta-promote-preflight2-20261218.md@69cdf68` 的 `beta=78d64cf` 及任务 pin 的 `5decf0c` 均非当前 tip。
   - 建议：提升执行前由授权 lane 重新 `ls-remote` 并冻结实际 tip；若漂移则重跑 merge-tree、构建、manifest 采集；不要基于旧 pin 直接提升。
2. **`test/regress.sh` 与 beta 的 stderr `DISPATCH-DECISION` 日志不兼容（2 项 FAIL）**
   - 现象：在隔离端口运行 `test/regress.sh` 得 `通过 22 / 失败 2`；`FAIL echo` 与 `FAIL stderr` 的“实际”值前均多了 `[bridge] DISPATCH-DECISION trace=... decision=selected backend=agent ...` 行。
   - 证据：`cmd/bridge/exec.go:248/331` 将 `plan.DecisionLine` 写到 stderr；`test/regress.sh` 第 2 节用 `2>&1` 精确比较 `"hello"`/`"E"`。原文见冒烟节。
   - 影响：beta 的 exec 语义功能正常，但既有回归脚本/可能类似精确 stderr 断言的发布门禁会失败，造成提升 gate 误判或阻断；若自动化仅看 rc 会判 FAIL。
   - 建议：在提升前统一约定（bugfix lane 调整 `test/regress.sh` 过滤/单独断言 stderr，或将决策日志改为可选/落盘由开关控制）；并检查其他脚本是否也有相同精确输出断言。

## 推送与边界声明

- 本分支仅新增本报告与两份 manifest JSON：`reports/bridge-beta-promote-rehearsal-20261218.md`、`reports/bridge-beta-promote-rehearsal-20261218-manifest.json`、`reports/bridge-beta-promote-rehearsal-20261218-known-good.json`。
- 仅 push `fix/bridge-beta-promote-rehearsal-20261218`；**不 push `main`、不 push `beta`、不强推、不删远端分支**。
- 未部署、未重启生产、未改控制面/状态；未记录或复述任何凭据/密钥值（仅出现环境变量名与脱敏后的运行输出）。
