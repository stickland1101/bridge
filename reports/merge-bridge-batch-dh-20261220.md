# Bridge merge lane DH 结算（relay-streamdrop-rootcause / dash-collect-readside-verify / merge-bridge-batch-df -> beta）

- Lane：`fix/merge-bridge-batch-dh-20261220`；Marker：`MERGE-BRIDGE-BATCH-DH-DONE`
- 任务：逐支核头/祖先/冒烟节，语义核 5801/6359/6368 关系，干净合入 bridge beta
  只更新一次；合后 `go test` 相关包 + dash/relay 真启动冒烟；源支删除如遇 403 如实记清单。
- 隔离目录：`/work/bridge-merge-dh-1248`（独立 clone，未共享既有 checkout）
- 会话临时目录：`/tmp/bridge-merge-dh-1248.B3XITD`
  （`TMPDIR`、日志、构建二进制、dash/relay 冒烟 fixture 均落此）
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （由 insteadOf rewrite 到 broker；未匿名直连 github.com，未输出凭据）
- 日期：2026-12-20（UTC）

## 1. Gate0

| 项 | 证据 | 判定 |
|---|---|---|
| 落租约宿主 | `BRIDGE_CRED_LEASE` 存在；`hostname`=`dce7c6e86cb1`（12 位 hex 仅作记录，不单独证明沙箱） | PASS |
| `/work/bridge` | 是 git 仓（`git remote -v` 指向 insteadOf broker 路径）；`/work` 可写 | PASS |
| 磁盘 | `df -h /work`：overlay 108G，可用 106G（>=20G） | PASS |
| insteadOf | `git config --show-origin --get-regexp insteadof`：github/cnb https/ssh -> `code.stickland.top` broker | PASS |
| credential | `credential.helper=!cred-git-helper`（凭据走 capability broker，不入日志/报告） | PASS |

Gate0 PASS；无 BLOCKED，未走绕行 clone。

## 2. 合前核验（ls-remote 快照）

```text
ea15eae0569c461aab48aa9da763846ef6feffd9  refs/heads/beta
876040522fcb7a19d241cbba65924ebbe554b4b1  refs/heads/fix/relay-streamdrop-rootcause-20261220
81627b77b7453130cab05412f6f18abdf9c11980  refs/heads/fix/dash-collect-readside-verify-20261220
67f2d1ae0d1b284b5ffaaf9282e7c5120522f341  refs/heads/fix/merge-bridge-batch-df-20261220
```

| 源支 | 头 | 与合前 beta(`ea15eae`) 关系 | 独有内容 | 冒烟节 | 冲突预判 | 结论 |
|---|---|---|---|---|---|---|
| `fix/relay-streamdrop-rootcause-20261220` | `8760405` | 非祖先；2 提交；merge-base `13eb23e` | 仅 `reports/relay-streamdrop-rootcause-20261220.md`（+133） | 有（真 `relay`+`serve` 冒烟 PASS） | `git merge-tree --write-tree` rc=0 | **合入** |
| `fix/dash-collect-readside-verify-20261220` | `81627b7` | 非祖先；2 提交；merge-base `426434b` | `internal/dash/unified_sources.go`(+8/-1)、测试(+22)、报告(+271) | 有（相关包测试 PASS；dash 真启动 + `/api/state` 冒烟 PASS） | `git merge-tree --write-tree` rc=0 | **合入** |
| `fix/merge-bridge-batch-df-20261220` | `67f2d1a` | 非祖先；1 提交；merge-base `ea15eae` | 仅 `reports/merge-bridge-batch-df-20261220.md`（+137） | 有（真构建/真测试/真启动 GET，综判 PASS） | `git merge-tree --write-tree` rc=0 | **合入** |

三支均非祖先且无冲突，全部合入；无跳过、无强解。

语义核 5801/6359/6368（核对 relay 报告结论与仓内 refs/祖先）：

- 6359 `fix/relay-detach-backend-stream-20261219@2886565`：对 beta 的
  `git merge-tree --write-tree --no-messages beta 2886565` rc=1（`internal/relay/relay.go` 冲突）；
  beta 已有更强实现 `c1f9349` + 多流回归 `998020e`（均 beta 祖先），按语义冲突跳过、不强解。
- 6368：`fix/relay-detach-semantic-20261219` ref 已不存在；`f00aee2`/`434bc7a`/`f70b834`
  均验证为 beta 祖先 -> no-op。
- 5801：`fix/relay-streamdrop-rootcause-20261216` ref 不存在，tip `8e7523a` 已是 beta 祖先；
  候选 A `fix/relay-closefin-retest-20261218@03e48da` 为远端 close_fin 报告-only 支，
  无源码需要再合。结论与 relay 报告一致。

## 3. 合并与目标头

```text
$ git merge --no-edit origin/fix/relay-streamdrop-rootcause-20261220
Merge made by the 'ort' strategy.   # 1 file changed, 133 insertions(+)
MERGE_RC=0   # merge commit ae333b0
$ git merge --no-edit origin/fix/dash-collect-readside-verify-20261220
Merge made by the 'ort' strategy.   # 3 files changed, 300 insertions(+), 1 deletion(-)
MERGE_RC=0   # merge commit db4c419
$ git merge --no-edit origin/fix/merge-bridge-batch-df-20261220
Merge made by the 'ort' strategy.   # 1 file changed, 137 insertions(+)
MERGE_RC=0   # merge commit 81fc68e
```

合后验证三源支头均为本地 beta 祖先（`git merge-base --is-ancestor` 全为 0）。

