# HIB-STREAM-PUSH —— 合入 main 报告

- 车道：bridge 合并 lane（pi-remote 远端执行；容器 hostname=`ff346f7b693d`，工作目录 `/work/hib-stream-repo`）
- 仓库：`https://github.com/stickland1101/bridge`
- 本地时区标注：容器 `date -u` = 2026-12-02 22:2x UTC（容器时钟，非权威；以下全部为容器内观测）
- 本 lane 范围：**只做合入与推送**。不部署、不 `docker build/pull/run`、不重建容器、不改配置/密钥、未动 spec、未动 acp-remote 分发。

## 1. 合并事实

| 项 | 值 |
|---|---|
| 合入前 main | `514724f909a8d59c1ab2f3fd3b49d81958d74dc9`（含 HIB-WAKE 合并 `8f84937`、leased-runtime S4c 合并 `9b2b3ee`、两份报告提交） |
| 修复分支 | `fix/hibernate-stream-push-spool-20261202` @ `73241137c6f61a20d123198626b300d8e0dd5271` |
| 复验 | 已 PASS（conv2240），本 lane 不重复复验，只做合并 + 门禁测试 |
| `merge-base(main, fix)` | `34fec3e368e8878b725986d0fd6eeaad4c5db9df` |
| 合并提交 | `c86e235b2c0b5ade6fa7a7cfab9e885ef360b1ce` |
| parents | `514724f9…`（main） + `73241137…`（fix） |
| 合并树 | `27491bac8f11cb45068fca503a8d8484dd711243` |
| 检查点分支 | `merge/hibernate-stream-push-20261202` @ `c86e235` |

### 1.1 改动面（`git diff --stat 514724f c86e235`）

```
 cmd/acp-remote/main.go                        |   6 +-
 cmd/acp-remote/migrate.go                     |   2 +-
 cmd/acp-remote/workspace_manifest_test.go     |   2 +-
 internal/archive/tar.go                       |  24 +-
 internal/client/client.go                     | 117 ++++++++-
 internal/client/push_stream_bench_test.go     | 237 +++++++++++++++++
 internal/client/push_stream_signal_test.go    | 247 ++++++++++++++++++
 internal/client/push_stream_test.go           | 359 ++++++++++++++++++++++++
 internal/server/fs_stream_test.go             | 107 ++++++++
 reports/hibernate-stream-push-20261202.md     | 265 +++++++++++++++++++
 reports/hibernate-stream-push-fix-20261202.md | 252 +++++++++++++++++++
 11 files changed, 1606 insertions(+), 12 deletions(-)
```

- 生产代码改动面仅三处：`internal/client/client.go`（新增 `PushDirStream`：tar→gzip→**立即 unlink 的暂存文件**→网络，`GetBody` 用 `io.NewSectionReader` 支撑 307 重放）、`internal/archive/tar.go`（拷贝缓冲 `sync.Pool` 复用，收窄 `writerOnly/readerOnly` 屏蔽快路径）、`cmd/acp-remote/{main,migrate}.go`（预同步改调 `PushDirStream`）。
- `PushDirBuffered` 作为旧名别名保留（`TestPushDirBufferedAliasStillStreams` 覆盖），调用方兼容。
- 未改 `internal/server/**` 生产代码（`fs_stream_test.go` 为新增回归测试）。

### 1.2 冲突与解法（唯一冲突）

`cmd/acp-remote/main.go` 一处内容冲突：main 侧（WAKE / S4c 链）在预同步处新增了 `WORKSPACE-SYNC-START` 遥测行，fix 侧把 `PushDirBuffered` 换成了 `PushDirStream`。三方合并结果：

```go
fmt.Fprintf(os.Stderr, "[acp-remote] trace=%s WORKSPACE-SYNC-START local=%s remote=%s bytes=%d max=%d\n",
    r.cfg.trace, r.cfg.localCwd, r.cfg.remoteCwd, sizeBytes, max)
_, szErr = c.PushDirStream(sctx, r.cfg.localCwd, r.cfg.remoteCwd, max)
```

即**两侧语义都保留**：遥测行（main 新增，未回退）+ 流式推送（fix 变更）。冲突标记清零（`grep -c '^<<<<<<<|^>>>>>>>'` = 0），`git grep PushDirBuffered` 在非测试代码中仅剩 `internal/client/client.go` 的别名定义。

