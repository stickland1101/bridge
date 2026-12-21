# HIB-STREAM-PUSH-FIX：流式推送 spool 进程退出残留修复

- 修复 lane（分支-only；不推 main、不部署、不动控制面生产文件）
- 实际落点后端：**pi-remote / Colab 租约**（执行端 `hostname=1af02a6e766b`，cwd `/work/bridge-work`；
  Go 工具链 `/work/go1.27.4/bin/go` = **go1.27.4**，`GOTOOLCHAIN=local`；未在控制面本地执行）
- 被修对象：`feat/hibernate-stream-push-20261202` @ `8aeaa7aa`
- 修复分支：`fix/hibernate-stream-push-spool-20261202`（基于 feat 新建）
- 基线（全量对比用）：`34fec3e368e8878b725986d0fd6eeaad4c5db9df`
- 当前 main（漂移检查）：`5e778a3fe876bd5c21f94d9d540516dfe7919588`（派发时为 `2c837bf`，之后又合入 HIB-GOMEMLIMIT）
- 日期：2026-12-02（UTC）

## 0. 自证

```
$ git ls-remote origin refs/heads/fix/hibernate-stream-push-spool-20261202 refs/heads/main
760bde3412280c231c82cf08842ad72c5bc0d049	refs/heads/fix/hibernate-stream-push-spool-20261202
5e778a3fe876bd5c21f94d9d540516dfe7919588	refs/heads/main

$ git log --oneline 8aeaa7a..HEAD
760bde3 docs(reports): HIB-STREAM-PUSH 实现报告残留语义与修复后一致（D1/D2）
d44bd0a fix(client): body 用 io.NopCloser 保护 fd，307 重定向重放可完整重发
b67c03c test(client): 父子进程探针实证 SIGTERM/SIGKILL 推送中退出 spool 零残留 (D1)
dec325e fix(client): 推送暂存文件 CreateTemp 后立即 unlink，进程退出零残留 (D1)

$ git diff --stat 8aeaa7a HEAD
 internal/client/client.go                  |  30 +++-
 internal/client/push_stream_signal_test.go | 247 +++++++++++++++++++++++++++++
 reports/hibernate-stream-push-20261202.md  |  24 +--
```

变更只碰 `internal/client`（实现 + 新测试）和实现报告；**未改** `cmd/**`、`internal/server/**`、
`internal/archive/**` 生产代码，不动 `data/**`。

工具链口径说明（诚实披露）：上一回合在 `/tmp/go` 解压了 go1.27.4，但本回合开始时执行端
`/tmp` 被重置，`/tmp/go` 退回系统自带 `go1.22.10`；`go.mod` 声明 `go 1.27`，`GOTOOLCHAIN=auto`
自动拉取 **go1.27.0** 跑了一部分中间验证。为满足「go1.27.4」要求，本回合已把 `/tmp/go.tgz`
（`go/VERSION`=`go1.27.4`，sha 校验由官方 tarball 提供）重新解压到稳定路径
`/work/go1.27.4`，并以 `GOROOT=/work/go1.27.4 GOTOOLCHAIN=local` **重跑了全部最终验证**
（§5、§6 数字均为 go1.27.4 实测）。

## 1. 根因与修复

### 1.1 缺陷 D1（阻塞，验证报告 §3.2/§7）

验证报告 D1 实证：`PushDirStream` 只在 `defer os.Remove(path)` 里清理暂存文件；进程在推送中
收到 SIGTERM（租约回收常规信号）或 SIGKILL（不可捕获）时 `defer` 不执行，spool 目录残留
`bridge-push-*.tar.gz`（两种信号各复现 1 个）。

### 1.2 修复（首选 fd 方案，已实证在 Linux 可行）

`CreateTemp` 成功后**立即 `os.Remove(path)` unlink 目录项、只保留打开的 fd**。此后目录里根本
不存在这个名字，进程无论以何种方式退出（正常返回 / SIGTERM / SIGKILL / panic / OOM）都不会
留下名字残留——fd 由内核随进程回收。`defer spool.Close()` 只负责 fd 生命周期，`defer os.Remove(path)`
保留为**幂等兜底**（名字已不存在时返回 ENOENT，被忽略；同时兜住 unlink 失败/非 POSIX 平台的退化语义）。

文件描述符上的一切操作在 unlink 后照常可用（`fstat`/`seek` 不依赖目录项）：

