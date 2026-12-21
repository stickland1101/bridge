# Bridge merge lane ES 结算（contains-unknown4 / zombie-freeze-audit2 / merge-ER -> beta）

- Lane：`fix/merge-bridge-batch-es-20261221`；Marker：`MERGE-BRIDGE-ES-DONE`
- Repo：`bridge`（`stickland1101/bridge.git`）
- 任务：合已结算 `7314 contains-unknown4` / `7315 zombie-freeze-audit2` / `7319 merge-ER 报告支`。
  先 `ls-remote` 核源支存在（不存在记未推、不空转）；逐支核祖先（已祖先 no-op 入清理清单、不凑数）；
  冲突跳过；合 beta 只 push 一次；合后冒烟；尝试删源支（403 列清单）。
- 隔离目录：`/tmp/mbes-20261221-4d4533a8/bridge`（唯一后缀 `4d4533a8`，独立 clone，未共享 `/work/bridge` checkout）
- 会话临时目录：`/tmp/mbes-20261221-4d4533a8/`（`TMPDIR`/`GOCACHE`/`GOPATH` 均落此；`GOMODCACHE` 复用本机模块缓存）
- 远端：broker `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （`insteadOf` github/cnb rewrite 已存在；`credential.helper=!cred-git-helper`；未匿名克隆私仓、未输出凭据）
- 日期：2026-12-20（UTC）
- 编号说明：`7314`/`7315`/`7319` 是 dispatch 号，不出现在 git 元数据里；下面按任务给出的语义名映射到分支。

## 1. Gate0

| 项 | 证据 | 判定 |
|---|---|---|
| 落点 | `hostname`=`30e3c7086b9f`（12 位 hex，按规则**不单独**作沙箱判据；非 `hcss-ecs-47d5`）；`/work` 存在，`/work/bridge` 是 git worktree（`git rev-parse --show-toplevel` -> `/work/bridge`） | PASS |
| 磁盘 | `df -h /tmp`：overlay 108G，可用 106G（>=20G） | PASS |
| insteadOf | `https://github.com/`、`git@github.com:` -> `https://code.stickland.top/v1/cred/v1/git/git/github/`；cnb 同形 | PASS |
| credential | `credential.helper=!cred-git-helper`（broker capability；未读真实 key） | PASS |
| 隔离 | clone 路径带唯一后缀 `4d4533a8`；会话临时目录 `/tmp/mbes-20261221-4d4533a8` | PASS |

Gate0 PASS，无 BLOCKED、零写门槛未触发。

## 2. 合前核验（ls-remote 快照）

```text
bb464ff7a2bbcb3dbbc9d664ef27e74d7e19ccc6  refs/heads/beta
e28c22559f560b083642ecbbf6163c8a2c0a51b9  refs/heads/fix/contains-unknown4-20261221
7c0966012499a2b391e0b88b5d16339379a9d674  refs/heads/fix/merge-bridge-batch-er-20261221
```

| dispatch | 语义名 | 源支 | 头 | 存在 | 与 beta 祖先关系 | 冲突预判（merge-tree） | 结论 |
|---|---|---|---|---|---|---|---|
| 7314 | contains-unknown4 | `fix/contains-unknown4-20261221` | `e28c225` | 是 | 非祖先（rc=1） | rc=0 | **合入** |
| 7315 | zombie-freeze-audit2 | 未定位 | - | **否** | 不适用 | 不适用 | **未推，不空转** |
| 7319 | merge-ER 报告支 | `fix/merge-bridge-batch-er-20261221` | `7c09660` | 是 | 非祖先（rc=1） | rc=0 | **合入** |

- 7315：`git ls-remote --heads origin | rg -i freeze` 无输出（rc=1）；`zombie` 仅命中 3 个旧支
  （`fix/zombie-close-verify-20261218`、`fix/zombie-session-audit-20261218`、`fix/zombie-session-close-20261218b`），
  没有 `zombie-freeze-audit2`。按任务规则记为**未推/不存在**，未猜支名、未合并、未删除。
