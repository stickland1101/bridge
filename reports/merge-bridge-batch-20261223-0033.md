# MERGE-BRIDGE-BATCH-0033-DONE

- Marker: `MERGE-BRIDGE-BATCH-0033-DONE`
- Repo: `bridge`
- Lane/report branch: `fix/merge-bridge-batch-20261223-0033`
- Isolated clone: `/work/bridge-merge0033`（唯一后缀，非共享 checkout）
- Session tmp: `/tmp/bridge-merge0033-9d50f4b6`
- Merge target: `beta`
- Pre-task beta: `970f23d15bb3984fe973e2fcf4a12e643597373c`（与任务给定一致）
- Final pushed beta: `56b735614eb3ab27e960e032761b24c682528693`（ls-remote 实核）
- Merged source: `fix/thinking-xhigh-mapping-20261222@fb8a0ca575688a65740349a53711017a61127144`
- Skipped (conflict): `fix/cred-direct-manifest-window-r2-20261222@4e5c025cf5b7e2098ffc400695617558d70dc508`、`fix/cred-direct-s1-mint-r2-20261222@10491073ef6de4ad2d83e14bb10ed8abe7d47b44`

## Gate0（正面核落点）

- 宿主 `hostname=44cbbd9f5d53`；12 位 hex 未单独作为沙箱证明，隔离由独立 clone/目录/会话 tmp 保证。
- `/work` 存在；`/work/bridge` 为 git 仓（`git rev-parse --is-inside-work-tree` = `true`）。
- `/work/bridge` remote 为 broker URL `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；全局 `insteadOf` 已含 GitHub/CNB → broker rewrite；未匿名直连 github.com 私仓。
- `df -h /work`：overlay 108G，可用 107G（>=20G）。
- 租约环境存在（`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`）；凭据走 capability broker，未入日志/报告/提交。

## 合前逐支核对与冲突预判

`ls-remote` 合前实核：beta `970f23d`、main `b861e52`、三源支头均与任务给定一致。

| 源支 | 远端头 | 相对 beta 独有提交 | 祖先/merge-base | 源支结算/冒烟节 | 冲突预判 | 决定 |
|---|---|---|---|---|---|---|
| `fix/thinking-xhigh-mapping-20261222` | `fb8a0ca575688a65740349a53711017a61127144` | 2（`153fe85`、`fb8a0ca`） | 祖先含于 beta；merge-base `5460d015` | `reports/thinking-xhigh-mapping-20261222.md` 有 marker/测试/冒烟节 | 无冲突，`ort` 自动合并成功 | **已合入** |
| `fix/cred-direct-manifest-window-r2-20261222` | `4e5c025cf5b7e2098ffc400695617558d70dc508` | 2（`55ed213`、`4e5c025`） | 祖先含于 beta；merge-base `5460d015` | `reports/cred-direct-manifest-window-r2-20261222.md` 有 marker/测试/冒烟节 | 冲突：`internal/credbroker/config.go`、`internal/credbroker/server.go` | **跳过并报告**（已 abort，未强合） |
| `fix/cred-direct-s1-mint-r2-20261222` | `10491073ef6de4ad2d83e14bb10ed8abe7d47b44` | 2（`31297bd`、`1049107`） | 祖先含于 beta；merge-base `5460d015` | **无**结算报告/marker/冒烟节（仅 8 个代码/测试/示例文件） | 冲突：`internal/credbroker/config.go`、`internal/credbroker/server.go`、`internal/credtools/githelper.go` | **跳过并报告**（已 abort，未强合） |

冲突证据（实际 `git merge --no-ff --no-edit` 预测后立即 abort）：
- manifest：`config.go` 中 beta 的 `DirectFetch`/`DirectFetchAPIBase` 字段及 `Validate` 块与源支 `ManifestWindow`/`GitHubAPIBase` 字段及校验块同点冲突；`server.go` 中 beta `DirectFetch *DirectFetch` 与源支 `ManifestWindow *ManifestWindow` 字段同点冲突。
- s1-mint-r2：`config.go`/`server.go` 同类 `DirectFetch` 与 `DirectMint` 字段/校验冲突；`internal/credtools/githelper.go` 中 beta direct-fetch helper 改动与源支 direct-mint helper 改动冲突。

## 合并结果（beta）

- 仅合入 `fix/thinking-xhigh-mapping-20261222`：`git merge --no-ff --no-edit origin/fix/thinking-xhigh-mapping-20261222` → merge commit `56b735614eb3ab27e960e032761b24c682528693`。
- 相对合前 beta 的最终代码差仅 4 个文件：`internal/piauth/piauth.go`、`internal/piauth/piauth_test.go`、`internal/piauth/testdata/models_xhigh.json`、`reports/thinking-xhigh-mapping-20261222.md`（+401/-14）。
- 8022 `cred-merge-deploy` 在飞检查：合前/推前 `ls-remote` 与 fetch 后 beta 均仍为 `970f23d`，未动；本地 `origin/beta` 是 HEAD 祖先（FF_OK），未 force、未 rebase、未非 ff 推送。

## 整树 build/vet

| 项 | 确切命令 | rc | 结果原文 |
|---|---|---|---|
| 整树构建 | `GOCACHE=/tmp/bridge-merge0033-9d50f4b6/gocache TMPDIR=/tmp/bridge-merge0033-9d50f4b6 go build ./...` | 0 | 无输出 |
| 整树 vet | `GOCACHE=/tmp/bridge-merge0033-9d50f4b6/gocache TMPDIR=/tmp/bridge-merge0033-9d50f4b6 go vet ./...` | 0 | 无输出 |

## 相关测试

| 模块/目标 | 确切命令 | rc | 结果原文 |
|---|---|---|---|
| piauth 全包 | `TMPDIR=/tmp/bridge-merge0033-9d50f4b6 GOCACHE=/tmp/bridge-merge0033-9d50f4b6/gocache go test ./internal/piauth -count=1` | 0 | `ok github.com/stickland1101/bridge/internal/piauth 0.355s` |
| laneqsink 全包 | `TMPDIR=/tmp/bridge-merge0033-9d50f4b6 GOCACHE=/tmp/bridge-merge0033-9d50f4b6/gocache go test ./internal/laneqsink -count=1` | 0 | `ok github.com/stickland1101/bridge/internal/laneqsink 1.296s` |
| cmd/bridge 定向 | `TMPDIR=/tmp/bridge-merge0033-9d50f4b6 GOCACHE=/tmp/bridge-merge0033-9d50f4b6/gocache go test ./cmd/bridge -run '^TestEnsurePiAuthRepushesChangedContent$' -count=1` | 0 | `ok github.com/stickland1101/bridge/cmd/bridge 0.041s` |
| cmd/acp-remote 定向 | `TMPDIR=/tmp/bridge-merge0033-9d50f4b6 GOCACHE=/tmp/bridge-merge0033-9d50f4b6/gocache go test ./cmd/acp-remote -run '^TestPrepareSessionLoadPushesPiCodeword$' -count=1` | 0 | `ok github.com/stickland1101/bridge/cmd/acp-remote 0.043s` |

## 冒烟节（模块 / 确切命令 / 结果原文，脱敏 rc）

- 模块：`internal/piauth` xhigh 映射 → 真实 `/usr/local/bin/pi --mode rpc` 启动并完成真实 prompt 调用；本地 loopback mock 捕获实际 `reasoning_effort` 线名（非仅单测/build）。
- 临时 Go helper（调用真实 `piauth.SanitizeNoneThinkingLevelMap` 处理 `internal/piauth/testdata/models_xhigh.json`，用后已删除、未入库）：

```sh
TMPDIR=/tmp/bridge-merge0033-9d50f4b6 GOCACHE=/tmp/bridge-merge0033-9d50f4b6/gocache \
  go run ./cmd/smoke-piauth-tmp "$TMPDIR/smoke/agent/models.json"