- `spool.Stat()` → fstat，拿 size；
- `spool.Seek(0, io.SeekStart)` → 回绕读游标；
- 上传 body 用 `io.NopCloser(spool)`；
- `GetBody` 用 `io.NewSectionReader(spool, 0, size)`（基于同一 fd 的 **pread**，独立偏移，不扰动主 fd
  读游标），供 307 重定向重放。**不用 `/proc/self/fd/N`**：SectionReader 更简洁、无 procfs 依赖。

关键代码（`internal/client/client.go`）：

| 位置 | 内容 |
|---|---|
| `client.go:891` | `func (c *Client) PushDirStream(...)` |
| `client.go:892` | `spool, err := os.CreateTemp(pushSpoolDir(), "bridge-push-*.tar.gz")` |
| `client.go:900-901` | `path := spool.Name()` → `_ = os.Remove(path)`（**立即 unlink**） |
| `client.go:905-906` | `defer os.Remove(path)`（幂等兜底）→ `defer spool.Close()`（LIFO：先 Close 再 Remove，与注释一致） |
| `client.go:928-930` | `getBody := func() (io.ReadCloser, error) { return io.NopCloser(io.NewSectionReader(spool, 0, size)), nil }` |
| `client.go:931` | `return size, c.putTar(ctx, remoteDir, io.NopCloser(spool), size, getBody)` |

### 1.3 顺带发现并修掉的回归：body 必须包 `io.NopCloser`

改成 fd 后单独跑一个 307 重定向重放探针，发现：若把 `*os.File` 直接当 body，`net/http`
transport 在首发送完后会调用 `req.Body.Close()` → 关掉这个 fd；随后 307 重定向触发 `GetBody`
时 SectionReader 读到 `file already closed`，重放 0 字节。原实现用 `os.Open(path)` 每次开新 fd 才
没暴露此问题。修复：body 传 `io.NopCloser(spool)`（不让 transport 关它），fd 由 `PushDirStream` 的
`defer spool.Close()` 统一关闭。307 重放随即恢复完整重发（见 §2.3 新增 `TestPushDirStreamRedirectReplay`）。

## 2. §3.1 八条清理路径逐条复核（不回归）

对照验证报告 §3.1 表逐条实证（go1.27.4）。修复后所有路径**均无残留**，且路径 8（进程退出）
由 FAIL 转为**零残留**：

| # | 路径 | 修复后行为 | 实证 |
|---|---|---|---|
| 1 | 暂存创建失败 | 同（无文件产生） | `TestPushDirStreamSpoolDirUnwritable` PASS，报错含 `BRIDGE_SYNC_SPOOL_DIR` |
| 2 | 压缩/写盘失败（ENOSPC） | unlink 后无名字；写失败照常报错 | 代码路径 `client.go:908-914`；无名字可残留（结构性保证） |
| 3 | 超限快败 | 0 次 put、spool 空 | 临时探针：`path3 overlimit err=…1024 bytes（写到 994 bytes 时中止） calls=0` + spool 空；`TestPushDirStreamOverLimitFailsFast` PASS |
| 4 | 上传失败/非 200 | 报错、spool 空 | 临时探针：`first 500 err=500 Internal Server Error: boom` + 空；`TestPushDirStreamBadGzipFails` 属 server 包仍 PASS |
| 5 | 连接中断 | 报错带目标路径、spool 空 | `TestPushDirStreamMidUploadFailureCleans` PASS |
| 6 | ctx 取消 | `…: context canceled`、spool 空 | 临时探针：`ctx cancel err=put tar to /work/cancel: … context canceled` + spool 空 |
| 7 | 失败后重试 | 每次独立 CreateTemp+unlink；失败后与成功后均空 | 临时探针：`path4 首次失败后: spool 空`、`path7 重试成功后: spool 空` |
| 8 | **进程退出 SIGTERM/SIGKILL** | **零残留**（名字已 unlink） | `TestPushStreamSignalLeavesNoSpool` PASS（§2.3），负向对照见 §2.2 |
| 9 | 成功路径 | spool 空 | `TestPushDirStreamMatchesLegacyBytes` 末尾断言 PASS |

### 2.2 进程信号探针 + 负向对照（证明测试真能抓 D1）

`internal/client/push_stream_signal_test.go`：

- 父（`go test`）用 `startSlowSink`（`push_stream_signal_test.go:46`）起一个读 4KiB 后挂住不读的
  裸 TCP 对端；子进程（`TestZZPushStreamSignalChild`，`:73`）推 3×4MiB 不可压缩目录，必然阻塞在上传；
  父进程分别发 **SIGTERM** 与 **SIGKILL**，`Wait` 后用 `listSpool`（`:189`）断言 spool 目录零残留。