- 已祖先 no-op 清理清单：**空（0 支）**；没有把已合支重复计数。
- 冲突跳过：**无**（两支 `merge-tree --write-tree` 均 rc=0）。

## 3. 合并与目标头

```text
$ git checkout -B es-integration origin/beta       # beta @ bb464ff7
$ git merge --no-edit origin/fix/contains-unknown4-20261221
Merge made by the 'ort' strategy.
 reports/contains-unknown4-20261221.md             | 154 ++++++++++++++++++++++
 reports/spawn-rootfix-main-cherrypick-20261221.md | 133 +++++++++++++++++++
 2 files changed, 287 insertions(+)
MERGE_CONTAINS_RC=0
$ git merge --no-edit origin/fix/merge-bridge-batch-er-20261221
Merge made by the 'ort' strategy.
 reports/merge-bridge-batch-er-20261221.md | 128 ++++++++++++++++++++++++++++++
 1 file changed, 128 insertions(+)
MERGE_ER_RC=0
```

合并后头：`4e8dfaa14f7a28ea7c024aae309f864a0c96b60b`。

`git diff --stat bb464ff7 4e8dfaa1` 仅 3 个报告文件、+415 行，**无代码文件变化**：
`contains-unknown4` 基于 `main`，其 `main` 独有提交的代码内容 beta 已具备（merge 只新增报告）；
`merge-ER` 本身是纯报告支。

## 4. 冒烟（合后 `4e8dfaa`，真二进制启动/真接口调用）

模块：`cmd/acp-remote` + `internal/sched`（spawn checkout 探测失败 -> 短路/故障转移）。

确切命令：

```bash
cd /tmp/mbes-20261221-4d4533a8/bridge
TMPDIR=/tmp/mbes-20261221-4d4533a8/tmp GOCACHE=/tmp/mbes-20261221-4d4533a8/gocache \
  GOPATH=/tmp/mbes-20261221-4d4533a8/gopath GOMODCACHE=/tmp/go/pkg/mod \
  bash scripts/smoke-okx-spawn-rootfix2-20261221.sh "$PWD"
```

结果原文（节选）：

```text
== build cmd/acp-remote ==
== run real-binary smoke ==
=== RUN   TestSmokeRealBinaryCheckoutNotReadyFailover
...
zz_acceptance_okx_rootfix2_test.go:507: SMOKE-BINARY-OK checkout_not_ready switched=unicom->colab session=sid-acc-rootfix2 cancelled=0 exit=0
--- PASS: TestSmokeRealBinaryCheckoutNotReadyFailover (0.33s)
PASS
ok  	github.com/stickland1101/bridge/cmd/acp-remote	0.337s
== SMOKE rc=0 ==
```

`SMOKE_RC=0`，冒烟综判：**PASS**。

## 5. push 与源支删除

beta 只 push 一次：

```text
$ git ls-remote origin refs/heads/beta
bb464ff7a2bbcb3dbbc9d664ef27e74d7e19ccc6  refs/heads/beta
$ git push origin HEAD:beta
   bb464ff7..4e8dfaa1  HEAD -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta
4e8dfaa14f7a28ea7c024aae309f864a0c96b60b  refs/heads/beta
```

源支删除尝试（合入后逐支一次，不重试）：

| 源支 | 命令 | rc | 结果原文 | 事后 ls-remote |
|---|---|---|---|---|
| `fix/contains-unknown4-20261221` | `git push origin --delete fix/contains-unknown4-20261221` | 0 | ` - [deleted]           fix/contains-unknown4-20261221` | 0 行 |
| `fix/merge-bridge-batch-er-20261221` | `git push origin --delete fix/merge-bridge-batch-er-20261221` | 0 | ` - [deleted]           fix/merge-bridge-batch-er-20261221` | 0 行 |

403 清单：**空**（两支均删除成功）。7315 无源支可删。

## 6. contains / zombie 结论原文

### contains-unknown4（7314，`reports/contains-unknown4-20261221.md` 末节原文）