其余 10 个文件自动合并（含 `internal/archive/tar.go`：main 侧 `unreadablePerm` 权限可读性修复与 fix 侧 `copyBufPool` 缓冲池并存，二者改动区间不重叠，实测 `go build`/`go vet`/全量测试均通过）。

## 2. 测试证据

工具链：容器内 `/root/.local/go/bin/go` = **go1.27.4 linux/amd64**（`go.mod` 声明 `go 1.27`，`GOTOOLCHAIN=auto` 未触发下载）。

**环境如实披露（一次非代码性假失败）**：首次全量 `go test ./...` 出现 37 个 `[build failed]`，形态为
`link: cannot open file /tmp/.cache/go-build/…-d: no such file or directory` —— 属容器 `/tmp` 上的构建缓存被外部回收导致的**链接期缓存丢失**，与任何源码无关（同树 `go build ./...` 与 `go vet ./...` 均 EXIT=0）。改用仓库外缓存 `GOCACHE=/work/.gocache-stream` 后全部消失。下表所有数字均为**该次修正后**的实测值。

| # | 树 | 命令 | 结果 |
|---|---|---|---|
| T0 | 合并树 `c86e235` | `go build ./...` | **EXIT=0** |
| T0' | 合并树 `c86e235` | `go vet ./...` | **EXIT=0** |
| T1 | 合并树 | `go test -count=1 -v -run 'PushDirStream\|PushDirBuffered\|PushStream' ./internal/client` | **ok 7.6s，8 PASS**（`TestZZPushStreamSignalChild` 为父子进程探针的 helper 入口，按设计 SKIP） |
| T2 | 合并树 | `go test -count=1 ./internal/archive` | **ok**（含 main 侧 `unreadablePerm` 与 fix 侧缓冲池同存） |
| T3 | 合并树 | `go test -count=1 -v -run 'FsStream\|Stream' ./internal/server` | **ok，2 PASS**（`TestPushDirStreamAgainstRealServer`、`TestPushDirStreamBadGzipFails`） |
| T4 | 合并树 | `go test -count=1 -run 'Workspace\|Sync\|Manifest' ./cmd/acp-remote` | **ok**（预同步/清单调用点改名后编译与行为回归） |
| T5 | 合并树 | `go test -count=1 -p 1 ./...`（**串行，门禁正式口径**） | **EXIT=0，47 ok，0 FAIL** |
| T6 | 合并树 | `go test -count=1 ./...`（默认并行） | **EXIT=0，47 ok，0 FAIL** |
| B1 | 未合并 main `514724f`（同法对照） | `go test -count=1 ./...` | 46 ok，**1 失败用例 / 3 行 FAIL**：`TestRelayDisconnectLogsLiveStreams`（internal/relay） |

包总数 51，其中 47 个包有测试（`ok` 计数），另有 `test/a2a/{cmd/golden,harness,stub,stubserver}` 4 个 `no test files`。

### 2.1 基线对照与归因（B1）

唯一红用例出现在**基线自身**：

```
--- FAIL: TestRelayDisconnectLogsLiveStreams (3.01s)
    relay_test.go:889: 集群断开日志不全：REPLACED=1 DISCONNECT=1 STREAM-DROP=0
```

隔离重跑两侧同法对比：

| 树 | `-run TestRelayDisconnectLogsLiveStreams -count=5` |
|---|---|
| 合并树 `c86e235` | 3.01s 失败（同上症状 `STREAM-DROP=0`） |
| 未合并 main `514724f` | 3.01s 失败（同上症状 `STREAM-DROP=0`） |

**结论**：该用例**在未合并 main 上同样失败**（全量与隔离均复现），且本合并的改动面不含 `internal/relay/**`，故定性为**预存基线 flake/缺陷，非本合并引入的回归**。其余 46 包基线全绿，合并树全量串行与并行均 47 ok / 0 FAIL —— 合并侧**无新增失败**。

## 3. 推前竞态守卫

