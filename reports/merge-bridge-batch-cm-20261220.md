# Bridge merge lane CM 结算（6766 merge-CK2 结算支 -> beta）

- Lane：`fix/merge-bridge-batch-cm-20261220`；Trace：`42042f0d`
- Marker：`MERGE-BRIDGE-CM-DONE`
- 目标：核对 `6766`（merge-CK2 结算支）的分支头/冒烟节；祖先核实后合入 `beta` 并仅 push 一次；合后关键包测试与真实启动冒烟；源支删除尝试。`6776`（合 `6764`）在飞，未重复处理。
- 隔离目录：`/work/bridge-cm-20261219T173654Z-31341`；会话临时目录：`/tmp/.pi/agent/sessions/tmp/bridge-cm-smoke.UdceCp`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经 `insteadOf` 指向 broker；未匿名直连 GitHub，凭据未入日志/报告）

## 1. Gate0

- 宿主为租约环境（`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`）；主机名 `60dcc9055a6f` 为 12 位 hex，未单独作为沙箱证明。
- `/work/bridge` 是 git 仓；`origin` 为 broker URL。
- `git config --get-regexp insteadOf`：`github.com` / `git@github.com:` / `cnb.cool` / `git@cnb.cool:` -> broker。
- `df -h /work`：可用约 `107G`，>= 20G。
- 隔离 clone 使用唯一后缀，未使用共享 checkout。

## 2. 结算支核对

| Lane | 分支 | ls-remote 分支头 | 结算报告 | 冒烟节 | 相对 `beta` |
|---|---|---|---|---|---|
| 6766 merge-CK2 | `fix/merge-bridge-batch-ck2-20261220` | `4f32d578e2e414bc4f94afc46c65b53268f2869e` | `reports/merge-bridge-batch-ck2-20261220.md` | 有：§4 在目标头 `9b88019` 真构建/关键包/真实 dash 启动，原文 `冒烟综合判定：**PASS**` | 结算提交独有 1（父 `9b88019`）；合前非 `beta` 祖先（rc=1） |

- 分支头与 `ls-remote` 实测一致；合前 `beta` 头 `0000f962b2ae6491f29de745564005de2ace53e2`。
- 报告记录的已合入头 `9b88019eb44abd44dfe45ad48d80814cc2b1c4cc` 经 `git merge-base --is-ancestor` 核实为当前 `beta` 祖先（rc=0）；结算提交 `4f32d57` 尚非祖先（rc=1，待合）；`beta` 中无同名报告文件。
- 冒烟节存在且为 PASS，满足合并前置条件。
- `6776`（`fix/merge-bridge-batch-cl-20261220`，合 `6764`）在飞：`beta` 已含 `6764` 的 merge `0000f96`，本 lane 未合并、未删除该结算支，避免重复。

## 3. 合并

```bash
git checkout -B beta origin/beta          # 0000f96
git merge --no-ff --no-edit -m "merge(beta): batch CM 6766 fix/merge-bridge-batch-ck2-20261220 (MERGE-BRIDGE-CM)" origin/fix/merge-bridge-batch-ck2-20261220
```

- 结果：`Merge made by the 'ort' strategy.`；`1 file changed, 88 insertions(+)`；无冲突；`MERGE_RC=0`。
- 合后目标头：`2282616af99e666c7e880562d0d7ac147ebb43ce`。

## 4. 合后冒烟（目标头 `2282616`，真构建/关键包/真启动）

| 模块 | 确切命令 | 结果原文（脱敏） | 判定 |
|---|---|---|---|
| 构建 | `go build ./...` | 无错误输出，`BUILD_RC=0` | PASS |
| 关键包测试 | `go test ./internal/sched ./internal/router ./internal/preflight ./internal/dash ./internal/branchcleanup ./cmd/bridge -count=1` | `ok .../internal/sched 3.042s`；`ok .../internal/router 7.620s`；`ok .../internal/preflight 22.425s`；`ok .../internal/dash 13.858s`；`ok .../internal/branchcleanup 0.497s`；`ok .../cmd/bridge 41.659s`；`TEST_FULL_RC=0` | PASS |
| dash 真启动 | `go build -o $T/bin/bridge ./cmd/bridge` 后：`HOME=$T/smoke-dash/home $T/bin/bridge dash -listen 127.0.0.1:$PORT -interval 1 -history 5 -procs 0 -agents=false -config $T/smoke-dash/backends.json`；`curl -sS -o $T/smoke-dash/state.json -w '%{http_code}' "http://127.0.0.1:$PORT/api/state?full=1"` | 启动日志：`bridge dash 已启动: http://127.0.0.1:59607/  采集 1s · 历史 5 点 · 认证 关闭（仅回环）`；`SMOKE_DASH port=59607 http=200`；状态 JSON `rev=1 backends=[]`；`kill` 后 `dash_wait_rc=0`，`RESIDUAL=no` | PASS |

冒烟综合判定：**PASS**。本批为纯报告合并，无 Go 模块修改，仍在合后目标头真跑构建、关键包测试与真实 dash 启动/接口。

## 5. 仅 push beta 一次

```text
$ git ls-remote origin refs/heads/beta   # push 前
0000f962b2ae6491f29de745564005de2ace53e2  refs/heads/beta
$ git push origin beta:beta
   0000f96..2282616  beta -> beta
PUSH_RC=0
$ git ls-remote origin refs/heads/beta   # push 后
2282616af99e666c7e880562d0d7ac147ebb43ce  refs/heads/beta
```

只成功推 `beta` 一次，未 force，未推 `main`。push 前预检 `ls-remote` 首次遇 broker 522，退避重试后恢复；未在 broker 不可用期间执行 push。

## 6. 源支删除尝试

```text
$ git push origin --delete fix/merge-bridge-batch-ck2-20261220
 - [deleted]         fix/merge-bridge-batch-ck2-20261220
DELETE_RC=0 ; ls-remote verify_count=0
```

403 清单：无（删除成功，未使用 `--force`/`-f`/`+refspec`）。

## 7. 新问题

- broker 预检 `ls-remote` 瞬时 522：现象为 `The requested URL returned error: 522`；证据为同一命令退避重试后返回 `RC=0` 且 `beta` 头正常；影响是若不重试会把可用 broker 误判为 blocked；建议 executor 保持 522/5xx 退避重试策略。无阻塞新问题。

## 8. 结论

- `beta` 目标头：`2282616af99e666c7e880562d0d7ac147ebb43ce`（已 push 并 `ls-remote` 自核）
- `6766` 的 CK2 结算支已合入并删除；`6776` 在飞事项未重复处理
- 本报告支：`fix/merge-bridge-batch-cm-20261220`（已结算，待合）

`MERGE-BRIDGE-CM-DONE`
