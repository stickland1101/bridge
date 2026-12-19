# Bridge merge lane CO 结算（6784 merge-CM 结算支 -> beta）

- Lane：`fix/merge-bridge-batch-co-20261220`；Trace：`58c34358`
- Marker：`MERGE-BRIDGE-CO-DONE`
- 任务：核对 `6784`（merge-CM 结算分支头/冒烟节）；缺冒烟则不合。`6789` merge-CN 在飞，不重复合 `6777`/`6776`；`6792` cleanup22 在飞，不重复处理。祖先核实后合入 `beta` 并仅 push 一次；合后关键包测试与真实启动冒烟；源支删除尝试。
- 隔离目录：`/work/bridge-co-20261220-58c34358`（唯一后缀，未使用共享 checkout）
- 会话临时目录：`/tmp/bridge-20261220-58c34358`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；未匿名直连 GitHub，凭据未入日志/报告）

## 0. Gate0

| 项 | 结果 |
|---|---|
| 宿主/租约 | 租约凭据经 `BRIDGE_CRED_*` 注入（值不回显）；hostname `1852ebd533b9` 为 12 位 hex，仅记录，不单独作为沙箱证明 |
| `/work/bridge` | PASS：git 仓（本地为 depth-1 shallow，未对其 `--unshallow`/全量比对；改用 broker 隔离 clone） |
| remote | PASS：origin 为 broker URL（见上） |
| insteadOf | PASS：`https://github.com/`、`git@github.com:` -> `https://code.stickland.top/v1/cred/v1/git/git/github/`；`cnb.cool` 同形 |
| 磁盘 | PASS：overlay 108G，可用约 107G（>=20G） |
| 凭据 | 由 capability broker/credential helper 提供；未读取或回显 token |

## 1. 结算支核对（ls-remote 为准）

| 任务 | Lane/分支 | ls-remote 分支头 | 结算报告 | 冒烟节 | 相对 `beta` |
|---|---|---|---|---|---|
| `6784` merge-CM | `fix/merge-bridge-batch-cm-20261220` | `8d3a1ebaa9b12013496db4dc8aea63f85df8ff10` | `reports/merge-bridge-batch-cm-20261220.md` | 有：§4 在目标头 `2282616` 真构建/关键包/真实 dash 启动，原文 `冒烟综合判定：**PASS**` | 结算提交独有 1（父 `2282616`）；合前非 `beta` 祖先（rc=1） |

- 分支头与 `ls-remote` 实测一致；合前 `beta` 头 `c55223f8145d18e0565e19257f49369a6be7af45`。
- 报告记录的已合入头 `9b88019eb44abd44dfe45ad48d80814cc2b1c4cc` 经 `git merge-base --is-ancestor` 核实为当前 `beta` 祖先（rc=0）；其 merge 提交 `2282616` 亦为 `beta` 祖先（rc=0）；结算提交 `8d3a1eb` 尚非祖先（rc=1，待合）。
- 与 `beta` 的差异仅 `reports/merge-bridge-batch-cm-20261220.md`（82 行新增）；`beta` 中无同名报告文件；`git merge-tree --write-tree` rc=0，结果树 `3e753245bb1930b43710123a667fe49e2a5fef93`，无冲突。
- 冒烟节存在且为 PASS，满足合并前置条件。

排除项（在飞，未合并、未删除）：

- `6789` merge-CN：`fix/merge-bridge-batch-cn-20261220` 头 `6c4f4c6`；`6777`/`6776` 已在 `beta`（`56c068a`/`c55223f`），未重复合入。
- `6792` cleanup22：`fix/branch-cleanup-batch22-20261220` 头 `2b8447e`，保持原样。

## 2. 合并记录

