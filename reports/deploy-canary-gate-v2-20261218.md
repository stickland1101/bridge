# Deploy canary gate v2：insteadOf 自动注入补缺与三态现网形态冒烟

- Lane：`fix/deploy-canary-gate-v2-20261218`
- Marker：`DEPLOY-CANARY-GATE-V2-DONE`
- 基线：`origin/beta` @ `e18040d`（工作目录 `/work/bridge-lane--v2-20261218`，会话临时目录 `/tmp/lane--v2-20261218/`）
- 原则：只补既有 canary gate 缺口；不重复实现四项 probe、三态判定、回滚整集、DB 记录；只推本 fix 分支，合 beta 待批。

## Gate0 / 既有核对

- Gate0：`hostname=c9234d81c051`（非 `hcss-ecs-47d5`）、`/work` 存在、`df -h /work` 可用 105G；`/work/bridge` 为 git 仓（HEAD `b4ce142`），`/tmp/.gitconfig` 含 GitHub/cnb 到 `code.stickland.top` 的 insteadOf rewrite；`BRIDGE_CRED_URL` 已设，`/usr/local/bin/cred-git-helper`、`/usr/local/bin/bridge` 存在；四仓 `/work/bridge /work/colab-lab /work/one-agent /work/newapi` 均存在且为 git 仓。PASS。
- 既有实现核对：
  - `a1be662`（`DEPLOY-CANARY-GATE-DONE`）与 `ec21c42`（`INTEGRATE-CANARY-GATE-DONE`）均在 `origin/beta` 祖先（`git merge-base --is-ancestor` rc=0），均不在 `main`（rc=1）。
  - `ae5ef7b`（`DEPLOY-CANARY-GATE-B-DONE`）也在 `origin/beta`。
  - beta 的 `deploy/deploy_canary_gate.py` 已有四项独立 probe（`spawn` external+真实语义转录增长、`capability_exact_repo`、`four_repo_read`、`insteadof`）、PASS/FAIL/UNKNOWN 三态（rc 0/1/3，FAIL 优先，UNKNOWN stop 不推进不回滚）、失败回滚控制镜像+acp-remote 整集二进制 manifest 与 dry-run、unified DB 记录；`deploy/deploy-atomic.py` 已接入三态。
  - 唯一识别缺口：`insteadof` probe 原先只读 gitconfig，缺失/错误直接 FAIL，不能完成“insteadOf 自动注入”；其余能力未重造。

## 派发方失败验收（改动前，现网形态脚本原文）

改动前在隔离空 `HOME`（无 gitconfig，模拟现网 rewrite 缺失）按现网形态真实调用 gate CLI：真实 broker capability、真实四仓只读 HEAD、真实外部 spawn 写语义 JSONL、隔离 state/transcripts；未改验收口径。结果 `RC=1`，`insteadof` 判 FAIL（“insteadOf missing/unreadable”），且未自动生成 rewrite。

```
[deploy-canary] run=prodshape-missing-insteadof-before tag=sha-1eeb091 sha256=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
[deploy-canary] spawn ok=True external spawn exit=0; transcripts=1 grew_bytes=169 real=1
[deploy-canary] capability_exact_repo ok=True exact repo read ok; other repo denied (exit=128, class=denied); shape-probes=absent(delete-branch,merge-protected): gap
[deploy-canary] four_repo_read ok=True four repos read with per-folder capabilities (bridge capability not reused): bridge=ok(4ms); colab-lab=ok(3ms); one-agent=ok(3ms); newapi=ok(3ms)
[deploy-canary] insteadof ok=False insteadOf missing/unreadable (git config exit=1): 
[deploy-canary] ROLLBACK attempted=True ok=True dry_run=False rollback ok
[deploy-canary] ALARM delivered=True channel=command
[deploy-canary] DB db record ok
[deploy-canary] verdict=fail failed=insteadof unknown=- rollback_ok=True run_dir=/tmp/lane--v2-20261218/prodshape-before-missing-insteadof/run
```

（首次隔离复跑时 `capability_exact_repo` 曾短暂超时，重跑干净隔离为上述仅 `insteadof` FAIL；非确定性缺陷。）

## 变更内容

代码提交：`6b10d34` `fix(deploy): auto-inject insteadOf in canary gate v2 with fail-closed recheck`