```
```text
SMOKE_SANITIZE_OK=true CHANGED=true IDEMPOTENT=true PATCHED_BYTES=1362
```

- 真实 pi RPC 冒烟（临时脚本 `/tmp/bridge-merge0033-9d50f4b6/smoke/local_pi_smoke.py`，未入库）：

```sh
cd /work/bridge-merge0033
TMPDIR=/tmp/bridge-merge0033-9d50f4b6 python3 /tmp/bridge-merge0033-9d50f4b6/smoke/local_pi_smoke.py
```
```text
SMOKE_SANITIZE_OK=true
PI_REQUEST_PATH=/v1/chat/completions
PI_REQUEST_REASONING_EFFORT='max'
PI_STATE_THINKING_LEVEL='xhigh'
PI_AVAILABLE_THINKING_LEVELS={"levels": ["minimal", "low", "medium", "high", "xhigh", "max"]}
PI_ASSISTANT_STOP='stop' THINKING='xhigh' TEXT='SMOKE-XHIGH-OK'
PI_RPC_RC=0
SMOKE_LOCAL_PI_PASS=True
SMOKE_LOCAL_RC=0
```
`SMOKE_RC=0`。判定：**PASS**。未合并的 manifest-window / s1-mint-r2 未进入 beta，不产生受影响模块冒烟；无 UNKNOWN 冒充 PASS。

## 推送与源支删除

- beta 只推一次：`git push origin beta:beta` rc=0，原文 `970f23d..56b7356  beta -> beta`。
- 推后 `git ls-remote origin refs/heads/beta` = `56b735614eb3ab27e960e032761b24c682528693`。
- 已合并源支删除尝试：`git push origin --delete fix/thinking-xhigh-mapping-20261222` rc=0，原文 `- [deleted]         fix/thinking-xhigh-mapping-20261222`；删后 `ls-remote` 该 ref 为 0 行。
- **403 清单：无**。
- 跳过未合并的两源支保留未删；`main` 未推；本报告分支单独推送。

## 登记面清单

| 面 | 本批 beta 状态 | 说明 |
|---|---|---|
| registry / migration / schema | 无新增 | 仅合入 thinking 修复，无表/迁移/schema 变更 |
| env | 无新增 | 未新增环境变量；既有优先级不变 |
| config / models.json | Sync 时钳制 | `xhigh -> max`（保留既有 `none -> null`/缺 `off` 补 null），幂等；不改控制面源文件 |
| 消费面 | 已核对 | `piauth.Sync`/`SyncAll` 下发前调用 sanitizer；`laneqsink` xhigh 档位保持可选；真实 pi 线名变为 `max` |
| 双写/凭据面 | 无/未泄露 | 无 shadow/双写；凭据仅走 capability broker |
| manifest-window 登记面（**未合入**） | beta 中不存在 | 若后续合入需登记 `KindGitApp`/`AppID`、`manifest_window`/`github_api_base`、admin conversion 路由、dash 单按钮与 state |
| s1-mint-r2 登记面（**未合入**） | beta 中不存在 | 若后续合入需登记 `direct_mint`/`direct_app_id`/`direct_install_id`/`direct_entry`/`direct_api_base`、`/v1/git/mint` 路由与 githelper direct-mint 分支 |

## 新问题

1. **manifest-window-r2 与 beta DirectFetch 冲突被跳过**：现象 `internal/credbroker/config.go`、`internal/credbroker/server.go` 合并冲突；证据为上述冲突文件与字段；影响是该 cred 源支未进入 beta；建议 rebase 到当前 beta，对账 `DirectFetch` 与 `ManifestWindow` 字段/校验后重提。
2. **s1-mint-r2 与 beta DirectFetch 冲突且缺结算证据被跳过**：现象三文件冲突（`config.go`、`server.go`、`credtools/githelper.go`），且源支无结算报告/marker/冒烟节；证据为分支文件列表与冲突预判；影响是该源支未进入 beta；建议补结算报告与真路径冒烟、rebase 并对账 `DirectMint`/`DirectFetch` 后重提。
3. 无其他新问题。

`MERGE-BRIDGE-BATCH-0033-DONE`