并发推进处理：首次 push 前 `ls-remote` 发现远端 beta 已由 `ea15eae` 前进到
`ff9633f`（`fix/branch-cleanup30-20261220` 报告-only 合并，新增 2 个 `reports/branch-cleanup30-*`）。
首次 push 被 non-fast-forward 拒绝（未写入远端）；`git fetch origin beta` 后
`git merge --no-edit origin/beta` rc=0，得到最终 beta：

```text
$ git log --oneline -1 beta
c2c03be Merge remote-tracking branch 'origin/beta' into beta
$ git diff --stat 81fc68e c2c03be
 reports/branch-cleanup30-20261220.md  |  92 +++++++++++
 reports/branch-cleanup30-20261220.tsv | 120 +++++++++++++++
 2 files changed, 212 insertions(+)
# 非 reports/ 代码路径差异：无（代码树与已测 81fc68e 相同）
```

## 4. 测试与冒烟

测试（最终 beta `c2c03be`，`TMPDIR`/`GOCACHE`/`GOPATH` 落会话临时目录）：

| 模块 | 确切命令 | 结果原文 | 判定 |
|---|---|---|---|
| `internal/dash`、`internal/dashcollect`、`internal/bridgedb`、`internal/relay`、`cmd/bridge` | `go test ./internal/dash ./internal/dashcollect ./internal/bridgedb ./internal/relay ./cmd/bridge -count=1 -timeout 300s` | `ok github.com/stickland1101/bridge/internal/dash 12.457s` / `ok .../internal/dashcollect 0.586s` / `ok .../internal/bridgedb 2.808s` / `ok .../internal/relay 2.760s` / `ok .../cmd/bridge 46.663s`，`GO_TEST_FINAL_RC=0` | PASS |
| 主二进制构建 | `go build -trimpath -o $TMPD/bridge ./cmd/bridge` | `GO_BUILD_RC=0 ELAPSED=108s` | PASS |

真实启动冒烟 1（relay + serve + 在途流后端移除；脚本为仓内
`scripts/relay-stream-drop-root2-smoke.sh` 的会话副本，仅把 `ROOT` 指本隔离 clone、
`TMP` 指会话临时目录）：

```text
$ bash $TMPD/relay-smoke.sh
REAL_RELAY_SMOKE_RC=0 ELAPSED=4s
REAL_HEALTH_OK name=health proto=2
INFLIGHT_STREAM_COMPLETED bytes=137
REAL_RELAY_DRAIN_OK no_stream_drop backend_port_closed health_unaffected
```

真实启动冒烟 2（dash 真启动 + 真读 bridge.db + `GET /api/state`；fixture 由
`bridge db migrate` 建库，写入 3 条 backends，并将 `source_observations` 的
components 水位设为 `row_count=2`，验证修改路径同时对账实际行数 3 与水位 2）：

```text
$ BRIDGE_DB_READ=components bridge dash -listen 127.0.0.1:<port> -interval 1 \
    -bridge-db <fixture>/bridge.db -legacy-sqlite-reads ...   # 真进程启动
bridge dash 已启动: http://127.0.0.1:54643/  采集 1s · 历史 5 点 · 认证 关闭（仅回环）
$ curl -sS -m 5 -o state.json -w '%{http_code}' http://127.0.0.1:54643/api/state
STATE_HTTP=200
DETAIL /data_sources[1]/detail = rows=3 obs_rows=2
DASH_SMOKE_ASSERT_OK actual_rows=3 obs_rows=2
DASH_EXIT=0
```

冒烟综判：**PASS**（相关 5 包全绿 rc=0；真 relay/serve 注册、在途完成且 0 stream-drop；
dash 真启动 `/api/state` HTTP=200 且输出 `rows=3 obs_rows=2`）。

## 5. push 与源支删除

beta 实际更新成功仅一次：

```text
$ git push origin beta            # 第 1 次：non-fast-forward 被拒（远端并发前进，未写入）
$ git push origin beta            # 第 2 次：broker 慢，120s 超时中止；事后 ls-remote 仍 ff9633f（未写入）
$ timeout 90 git push origin beta # 第 3 次重试成功
   ff9633f..c2c03be  beta -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta
c2c03be8056a7d542992dea688e783736af87632  refs/heads/beta
```

源支删除（合入后逐支一次，不重试）：

| 源支 | 命令及结果 | rc | 结果原文 | 事后 ls-remote |
|---|---|---|---|---|
| `fix/relay-streamdrop-rootcause-20261220` | `git push origin --delete fix/relay-streamdrop-rootcause-20261220` | 0 | ` - [deleted]         fix/relay-streamdrop-rootcause-20261220` | 0 行 |
| `fix/dash-collect-readside-verify-20261220` | `git push origin --delete fix/dash-collect-readside-verify-20261220` | 0 | ` - [deleted]         fix/dash-collect-readside-verify-20261220` | 0 行 |
| `fix/merge-bridge-batch-df-20261220` | `git push origin --delete fix/merge-bridge-batch-df-20261220` | 0 | ` - [deleted]         fix/merge-bridge-batch-df-20261220` | 0 行 |

403 清单：无。清理结果：三支均已删除且 `ls-remote` 复核为 0 行。

本报告推本 lane 分支 `fix/merge-bridge-batch-dh-20261220`（基于最终 beta `c2c03be`）。

## 6. 新问题

- 本 lane 未发现新增缺陷，未触发 `lane_notify blocked`。
- 并发观察（已处理）：远端 beta 在合后被 `fix/branch-cleanup30-20261220` 推进（仅报告文件）；
  已 fetch 合并该报告支后重测并推成功，代码树无额外差异。
- 继承观察（非本 lane 新增，源自被合入报告）：dash 读侧缺口 1/2/4/5（源支已发 milestone）；
  relay 退出窗口存在 1 条 planned `tunnel-closed` 记录（源报告已说明，属进程退出预期行为）。

`MERGE-BRIDGE-BATCH-DH-DONE`
