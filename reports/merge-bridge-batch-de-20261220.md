# Bridge merge lane DE 结算（DB / canary 批次核验 -> beta）

- Lane：`fix/merge-bridge-batch-de-20261220`；Marker：`MERGE-BRIDGE-DE-DONE`
- 任务：ls-remote 核 `fix/merge-bridge-batch-db-20261220`（6932 结算）、`fix/spawn-canary-20261220-426434b`（6942 canary 报告）与 `fix/spawn-fatal-alltypes-failover-20261220`（6900，若存在）头/祖先，干净则合入 beta 只 push 一次；本报告推本分支。
- 隔离目录：`/work/bridge-merge-de1133`（唯一后缀，独立 clone，未共享 checkout）
- 会话临时目录：`/tmp/merge-de1133.mYM69D`（`TMPDIR`/`GOCACHE`/`HOME` 冒烟用均落此；未写共享工作树）
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（既有 insteadOf broker rewrite；未匿名直连、未输出凭据）
- 日期：2026-12-20（UTC）

## 1. Gate0

| 项 | 证据 | 判定 |
|---|---|---|
| 落点 | `hostname`=`de3778cb8c04`（12 位 hex 仅作记录，不单独证明沙箱；本会话由租约宿主提供隔离工作区） | PASS |
| `/work` | `/work` 存在且可用；仓库 `/work/bridge`（`rev-parse --is-inside-work-tree`=true） | PASS |
| 磁盘 | `df -h /work`：overlay 108G，可用 107G（>=20G） | PASS |
| insteadOf | `git config --get-regexp insteadOf`：github/cnb 的 https 与 ssh -> `code.stickland.top` broker；origin 亦为 broker URL | PASS |

Gate0 PASS；无 BLOCKED，未走绕行 clone。

## 2. 合前核验（ls-remote 快照）

```text
e85d07e360487c1444aae5983e87e86f90e0c1f3  refs/heads/beta
d2856822ca70acaf3af39d63cb06b749b09bf07b  refs/heads/fix/merge-bridge-batch-db-20261220
5a3c1567d9d8e231751071b245c3275a19f54244  refs/heads/fix/spawn-canary-20261220-426434b
426434bc2fdb547e970fec41e57c817d85afdb2d  refs/heads/main
```

`fix/spawn-fatal-alltypes-failover-20261220`：`git ls-remote origin 'refs/heads/*alltypes*'` 返回 0 行（rc=0），本地亦无同名 ref -> **MISSING，按任务跳过报告**（未虚构冒烟节）。

| 源支 | 头 | 与 beta 关系 | 独有内容（`beta...src`） | 冲突预判 | 结论 |
|---|---|---|---|---|---|
| `fix/merge-bridge-batch-db-20261220`（6932 结算） | `d285682` | 非祖先，领先 beta 2 个提交 | 1 文件 +94：仅 `reports/merge-bridge-batch-db-20261220.md` | `git merge-tree --write-tree` rc=0 | **合入** |
| `fix/spawn-canary-20261220-426434b`（6942 canary 报告） | `5a3c156` | 非祖先，领先 beta 5 个提交（历史含 `origin/main` 的 merge 提交 `426434b`） | 6 文件 +1123：`cmd/acp-remote/main.go`(+129)、`cmd/acp-remote/spawn_breaker.go`(+364，新建)、2 份报告、1 个 acceptance 脚本、1 个 fixture | `git merge-tree --write-tree` rc=0 | **合入** |
| `fix/spawn-fatal-alltypes-failover-20261220`（6900） | — | 不存在 | — | — | **跳过（missing）** |

beta 基线：`e85d07e360487c1444aae5983e87e86f90e0c1f3`；`main` 未作为分支合入（beta/main merge-base=`b2ae06c`）。canary 源支自身历史含 main 的 merge 提交，属源支既有历史，按任务只合该 fix 分支。

## 3. 合入

```text
$ git merge --no-edit origin/fix/merge-bridge-batch-db-20261220
Merge made by the 'ort' strategy.
 reports/merge-bridge-batch-db-20261220.md | 94 ++++++++++++++++++++++++++++++++
MERGE_DB_RC=0
合后头：057382eff6b05788177be129c2ea183e5716b7bb

$ git merge --no-edit origin/fix/spawn-canary-20261220-426434b
Merge made by the 'ort' strategy.
 cmd/acp-remote/main.go                   | 129 ++++++++
 cmd/acp-remote/spawn_breaker.go          | 364 +++++++++++++++++++++
 reports/spawn-canary-20261220-426434b.md |  55 ++++
 reports/spawn-fatal-failover-all-20261220.md | 208 ++++++++++++++
 scripts/acceptance-spawn-fatal-failover-all-20261220.sh | 50 +++
 scripts/acceptance/spawn-fatal-failover-all-20261220/spawn503_fixture_test.go.fixture | 317 +++++
MERGE_CANARY_RC=0
合后头：13eb23e42c4fc2939f3b360a9bc5f1573e56cfd5
```