- `deploy/deploy_canary_gate.py`
  - `probe_insteadof` 保持“已正确配置时只读、不写配置”的快速路径。
  - 发现 broker `insteadOf -> https://github.com/` 缺失或有效 rewrite 不匹配时，仅尝试一次自动注入：默认 `git config --global --add url.<broker_base>.insteadOf https://github.com/` 与 `git@github.com:`（与 `bridge cred install` 一致），支持 `--insteadof-inject-cmd` / `DEPLOY_CANARY_INSTEADOF_INJECT_CMD`（`{broker_base}`/`{github_url}` 占位），可用 `--no-insteadof-auto-inject` 强制只读审计。
  - 注入后重新读取真实 gitconfig 并复验 `git ls-remote --get-url https://github.com/stickland1101/bridge.git` 等于 broker 重写地址；注入失败、仍不匹配、超时按既有 FAIL/UNKNOWN 语义处理（不重复重试、不回滚 UNKNOWN）。
  - 输出继续脱敏，结果/请求/日志不写 token。
- `deploy/test_deploy_canary_gate.py`
  - 新增真实 git + 隔离 `GIT_CONFIG_GLOBAL` 的缺失 rewrite 自动注入通过测试；新增 `--no-insteadof-auto-inject` 只读 FAIL 测试；保留原有 17 项 hermetic 测试（含 placeholder 转录、scope 拒绝、四仓读、UNKNOWN、失败回滚/报警/DB、无 --add 快速路径）。
- `docs/deploy-canary-gate-20261217.md`、`docs/integrate-canary-gate-20261217.md`
  - 更新为正确配置只读、缺失/错误一次自动注入后 fail-closed 复验；文档无独立运行入口，无额外运行时冒烟。

## 冒烟（门脚本真跑 PASS/FAIL/UNKNOWN 三态 rc）

修改模块：`deploy/deploy_canary_gate.py`（含测试文件与文档；文档无运行时冒烟）。以下均为实际 CLI 子进程调用，非 unit 替代；输出已脱敏。

### 1) 现网形态 PASS（空 HOME，insteadOf 自动注入后通过）

命令（工作目录 `/work/bridge-lane--v2-20261218`，`SHA=$(printf 'b%.0s' $(seq 1 64))`）：

```
HOME=/tmp/lane--v2-20261218/smoke-pass/home GIT_CONFIG_NOSYSTEM=1 TMPDIR=/tmp/lane--v2-20261218 python3 deploy/deploy_canary_gate.py \
  --run-id smoke-pass --run-dir /tmp/lane--v2-20261218/smoke-pass/run \
  --tag sha-1eeb091 --sha256 $SHA --image-before bridge-control:old --image-after bridge-control:new \
  --state-dir /tmp/lane--v2-20261218/smoke-pass/state \
  --transcript-dir /tmp/lane--v2-20261218/smoke-pass/transcripts \
  --spawn-cmd "python3 /tmp/lane--v2-20261218/smoke-pass/spawn.py /tmp/lane--v2-20261218/smoke-pass/transcripts" \
  --repo-cmd "bridge=git -C /work/bridge rev-parse HEAD" \
  --repo-cmd "colab-lab=git -C /work/colab-lab rev-parse HEAD" \
  --repo-cmd "one-agent=git -C /work/one-agent rev-parse HEAD" \
  --repo-cmd "newapi=git -C /work/newapi rev-parse HEAD" \
  --capability-timeout 30 --rollback-cmd true --alarm-cmd true --db-record-cmd true
```

结果 `RC=0`：

```
[deploy-canary] run=smoke-pass tag=sha-1eeb091 sha256=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
[deploy-canary] spawn ok=True external spawn exit=0; transcripts=1 grew_bytes=169 real=1
[deploy-canary] capability_exact_repo ok=True exact repo read ok; other repo denied (exit=128, class=denied); shape-probes=absent(delete-branch,merge-protected): gap
[deploy-canary] four_repo_read ok=True four repos read with per-folder capabilities (bridge capability not reused): bridge=ok(9ms); colab-lab=ok(7ms); one-agent=ok(6ms); newapi=ok(7ms)
[deploy-canary] insteadof ok=True insteadOf auto-injected (git config --global --add ok; file:/tmp/lane--v2-20261218/smoke-pass/home/.gitconfig); effective rewrite verified
[deploy-canary] DB db record ok
[deploy-canary] verdict=pass failed=- unknown=- rollback_ok=False run_dir=/tmp/lane--v2-20261218/smoke-pass/run
```

隔离 gitconfig 实际内容（无 token）：`[url "https://code.stickland.top/v1/cred/v1/git/git/github/"]` 下 `insteadOf = https://github.com/` 与 `insteadOf = git@github.com:`。同 HOME 重跑 `smoke-pass-idempotent` 得 `RC=0`，`insteadof reason=read from gitconfig (...); effective rewrite verified`，`insteadOf = https://github.com/` 行数仍为 1（无重复注入）。

### 2) FAIL（占位转录触发 spawn 失败 + 自动回滚）

命令：同 PASS 形态，但 `--run-id smoke-fail`、隔离目录 `/tmp/lane--v2-20261218/smoke-fail`，`--spawn-cmd "python3 .../spawn-placeholder.py ..."`（仅写 `{"placeholder":true}`），其余真实 broker/四仓/gitconfig 参数相同。

