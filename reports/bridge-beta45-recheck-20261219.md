# Bridge beta45 read-only recheck（2026-12-19）

- 任务分支：`fix/bridge-beta45-recheck-20261219`
- Marker：`BRIDGE-BETA45-RECHECK-DONE`
- 性质：只读复核 + 报告；未合 `main`、未直推 `main`/`beta`、未部署、未删任何分支。
- 复核快照：`origin/main=9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06`，`origin/beta=d5fdd31dd389fb63f231ddb4956f15bf7f985bce`（2026-12-19T02:17:45Z `ls-remote` 自核）。

## 1. Gate0 与隔离环境

- `/work` 存在且可写；Worktree 在 `/work/bridge-beta45-0948`（独立 clone，非共享 checkout `/work/bridge`）。
- 临时目录：`/tmp/beta45-0948`；Go `GOCACHE=/tmp/beta45-0948/gocache`、`TMPDIR=/tmp/beta45-0948/tmp`。
- remote：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；全局 `insteadOf` 已把 `https://github.com/`、`git@github.com:`、cnb 重写到 broker；凭据走 capability（未匿名直连私有仓，未回显 token）。
- 租约凭据经 broker：`BRIDGE_TRACE_ID/BRIDGE_CRED_TASK=438c2544`、`lease-cred-prod-20261214`；主机名 `d487938ae0ea` 仅作旁证，未单独作为沙箱证明。
- 磁盘 overlay 108G、复核时可用 97G（>=20G）。

## 2. 头/祖先/合入面

- `origin/main=9351369` 为 PR#40 合并提交，其后仅 `595493b`（integrate2 settle 报告）。
- `origin/beta=d5fdd31` 不包含 `main`（`git rev-list --left-right --count origin/main...origin/beta` → `2 17`；main-in-beta=0，beta 相对 main 有 17 个独有提交；main 独有 2 个）。
- 任务给定旧基线 `45db7a2` 已不是 beta 头：`45db7a2..origin/beta` 期间 beta 又推进到 `d5fdd31`（新增 `99614b0` 及 BG cred/manifest2/batchbf 合并与报告）。
- 的合入预判：`git merge-tree --write-tree origin/main origin/beta` → tree `3370e50392f7967508e851e1998185771e174d99`，`MT_RC=0`，无冲突。

### 逐提交复核（`origin/main..origin/beta`，17 个）

| # | 提交 | 类型/语义 | 复核结论 |
|---|---|---|---|
| 1 | `3b1de7f` | premerge manifest-schema / cred-healthz 报告 | 文档，无运行时代码；结论记录 UNKNOWN/截图边界 |
| 2 | `432c671` | merge batch BD（`3b1de7f` 等） | 合并树仅文档增量，无冲突丢弃 |
| 3 | `95040d9` | laneq shadow isolation：compose/systemd env 示例、README、`deploy/test_laneq_deploy_owner.py`、`scripts/laneq-cutover-preflight.sh` | 仅配置示例/校验脚本/测试；不改生产启动默认值，显式隔离 `/tmp/laneq-shadow`；preflight 缺 env 时故意 NO-GO |
| 4 | `e3e39b2` | laneq deploy-owner verify 报告 | 文档；记录 permanent wiring GO、shadow cutover NO-GO |
| 5 | `5333442` | batch BE no-op settle 报告 | 文档 |
| 6 | `8388cdd` | branch audit incremental3 报告 + TSV + inventory artifact | 文档/静态盘点脚本，无运行时 |
| 7 | `4e1ce4a` | merge branch audit incremental3 | 文档增量合并，无冲突 |
| 8 | `9ea9054` | merge batch BE no-op report | 文档增量合并，无冲突 |
| 9 | `45db7a2` | merge laneq deploy owner verify + shadow NO-GO | 文档/脚本/测试增量合并，无冲突 |
| 10 | `6947bca` | batch BF settle 报告 | 文档 |
| 11 | `c44c7b7` | manifest2 evidence settle 报告 | 文档；记录 432c671 快照当时状态 |
| 12 | `6588f8c` | 6205 删除授权核查报告 + `scripts/acceptance-cred-delete-grant-verify-20261219.sh` | 报告与验收脚本；默认 static 非破坏，delete 模式需 `--mode delete --yes`；未改权限/生产代码 |
| 13 | `340204a` | 外部 main/beta 推进记录 | 文档 |
| 14 | `99614b0` | `cmd/acp-remote` 瞬时 repo probe 失败重试：`cred_repo_probe.go`/`cred_repo_probe_retry_test.go`/`main.go`/`migrate.go`、`internal/sessionclient/pump.go` | 仅对 transient 类换 lease 有界退避；确定性失败立即 fail-closed；`beginRepoProbeRetry` 只取消当前 attempt，不污染 `r.ctx`；不重复转发 initialize/session/new；测试覆盖成功换租与负例 |
| 15 | `e0a846f` | merge BG cred（`6588f8c`） | 文档/验收脚本增量合并，无冲突 |
| 16 | `da1fe75` | merge BG manifest2（`340204a`） | 文档增量合并，无冲突 |
| 17 | `d5fdd31` | merge BG batchbf（`6947bca`） | 文档增量合并，无冲突 |