两次均无冲突、无 `--no-verify`；本 clone 本地身份为 `bridge-lane-de <lane-de@local>`（仅隔离仓配置）。

## 4. 冒烟（目标头 `13eb23e`，真构建/真启动/真 GET）

| 模块/项 | 确切命令 | 结果原文（脱敏，含 rc） | 判定 |
|---|---|---|---|
| 真构建（全包） | `GOCACHE=<iso-tmp>/gocache go build ./...` | 依赖经 GOPROXY 下载后完成；`BUILD_ALL_RC=0`（real 3m25.6s） | PASS |
| 真构建（dash 二进制） | `go build -trimpath -o <iso-tmp>/bin/bridge ./cmd/bridge` | `BUILD_BIN_RC=0`；产物 28,665,939 bytes | PASS |
| dash 真启动 | `HOME=<iso-tmp>/home <bin> dash -listen 127.0.0.1:18765 -interval 60`（回环，无认证） | 日志：`bridge dash 已启动: http://127.0.0.1:18765/  采集 60s · 历史 90 点 · 认证 关闭（仅回环）` | PASS |
| GET 存活 | `curl -sS -m 5 http://127.0.0.1:18765/healthz` | `{"ok":true}`；`HEALTHZ_HTTP=200` | PASS |
| GET 首页 | `curl -sS -m 5 -o root.html -w '%{http_code} %{size_download}' http://127.0.0.1:18765/` | `ROOT_HTTP=200 bytes=247445` | PASS |
| GET 状态 API | `curl -sS -m 10 -o state.json -w '%{http_code} %{size_download}' http://127.0.0.1:18765/api/state` | `STATE_HTTP=200 bytes=23884` | PASS |
| 进程收尾 | 我们 GET 后 `kill <pid>` | `DASH_EXIT=143`（SIGTERM，主动停止，非崩溃） | PASS |
| 相关测试 | `go test ./cmd/acp-remote -count=1 -timeout 180s` | `TEST_RC=1`；唯一失败 `--- FAIL: TestEnvPairsForSessionTmpFallback`（原因：会话环境 `TMPDIR`/`BRIDGE_SESSION_TMP` 已设，测试期望回退到 `/tmp`） | 既有环境依赖失败（非本批） |
| 同测试（清环境） | `env -u TMPDIR -u BRIDGE_SESSION_TMP go test ./cmd/acp-remote -run '^TestEnvPairsForSessionTmpFallback$' -count=1` | `PASS`；`ok ... 0.013s`；`CLEANENV_RC=0` | PASS |
| 同测试（基线 `e85d07e`，同环境） | 在隔离 worktree 运行同命令 | 同样 `FAIL`（相同 `TMPDIR=...` 回显）；`BASE_AMBIENT_RC=1` | 基线同失败（既有） |

冒烟综判：**PASS**（真构建 + dash 真启动 + 三个 GET 全 200）。`cmd/acp-remote` 整包唯一失败项是环境变量导致的既有测试失败，基线 `e85d07e` 在相同环境下同样失败，清环境下通过；非本批合入引入。

## 5. push 与源支删除

beta 只 push 一次：

```text
$ git push origin beta
   e85d07e..13eb23e  beta -> beta
PUSH_BETA_RC=0
$ git ls-remote origin refs/heads/beta
13eb23e42c4fc2939f3b360a9bc5f1573e56cfd5  refs/heads/beta
```

源支删除尝试（合入后逐支一次，不重试）：

| 源支 | 命令 | rc | 结果原文 | 事后 ls-remote |
|---|---|---|---|---|
| `fix/merge-bridge-batch-db-20261220` | `git push origin --delete fix/merge-bridge-batch-db-20261220` | 0 | ` - [deleted]         fix/merge-bridge-batch-db-20261220` | 0 行 |
| `fix/spawn-canary-20261220-426434b` | `git push origin --delete fix/spawn-canary-20261220-426434b` | 0 | ` - [deleted]         fix/spawn-canary-20261220-426434b` | 0 行 |

无 403；清理清单为空（已合入的两支均已删除）。`fix/spawn-fatal-alltypes-failover-20261220` 不存在，无可删。

## 6. 新问题

- 既有环境依赖测试：`TestEnvPairsForSessionTmpFallback` 在 `TMPDIR`/`BRIDGE_SESSION_TMP` 已设时失败，基线 `e85d07e` 同样失败，清环境通过；与本批合入无关，建议测试内显式隔离这两个变量。
- 审计观察：`fix/spawn-canary-20261220-426434b` 的历史含 `origin/main` merge 提交 `426434b`，本次按任务只合该 fix 分支（未直接合 `main`）；内容增量仅上表 6 文件，若策略要求 beta 历史不得含 main 提交，需后续评估。

`MERGE-BRIDGE-DE-DONE`
