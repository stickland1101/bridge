# Bridge beta 刷新核对与整提定版报告（BRIDGE-BETA-PROMOTE-REFRESH-DONE）

- 任务分支：`fix/bridge-beta-promote-refresh-20261219`
- Marker：`BRIDGE-BETA-PROMOTE-REFRESH-DONE`
- 隔离目录：`/work/bridge-promote-refresh-0548`；会话临时目录：`/tmp/promote-refresh-0548`
- 性质：**纯报告 + 集成支**；本 lane 未推 `main`/`beta`、未部署、未删任何分支、未改共享 `/work/bridge`。
- 核对/验证时点：`2026-12-18T22:39Z–22:50Z`（UTC）。pin 快照：`main=7d80b3e`、`beta=7f1bd8d`。
- 候选集成头：`645d5ebec9a4c43b1880b964f13232e0a39e7767`；其树与 `origin/beta` 完全一致（`git diff --quiet HEAD origin/beta` rc=0）。
- 分支最终头：在集成头之后仅追加本报告与 manifest 的结算提交（详见 §7 `ls-remote` 自核）。

## 0. Gate0 与隔离环境

- `hostname` = `2c7c6f9ef08a`（12-hex；不是 `hcss-ecs-47d5`）。
- 正面核对：
  - `/work/bridge` 存在且为 git checkout；
  - `origin=https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；
  - `git config --get-regexp` 已确认 `https://github.com/`、`git@github.com:` → `https://code.stickland.top/v1/cred/v1/git/git/github/` 的 `insteadOf` 重写，及 `credential.helper=!cred-git-helper`；
  - `df -h /work`：overlay 108G，可用 107G（≥20G）。
- 隔离 clone（经 broker，未匿名直连 github.com，凭据值不入日志）：
  ```bash
  git clone --filter=blob:none --no-checkout --single-branch --branch main \
    https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git \
    /work/bridge-promote-refresh-0548
  ```
  之后仅 fetch 所需 refs：`origin/beta`、`origin/main`、本 fix 分支、`refs/pull/39/head`；未用 `--no-filter`、未 `--unshallow`、未做全量历史取回。
- **会话迁移记录（新问题）**：约 `22:36Z` 网关报旧租约传输中断，旧沙箱的隔离目录和 `/tmp` 临时产物丢失。因 checkpoint `a148580` 已推远端，在新沙箱按上述配方重建隔离 clone、从远端取回本 fix 支并继续；随后 `--no-ff` 合并当前 `origin/beta` 得到集成头 `645d5eb`（树==beta）；其后仅追加报告/manifest 结算提交。本报告中全部 build/测试/冒烟均在新沙箱集成树上重新实跑。

## 1. beta 相对 main 超前/落后（ls-remote + 本地对象）

核对时 `git ls-remote origin refs/heads/main refs/heads/beta refs/heads/fix/bridge-beta-promote-refresh-20261219 refs/pull/39/head`：

| ref | SHA |
|---|---|
| `origin/main` | `7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a` |
| `origin/beta` | `7f1bd8d356e460a27a88fdadb249d38bb4316fef` |
| 本 fix 支（核对时；报告结算提交前） | `645d5ebec9a4c43b1880b964f13232e0a39e7767` |
| `refs/pull/39/head`（旧 PR39） | `4316cc91fc0ae08cc8e41a8b2ab5ba5fd9ee32cf` |

- `git merge-base --all origin/main origin/beta` → **仅单一基** `7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a`（旧 `e9097ed` 时点的 criss-cross 双基已被 beta 合并 main 的历史消除）。
- `git merge-base --is-ancestor origin/main origin/beta` → rc=0：**main 是 beta 的祖先**。
- `git rev-list --left-right --count origin/main...origin/beta` → **`0	74`**：即 **beta 落后 main 0 个提交、超前 main 74 个提交**（main 全部包含于 beta）。
- 这 74 个 beta 超前提交 = **52 个非合并提交 + 22 个合并提交**。
- `git diff --stat origin/main..origin/beta`：`156 files changed, 24299 insertions(+), 446 deletions(-)`（集中在 cmd/acp-remote、cmd/bridge、cmd/cred-broker、deploy、dash/laneq/cred/relay 与 reports/scripts）。
- 旧 PR39 头 `4316cc9`：`merge-base --is-ancestor 4316cc9 origin/main` rc=0 且对 `origin/beta` rc=0；旧 `9db4f7a` 同样双含。即旧 `integrate-beta-9db4f7a` 快照已在 main+beta 中，PR39 内容过期。
- 旧 checkpoint 用的 beta 快照 `368f025` 至当前 `7f1bd8d` 又前进 15 个提交（含 pi-acp dist publish 验证、dash envelope、branch cleanup 验证、relay stream-drop 调查、beta/main reconcile 报告等）。
- beta 为活动分支；本报告 pin 为 `7f1bd8d`。若合并前 beta 再前进，需重新 merge refresh 并重跑门禁。

