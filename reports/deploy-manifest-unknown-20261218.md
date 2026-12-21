# DEPLOY-MANIFEST-UNKNOWN — UNKNOWN schema/precheck 三态一致性核验与验收守卫

- Lane：`fix/deploy-manifest-unknown-20261218`
- Marker：`DEPLOY-MANIFEST-UNKNOWN-DONE`
- 目标仓库：`stickland1101/bridge`
- 隔离目录：`/work/bridge-manifestunk-2203`
- 会话临时目录：`TMPDIR=/tmp/lane-manifestunk`

## 任务口径与约束

- 派发口径：`PLAN manifest schema拒UNKNOWN与三态门冲突`；先失败验收脚本（现网 `UNKNOWN` 被拒），lane 不改变验收语义。
- 验收语义保持原样：schema 接受 `UNKNOWN`；precheck 三态 `PASS rc=0 / FAIL rc=1 / UNKNOWN rc=2`，
  `UNKNOWN` 必须停放（park），既不拒绝为 `FAIL`，也不当作 `PASS`。
- 仅推自有 `fix/deploy-manifest-unknown-20261218` 分支；未推 `main`/`beta`，未删分支。

## Gate0 与隔离环境

- `hostname=52c533a5e6d0`（12 位 hex 不单独证明沙箱）；已配合 `/work` 存在与目标仓库隔离 clone 成功作为正面证据。
- `/work` 存在；`/work/bridge` 为共享 checkout，本轮未修改；隔离 clone：`/work/bridge-manifestunk-2203`。
- `git config --get-regexp insteadOf` 含 GitHub -> `https://code.stickland.top/v1/cred/v1/git/git/github/` broker rewrite；
  `credential.helper` 存在（未打印任何凭据值）。
- `df -h /work`：overlay 108G，可用 `107G`（>=20G）。
- 远端可达与基线祖先核对（`git ls-remote` / `merge-base`）：
  - `origin/beta`：`37b364c290434238fbce668fdea54fafb5844bd0`
  - `origin/fix/deploy-manifest-unknown-20261218` 原远端头：`c6102ea975a757d3bd00a57a500a1255e6884be3`
  - `git merge-base --is-ancestor 9e878cf HEAD` -> `rc=0`（基线含 5866 集成支 `fix/integrate-bridge-batch-b-20261218`）
  - `git merge-base --is-ancestor ccbcf7a HEAD` -> `rc=0`（基线已含 UNKNOWN 修复提交）

## 缺陷与现状

- 原缺陷位于 pre-fix 提交 `8ff66db`：`validateComponent` / config hash 仅允许 64 位 sha256，
  `UNKNOWN` 被 schema 直接拒绝；precheck 也因此返回失败语义而非三态停放。
- 当前 `origin/beta`（`37b364c`）已包含修复 `ccbcf7a`（经 `3234434` 合入）：
  `Validate` 通过 `hashOrUnknown` 接受 `UNKNOWN`；precheck 对 expected `UNKNOWN` 组件/配置返回 `UNKNOWN`，
  CLI 退出码 `0/1/2`。故本轮不改验收语义，只补黑盒验收脚本防回归并记录证据。

## 先失败验收脚本

脚本：`scripts/acceptance-deploy-manifest-unknown.sh`（真实构建并调用 `cmd/deploy-manifest` CLI）。

1. 在 pre-fix `8ff66db` 临时 worktree 上运行（先失败）：

```text
$ TMPDIR=/tmp/lane-manifestunk REPO_ROOT=/tmp/lane-manifestunk/red-8ff66db \
    bash scripts/acceptance-deploy-manifest-unknown.sh
VALIDATE_PASS_RC=0
PRECHECK_PASS_RC=0
VALIDATE_UNKNOWN_RC=1
PRECHECK_UNKNOWN_RC=1
PRECHECK_FAIL_RC=1
FAIL: schema rejected UNKNOWN rc=1: validate: component bridge_image: sha256 must be 64 lowercase hex characters
FAIL: precheck did not park UNKNOWN at rc=2 (rc=1): precheck: component bridge_image: sha256 must be 64 lowercase hex characters
RED_SCRIPT_RC=1
```

2. 在当前 beta 基线（含修复）上运行（后通过）：

```text
$ TMPDIR=/tmp/lane-manifestunk bash scripts/acceptance-deploy-manifest-unknown.sh
VALIDATE_PASS_RC=0
PRECHECK_PASS_RC=0
VALIDATE_UNKNOWN_RC=0
PRECHECK_UNKNOWN_RC=2
PRECHECK_FAIL_RC=1
PASS: schema accepts UNKNOWN; precheck tri-state PASS=0 FAIL=1 UNKNOWN=2 parks UNKNOWN
GREEN_SCRIPT_RC=0
```

## 相关测试

```text
$ go test -count=1 ./internal/deploymanifest ./cmd/deploy-manifest
ok  	github.com/stickland1101/bridge/internal/deploymanifest	0.107s
?   	github.com/stickland1101/bridge/cmd/deploy-manifest	[no test files]
rc=0
```

```text
$ python3 -m unittest deploy/test_deploy_manifest.py deploy/test_manifest_compare.py deploy/test_deploy_atomic.py -v
Ran 37 tests in 16.463s
OK (skipped=1)
rc=0
```

## 冒烟

- 模块：`internal/deploymanifest` + `cmd/deploy-manifest`（真实 `go build` 后执行 CLI 的
  `build` / `validate` / `precheck`，覆盖 PASS、FAIL drift、UNKNOWN schema+precheck）。
- 确切命令：

```text
$ TMPDIR=/tmp/lane-manifestunk bash scripts/acceptance-deploy-manifest-unknown.sh
```

- 结果原文（脱敏）：

```text
VALIDATE_PASS_RC=0
PRECHECK_PASS_RC=0
VALIDATE_UNKNOWN_RC=0
PRECHECK_UNKNOWN_RC=2
PRECHECK_FAIL_RC=1
PASS: schema accepts UNKNOWN; precheck tri-state PASS=0 FAIL=1 UNKNOWN=2 parks UNKNOWN
GREEN_SCRIPT_RC=0
```

- 结论：畸形/缺件 `UNKNOWN` 被 schema 接受且 precheck 停放为 `UNKNOWN`（exit 2），drift 仍为 `FAIL`
  （exit 1），正常为 `PASS`（exit 0）；未泄露 fixture 凭据值。

## 新问题

无阻塞新问题。口径差异记录：任务描述称“现网 UNKNOWN 被拒”，实测当前 beta 基线已含 `ccbcf7a` 修复，
因此红测在 pre-fix `8ff66db` 复现原缺陷，当前基线直接通过；本轮仅补验收脚本与结算报告，不改验收语义。