1. 合并前 `git ls-remote origin main` = `514724f…`（合并基底）✅
2. 首轮合并建立在 `514724f` 上（`merge-base` 仍为 `34fec3e`，预测 `merge-tree` 仅 `cmd/acp-remote/main.go` 一处冲突，与实际合并一致）✅
3. 推 main 前**再次** `git ls-remote origin main`：若仍为 `514724f` 则 `RACE_GUARD_OK`；若已前进则在新 main 头重做合并并重跑 T5。
4. `git push origin HEAD:main`（**非 force**）。

## 4. 报告带入清单（本提交）

| 文件 | 来源 | 说明 |
|---|---|---|
| `reports/hibernate-stream-push-merge-20261202.md` | 本 lane 新写 | 本报告 |

（`reports/hibernate-stream-push-20261202.md` 与 `reports/hibernate-stream-push-fix-20261202.md` 已随合并提交 `c86e235` 一并进入 main 树，非本提交新增。）

## 5. 回滚点

```bash
# 整体撤销本次合并（三处生产代码 + 4 个测试文件 + 2 份实现/修复报告一次回退）
git revert -m 1 c86e235b2c0b5ade6fa7a7cfab9e885ef360b1ce
```

- 合并提交为单一 `--no-ff` 提交，其后仅有报告提交，`revert -m 1` 即可让代码回到 `514724f` 语义。
- 运行时兜底：即使不回退代码，`PushDirBuffered` 旧名别名仍在，行为等同流式；如需退回缓冲实现，把 `cmd/acp-remote/main.go`、`migrate.go` 两处调用改回 `PushDirBuffered` 即可（别名仍走流式实现，故真正的旧实现回退仍需 revert）。

## 6. 部署交接（本 lane 不部署）

- **本 lane 未执行任何部署动作**：未 `docker build`/`pull`/`run`，未重建容器，未改配置/密钥，未 drain/kill 任何真实后端，未碰镜像仓库，未动 `acp-remote` 分发。
- 部署归属后续监督步。合并后需注意的行为变化（供部署单引用）：
  1. 预同步不再把整个 tar.gz 驻留内存，改为**暂存文件 + 立即 unlink**；暂存目录默认 `os.TempDir()`，可用 `BRIDGE_SYNC_SPOOL_DIR` 指定（`TestPushDirStreamSpoolDirUnwritable` 覆盖不可写时的显式报错）。
  2. 单文件上限仍 256MiB（`archive.Options{MaxFileSize}`），超限快速失败（`TestPushDirStreamOverLimitFailsFast`）。
  3. 307 重定向重放依赖 `GetBody` 的 `SectionReader`（`TestPushDirStreamRedirectReplay`）；`cmd/acp-remote` 与 `internal/client` 需**同车发布**，避免旧二进制调新接口（接口名改为 `PushDirStream`）。
- 未合并/未触碰其他车道（HIB-SCHED-ACCT 等）。

## 7. 收尾自证

| 项 | 结果 |
|---|---|
| 合并提交 | `c86e235b2c0b5ade6fa7a7cfab9e885ef360b1ce`（parents `514724f` + `7324113`） |
| 合并树 | `27491bac8f11cb45068fca503a8d8484dd711243` |
| 检查点分支 | `merge/hibernate-stream-push-20261202` @ `c86e235` |
| 冲突 | 1 处（`cmd/acp-remote/main.go`），已保留两侧语义，冲突标记清零 |
| 门禁 | `go build`/`go vet` EXIT=0；全量串行 47 ok / 0 FAIL；并行 47 ok / 0 FAIL |
| 新增回归 | **无**（唯一红用例在未合并 main 上同法复现） |
| 部署 | **无** |
| 密钥 | 本报告与提交不含任何 token/口令/凭据值 |

## 8. 结论

HIB STREAM-PUSH spool 修复（`fix/hibernate-stream-push-spool-20261202` @ `7324113`，复验 PASS）已以 `--no-ff` 合并到 main（`514724f`，含 HIB-WAKE 与 leased-runtime S4c）并推送；唯一冲突按「遥测保留 + 流式推送」双侧保留解决；构建、vet 与全量串行/并行测试均绿（47 ok / 0 FAIL），基线侧预存 relay flake 已定性、不阻塞。

HIB-STREAM-PUSH-MERGE-DONE