## 2. 三选一判定：整提（whole-branch merge）GO；不做 cherry-pick；不作废

**代码集成结论：整提 GO（可干净集成，已推集成头供 PR）。**

- 理由：`main` 是 `beta` 严格祖先，当前 74 个 beta 提交可由一次整提全部纳入，零冲突、无回退。
- 实跑集成：
  ```bash
  git checkout -B fix/bridge-beta-promote-refresh-20261219 origin/fix/bridge-beta-promote-refresh-20261219
  git merge --no-ff origin/beta -m 'merge(beta): refresh integrate beta 7f1bd8d into main 7d80b3e'
  ```
  merge rc=0，自动合并无冲突文件；`git diff --quiet HEAD origin/beta` rc=0（结果树与 beta 完全一致）。
- 最终集成提交：`645d5ebec9a4c43b1880b964f13232e0a39e7767`，父提交 `a148580`（前次 checkpoint，合并 `368f025`）与 `7f1bd8d`（beta）。保留单支 checkpoint 历史，未 force push；之后仅追加报告/manifest 结算提交。
- **排除 cherry-pick**：52 个非合并提交（且伴随 22 个合并提交）逐个 pick 冗余、易丢顺序/重复历史；整提零冲突时无必要。
- **排除作废**：旧 PR39 只是旧 sha/旧报告过期，不等于 beta 增量作废；beta 74 提交仍需进 main。
- PR 建议：将 PR#39 头更新为本 fix 支（集成提交 `645d5eb` + 报告结算提交；或由 merge lane 将该支纳入 main）；旧 `4316cc9` 不应继续作为 PR 头。本 lane **只推本 fix 分支**，未推 main/beta。
- **部署结论：NO-GO / HOLD**：manifest 五件套缺件、preflight `UNKNOWN rc=2`、pi-acp online bundle 仍 stale（详见 §3），不得把代码整提 GO 等同于可部署。

## 3. Manifest 五件套缺口清单

本 lane 在最终头重建的候选 manifest：`reports/bridge-beta-promote-refresh-20261219-manifest.json`（`release_id=refresh-beta-7f1bd8d`，`created_at=2026-12-18T22:42:20Z`）。

| 五件套字段 | 当前值 | 缺口/判定 |
|---|---|---|
| `components.bridge_image` | `tag=UNKNOWN`, `sha256=UNKNOWN` | **UNKNOWN 缺口**：缺真实控制面/执行端镜像 tag 与 digest，部署 lane 需给 `--image-ref` 等真实产物 |
| `components.acp_remote` | `version=refresh-7f1bd8d`, `sha256=ba8f6a35180d05024548b0a23b7b2131b39babe4c4c9b52f0949501255ccfbaa` | 已填本 lane 最终树构建的本地产物哈希；发布前仍需用实际发布制品重建 |
| `components.lease_bin` | `version=refresh-7f1bd8d`, `sha256=f9bc6a2bae330e85f09f42e2af6e87ada5e3e4bda0ff8e2abbb6e23f1ed1b456` | 已填本地产物哈希；同上 |
| `components.local_bin` | `version=refresh-7f1bd8d`, `sha256=f9bc6a2bae330e85f09f42e2af6e87ada5e3e4bda0ff8e2abbb6e23f1ed1b456` | 已填本地产物哈希；同上 |
| `components.colab_harness` | `tag=UNKNOWN`, `sha256=UNKNOWN` | **UNKNOWN 缺口**：缺真实 colab harness 制品 tag/目录摘要 |
| `config.keys` | `[]` | **缺口**：未采集生产 config env/逐键哈希（只应记 hash，不记凭据值） |
| `known_good` | `null` | **缺口**：未采集生产 known-good 指针 |
| `rollback` | `{}` | **缺口**：缺 previous manifest / rollback point 与 `previous_manifest_sha256` |

Preflight 实跑原文（`python3 deploy/deploy-atomic.py preflight --manifest "$S/manifest-refresh.json" --json`）：

