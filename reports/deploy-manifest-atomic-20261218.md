# DEPLOY-MANIFEST-ATOMIC-DONE — 系统性 C 版本清单与原子部署

- Lane: `fix/deploy-manifest-atomic-20261218`
- Branch commit: `d2171aa` (plus this report commit), based on `origin/beta` `93c10c4`
- Ancestors verified on HEAD: `b1a87c4` (beta baseline), `ccbcf7a` (manifest UNKNOWN tri-state), `ae5ef7b` (deploy canary gate B) → all exit 0.
- Merge target: `beta` only; branch pushed to `origin/fix/deploy-manifest-atomic-20261218`.

## 范围

PLAN §4 「系统性 C 版本清单与原子部署」：

1. 复用/补齐 `deploy/deploy-manifest.py`：五组件 sha256（`bridge_image` / `acp_remote` / `lease_bin` / `local_bin` / `colab_harness`）、config 仅记录键名+来源+hash（绝不落值）、known-good、rollback point（`--previous-manifest` / `--rollback-point-json`，rollback point 不完整时 `status=UNKNOWN`）。
2. 新增 `deploy/deploy-atomic.py`：`preflight|verify`、`rollback`、`run` 三段式原子部署状态机：
   - 目标 manifest 校验（schema + `overall_status`）；
   - 可选 apply 前 drift check（observed vs known-good baseline）；
   - 捕获并冻结 rollback point；
   - apply；
   - post-apply readback（observed vs target）；
   - 调用现有 `deploy/deploy_canary_gate.py`（不复制探针/回滚/告警/DB；只读 `result.json`）；
   - PASS 推进并原子写 known-good pointer；FAIL 只回滚一次（复用 gate 已执行的 rollback 结果，避免重复回滚）；UNKNOWN 停在 `stopped_unknown`，不推进、不回滚、不写 pointer、退出码 2。
   - 退出码与现有工具一致：0=PASS/DRY_RUN，1=FAIL，2=UNKNOWN。
3. 新增 `deploy/test_deploy_atomic.py`（13 项）并在 `deploy/test_deploy_manifest.py` 增加 2 项 config-index hash / rollback point 测试。

## 变更前失败复现（原始输出，redacted）

变更前 `deploy/deploy-atomic.py` 不存在：

```
$ python3 deploy/deploy-atomic.py --help
python3: can't open file '/work/bridge-lane-manifest-atomic/deploy/deploy-atomic.py': [Errno 2] No such file or directory
rc=2
```

变更前仅使用 `manifest_compare.py` 的对比基线：

```
$ BRIDGE_MODE=prod python3 deploy/manifest_compare.py .../full.json .../full.json
rc=0  status=PASS   summary={PASS:6}
$ BRIDGE_MODE=prod python3 deploy/manifest_compare.py .../drift.json .../full.json
rc=1  status=FAIL   summary={PASS:5,FAIL:1}
$ BRIDGE_MODE=prod python3 deploy/manifest_compare.py .../missing.json .../full.json
rc=2  status=UNKNOWN summary={PASS:5,UNKNOWN:1}
$ BRIDGE_MODE=prod python3 deploy/manifest_compare.py .../unknown.json .../full.json
rc=2  status=UNKNOWN summary={PASS:5,UNKNOWN:1}
```

## 变更后输出（原始输出，redacted）

四组 fixture `preflight`：

```
$ BRIDGE_MODE=prod python3 deploy/deploy-atomic.py preflight --manifest .../full.json --observe-dir .../observe --json
rc=0 status=PASS readback=PASS summary={PASS:6}
$ ... drift.json
rc=1 status=FAIL readback=FAIL summary={PASS:5,FAIL:1}
  FAIL component:local_bin: version mismatch; sha256 mismatch
$ ... missing.json
rc=2 status=UNKNOWN readback=UNKNOWN summary={PASS:5,UNKNOWN:1}
  reason: component colab_harness: tag missing or UNKNOWN; component colab_harness: sha256 missing or UNKNOWN
$ ... unknown.json
rc=2 status=UNKNOWN readback=UNKNOWN summary={PASS:5,UNKNOWN:1}
  reason: component acp_remote: version missing or UNKNOWN; component acp_remote: sha256 missing or UNKNOWN
```

状态机（`smoke/smoke_state_machine.py`）：

```
FULL rc=0 status=PASS phase=done readback=PASS pointer=True
MISSING rc=2 status=UNKNOWN phase=stopped_unknown readback=None pointer=False
UNKNOWN rc=2 status=UNKNOWN phase=stopped_unknown readback=None pointer=False
DRIFT rc=1 status=FAIL phase=precheck_failed readback=None pointer=False
TOTALS apply_count=1 rollback_count=0
```

- UNKNOWN 均为 `stopped_unknown`：无 apply 推进（`MISSING`/`UNKNOWN` 在 drift 前停）、无 rollback、无 pointer。
- drift 停止在 apply 前。