结果 `RC=1`：

```
[deploy-canary] run=smoke-fail tag=sha-1eeb091 sha256=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
[deploy-canary] spawn ok=False placeholder: placeholder_or_non_event growth (semantic=0 generic=0)
[deploy-canary] capability_exact_repo ok=True exact repo read ok; other repo denied (exit=128, class=denied); shape-probes=absent(delete-branch,merge-protected): gap
[deploy-canary] four_repo_read ok=True four repos read with per-folder capabilities (bridge capability not reused): bridge=ok(8ms); colab-lab=ok(6ms); one-agent=ok(8ms); newapi=ok(6ms)
[deploy-canary] insteadof ok=True read from gitconfig (file:/tmp/.gitconfig); effective rewrite verified
[deploy-canary] ROLLBACK attempted=True ok=True dry_run=False rollback ok
[deploy-canary] ALARM delivered=True channel=command
[deploy-canary] DB db record ok
[deploy-canary] verdict=fail failed=spawn unknown=- rollback_ok=True run_dir=/tmp/lane--v2-20261218/smoke-fail/run
```

### 3) UNKNOWN（colab-lab repo 命令 exit 75：停放、不推进、不回滚）

命令：同 PASS 形态，`--run-id smoke-unknown`、隔离目录 `/tmp/lane--v2-20261218/smoke-unknown`，`--repo-cmd "colab-lab=python3 .../repo-unknown.py"`（stderr `relay temporarily unavailable`，exit 75），其余相同。

结果 `RC=3`：

```
[deploy-canary] run=smoke-unknown tag=sha-1eeb091 sha256=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
[deploy-canary] spawn ok=True external spawn exit=0; transcripts=1 grew_bytes=169 real=1
[deploy-canary] capability_exact_repo ok=True exact repo read ok; other repo denied (exit=128, class=denied); shape-probes=absent(delete-branch,merge-protected): gap
[deploy-canary] four_repo_read ok=False UNKNOWN: four-repo read indeterminate [colab-lab:UNKNOWN75]: bridge=ok(11ms); colab-lab=UNKNOWN: relay temporarily unavailable; one-agent=ok(11ms); newapi=ok(12ms)
[deploy-canary] insteadof ok=True read from gitconfig (file:/tmp/.gitconfig); effective rewrite verified
[deploy-canary] UNKNOWN stop no-advance no-rollback checks=four_repo_read alarm_delivered=True
[deploy-canary] DB db record ok
[deploy-canary] verdict=unknown failed=- unknown=four_repo_read rollback_ok=False run_dir=/tmp/lane--v2-20261218/smoke-unknown/run
```

### 4) 配套测试真跑

```
TMPDIR=/tmp/lane--v2-20261218 python3 deploy/test_deploy_canary_gate.py                  # Ran 19 tests, OK, RC=0
TMPDIR=/tmp/lane--v2-20261218 python3 deploy/test_canary_gate_rollback_dryrun.py         # Ran 2 tests, OK, RC=0
TMPDIR=/tmp/lane--v2-20261218 python3 deploy/test_deploy_atomic.py                      # Ran 13 tests, OK (skipped=1), RC=0
TMPDIR=/tmp/lane--v2-20261218 python3 deploy/test_acp_remote_sync.py                    # Ran 9 tests, OK, RC=0
```

## 新问题

- 无新增阻塞性新问题。
- 已知非本刀新增事项保持：既有 delete-branch/merge-protected 可选 shape probes 未配置时显式记 gap；生产四仓需各仓 per-repo capability 命令（本冒烟只读本机 `/work/<repo>` HEAD，不复用 bridge 能力）；分支仍未合 beta/main，合 beta 待批。
- 删源分支尝试一次（合入前按协议）：`bridge branch cleanup -source fix/deploy-canary-gate-v2-20261218 -merged-into origin/beta -remote origin -json` 返回 `status=skipped-not-merged`、`deleted=false`、`report_action=source branch is not an ancestor ...; merge first, do not delete`（rc=2）；按规则不重试、不强删，保留本分支待审批合入。首次误写 `-merged-into refs/heads/beta` 因本地无该 ref 返回 `Not a valid object name` 未触达删除；未发生 403，未放宽权限。

## 远端头

- 代码提交推送后 `git ls-remote origin refs/heads/fix/deploy-canary-gate-v2-20261218`：`6b10d3456a2f819fe8d7230e77b93218aa9b4ee2 refs/heads/fix/deploy-canary-gate-v2-20261218`（rc=0）。
- 本结算报告作为后续纯文档提交推同一分支；最终头以推送后 `ls-remote` 回读为准（见结算消息）。

DEPLOY-CANARY-GATE-V2-DONE