修复后（go1.27.4）：

```
--- PASS: TestPushStreamSignalLeavesNoSpool/SIGTERM (…)
--- PASS: TestPushStreamSignalLeavesNoSpool/SIGKILL (…)
    push_stream_signal_test.go:187: SIGTERM：子进程退出后 spool 目录零残留
    push_stream_signal_test.go:187: SIGKILL：子进程退出后 spool 目录零残留
```

**负向对照**（临时移除立即 unlink，模拟修复前）：

```
    push_stream_signal_test.go:184: 子进程被 SIGTERM 终止后 spool 目录残留 1 个文件: [bridge-push-3308013498.tar.gz]（D1 未修复）
    push_stream_signal_test.go:184: 子进程被 SIGKILL 终止后 spool 目录残留 1 个文件: [bridge-push-3570973935.tar.gz]（D1 未修复）
--- FAIL: TestPushStreamSignalLeavesNoSpool/SIGTERM
--- FAIL: TestPushStreamSignalLeavesNoSpool/SIGKILL
```

→ 测试确实复现验证报告 D1 的「两种信号各残留 1 个」，修复后转 PASS，非空跑。

### 2.3 新增单元测试

| 用例 | 位置 | 断言 |
|---|---|---|
| `TestPushStreamSignalLeavesNoSpool`（含 SIGTERM/SIGKILL 子用例） | `push_stream_signal_test.go:94` | 父发信号后子进程退出，spool 零残留 |
| `TestZZPushStreamSignalChild` | `push_stream_signal_test.go:73` | 子进程推送入口（非 `BRIDGE_STREAM_SIGNAL_CHILD=1` 时 Skip） |
| `TestPushDirStreamRedirectReplay` | `push_stream_signal_test.go:206` | 307 保方法保 body、重放长度=首发长度、重放后 spool 零残留 |

既有 push_stream 测试全绿（go1.27.4）：

```
--- PASS: TestPushStreamSignalLeavesNoSpool        (3.27s)
--- PASS: TestPushDirStreamRedirectReplay          (0.03s)
--- PASS: TestPushDirStreamMatchesLegacyBytes      (0.03s)   # 字节一致，未回归
--- PASS: TestPushDirStreamAllocBounded            (0.73s)   # 分配量，未回归
--- PASS: TestPushDirStreamOverLimitFailsFast      (0.01s)
--- PASS: TestPushDirStreamMidUploadFailureCleans  (0.10s)
--- PASS: TestPushDirBufferedAliasStillStreams     (0.00s)
--- PASS: TestPushDirStreamSpoolDirUnwritable      (0.00s)
PASS  ok  github.com/stickland1101/bridge/internal/client  4.206s
```

## 3. D2 注释修正

原 `client.go:890-891` 注释「先删名字再关 fd」与 defer LIFO（实际先 `spool.Close()` 再
`os.Remove`）相反。新注释（`client.go:902-904`）明确写：

> 顺序：先 Close（defer 后注册先执行），再 Remove（幂等，无副作用）。

并移除原「先删名字再关 fd」的错误表述。

## 4. 实现报告 §3 / §7.2 矛盾表述修正

`reports/hibernate-stream-push-20261202.md`：原 §3 表格「残留：无（`defer os.Remove` 覆盖所有路径）」与 §7.2
「异常退出（SIGKILL）最多留下一个」自相矛盾。已统一为修复后真实语义：

- §1（数据流）第 4 点：暂存文件 `CreateTemp` 后立即 `unlink`、只保留 fd，任何退出方式零名字残留；
- §1.1 数据流图：`CreateTemp 后立即 unlink，只留 fd` → `defer spool.Close()`；
- §2 失败语义表：ENOSPC / 上传失败「关闭 fd（名字已 unlink）」，新增「进程被信号终止 → 无名字残留」行；
- §3 残留行：改为「`CreateTemp` 后立即 `unlink` …进程任何退出方式都不留 `bridge-push-*.tar.gz`」；
- §7.2：删除「SIGKILL 最多留一个」，改为「任何方式退出都零名字残留（内核回收 fd）」。

## 5. 全量单测（go1.27.4，与基线 34fec3e 同法）

命令：`go test ./... -count=1 -timeout 900s`（`GOROOT=/work/go1.27.4 GOTOOLCHAIN=local`）。