## 冒烟

要求：每个修改模块都以真实 CLI/脚本执行（非仅单测）。以下命令均在 `/work/bridge-lane-manifest-atomic`、`/tmp/lane-manifest-atomic/smoke` 下实际执行，输出已 redacted（`<redacted>` 表示不记录任何凭据值）。

### 1) 四组 fixture preflight（真实 CLI）

```
$ bash /tmp/lane-manifest-atomic/smoke/run_preflight.sh > /tmp/lane-manifest-atomic/smoke/preflight_four.log 2>&1
$ cat /tmp/lane-manifest-atomic/smoke/preflight_four.log
$ python3 deploy/deploy-atomic.py preflight --manifest /tmp/lane-manifest-atomic/pre/fixtures/full.json --observe-dir /tmp/lane-manifest-atomic/pre/fixtures/observe --json
{"status":"PASS", ... "readback":{"status":"PASS","summary":{"PASS":6,"FAIL":0,"UNKNOWN":0}, ...}}
rc=0
$ python3 deploy/deploy-atomic.py preflight --manifest /tmp/lane-manifest-atomic/pre/fixtures/drift.json --observe-dir /tmp/lane-manifest-atomic/pre/fixtures/observe --json
{"status":"FAIL", ... "state":"FAIL","reason":"version mismatch; sha256 mismatch" ...}
rc=1
$ python3 deploy/deploy-atomic.py preflight --manifest /tmp/lane-manifest-atomic/pre/fixtures/missing.json --observe-dir /tmp/lane-manifest-atomic/pre/fixtures/observe --json
{"status":"UNKNOWN","reason":"component colab_harness: tag missing or UNKNOWN; component colab_harness: sha256 missing or UNKNOWN", ...}
rc=2
$ python3 deploy/deploy-atomic.py preflight --manifest /tmp/lane-manifest-atomic/pre/fixtures/unknown.json --observe-dir /tmp/lane-manifest-atomic/pre/fixtures/observe --json
{"status":"UNKNOWN","reason":"component acp_remote: version missing or UNKNOWN; component acp_remote: sha256 missing or UNKNOWN", ...}
rc=2
```

### 2) 状态机（真实 `run` CLI：PASS/UNKNOWN/FAIL、apply/rollback 计数）

```
$ python3 /tmp/lane-manifest-atomic/smoke/smoke_state_machine.py > /tmp/lane-manifest-atomic/smoke/state_machine_smoke.log 2>&1
$ cat /tmp/lane-manifest-atomic/smoke/state_machine_smoke.log
FULL rc=0 status=PASS phase=done readback=PASS pointer=True
MISSING rc=2 status=UNKNOWN phase=stopped_unknown readback=None pointer=False
  reason=component colab_harness: tag missing or UNKNOWN; component colab_harness: sha256 missing or UNKNOWN
UNKNOWN rc=2 status=UNKNOWN phase=stopped_unknown readback=None pointer=False
  reason=component acp_remote: version missing or UNKNOWN; component acp_remote: sha256 missing or UNKNOWN
DRIFT rc=1 status=FAIL phase=precheck_failed readback=None pointer=False
  reason=pre-apply drift check: FAIL
TOTALS apply_count=1 rollback_count=0
```

### 3) 原子层对接现有 canary gate（真实 `deploy_canary_gate.py` + 真实 `sync-acp-remote-from-image.py --rollback --dry-run`）

```
$ python3 /tmp/lane-manifest-atomic/smoke/smoke_atomic_gate.py > /tmp/lane-manifest-atomic/smoke/atomic_gate_smoke.log 2>&1
$ cat /tmp/lane-manifest-atomic/smoke/atomic_gate_smoke.log
ATOMIC_GOOD rc=0 status=PASS phase=done readback=PASS canary=PASS gate_overall=pass rollback_command=None rollback_exit=None rollback_dry_run=None pointer=True
  gate_stderr=[deploy-canary] ... spawn ok=True external spawn exit=0; transcripts=1 grew_bytes=169 real=1 | capability_exact_repo ok=True exact repo read ok ...
ATOMIC_BAD rc=1 status=FAIL phase=rolled_back readback=PASS canary=FAIL gate_overall=fail rollback_command=sync-acp-remote-rollback rollback_exit=0 rollback_dry_run=True pointer=False
  gate_stderr=[deploy-canary] ... spawn ok=False placeholder: placeholder_or_non_event growth ... | capability_exact_repo ok=True ...
ATOMIC_ROLLBACK_DRY_RUN rc=0 status=PASS dry_run=True command=sync-acp-remote-rollback rollback_exit=0 request_file=True
  rollback_stdout=[rollback-acp-remote] dry-run=1 preflight OK (no files/tags changed) | [rollback-acp-remote] would_restore ... acp-remote sha256=e1c68ed7c76e ...
```

