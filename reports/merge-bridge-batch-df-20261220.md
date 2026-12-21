# Bridge merge lane DF 结算（merge-DE / cleanup29 / collect-cron-solidify -> beta）

- Lane：`fix/merge-bridge-batch-df-20261220`；Marker：`MERGE-BRIDGE-DF-DONE`
- 任务：核 `fix/merge-bridge-batch-de-20261220`（6944 merge-DE 报告）、
  `fix/branch-cleanup29-20261220`（6946 cleanup29 报告）与
  `fix/collect-cron-solidify-20261220`（6925，若存在）头/祖先/冒烟节，干净则合入 beta
  只 push 一次；合后 `go test` 关键包 + dash/serve 冒烟；本报告推本分支。
- 隔离目录：`/work/bridge-lane-merge-bridge-batch-df-20261220/bridge`
  （唯一后缀，独立 clone，未共享 checkout）
- 会话临时目录：`/tmp/lane-merge-bridge-batch-df-20261220/`
  （`TMPDIR`/`GOCACHE`/`HOME`/`GOPATH`/二进制与日志均落此；未写共享工作树）
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （既有 insteadOf broker rewrite；未匿名直连、未输出凭据）
- 日期：2026-12-20（UTC）

## 1. Gate0

| 项 | 证据 | 判定 |
|---|---|---|
| 落点 | `hostname`=`4200640a3a51`（12 位 hex 仅作记录，不单独证明沙箱）；正面核验 `/work` 存在（`drwxr-xr-x 17 root root`） | PASS |
| `/work` | 存在且可写；本 lane 在其下建独立目录 | PASS |
| 磁盘 | `df -h /work`：overlay 108G，可用 107G（>=20G） | PASS |
| insteadOf | `git config --show-origin --get-regexp insteadof`：github/cnb 的 https 与 ssh -> `code.stickland.top` broker（`file:/tmp/.gitconfig`） | PASS |
| credential | `credential.helper=!cred-git-helper` | PASS |

Gate0 PASS；无 BLOCKED，未走绕行 clone。

## 2. 合前核验（ls-remote 快照）

```text
13eb23e42c4fc2939f3b360a9bc5f1573e56cfd5  refs/heads/beta
eb33d1332779164cc741cba45b6ebd69d3ea51da  refs/heads/fix/merge-bridge-batch-de-20261220
53c8a0673dac8c7f04c9c3d575f7cd5b521cc9ba  refs/heads/fix/branch-cleanup29-20261220
```

`fix/collect-cron-solidify-20261220`：`git ls-remote` 该 ref 返回 0 行（分支已不存在）；
其提交 `c2890f9`（`fix(dash): solidify collect cron and reconcile lease pools`）
已是 beta 祖先（beta 历史含 `e85d07e Merge branch 'fix/collect-cron-solidify-20261220' into beta`）
-> **no-op，入清理清单**。

| 源支 | 头 | 与 beta 关系 | 独有内容（`beta...src`） | 冒烟节 | 冲突预判 | 结论 |
|---|---|---|---|---|---|---|
| `fix/merge-bridge-batch-de-20261220`（6944） | `eb33d13` | 非祖先，领先 1 提交 | 1 文件 +106：仅 `reports/merge-bridge-batch-de-20261220.md` | 有（真构建/真启动/GET，综判 PASS） | `git merge-tree --write-tree` rc=0 | **合入**（fast-forward 13eb23e->eb33d13） |
| `fix/branch-cleanup29-20261220`（6946） | `53c8a06` | 非祖先，领先 1 提交 | 1 文件 +118：仅 `reports/branch-cleanup29-20261220.md` | 有（真实 CLI `bridge branch cleanup`，DELETE_*_RC=0） | `git merge-tree --write-tree` rc=0 | **合入**（merge commit `ea15eae`） |
| `fix/collect-cron-solidify-20261220`（6925） | —（分支不存在；`c2890f9` 已祖先） | 已祖先 | 无（no-op） | 不适用（已合入） | 不适用 | **no-op，入清理清单** |

两支均为纯报告支，冒烟节齐全（无缺冒烟项）；合并无冲突，未强解、未跳过。

## 3. 合并与目标头

```text
$ git checkout beta && git reset --hard origin/beta
beta @ 13eb23e
$ git merge --no-edit origin/fix/merge-bridge-batch-de-20261220
MERGE_DE_RC=0   # fast-forward 13eb23e..eb33d13
$ git merge --no-edit origin/fix/branch-cleanup29-20261220
Merge made by the 'ort' strategy.
MERGE_CLEANUP29_RC=0
```

合并后 beta 头：`ea15eae0569c461aab48aa9da763846ef6feffd9`。

## 4. 冒烟（合后 `ea15eae`，真构建/真测试/真启动）

