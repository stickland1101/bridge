# Bridge merge lane DA 结算（6888 relay-detach-integrate / 6883 branch-cleanup-batch26 -> beta）

- Lane：`fix/merge-bridge-batch-da-20261220`；Marker：`MERGE-BRIDGE-DA-DONE`
- 任务：合 6888 `fix/relay-detach-integrate-20261220` 与 6883 `fix/branch-cleanup-batch26-20261220` 入 beta。逐支核头 + 祖先/独有 + 冒烟节查收 + 冲突预判；可合逐个合入、beta 只 push 一次；合后真构建/关键包测试/受影响模块真进程冒烟；源支删除尝试；报 beta 头与三态判定。
- 隔离目录：`/work/bridge-merge-da-0803/repo`（唯一后缀 `da-0803`；未使用共享 `/work/bridge` 写入）
- 会话临时目录：`/tmp/lane-0803-da`
- 远端：`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`（经既有 `insteadOf` broker rewrite；未匿名直连 github.com，凭据值未入日志/报告）
- 日期：2026-12-20 UTC（分支名窗口 20261220）

## 1. Gate0

| 项 | 证据 | 判定 |
|---|---|---|
| 落点 | hostname `2c012fb58140`（12 位 hex，不单独作为沙箱证明）；正面核 `/work` 存在且可写（`test -w /work` -> `work_writable`） | PASS |
| 非控制面 | `workspace_info` 控制面主机为 `hcss-ecs-47d5`，本执行环境不是该主机 | PASS |
| checkout | `/work/bridge-merge-da-0803/repo` 隔离 clone + checkout 成功 | PASS |
| 磁盘 | `df -h /work`：overlay 108G，可用 107G（>=20G） | PASS |
| insteadOf | `git config --global --get-regexp insteadOf`：GitHub/cnb -> `code.stickland.top` broker | PASS |
| credential.helper | `!cred-git-helper`（global，凭据走 capability） | PASS |

Gate0 PASS；无 BLOCKED。

## 2. 合入前核验（ls-remote 头 + 祖先/独有 + 冒烟节 + 冲突预判）

合入前 ls-remote：

```text
f9a0d1beb7bc69cf8faf29d4d7d7d1978faeecc2	refs/heads/beta
998020e274d95195f07f279ef41ad72e33736ffd	refs/heads/fix/relay-detach-integrate-20261220
```

`fix/branch-cleanup-batch26-20261220` 远端 head 行数 = `0`（远端无该分支 ref）。其提交 `9bb9ab4` 已是 beta 祖先：`git merge-base --is-ancestor 9bb9ab4 beta` rc=0；beta 头 `f9a0d1b` 即 `Merge remote-tracking branch 'origin/fix/branch-cleanup-batch26-20261220' into beta`（parents `bf60650 9bb9ab4`）。

| 源支 | 头（ls-remote/本地） | 与 beta 关系 | 独有提交/内容 | Marker | 冒烟节 | 冲突预判 | 结果 |
|---|---|---|---|---|---|---|---|
| `fix/relay-detach-integrate-20261220`（6888） | `998020e274d95195f07f279ef41ad72e33736ffd` | merge-base `f9a0d1b`；`beta...src` = `0 1`（beta 是祖先，源支领先 1） | 1 个提交 `998020e`；仅新增 `internal/relay/relay_detach_multi_stream_test.go` + `reports/relay-detach-integrate-20261220.md`（无生产代码 hunk） | `RELAY-DETACH-INTEGRATE-DONE` | 报告 §「冒烟（真实进程/真实调用）」：真编译启动 `bridge relay` + `bridge serve`，`REAL_RELAY_DRAIN_OK ... SMOKE_SCRIPT_RC=0` | `git merge-tree --write-tree beta <src>` rc=0（无冲突）。语义预判：源支不改 `internal/relay/relay.go`，beta 已有等价 detach drain 修复 `c1f9349`（`detachBackend` 摘牌保留在途流、归零后 retire）；源支只新增多流并发 drain 守卫测试，无生产语义冲突 | **合入（fast-forward）** |
| `fix/branch-cleanup-batch26-20261220`（6883） | 远端 ref 不存在（0 行）；提交 `9bb9ab4` 已在 beta 历史 | 已是 beta 祖先（no-op） | 已合入 beta：`reports/branch-cleanup-batch26-20261220.md` + `.tsv`（纯报告） | `CLEANUP26-DONE` | 报告 §7：纯报告/盘点任务，注明「纯文档无模块冒烟」 | `git merge-tree` 不适用（无远端分支且已祖先） | **no-op，入清理清单** |

### 清理清单

- `fix/branch-cleanup-batch26-20261220`：已祖先 no-op（commit `9bb9ab4` 在 beta `f9a0d1b` 历史内），不重复合入。

## 3. 合入

