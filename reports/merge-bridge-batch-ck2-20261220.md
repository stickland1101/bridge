# Bridge merge lane CK2 结算（6748 merge-CI + 6743 cleanup18 -> beta）

- Lane：`fix/merge-bridge-batch-ck2-20261220`；Trace：`c4c39753`
- Marker：`MERGE-BRIDGE-CK2-DONE`
- 目标：核对 `6748`（merge-CI）与 `6743`（cleanup18）的结算分支头/冒烟节；祖先核实后合入 `beta` 并仅 push 一次；合后关键包冒烟；源支删除尝试。
- 隔离目录：`/work/bridge-ck2-c4c39753`；会话临时目录：`/tmp/lane-merge-bridge-batch-ck2-c4c39753`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；未匿名直连 GitHub，凭据未入日志/报告）

## 1. Gate0

- 宿主为租约环境；主机名 `8707715dd1d0` 为 12 位 hex，未单独作为沙箱证明。
- `/work/bridge` 是 git 仓；`origin` 为 broker URL。
- `git config --get-regexp insteadOf`：`github.com` / `git@github.com:` / `cnb.cool` -> broker。
- `df -h /work`：可用约 `98G`，>= 20G。
- 隔离 clone 使用唯一后缀，未使用共享 checkout。
- 迁移续跑：上一 CK turn 因网关错误发生会话迁移，旧隔离目录 `/work/bridge-ck-9f1414b7` 已无 `.git`，旧本地 merge 未推送（当时远端 `beta` 仍为 `17148e8`）。本 lane 在新隔离目录重新核验并合并，未假设旧工作存在。

## 2. 结算支核对

| Lane | 分支 | ls-remote 分支头 | 结算报告 | 冒烟节 | 相对 `beta` |
|---|---|---|---|---|---|
| 6748 merge-CI | `fix/merge-bridge-batch-ci-20261220` | `c095c1d34eeba8305cb14449dcfe2c4bbd90d540` | `reports/merge-bridge-batch-ci-20261220.md` | 有：§4 在目标头 `bd1c827` 真构建/关键包/真实 dash 启动，原文 `冒烟综合判定：**PASS**` | 独有 3 提交 |
| 6743 cleanup18 | `fix/branch-cleanup-batch18-20261219` | `2b21921e62af49029c4ce01a5cce5ebbc43187b4` | `reports/branch-cleanup-batch18-20261219.md` | 有：`go test ./internal/branchcleanup ./cmd/bridge -count=1` PASS；`CGO_ENABLED=0 go build ./cmd/bridge` PASS | 独有 1 提交 |

- 两个分支头与 `ls-remote` 实测一致；合前 `beta` 头 `17148e8adae9401371179cb706938e4e5fc28322`。
- 报告内记录的历史 tip（`febb07a`、`d8dbf4c`、`bd1c827`）经 `git merge-base --is-ancestor` 核实均为当前 `beta` 祖先（rc=0）。
- 两个源支均非 `beta` 祖先（rc=1，待合）；均无缺失冒烟节。

## 3. 合并

```bash
git checkout -B beta origin/beta          # 17148e8
git merge --no-ff --no-edit -m "merge(beta): batch CK2 6748 fix/merge-bridge-batch-ci-20261220 (MERGE-BRIDGE-CK2)" origin/fix/merge-bridge-batch-ci-20261220
git merge --no-ff --no-edit -m "merge(beta): batch CK2 6743 fix/branch-cleanup-batch18-20261219 (MERGE-BRIDGE-CK2)" origin/fix/branch-cleanup-batch18-20261219
```

- 结果：两次均 `Merge made by the 'ort' strategy.`，无冲突；`MERGE_CI_RC=0`（HEAD `220d282`），`MERGE_CLEANUP18_RC=0`。
- 合后目标头：`9b88019eb44abd44dfe45ad48d80814cc2b1c4cc`。

## 4. 合后冒烟（目标头 `9b88019`，真构建/关键包/真启动）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | 无错误输出，`BUILD_RC=0` | PASS |
| 关键包测试 | `go test ./internal/sched ./internal/router ./internal/preflight ./internal/dash ./internal/branchcleanup ./cmd/bridge -count=1` | `ok .../internal/sched 5.308s`；`ok .../internal/router 7.721s`；`ok .../internal/preflight 22.681s`；`ok .../internal/dash 14.127s`；`ok .../internal/branchcleanup 0.720s`；`ok .../cmd/bridge 45.892s`；`TEST_FULL_RC=0` | PASS |
| dash 真启动 | `go build -o $T/bin/bridge ./cmd/bridge` 后：`HOME=$T/smoke-dash/home $T/bin/bridge dash -listen 127.0.0.1:$PORT -interval 1 -history 5 -procs 0 -agents=false -config $T/smoke-dash/backends.json`；`curl -sS -o $T/smoke-dash/state.json -w '%{http_code}' "http://127.0.0.1:$PORT/api/state?full=1"` | 启动日志：`bridge dash 已启动: http://127.0.0.1:55295/  采集 1s · 历史 5 点 · 认证 关闭（仅回环）`；`SMOKE_DASH port=55295 http=200`；状态 JSON `rev=4 backends=[]`；`kill` 后 `dash_wait_rc=0`，`RESIDUAL=no` | PASS |

冒烟综合判定：**PASS**。本批为纯报告合并，无 Go 模块修改，仍在合后目标头真跑构建、全包关键测试与真实 dash 启动/接口。

## 5. 仅 push beta 一次

```text
$ git ls-remote origin refs/heads/beta   # push 前
17148e8adae9401371179cb706938e4e5fc28322  refs/heads/beta
$ git push origin beta:beta
   17148e8..9b88019  beta -> beta
PUSH_RC=0
$ git ls-remote origin refs/heads/beta   # push 后
9b88019eb44abd44dfe45ad48d80814cc2b1c4cc  refs/heads/beta
```

只成功推 `beta` 一次，未 force，未推 `main`。（首次尝试因环境注入的过期 extraheader 返回 403，远端未变；改用 credential helper 后成功。）

## 6. 源支删除尝试

```text
$ git push origin --delete fix/merge-bridge-batch-ci-20261220
 - [deleted]         fix/merge-bridge-batch-ci-20261220
DELETE_RC=0 ; ls-remote verify_count=0
$ git push origin --delete fix/branch-cleanup-batch18-20261219
 - [deleted]         fix/branch-cleanup-batch18-20261219
DELETE_RC=0 ; ls-remote verify_count=0
```

403 清单：无（两条均删除成功，未使用 `--force`/`-f`/`+refspec`）。

## 7. 新问题

- 环境注入的 `http.<broker>.extraheader` Bearer 已过期，导致 push/ls-remote 返回 403；改用 `cred-git-helper`（`git -c http.<broker>.extraheader= ...`）后恢复正常。影响：会把可用 broker 误判为 blocked。建议 executor 刷新或移除过期 header，优先使用 credential helper。无阻塞新问题。
- 会话迁移导致上一 CK 隔离目录的未推送 merge 丢失；本 lane 已在远端无副作用的前提下重做。

## 8. 结论

- `beta` 目标头：`9b88019eb44abd44dfe45ad48d80814cc2b1c4cc`（已 push 并 `ls-remote` 自核）
- 6748、6743 结算支已合入并删除
- 本报告支：`fix/merge-bridge-batch-ck2-20261220`

`MERGE-BRIDGE-CK2-DONE`