| 分支 | 轮次 | 结果 | 失败用例 |
|---|---|---|---|
| fix | 第 1 轮 | EXIT=1，46 ok / 1 FAIL | `TestLifecycleObservableEndToEnd`（internal/server，4.09s） |
| fix | 第 2 轮 | **EXIT=0，47 ok / 0 FAIL** | — |
| base 34fec3e | 第 1 轮 | **EXIT=0，47 ok / 0 FAIL** | — |

（同一套 go1.27.0 中间轮次里，fix/base 各自的 flaky 也不同：fix 出现过 `TestRelayDisconnectLogsLiveStreams`，
base 出现过 `TestLifecycleObservableEndToEnd`——两项均为验证报告 §5 已定性的环境/时序 flaky。）

失败隔离复跑：

```
$ go test ./internal/server/ -run TestLifecycleObservableEndToEnd -count=3   # fix
ok  github.com/stickland1101/bridge/internal/server  0.255s    (3/3 PASS)
$ go test ./internal/relay/  -run TestRelayDisconnectLogsLiveStreams -count=5 # fix
ok  github.com/stickland1101/bridge/internal/relay   0.023s    (5/5 PASS)
```

归因：`TestLifecycleObservableEndToEnd`（internal/server）与 `TestRelayDisconnectLogsLiveStreams`
（internal/relay）在高负载下偶发，隔离复跑全过；本分支**未改动** `internal/server`/`internal/relay`
任何生产代码与测试（`git diff 8aeaa7a HEAD -- internal/server internal/relay` 为空）。校准后
fix 与 base 干净轮次完全相同（47 ok / 0 FAIL），**失败集差异为空**。

`go vet`（go1.27.4）：

```
$ go vet ./...
VET-RC=0
```

## 6. main 漂移检查（fix vs 当前 main 5e778a3）

```
$ git merge-tree --write-tree --name-only origin/main fix/hibernate-stream-push-spool-20261202
1c504d4b10c433551bae94aff6d27fa0f17d48c6
MERGE-TREE-EXIT=0            # 无冲突文件输出

$ git merge-base origin/main fix/hibernate-stream-push-spool-20261202
34fec3e368e8878b725986d0fd6eeaad4c5db9df
```

真实合并演练（临时 worktree，合并后不提交）：

```
$ git worktree add --detach /tmp/mergetest origin/main && cd /tmp/mergetest
$ git merge --no-commit --no-ff fix/hibernate-stream-push-spool-20261202
Auto-merging internal/client/client.go
Automatic merge went well; stopped before committing as requested
$ go build ./internal/client/      # 0
$ go test ./internal/client/ -count=1
ok  github.com/stickland1101/bridge/internal/client  3.594s
```

main 自 merge-base 后动到的 22 个文件里，与本分支唯一交集是 `internal/client/client.go`，main 侧
在该文件仅 **+1 行**（`Health` 结构体新字段，远离本分支的 880-931 行区域）；合并干净、无语义重叠。

## 7. 部署与回滚（分支-only，未执行）

- 不部署、不推 main。仅推送分支 `fix/hibernate-stream-push-spool-20261202`。
- 协议不变（`POST /v1/fs/put?dest=` + `Content-Type: application/gzip` + 精确 `Content-Length` + 同一
  tar.gz body），执行端无需改动，回滚只需退回控制面二进制。
- 行为变化只有一处内部细节：暂存文件在上传期间不再有可见目录项（`ls` 看不到，`lsof`/`/proc/<pid>/fd`
  可见 `(deleted)`）。若运维脚本按 `bridge-push-*.tar.gz` 目录项做监控/清理，会看不到该文件——
  这是预期的（残留问题正是被消除）。

## 8. 结论

| 项 | 内容 | 判定 |
|---|---|---|
| D1 | SIGTERM/SIGKILL 进程退出 spool 零残留（fd unlink 方案） | **PASS**（探针 PASS + 负向对照复现 FAIL） |
| §3.1 路径 | 8 条清理路径逐条复核无回归 | **PASS** |
| D2 | 注释与 defer LIFO 顺序一致 | **PASS** |
| 报告矛盾 | §3/§7.2 改为修复后真实语义 | **PASS** |
| 新单测 | 父子进程 SIGTERM/SIGKILL 零残留 + 307 重定向重放 | **PASS** |
| 全量单测 | fix/base 干净轮次均 47 ok / 0 FAIL，失败集差异为空 | **PASS** |
| go vet | `go vet ./...` RC=0（go1.27.4） | **PASS** |
| 漂移 | merge-tree 干净 + 真实合并演练 build/test 通过 | **PASS** |

HIB-STREAM-PUSH-FIX-DONE