结论：
- 正常（gate overall=pass）→ atomic PASS/done，pointer 写入，未触发回滚。
- 失败（gate bad spawn，overall=fail）→ atomic FAIL/rolled_back；**复用 gate 已执行的整组回滚结果**（`rollback_command=sync-acp-remote-rollback`，`rollback_exit=0`，未重复执行第二次回滚），pointer 不写。
- 手动 `rollback --dry-run` 实际执行，`rc=0`，输出 `dry-run=1 preflight OK (no files/tags changed)`。

### 4) manifest 生成 + config key hash（不落值）+ rollback point 读取

```
$ BRIDGE_MODE=prod BRIDGE_TOKEN=<redacted> python3 /tmp/lane-manifest-atomic/smoke/smoke_manifest.py > /tmp/lane-manifest-atomic/smoke/deploy_manifest_smoke.log 2>&1
$ cat /tmp/lane-manifest-atomic/smoke/deploy_manifest_smoke.log
MANIFEST_GEN rc=0 release_id=rel-fixture config_keys=['BRIDGE_MODE', 'BRIDGE_TOKEN'] config_value_emitted=False secret_present_in_manifest=False token_hash=924b1069e95b... rollback_point_status=OK previous_release=rel-fixture
PREFLIGHT_WITH_CONFIG_KEY rc=0 status=PASS readback=PASS checks=7 secret_present_in_output=False
```

### 5) 回归测试矩阵

```
$ python3 deploy/test_deploy_manifest.py      -> Ran 12 tests ... OK
$ python3 deploy/test_manifest_compare.py     -> Ran 12 tests ... OK
$ python3 deploy/test_deploy_canary_gate.py   -> Ran 17 tests ... OK
$ python3 deploy/test_canary_gate_rollback_dryrun.py -> Ran 2 tests ... OK
$ python3 deploy/test_acp_remote_sync.py      -> Ran 9 tests ... OK
$ python3 deploy/test_deploy_atomic.py        -> Ran 13 tests ... OK
$ go test ./internal/deploymanifest           -> ok github.com/stickland1101/bridge/internal/deploymanifest
```

注：`internal/deployorder` 在当前 `origin/beta`（`93c10c4`）不存在（未合入），因此 Go 侧只运行 beta 实际存在的 `./internal/deploymanifest`；未为对齐而合入未稳的 `55637e9`。

## PASS_TO_PASS

- spawn / lane_notify：`python3 deploy/test_lane_notify_inbox.py` → `Ran 14 tests ... OK`；canary gate good smoke 中 `spawn ok=True external spawn exit=0; transcripts=1 grew_bytes=169 real=1`。
- 四仓 read / exact repo scope：canary gate 17 项测试全绿（含 `four_repo_read` / `capability_exact_repo` / 失败与 UNKNOWN 分支），good smoke `capability_exact_repo ok=True exact repo read ok; other repo denied`。
- insteadOf 自动注入：`git config --global --get-regexp 'url\..*\.insteadof'` 返回 broker rewrite（`https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof https://github.com/`、`git@github.com:`），credential.helper=`!cred-git-helper`；gate `insteadof` 探针通过。
- 目标仓库 clone + push：隔离 clone `/work/bridge-lane-manifest-atomic` 成功；仅推送自有分支 `fix/deploy-manifest-atomic-20261218` 至 `origin`（`git log -1 origin/fix/...` → `d2171aa`），未动 main/beta、未 force、未删分支。
- 原始记录：`/tmp/lane-manifest-atomic/smoke/pass_to_pass.log`。

## 新问题

1. **会话迁移导致先前未提交工作丢失**：本轮开始磁盘上旧 lease 的 `/work/bridge-lane-manifest-atomic` 与 `/tmp/lane-manifest-atomic/` 均不存在；前轮未提交的 `deploy-atomic.py`、测试与 smoke 工件无法恢复，本轮已按远端分支重新实现、重跑并重新留存全部工件。报告与结论只基于本轮磁盘上的真实产物。
2. **任务描述与 beta 实际状态不一致**：任务称 `ccbcf7a` / `ae5ef7b` 待合入 beta，但当前 `origin/beta`=`93c10c4` 已验证二者均为祖先（`merge-base --is-ancestor` 均 exit 0）。本轮据此直接对齐 beta 上已存在的 gate 接口，未重复合入。
3. **schema/校验逻辑仍存在 Python/Go 双实现**：`deploy/deploy-manifest.py` 与 `internal/deploymanifest` 仍各自维护 schema/状态判定；本轮未合并二者，建议后续单一来源化以降低漂移风险。
4. **`deployorder` 未在 beta**：`internal/deployorder`（`55637e9`）不在当前 beta；本轮以 `deploy-atomic.py` 实现 UNKNOWN park 语义，未合入该分支，后续若合并需统一状态机以免语义分叉。

DEPLOY-MANIFEST-ATOMIC-DONE