模块与确切命令/结果原文（`TMPDIR`/`GOCACHE`/`HOME`/`GOPATH` 均落会话临时目录）：

| 模块 | 确切命令 | 结果原文（含 rc） | 判定 |
|---|---|---|---|
| 全仓构建 | `go build ./...`（依赖已缓存后 `GOPROXY=off`） | `BUILD_ALL_RC=0`（real 1m10.909s） | PASS |
| 主二进制构建 | `go build -trimpath -o <iso>/bin/bridge ./cmd/bridge` | `BUILD_BIN_RC=0`（real 6m32.125s） | PASS |
| `internal/dash` | `go test ./internal/dash -count=1 -timeout 300s` | `ok  github.com/stickland1101/bridge/internal/dash  40.951s`（rc=0） | PASS |
| `internal/dashcollect` | `go test ./internal/dashcollect -count=1 -timeout 300s` | `ok  github.com/stickland1101/bridge/internal/dashcollect  0.908s`（rc=0） | PASS |
| `internal/branchcleanup` | `go test ./internal/branchcleanup -count=1 -timeout 300s` | `ok  github.com/stickland1101/bridge/internal/branchcleanup  5.802s`（rc=0） | PASS |
| `internal/lanequeue` | `go test ./internal/lanequeue -count=1 -timeout 300s` | `ok  github.com/stickland1101/bridge/internal/lanequeue  42.839s`（rc=0） | PASS |
| `internal/laneinbox` | `go test ./internal/laneinbox -count=1 -timeout 300s` | `ok  github.com/stickland1101/bridge/internal/laneinbox  0.421s`（rc=0） | PASS |
| `cmd/bridge` | `go test ./cmd/bridge -count=1 -timeout 300s` | `ok  github.com/stickland1101/bridge/cmd/bridge  51.892s`（rc=0） | PASS |

dash 真启动（回环，无认证）：

```text
$ HOME=<iso>/home <bin> dash -listen 127.0.0.1:18765 -interval 60
bridge dash 已启动: http://127.0.0.1:18765/  采集 60s · 历史 90 点 · 认证 关闭（仅回环）
HEALTHZ_HTTP=200  {"ok":true}
ROOT_HTTP=200 bytes=247445
STATE_HTTP=200 bytes=24872
DASH_EXIT=0
```

serve 真启动（本地 relay + serve 注册，隧道存活）：

```text
$ RELAY_TOKEN=... <bin> relay -listen 127.0.0.1:18880 -backend agent=127.0.0.1:19001
relay register listening on 127.0.0.1:18880
$ BRIDGE_TOKEN=... <bin> serve -connect ws://127.0.0.1:18880/v1/tunnel/register -name agent -roots <iso>
reverse: connected name=agent relay=ws://127.0.0.1:18880/v1/tunnel/register mux=v2
REGISTER OK name=agent remote=127.0.0.1:58766 mux=v2 close_fin=true
$ curl -sS -m 5 http://127.0.0.1:19001/healthz
BACKEND_HTTP=404   # 隧道存活，serve 侧无该路由
SERVE_EXIT=0  RELAY_EXIT=0
```

环境说明（非本批代码问题，不计 FAIL）：首次在超长 `TMPDIR` 下跑
`internal/dashcollect` 时，测试的 unix socket 路径超出 Linux 上限，报
`listen unix .../owner.sock: bind: invalid argument`；改用短路径（bind mount 回会话
目录，避免 symlink 路径解析不一致）后同测试通过（见上表）。

冒烟综判：**PASS**（构建 rc=0；6 个关键包全 ok；dash 三个 GET 全 200；serve 注册成功）。

## 5. push 与源支删除

beta 只 push 一次：

```text
$ git push origin beta
   13eb23e..ea15eae  beta -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta
ea15eae0569c461aab48aa9da763846ef6feffd9  refs/heads/beta
```

源支删除尝试（合入后逐支一次，不重试）：

| 源支 | 命令 | rc | 结果原文 | 事后 ls-remote |
|---|---|---|---|---|
| `fix/collect-cron-solidify-20261220` | 先 `ls-remote`（分支不存在） | 0 | 0 行，跳过删除 | 0 行 |
| `fix/merge-bridge-batch-de-20261220` | `git push origin --delete fix/merge-bridge-batch-de-20261220` | 0 | ` - [deleted]         fix/merge-bridge-batch-de-20261220` | 0 行 |
| `fix/branch-cleanup29-20261220` | `git push origin --delete fix/branch-cleanup29-20261220` | 0 | ` - [deleted]         fix/branch-cleanup29-20261220` | 0 行 |

无 403；清理清单为空（no-op 支本已不存在，已合入的两支均已删除）。

本报告推本 lane 分支 `fix/merge-bridge-batch-df-20261220`（基于 beta `ea15eae`）。

## 6. 新问题

无。

`MERGE-BRIDGE-DF-DONE`