```text
BASE_BETA=c55223f8145d18e0565e19257f49369a6be7af45
git checkout -B fix/merge-bridge-batch-co-20261220 origin/beta
git merge --no-ff --no-edit -m "merge(beta): batch CO 6784 fix/merge-bridge-batch-cm-20261220 (MERGE-BRIDGE-CO)" origin/fix/merge-bridge-batch-cm-20261220
Merge made by the 'ort' strategy.
 reports/merge-bridge-batch-cm-20261220.md | 82 +++++++++++++++++++++++++++++++
 1 file changed, 82 insertions(+)
MERGE_RC=0
合后目标头：dd277fabc7c96e8b6213401204410c9a9a79fc02
```

无冲突、无强解。

## 3. 合后冒烟（目标头 `dd277fa`，真构建/关键包/真启动）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | 依赖下载日志后无错误输出，`BUILD_RC=0` | PASS |
| 关键包测试 | `env -u BRIDGE_SESSION_TMP go test ./internal/sched ./internal/router ./internal/preflight ./internal/dash ./internal/branchcleanup ./cmd/bridge -count=1` | `ok .../internal/sched 3.672s`；`ok .../internal/router 7.733s`；`ok .../internal/preflight 22.910s`；`ok .../internal/dash 19.889s`；`ok .../internal/branchcleanup 0.474s`；`ok .../cmd/bridge 46.287s`；`TEST_RC=0` | PASS |
| dash 真启动/接口 | `go build -o $T/bin/bridge ./cmd/bridge` 后：`HOME=$T/home $T/bin/bridge dash -listen 127.0.0.1:$PORT -interval 1 -history 5 -procs 0 -agents=false -config $T/backends.json`；`curl .../healthz`；`curl .../api/state?full=1` | 启动日志：`bridge dash 已启动: http://127.0.0.1:55763/  采集 1s · 历史 5 点 · 认证 关闭（仅回环）`；`SMOKE_DASH port=55763 healthz_http=200 state_http=200`；state JSON `rev=1`、`backends=[]`；`dash_kill_rc=0`，`RESIDUAL=no` | PASS |

冒烟综合判定：**PASS**。本批为纯报告合并，无 Go 模块修改，仍在合后目标头真跑构建、关键包测试与真实 dash 启动/接口。

## 4. 仅 push beta 一次

```text
$ git ls-remote origin refs/heads/beta   # push 前
c55223f8145d18e0565e19257f49369a6be7af45  refs/heads/beta
$ git push origin HEAD:beta
   c55223f..dd277fa  HEAD -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta   # push 后
dd277fabc7c96e8b6213401204410c9a9a79fc02  refs/heads/beta
```

只成功推 `beta` 一次，未 force，未推 `main`。

## 5. 源支删除尝试与结果

```text
$ git push origin --delete fix/merge-bridge-batch-cm-20261220
 - [deleted]         fix/merge-bridge-batch-cm-20261220
DELETE_CM_RC=0
$ git ls-remote --heads origin refs/heads/fix/merge-bridge-batch-cm-20261220 | wc -l
0
```

403 清单：无。未使用 `--force`/`-f`/`+refspec`。在飞分支未删除：CN `6c4f4c6`、cleanup22 `2b8447e`。

## 6. 新问题

- broker 首次全量隔离 clone 遇瞬时 522：现象为 `The requested URL returned error: 522`；证据为同命令退避重试后 clone 成功（17M）且后续 `ls-remote`/push 正常；影响是若不重试会把可用 broker 误判为 blocked；建议 executor 保持 522/5xx 退避重试策略。无阻塞新问题。

## 7. 结论

- `beta` 目标头：`dd277fabc7c96e8b6213401204410c9a9a79fc02`（已 push 一次并 `ls-remote` 自核）
- `6784` 的 merge-CM 结算支已合入并删除；`6789` merge-CN 与 `6792` cleanup22 在飞事项未重复处理
- 本报告支：`fix/merge-bridge-batch-co-20261220`（已结算，待合）

`MERGE-BRIDGE-CO-DONE`