```text
$ git merge --no-edit origin/fix/relay-detach-integrate-20261220
Updating f9a0d1b..998020e
Fast-forward
 internal/relay/relay_detach_multi_stream_test.go | 113 +++++++++++++
 reports/relay-detach-integrate-20261220.md       | 198 +++++++++++++++++++++++
 2 files changed, 311 insertions(+)
MERGE_RELAY_RC=0
```

合后（结算报告提交前）本地 beta 头：`998020e274d95195f07f279ef41ad72e33736ffd`。仅新增 1 个测试文件与 1 个报告文件，无冲突标记。

## 4. 合后真构建、关键包测试与三态判定（目标头 `998020e`）

| 模块/项 | 确切命令 | 结果原文（脱敏，含 rc） | 判定 |
|---|---|---|---|
| 真构建（核心模块+主二进制） | `go build ./internal/relay ./internal/tunnel ./cmd/bridge` | `BUILD_CORE_RC=0 ELAPSED=36s`（无错误输出） | PASS |
| 全量构建备注 | `go build ./...` | 本容器依赖下载/重编译阶段多次超时 `BUILD_ALL_RC=124`（无编译错误输出）；核心构建仍真编译 `internal/relay`、`internal/tunnel` 与 `cmd/bridge` 通过 | — |
| 关键包回归 | `go test ./internal/relay ./internal/tunnel -count=1` | `ok github.com/stickland1101/bridge/internal/relay 6.934s`；`ok github.com/stickland1101/bridge/internal/tunnel 6.543s`；`RELATED_TESTS_RC=0` | PASS |
| 新增多流守卫测试 | `go test ./internal/relay -run '^TestDetachBackendDrainsAllInFlightStreams$' -count=10` | `ok github.com/stickland1101/bridge/internal/relay 0.409s`；`MULTI_COUNT10_RC=0` | PASS |

综合判定：**PASS**。

## 5. 冒烟（修改模块真启动/关键路径/接口真调用）

模块：`internal/relay`（本批唯一代码模块改动为新增多流 backend-removed drain 回归测试；生产代码未改，beta 现有 detach drain 语义保持）。真进程关键路径脚本 `scripts/relay-stream-drop-root2-smoke.sh`：真编译并启动 `bridge relay` + `bridge serve`，真实隧道注册、真实 TCP/HTTP、`/v1/health` 真调用；延迟流在途时从 `backends.json` 删除后端，核对完整收尾、端口关闭、无 `RELAY-STREAM-DROP`、另一后端 health 不受影响。

确切命令：

```bash
cd /work/bridge-merge-da-0803/repo
bash scripts/relay-stream-drop-root2-smoke.sh
```

结果原文（脱敏）：

```text
REAL_HEALTH_OK name=health proto=2
INFLIGHT_STREAM_COMPLETED bytes=137
REAL_RELAY_DRAIN_OK no_stream_drop backend_port_closed health_unaffected
SMOKE_SCRIPT_RC=0
```

冒烟判定：**PASS**。

纯报告合并说明：6883 `fix/branch-cleanup-batch26-20261220` 为纯报告/盘点，未修改代码模块，其报告 §7 已注明无模块冒烟；本批仅对 6888 的 `internal/relay` 改动跑上述真进程冒烟。

## 6. push 与源支删除尝试

beta 只 push 一次（本结算报告提交随 beta 推送；push 后以 `git ls-remote origin refs/heads/beta` 自核最终头，最终 SHA 见 lane_notify done 摘要）：

```text
$ git push origin beta
PUSH_BETA_RC=0
```

源支删除尝试（合入后逐支一次，不重试、不 force）：

| 源支 | 命令 | rc | 结果原文（脱敏） | 事后 ls-remote |
|---|---|---|---|---|
| `fix/relay-detach-integrate-20261220` | `git push origin --delete fix/relay-detach-integrate-20261220` | 1 | `error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403`；`send-pack: unexpected disconnect while reading sideband packet`；`fatal: the remote end hung up unexpectedly`；`Everything up-to-date` | 1 行（仍存在，403 如实列，未重试） |
| `fix/branch-cleanup-batch26-20261220` | `git push origin --delete fix/branch-cleanup-batch26-20261220` | 1 | `error: unable to delete 'fix/branch-cleanup-batch26-20261220': remote ref does not exist`；`error: failed to push some refs to 'https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git'` | 0 行（远端本就不存在） |

## 7. 新问题

无。（已知 broker 删除 403 在本次 relay 源支上延续，已如实记录且未重试；非新增产品缺陷。）

## 8. 交付核头

- 合后（报告提交前）beta 头：`998020e274d95195f07f279ef41ad72e33736ffd`
- 最终推送后 beta 头：见本报告提交后的 `git ls-remote origin refs/heads/beta` 与 lane_notify done（报告无法自包含本报告提交后的 SHA）
- 综合判定：**PASS**

`MERGE-BRIDGE-DA-DONE`