```text
- 5800：**UNKNOWN**（无支名/头；bridge 无命中；colab 不可访问）
- 6162：**UNKNOWN**（无支名/头；bridge 无命中；colab 不可访问；`6162` 仅为 tree 子串）
- 无分支被删除，无合并，无代码改动；仅推送本分支 `fix/contains-unknown4-20261221`，不推 `main`/`beta`。
- Marker：`CONTAINS-UNKNOWN4-DONE`
```

（后两行是该报告当时的自述；本轮已把该报告支合入 beta 并删除源支。）

### zombie-freeze-audit2（7315）

无远端分支、无 audit2 报告，**没有 audit2 结论可引**。既有前置审计
`reports/zombie-freeze-audit-20261221.md`（`fix/zombie-freeze-audit-20261221`，已在 beta，batch EJ 合入）
的结论原文如下，**仅作参照，不代表 audit2**：

```text
**不能**用本 lane 可达的证据唯一锁定 01:20 事故的触发源：这里没有执行端/控制面当时的事故日志，也没有 DB 查询通道；本报告不臆造因果。代码审计能确定的是：**至少有三类彼此独立、又能互相掩盖的缺陷，每一类都足以造成“冻结之后不续跑、不结算”**：

| # | 级别 | 结论（代码已证） | 一句话后果 |
| --- | --- | --- | --- |
| F1 | P0 | `attach` 只在 `frozen` 标记为真时 `SIGCONT`；`freeze` 在置位并**解锁之后**才 `SIGSTOP`；`thaw` 不核对内核状态且忽略 `SIGCONT` 错误 | 竞态可留下“attached、进程已 stopped、frozen=false”的永久僵尸；之后每次 resume 都不会再解冻，TTL 回调也因 `att != nil` 跳过 |
| F2 | P0 | 应用层心跳由服务端**读循环**直接写回，绕过 `writeLoop`/输出环；客户端对**任何帧**续期读 deadline；没有“无数据进展上限” | 被停住或卡死的 agent 永远看起来在线：不重连、不迁移、不结算；`close-zombies` 也因“有活连接”跳过 |
| F3 | P1 | 跨进程 resume 凭据只在 acp-remote **进程启动时**按 `BRIDGE_RESUME_SESSION_ID` 加载；`session/load` 里的 sid 来得太晚；普通 resume 不续跑被打断的 turn（`ResumeInterruptedTurn` 只在迁移路径调用） | codeg 重启后 resume 可能只是“冷加载历史”：没有新 turn，也没人给在途 prompt 一个终局 |
| F4 | P1 | `startSessionSync` 跨 `stop()` 持有 `syncMu`；`syncOnce` 持 `runMu`；迁移 push 持 `pullMu` 并用无 deadline 的 `r.ctx`；HTTP client `Timeout: 0` | 一条卡住的流处理就能把会话同步、`session/load` 转发、甚至泵读循环串行拖死 |
```

## 7. 新问题

1. 7315 `zombie-freeze-audit2` 的源支在远端不存在（未推或已删且无记录），本轮无法合并；不阻塞 beta 合并，已按规则不空转。
2. `contains-unknown4` 基于 `main`，而 `main` 与 `beta` 当前已分叉（merge-base `d7847e4`；beta 独有 108、main 独有 4 提交）。本轮 merge 净代码 diff 为 0，只进报告；若后续再合 main 系报告支，仍应逐次核净 diff。

无需要 `lane_notify blocked` 的新阻塞。

## 8. 结算

- 合入 beta：`fix/contains-unknown4-20261221`（7314）、`fix/merge-bridge-batch-er-20261221`（7319）。
- 未推/跳过：7315 `zombie-freeze-audit2`（远端无此支）。
- beta：`bb464ff` -> `4e8dfaa`（只 push 一次）；未 push `main`。
- 源支删除：2/2 成功；403 清单空。
- 本报告推本 lane 分支 `fix/merge-bridge-batch-es-20261221`。

`MERGE-BRIDGE-ES-DONE`
