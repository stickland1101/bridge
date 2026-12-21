# Bridge beta 合批 AC

- Lane：`fix/merge-bridge-batch-ac-20261218`
- Marker：`MERGE-BRIDGE-BATCH-AC-DONE`
- Trace：`merge-bridge-batch-ac-20261218`
- 工作目录：`/work/bridge-wt/merge-bridge-batch-ac-20261218-1300`（隔离 full clone，非共享 checkout）；会话目录 `/tmp/lane-merge-batch-ac/`

## Gate0 与基线

- `hostname`：`d54b91f15cfe`（12 位 hex 本身不作沙箱证明）。正面核对：`/work` 存在，`/work/bridge/.git` 含 `HEAD`、`objects`、`refs`、`index`、`worktrees`，是完整可用的 git 目录；不是控制面主机 `hcss-ecs-47d5`。
- `df -h /work`：overlay 108G，106G 可用（2% used），≥20G，开工。
- `git config --show-origin --get-regexp 'url\..*\.insteadof|credential\.helper'`：已有 GitHub→`code.stickland.top` broker rewrite（github/cnb 两种）、`credential.helper=!cred-git-helper`。仅核对 `BRIDGE_CRED_*` 键名存在，凭据值未读取/未回显/未落盘。
- 基线：broker `ls-remote` 与隔离 clone 一致，`beta=b726996451434e8a772c2defd4bcbaa8b1db556e`。共享 `/work/bridge` 是 shallow（grafted），故祖先判定全部在 full clone 中做。

## 合前目标支核对（ls-remote 头 + 祖先）

| 目标支 | 远端头（与派单一致） | 合前祖先判定 | 处理 |
|---|---|---|---|
| `fix/deploy-canary-gate-v2-20261218` | `32de7b4e0619267e1e62e7bd7f44e07c8f0eccf9` | 非祖先，merge-base `e18040d` | 合入 |
| `fix/cred-install-rewrite-rebase2-20261218` | `6141fcfe9ceecf8d6e52dd627101a47bc05319e2` | 非祖先，merge-base `e18040d` | 合入 |
| `fix/dash-v3-pool-20261218` | `b0a706672db7203f3da344106eb3a7f3e6bce196` | **已是 beta 祖先** | no-op，如实报，不重复合 |

## 合批结果

逐个 `git merge --no-ff --no-edit origin/<branch>`；无冲突，无跳过（dash 为 no-op）。

| 源支 | 合并后 HEAD | 结果 |
|---|---|---|
| `fix/deploy-canary-gate-v2-20261218` | `5a72bd103470ee6876c3e5b3000f5a25c68973b8` | 干净合入 |
| `fix/cred-install-rewrite-rebase2-20261218` | `2c866ce8ce0ed5dc9d7604a8ca55eb706ff83099` | 干净合入 |
| `fix/dash-v3-pool-20261218` | `2c866ce8ce0ed5dc9d7604a8ca55eb706ff83099` | no-op（已在 beta） |

合后本分支对三支 `git merge-base --is-ancestor origin/<branch> HEAD` 均为 OK。

## FAIL_TO_PASS（先红后绿，原文脱敏）

在 beta 基线 worktree（`/tmp/lane-merge-batch-ac/beta-baseline`，detached `b726996`）叠加源支的验收测试文件后运行：

- Python：`python3 deploy/test_deploy_canary_gate.py CanaryGateTest.test_missing_insteadof_auto_injected_once_and_verified_with_real_git CanaryGateTest.test_no_auto_inject_flag_keeps_missing_rewrite_read_only_fail`
  - 红：`Ran 2 tests ... FAILED (failures=1, errors=1)`；失败原文含 `AssertionError: 1 != 0` 且 `'insteadof': {'ok': False, 'reason': 'insteadOf missing/unreadable (git config exit=1)'}`；另一条为 `--no-insteadof-auto-inject` 未识别导致 `SystemExit: 2`。
- Go：`go test -count=1 -run 'TestRefreshInstallsDefaultRemoteRewriteWithoutBrokerURL|TestDoctorBrokerRemoteCheckDefaultsWithoutURL|TestRunInstallWithoutBrokerURLInstallsDefaultRewrite' ./internal/credtools ./internal/credgate`
  - 红（旧代码缺新符号，构建失败）：`undefined: DefaultBrokerURL`（`internal/credtools/githelper_remote_test.go:373`、`internal/credtools/install_remote_test.go:236`、`internal/credgate/gate_remote_test.go:56`），两包均 `FAIL ... [build failed]`。
- 合后绿：同一 Go 命令两包 `ok`；Python 全量 `Ran 19 tests ... OK`。

## PASS_TO_PASS（真跑）

| 命令 | 结果 |
|---|---|
| `go test -count=1 ./internal/credtools ./internal/credgate ./internal/dash ./cmd/bridge` | 全 PASS：`8.771s / 0.794s / 18.867s / 39.328s` |
| `go build ./...` | PASS，exit 0 |

UNKNOWN 未当 PASS：canary 的 UNKNOWN 态明确按 unknown 处理，不计通过。

## 冒烟（用户令）

| 模块 | 确切命令 | 结果原文（脱敏） |
|---|---|---|
| canary gate 脚本（Python，真跑脚本三态） | `python3 deploy/test_deploy_canary_gate.py` | rc=0，`Ran 19 tests in 13.556s` / `OK`；输出含真实 gate 运行的 `[deploy-canary] UNKNOWN stop no-advance no-rollback ...`、`[deploy-canary] DB db record ok` 等 pass/fail/unknown 路径 |
| cred install CLI（真执行 + 消费者核验） | `go build -o $T/bridge ./cmd/bridge && HOME=$T GIT_CONFIG_NOSYSTEM=1 $T/bridge cred install -dir $T/bin` | install rc=0，`CRED-INSTALL-OK dir=$T/bin bridge=$T/bridge`；消费者 `git config --global --get-regexp 'url\..*\.insteadof'` rc=0 见到 broker rewrite，`git ls-remote --get-url https://github.com/stickland1101/bridge.git` → `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`，`credential.helper` → `!cred-git-helper` |
| dash（本批 no-op） | `go test -count=1 ./internal/dash` | `ok ... 18.867s`；因该支已是 beta 祖先、本批未改 dash，未另做启动探活 |

## 推送与合入后删源分支

- 单次 push：`beta` 与本 lane 分支一起普通快进推送，不推 `main`。推送前再次 `ls-remote` 核 `beta` 仍为 `b726996`。最终远端头与删除结果以 `lane_notify done` 回执为准（本记录为推送前落盘）。
- 源支删除仅对本次实际合入且合后为远端 beta 祖先的 `fix/deploy-canary-gate-v2-20261218`、`fix/cred-install-rewrite-rebase2-20261218` 各尝试一次；`fix/dash-v3-pool-20261218` 为 no-op 不删。403/拒绝如实上报，不重试、不放宽权限。
- 不动 `main`、`beta` 之外的他人分支，不改控制面文件/配置，不重启不部署。

## 新问题

1. 共享 `/work/bridge` 为 shallow clone（`grafted`，`shallow=true`），在共享 checkout 上做 merge-base/祖先判定不可靠。本 lane 已用隔离 full clone 规避；建议后续 lane 统一先确认 `--is-shallow-repository=false` 或使用 `--filter=blob:none` 的完整历史 clone。
2. Go 的 FAIL_TO_PASS 在旧代码上只能到编译红（测试引用修复新增的 `DefaultBrokerURL`），不是行为断言红；行为红由 Python 用例覆盖。合并后两者均转绿，未发现产品缺陷。