- 三个新增 BG merge（`e0a846f`、`da1fe75`、`d5fdd31`）逐一对 parents 做 diff 核对：均为文档/既有脚本并集，无生产代码冲突解决、无丢改动。合并树 `MT_RC=0`。

## 3. Manifest 五件套 / UNKNOWN5 与发布判定

- `origin/main` 上现有 `reports/bridge-beta-promote-integrate2-20261219-manifest.json`：`release_id=integrate2-beta-65737f2`，固定的是旧 `65737f2`（早于当前 beta 17 个提交），且五件套不完整。
- 对该 manifest 实跑 `python3 deploy/deploy-atomic.py preflight --manifest ... --json` → `ATOMIC_PREFLIGHT_RC=2`、`status=UNKNOWN`，reason 列出 `bridge_image tag/sha256 UNKNOWN`、`acp_remote version UNKNOWN`、`lease_bin version/sha256 UNKNOWN`、`local_bin version/sha256 UNKNOWN`、`colab_harness tag UNKNOWN`。
- 对当前树实跑 lease-side 五件套检查（`promote-manifest-check.py --release-id recheck-beta-d5fdd31 --acp-remote /tmp/beta45-0948/bin/acp-remote --colab-harness /work/colab-lab/harness`）→ `PROMOTE_PREFLIGHT_RC=2`，`status=UNKNOWN`，`summary={'PASS': 0, 'FAIL': 0, 'UNKNOWN': 5}`；`known_good=UNKNOWN`、`rollback=UNKNOWN`、`control_plane=UNKNOWN`。即 **UNKNOWN5 未消除**（五件套缺发布 tag/version/sha 等完整绑定）。本次观测到的临时二进制 sha（仅复核构建，不是发布制品）：`bridge=689c51046f3bacd776d3d8618eeace302d0e06a6dd90a447d28abc0e7f497fb8`，`acp-remote=44b01566f54f9c76ac0a453854c61b92e165374ecac06f61c2c410b78351b328`。

## 4. GO / NO-GO 与部署 canary / rollback 建议

- **代码复核结论（d5fdd31 的 17 提交代码/文本增量）：GO**。`MT_RC=0`，相关构建/测试/dash/laneq-owner smoke 通过；未发现新的阻塞性代码回归。
- **整 PR 提升/部署结论：NO-GO（HOLD）**。原因：当前候选 manifest 绑定旧快照 `65737f2`，当前 beta `d5fdd31` 未生成五件套全固定 manifest（UNKNOWN5）；laneq cutover preflight 明确 `NO-GO (unknown=3)`；本沙箱无生产 docker/systemd/生产 `laneq.env`，生产 lane 路径仍标 UNKNOWN。
- **部署 canary checklist（满足后才可改判 GO）**：
  1. 以最终合入后的提交重新生成 manifest，五件套（bridge_image/acp_remote/lease_bin/local_bin/colab_harness）全部有确定 tag/version/sha256，`deploy-atomic.py preflight` rc=0；
  2. 补 `BRIDGE_LANE_QUEUE`、`BRIDGE_DISPATCH_LEDGER` 等生产证据，`scripts/laneq-cutover-preflight.sh` 不再 UNKNOWN（keeper standby、backfill ≤1min、double-dispatch=0）；
  3. 部署前保存当前 live release 的完整 manifest/readback，确认回滚制品可定位；
  4. 灰度仅回环/小流量启动 dash，检查 `/healthz`、`/healthz/`、`/dash/healthz` 200 与 `/api/state?full=1` 合法 JSON；
  5. shadow 模式先观察 dispatch ledger：double-dispatch=0、pause 零新派发、resume 补派、sink shadow 记录正常；
  6. 任何 FAIL/UNKNOWN 继续 HOLD，不把 UNKNOWN 写成 PASS；未满足前不部署、不直推 main、不删支。
- **Rollback-point pin 建议**：不要固定 `integrate2-beta-65737f2`（旧快照且 UNKNOWN5，不可作为完整 known-good）。建议把候选前基线固定在当前 `origin/main=9351369ca1a5b189c06d2ae1cfe3e1d0e76bab06`；若需部署级 known-good/rollback release，必须以生产实际运行版本的完整五件套 manifest 作回滚点并补齐五件套后再钉死。

## 5. 冒烟/测试（模块 + 确切命令 + 原始结果脱敏）