```text
PREFLIGHT_RC=2
{
  "status": "UNKNOWN",
  "release_id": "refresh-beta-7f1bd8d",
  "reason": "component bridge_image: tag missing or UNKNOWN; component bridge_image: sha256 missing or UNKNOWN; component colab_harness: tag missing or UNKNOWN; component colab_harness: sha256 missing or UNKNOWN",
  "readback": null,
  "drift": null
}
```

**部署链同步缺口（非五件套本身，但阻塞上线）**：

- `python3 scripts/sync_pi_acp_dist.py check-published` rc=1，实测：
  ```text
  FAIL published bundle stale: expected=58ab67b0812c0a5e4e168844d7dfb0316ece837ec7a36bf33e4edc06b6068153 actual=1477fc8511ebbb9c8f2277b2ba2d49f8b7b0d370392edf99383676e5e4c3f549 source=https://raw.githubusercontent.com/stickland1101/bridge-artifacts/main/pi-acp-pkg.cjs
  FAIL published sidecar stale: ... actual=1477fc85...
  FAIL published bundle missing markers ['turnLength'] ...
  ```
- beta 新代码已给 `sync_pi_acp_dist.py` 加 `check-published`/`sync --require-published` fail-closed 守卫（10 场景测试已过），但实际 `bridge-artifacts` 发布仍被 403 阻塞（见 `reports/pi-acp-dist-publish-sync-20261219.md`）；线上 bundle 仍是旧 `1477fc...`，五消费端 pin 同步须等真实 publish 后执行。

补齐顺序（部署 lane）：① 真实 `bridge_image`/`colab_harness` 制品 → ② 采集 config keys 逐键 hash → ③ previous manifest/known-good/rollback point → ④ 发布 pi-acp bundle 并 `check-published` PASS 后再 `sync` 五 pin → ⑤ 重生成 manifest 并复检 preflight 到 `status=PASS, rc=0, UNKNOWN=0`。

## 4. Canary 清单（交部署/merge-after lane；本次未执行）

> 本环境无 Docker daemon、无生产 codeg/真实 `~/.codeg` 状态、无发布凭据，本 lane 未执行生产 canary，以下为必须检查项。

- [ ] 目标宿主 Gate0 正面核对：`/work/bridge`、broker `insteadOf`、credential helper、磁盘余量 ≥20G。
- [ ] Manifest 预检：`deploy/deploy-atomic.py preflight --manifest <manifest> --json` 返回 `status=PASS` rc=0；`bridge_image`/`colab_harness`/config keys/known_good/rollback 全有真实值，无 `UNKNOWN`。
- [ ] 发布同步：pi-acp bundle publish 成功且 `check-published` rc=0；五消费端 pins 与线上 bundle 一致；运行时 `/work/pi-acp-pkg.cjs` 哈希核对。
- [ ] 回滚准备：保存 previous manifest（含 old/new 镜像与 acp-remote 二进制 sha256/备份），rollback point dry-run 通过，确认 alarm 通道。
- [ ] `deploy_canary_gate.py` 真跑：传入真实 `--tag`、`--sha256`、`--image-before/--image-after`、`--rollback-manifest`、`--rollback-dry-run`、真实 gitconfig/broker、四仓 read `--repo-cmd`、capability exact/deny（含 delete/merge 越权拒绝）、spawn/transcript grow、DB record、alarm。
- [ ] 三态处理：`UNKNOWN` 必须 stop/no-advance/no-rollback（exit 3）且不当作通过；`FAIL` 仅触发一次整集回滚并验证 rollback 结果/告警；只有 `pass` 可推进且 DB 记录 `pass`。
- [ ] `dash`：部署前后 `/healthz`、`/api/state` 对比 `sessions`/`queue`/`session_reconcile`/`failures`/`events_err` 与 `generated_at/ts` 刷新，确认无掉会话/积压。
- [ ] `laneq` shadow：使用 0600/0400 私有 `laneq.env`，保持 `shadow`（不设 `real`/`CODEG_TOKEN`）；`/healthz` 200、`loop_started=true`、`consecutive_errors=0`；sink-ledger 有 `mode=shadow/outcome=shadow/http_status=200/lock_result=acquired`；验证 `pause`/`resume` 生效且无 codeg 副作用。
- [ ] retention/owner：`session-archive`/`session-backups`/`image-retention`/`disk-watermark` 先 dry-run，验证 settled 门控与 cap，再按授权 apply；确认单一 owner（compose 或 systemd 不并存）。
- [ ] `relay`：部署前后各 4h 对比 `STREAM-DROP`/`class=tunnel-closed` 等分类计数与恢复率，结合既有 kernel_dead 调查观察无异常增长。
- [ ] 收尾：保留日志/DB/回滚证据；若发现问题按回滚命令执行并如实记录 rc/文本（不重试越权/不删非授权分支）。