| 模块 | 确切命令 | 结果原文/rc |
|---|---|---|
| 全仓构建 | `cd /work/bridge-beta45-0948 && go build ./...` | rc=0（`BUILD_ALL_RC=0`，耗时 1m19s） |
| Go 关键包 | `go test -p 2 -count=1 -timeout=520s ./cmd/acp-remote ./internal/sessionclient ./internal/lanequeue ./internal/laneqsink ./internal/dash ./cmd/bridge` | `GO_TEST_RC=0`；`ok cmd/acp-remote 112.994s`、`ok internal/sessionclient 15.213s`、`ok internal/lanequeue 22.527s`、`ok internal/laneqsink 1.377s`、`ok internal/dash 23.679s`、`ok cmd/bridge 39.130s` |
| deploy 测试 | `python3 deploy/test_laneq_deploy_owner.py`；`python3 deploy/test_promote_manifest_check.py`；`python3 deploy/test_deploy_manifest.py` | 分别 `Ran 11 tests ... OK` / `Ran 5 tests ... OK` / `Ran 12 tests ... OK`，均 rc=0 |
| 脚本语法 | `bash -n scripts/laneq-cutover-preflight.sh`；`bash -n scripts/acceptance-cred-delete-grant-verify-20261219.sh` | 均 rc=0，无输出 |
| 真实构建产物 | `go build -o /tmp/beta45-0948/bin/bridge ./cmd/bridge`；`go build -o /tmp/beta45-0948/bin/acp-remote ./cmd/acp-remote` | 均 rc=0；`bridge` 28,573,449 bytes、`acp-remote` 21,332,762 bytes；sha 见 §3 |
| dash 真启动 + HTTP | 隔离 `HOME=/tmp/beta45-0948/dashsmoke/home`、`{"backends":[]}`，运行 `/tmp/beta45-0948/bin/bridge dash -listen 127.0.0.1:45547 -interval 1 -history 5 -config ...`；随后 `curl /healthz`、`/healthz/`、`/dash/healthz`、`/api/state?full=1`、`/` | 启动日志：`bridge dash 已启动: http://127.0.0.1:45547/  采集 1s · 历史 5 点 · 认证 关闭（仅回环）`；HTTP 结果原文：`PATH=/healthz HTTP=200 CT=application/json; charset=utf-8 BYTES=12 PREFIX={"ok":true}`；`/healthz/` 200、`/dash/healthz` 200；`PATH=/api/state?full=1 HTTP=200 CT=application/json; charset=utf-8 BYTES=21178 PREFIX={"ts":...{"backends":[],"queue":...` 且 `STATE_JSON_OK keys=23 has_backends=True has_queue=True`；`/` 200 `text/html`；`DASH_RC=0` |
| laneq deploy-owner 真二进制 smoke | `BRIDGE_BIN=/tmp/beta45-0948/bin/bridge bash scripts/laneq-deploy-owner-smoke.sh` | `LANEQ_OWNER_SMOKE_RC=0`；输出含 `sink /healthz {"detail":"ok mode=shadow",...}`、`healthcheck-laneq: OK`、pause 零新派发、resume 补派、`entrypoint rc=0 children_stopped=yes ports_closed=yes shutdown_markers=owner,serve,sink`、`SMOKE_OK` |
| laneq cutover preflight | `bash scripts/laneq-cutover-preflight.sh` | `CUTOVER_RC=2`；`SUMMARY pass=1 fail=0 unknown=3`；`DECISION: NO-GO (fail=0 unknown=3)`（缺生产 env，符合故意 NO-GO 门） |

- 本沙箱无 docker daemon/systemd/真实生产 `laneq.env`/`backends.json`，laneq 生产部署运行路径标 **UNKNOWN**，未写成 PASS。

## 6. 推送与结算

- 仅推本支 `fix/bridge-beta45-recheck-20261219`；不推 `main`/`beta`，不删分支。
- 远端复核（推送后 `ls-remote`）见结算记录；Marker：`BRIDGE-BETA45-RECHECK-DONE`。
- 性质：**已结算，待合并**；整 PR 部署仍 HOLD，需满足 §4 后由主会话改判。

## 7. 新问题

| 级别 | 现象 | 证据 | 影响/建议 |
|---|---|---|---|
| 发布阻塞（已有状态的复核确认） | 当前 beta `d5fdd31` 无完整五件套 manifest，现有 manifest 仍是 `65737f2` 快照且 UNKNOWN5 | §3 `deploy-atomic.py` rc=2；`promote-manifest-check.py` UNKNOWN=5 | 保持部署 HOLD；按 §4 checklist 重建并钉死五件套 |
| 已有门禁 | laneq cutover preflight 缺生产 env 证据 → NO-GO | §5 `CUTOVER_RC=2`, unknown=3 | 生产环境补齐 keeper/ledger 证据后再跑 |
| 低风险卫生项（不阻塞） | `scripts/acceptance-cred-delete-grant-verify-20261219.sh` static 模式使用固定 `/tmp/.cred-delete-accept-probe.bin` | 脚本第 109、123 行左右 | 并发运行可能互相覆盖；建议后续改为 `mktemp` 会话目录文件后再用（本次未运行破坏性模式，未影响生产） |

`BRIDGE-BETA45-RECHECK-DONE`