## 5. 构建、测试与冒烟（最终集成树 `645d5eb`，EXACT 命令/结果/rc）

环境：Go `go1.27.5 linux/amd64`；所有 Go 命令均使用会话缓存 `GOPATH=/tmp/promote-refresh-0548/go GOMODCACHE=.../gomodcache GOCACHE=.../gocache TMPDIR=.../tmp`。未使用 `--no-filter`/`--unshallow`。

| 模块 | 确切命令 | 结果原文（脱敏，截断） | rc |
|---|---|---|---:|
| `cmd/bridge` 构建 | `go build -o $S/bin/bridge ./cmd/bridge` | `BUILD_BRIDGE_RC=0`；`"$S/bin/bridge" version` → `bridge dev` | 0 |
| `cmd/acp-remote` 构建 | `go build -o $S/bin/acp-remote ./cmd/acp-remote` | `ACP_BUILD_RC=0`；sha256=`ba8f6a35...5ccfbaa` | 0 |
| `cmd/cred-broker` 构建 | `go build -o $S/bin/cred-broker ./cmd/cred-broker` | `CRED_BUILD_RC=0`；sha256=`094d6cdd...59d8e7` | 0 |
| Go 相关包测试 | `go test -p 1 -count=1 -timeout=450s ./cmd/bridge ./cmd/acp-remote ./internal/artifact ./internal/agents ./internal/archive ./internal/server ./internal/deploymanifest ./internal/channelhealth ./internal/lanequeue ./internal/laneqsink ./internal/dashcollect ./internal/credevents ./internal/stateowner ./internal/credbroker ./internal/dash ./internal/sched ./internal/lanelledger ./internal/credgate ./internal/relay ./internal/branchcleanup` | 20 个包全部 `ok`：`cmd/bridge 40.914s`、`cmd/acp-remote 86.382s`、`internal/artifact 0.153s`、`internal/agents 0.045s`、`internal/archive 0.029s`、`internal/server 28.349s`、`internal/deploymanifest 0.100s`、`internal/channelhealth 1.002s`、`internal/lanequeue 12.318s`、`internal/laneqsink 0.713s`、`internal/dashcollect 0.407s`、`internal/credevents 0.609s`、`internal/stateowner 0.277s`、`internal/credbroker 34.317s`、`internal/dash 12.230s`、`internal/sched 2.613s`、`internal/lanelledger 0.444s`、`internal/credgate 0.137s`、`internal/relay 2.813s`、`internal/branchcleanup 0.439s` | 0 |
| deploy Python 测试 | `python3 -m unittest deploy/test_deploy_manifest.py deploy/test_manifest_compare.py deploy/test_deploy_atomic.py deploy/test_session_archive_retention.py deploy/test_disk_watermark_governor.py deploy/test_image_retention.py deploy/test_laneq_deploy_owner.py` | `Ran 59 tests in 8.704s` / `OK (skipped=1)`；含 `error: --apply is refused with --inventory; inventory mode is audit-only` 预期守卫输出 | 0 |
| pi-acp 同步脚本测试 | `python3 scripts/test_pi_acp_dist_sync.py` | `PASS test_pi_acp_dist_sync (10 scenarios)` | 0 |
| `test/regress.sh` 真启动回归 | `bash test/regress.sh "$S/bin/bridge"` | 9 组全 ok，尾部 `===== 通过 25 / 失败 0 =====` | 0 |
| `dash` 真启动冒烟（隔离 127.0.0.1:19675） | `HOME=$S/dash-smoke/home ... "$S/bin/bridge" dash -listen 127.0.0.1:19675 -auth-file $S/dash-smoke/auth` + `curl /healthz /api/state` | `noauth_http=401`；`auth_health={"ok":true} [200]`；`state_http=200 bytes=24635`；keys 含 `backends, data_sources, generated_at/ts, lane_queue, relay, sched, ...`；startup log `bridge dash 已启动: http://127.0.0.1:19675/`；`dash_rc=0` | 0 |
| channel-health 冒烟 | `bash test/channel_health_smoke.sh "$S/bin/bridge"` | `=== 10. no secret/raw response body in outputs, state, events, or configs ===` / `SMOKE ASSERT OK: no secret or raw body leaked; all v2 smoke checks passed` | 0 |
| laneq deploy owner 冒烟 | `bash scripts/laneq-deploy-owner-smoke.sh` | sink-ledger 两笔 `mode=shadow/outcome=shadow/http_status=200/lock_result=acquired`；`entrypoint rc=0 children_stopped=yes ports_closed=yes`；`SMOKE_OK` | 0 |
| manifest preflight（缺口负向） | `python3 deploy/deploy-atomic.py preflight --manifest "$S/manifest-refresh.json" --json` | `status=UNKNOWN`, reason 指 `bridge_image`/`colab_harness` tag/sha missing or UNKNOWN；**视作 HOLD 非 PASS** | 2 |
| pi-acp 线上包核查（已知缺口） | `python3 scripts/sync_pi_acp_dist.py check-published` | `FAIL published bundle stale: expected=58ab67b0... actual=1477fc85...`；`FAIL published bundle missing markers ['turnLength']` | 1 |

说明：`dash` 冒烟使用隔离 home/run 与最小 `backends.json`（`{"backends":[]}`），`noauth=401` 是启用 Basic auth 后的预期拒绝，带凭据 `/healthz` 与 `/api/state` 均 200；`backends_len=0` 为隔离环境无真实后端配置的预期形态，不代表生产数据面已验证。全量 `go build ./...` 未作为必需门禁（资源/依赖原因），已实际构建关键 cmd 并运行上表测试与真启动冒烟。

## 6. 新问题、UNKNOWN 与风险

1. **会话迁移（已恢复）**：`22:36Z` 旧租约中断，原沙箱工作目录/临时缓存丢失；已推 checkpoint `a148580` 保全，按远端恢复并刷新到 `645d5eb`；本报告全部 build/测试/冒烟在新沙箱最终树上补跑。无代码丢失，旧日志引用已失效。
2. **Manifest 部署阻塞（UNKNOWN）**：`bridge_image`、`colab_harness` 为 UNKNOWN；`config.keys=[]`、`known_good=null`、`rollback={}`；preflight `status=UNKNOWN rc=2`。部署 lane 补齐前保持 **NO-GO/HOLD**。
3. **pi-acp 发布同步阻塞**：线上 bundle 实测仍 `1477fc...`（期望 `58ab67b0...`），缺 `turnLength` 标记，`check-published` rc=1；发布 push 到 `bridge-artifacts` 仍受 403 阻塞（见既有报告）；五消费端 pin 未迁移。
4. **活动 beta 漂移风险**：本次 pin `beta=7f1bd8d`（相对 `368f025` 已再进 15 提交）；合并前若 beta 继续前进，需要重新 merge refresh、重跑构建/测试/冒烟并重审 manifest。
5. **旧 PR39 头过期**：`4316cc9` 已双含于 main+beta，旧 manifest `integrate-beta-9db4f7a` 和旧报告口径不应作为当前 pin；建议以本分支（集成提交 `645d5eb` + 报告结算提交）更新/替代 PR#39。
6. **范围限制**：未执行生产部署、未启动真实 Docker/生产 canary、未调用真实 codeg、未推送 main/beta、未尝试/执行任何远端分支删除（无 403 删除记录）；冒烟与测试均在隔离环境完成。

## 7. 证据位置

- 会话临时目录：`/tmp/promote-refresh-0548/logs/`（`build-bridge.txt`、`go-tests-final.txt`、`deploy-pytests.txt`、`pi-acp-sync-test.txt`、`pi-acp-check-published.txt`、`regress-test.txt`、`dash-smoke.txt`、`dash-state.json`、`channel-health-smoke.txt`、`laneq-deploy-smoke.txt`、`manifest-gen.txt`、`manifest-pretty.txt`、`preflight.txt`）。
- 候选 manifest JSON：`reports/bridge-beta-promote-refresh-20261219-manifest.json`。
- 远端自核：`git ls-remote origin refs/heads/fix/bridge-beta-promote-refresh-20261219` 的分支头（含本报告/manifest 结算提交）与本地 `git rev-parse HEAD` 一致（最终核对结果见任务结算输出）。

BRIDGE-BETA-PROMOTE-REFRESH-DONE
