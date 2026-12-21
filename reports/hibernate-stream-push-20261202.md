# HIB-STREAM-PUSH：PushDirBuffered 流式化（平台期根治）

- 分支：`feat/hibernate-stream-push-20261202`（只推分支，未合 main）
- 基线：bridge `main` @ **34fec3e**（派发时核实；作业期间 main 未前进，仍为 34fec3e）
- 日期：2026-12-02（UTC）
- 范围：`internal/client`（预同步推送）+ `internal/archive`（打包侧拷贝缓冲）+ `cmd/acp-remote` 两处调用点
- 未触碰：GOMEMLIMIT spec（另路）、`sched` 记账、`pump.go` 队列、`-sync-max-mb` 语义

## 0. 结论摘要

1. **平台期的分配源被彻底移除**：`PushDirBuffered` 不再把整个 tar.gz 压进
   `bytes.Buffer`。新实现 `PushDirStream` 走 `tar → gzip → 本地暂存文件 → 网络`，
   压缩结果边写边落盘，用 `Stat` 拿长度，堆占用从「压缩后体积 × 2」降到
   flate 窗口量级。
   P1 口径（148MiB / 2527 文件 → 28.1MiB tar.gz）实测：**旧 66.8MiB/op → 新 2.7MiB/op**，
   整进程峰值 RSS **76.7MiB → 12.6MiB**。
2. **同一条路径上的第二大分配源一并消掉**：`archive.TarGz` 里 `io.Copy(tw, f)`
   因为 `tar.Writer` 实现了 `io.ReaderFrom`，会在**每个文件**新分配一块 32KiB
   拷贝缓冲——2527 文件的工作区每推一次白造 **~80MiB** 垃圾（P1 分配榜第二名
   `io.copyBuffer`）。改用 `sync.Pool` 复用后为 0，且**产出的 gzip 字节流逐字节不变**
   （见 §6.3 的 A/B 校验）。
3. **协议与对端完全兼容**：仍是 `POST /v1/fs/put?dest=…`、`Content-Type: application/gzip`、
   body 仍是同一份 tar.gz；签名覆盖项（method/path/query/bodyHash 为空）不变；
   唯一变化是 **Content-Length 现在一定存在且准确**（旧实现也是，只是靠内存缓冲换来）。
   没有帧、没有分块协议、没有校验和字段——tar.gz 自带 gzip CRC32，语义未动。
4. **失败语义不变差，且更早失败**：超限（`maxBytes`）从「压完整包再比大小」提前到
   压缩过程中立即中止（`limitWriter`），既不先吃满内存，也不把一个注定被拒的包推上去；
   暂存文件 `CreateTemp` 后立即 `unlink`、只保留打开的 fd：进程任何方式退出（成功/
   超限/打包失败/上传失败/ctx 取消/SIGTERM/SIGKILL）都不留名字残留（fd 随进程退出
   由内核回收）。`defer spool.Close()` 仅负责 fd 生命周期，不再是「删文件」的唯一依靠。
   重试策略未改（仍是调用方原有逻辑）。
5. 性能顺带变好：**23.9s → 19.8s/op**（-17%）。原因是旧实现的 `bytes.Buffer`
   翻倍扩容要把已写的 60MiB 反复 memmove，而流式版本是顺序写。

## 1. 改法

### 1.1 数据流

```
旧：walk(读文件) → tar.Writer → gzip.Writer → bytes.Buffer（翻倍扩容，峰值 2×体积）
                                            → bytes.NewReader → HTTP(POST, Content-Length)

新：walk(读文件) → tar.Writer → gzip.Writer → limitWriter(计数/超限快败)
                                            → *os.File（暂存，CreateTemp 后立即 unlink，只留 fd）
                                            → Stat 拿长度 → Seek(0) → HTTP(POST, Content-Length；body=io.NopCloser(fd))
                                            → defer spool.Close()（fd 随进程退出由内核回收，名字已不存在）
```

### 1.2 为什么还要落一次盘

`/v1/fs/put` **必须带准确的 Content-Length**：relay / colab 代理对 chunked 请求体支持
不完整，会把 body 丢掉。`PushDirBuffered` 存在的原因就是它（`PushDir` 走 chunked）。
要既保留 Content-Length 又不整包进内存，只有三条路：

| 方案 | 内存 | CPU | 判定 |
|---|---|---|---|
| A. 两遍压缩（先数长度再上传） | ~1MiB | 2× 压缩 | 压缩是这条路径的主要成本（P1：252s 窗口），翻倍不可接受 |
| B. 暂存文件（本实现） | ~1MiB | 1× 压缩 + 一次本地写读（28MiB 级） | 采用 |
| C. 直连 chunked 流式 | ~1MiB | 1× 压缩 | 违反"relay 不吃 chunked"的既有约束，会退回 P0 故障 |

选 B：暂存文件默认放 `os.TempDir()`，可用 **`BRIDGE_SYNC_SPOOL_DIR`** 覆盖
（控制面 `/tmp` 只读/太小的时候换目录，报错文案里也会提示它）。暂存文件创建失败
**显式报错，不静默退回内存缓冲**——静默退回等于把这个平台期又装回去。

### 1.3 代码位置

| 位置 | 改动 |
|---|---|
| `internal/client/client.go:884` | **新增** `PushDirStream`：流式推送主实现 |
| `internal/client/client.go:833` | `PushDirBuffered` 保留为别名（`Deprecated: use PushDirStream`），签名不变 |
| `internal/client/client.go:844` | 新增 `limitWriter`：计数 + 压缩中超限即停 |
| `internal/client/client.go:861` | 新增 `pushSpoolDir()`：`BRIDGE_SYNC_SPOOL_DIR` 覆盖 |
| `internal/client/client.go:713` | `PutTar` 拆出内部 `putTar(ctx,dest,r,size,getBody)`：`size>0` 时显式置 `ContentLength`，`GetBody` 供重定向重放 |
| `internal/archive/tar.go:68,139` | 32KiB 拷贝缓冲改 `sync.Pool` + `writerOnly/readerOnly` 收窄接口 |
| `cmd/acp-remote/main.go:362,2393` | `workspaceSyncClient` 接口方法与调用点改名 `PushDirStream` |
| `cmd/acp-remote/migrate.go:501` | 迁移路径同样改用 `PushDirStream` |
| `cmd/acp-remote/workspace_manifest_test.go:56` | 测试替身随之改名 |

## 2. 兼容性（逐项核对）

| 维度 | 旧 | 新 | 判定 |
|---|---|---|---|
| 端点 | `POST /v1/fs/put?dest=…` | 同 | 不变 |
| 请求头 | `Content-Type: application/gzip`、HMAC 四件套、`X-Bridge-Sticky` | 同 | 不变 |
| `bodyHash` | 空（服务端对 `/v1/fs/put` 不入签 body） | 同 | 不变 |
| 传输编码 | Content-Length（精确） | Content-Length（精确，来自暂存文件 `Stat`） | 不变，且**断言进单测** |
| body 内容 | `archive.TarGz` 产物 | 同一函数、同一 walk 顺序、同一 `MaxFileSize=256MiB`、同一 gzip 参数 | 逐字节一致（§6.3 实测 sha 相同） |
| 压缩/校验 | gzip（deflate + CRC32 + ISIZE） | 同 | 不变 |
| 分块大小 | 无应用层分块；HTTP 由 transport 按 32KiB 读 body | 同 | 不变 |
| 解包端 | `extractInto` → `ExtractTarGz` | 未改 | 不变 |
| 对端版本 | — | 旧执行端一样能收（协议没变，没有新端点/新头） | 双向兼容 |
| 返回值 | 压缩后字节数 | 同（超限失败时是"中止前已写字节数"，见 §4） | 兼容（调用方只判 error） |
| `-sync-max-mb` | 调用方比未压缩体积 + `PushDirBuffered` 比压缩后体积 | 两道闸都在，**语义不变**（默认 64MB） | 不变 |

## 3. 失败语义

| 场景 | 旧行为 | 新行为 |
|---|---|---|
| 打包读文件失败 | `archive <dir>: …` | 同（文案不变） |
| 压缩后超 `maxBytes` | 压完整包 → 比大小 → 报错，不上传 | 压缩中即中止 → `目录压缩后超过上限 N bytes（写到 M bytes 时中止）` → 不上传 |
| 暂存文件创建失败（`/tmp` 只读/满） | 不发生（用内存） | 显式报错 + 提示 `BRIDGE_SYNC_SPOOL_DIR`；**不**静默退回内存 |
| 暂存写盘失败（ENOSPC） | 不发生 | `archive <dir>: …` + 关闭 fd（名字已 unlink） |
| 上传中途失败（对端断链/500/ctx 取消） | `put tar to <dest>: …` | 同文案 + 关闭 fd（名字已 unlink） |
| 进程被信号终止（SIGTERM/SIGKILL） | 不发生（用内存） | 无名字残留（`CreateTemp` 后已 unlink；fd 由内核回收） |
| 残留 | 无（内存在进程里） | 无：`CreateTemp` 后立即 `unlink` 名字、只保留打开的 fd，进程任何退出方式（正常/SIGTERM/SIGKILL/panic）都不留 `bridge-push-*.tar.gz`；单测逐条断言 + 父子进程信号探针实证（§3.1 路径 8） |

「预同步快败」方向一致：超限与暂存不可用都在**上传前**失败，不会先跑满压缩再被拒。
重试策略（换后端/重建 manifest）**未动**，仍由调用方决定。

## 4. `maxBytes` 的一处口径说明

`PushDirBuffered(maxBytes)` 旧实现的顺序是「压完 → 比 `size > maxBytes` → 报错」。
新实现在压缩过程中判断 `已写 + 下一块 > maxBytes` 即中止，因此：

- 拒绝条件等价（`size > maxBytes` 才拒，等于上限仍放行）；
- 报错里的字节数是**中止点**而不是最终体积（少写一段，正是快败的目的）；
- 返回的 `size` 同义（已写字节数）。

调用方（`maybePushWorkspace` / `forcePushWorkspace`）都只判 `err`，不受影响。
`-sync-max-mb` 的默认值与两道闸的语义未改。

## 5. 单测

新增 `internal/client/push_stream_test.go`：

| 用例 | 断言 |
|---|---|
| `TestPushDirStreamMatchesLegacyBytes` | 同一目录：新旧实现上传的 tar.gz **逐字节相同**（sha256 相等）、体积相等；`Content-Length == size`；**不是 chunked**；解包内容正确；成功后暂存目录为空 |
| `TestPushDirStreamAllocBounded` | 12MiB 不可压缩数据：旧实现分配 37.1MiB（≥2×压缩体积，先验证基准可信），新实现 **1.2MiB**（上限 4MiB），且新旧差 ≥4× —— 分配量数量级断言 |
| `TestPushDirStreamOverLimitFailsFast` | `maxBytes=1KiB`：显式报错、文案含「超过上限」、**零请求**（本地快败）、暂存目录为空 |
| `TestPushDirStreamMidUploadFailureCleans` | 对端读 4KiB 后 hijack+断链：显式报错、错误带目标路径、暂存目录为空 |
| `TestPushDirBufferedAliasStillStreams` | 旧名字仍可用，行为等同流式（Content-Length 存在、非 chunked、gzip 魔数） |
| `TestPushDirStreamSpoolDirUnwritable` | 暂存目录不可用时显式报错并提示 `BRIDGE_SYNC_SPOOL_DIR`（不静默退回内存） |

新增 `internal/server/fs_stream_test.go`（真实 Handler 端到端）：

| 用例 | 断言 |
|---|---|
| `TestPushDirStreamAgainstRealServer` | 真实 `/v1/fs/put`（HMAC 校验 + `extractInto` 的"先解到同级临时目录再搬"）+ 真实 `PushDirStream`：文件内容一致、可执行位保留、重复推送幂等、暂存无残留 |
| `TestPushDirStreamBadGzipFails` | 坏包必须显式失败（不会因为"读到 EOF 即完成"被当空工作区收下） |

### 全量单测

```
$ go test ./...
...
EXIT=0            # 47 个包 ok，0 FAIL
```

基线（同一 clone、`main` @34fec3e、改动前）：

```
$ go test ./...
--- FAIL: TestRelayDisconnectLogsLiveStreams (3.01s)
FAIL	github.com/stickland1101/bridge/internal/relay	3.514s
EXIT=1            # 基线失败数 = 1（relay 断链日志的时序敏感用例）
```

- 基线失败数 **1**，分支上 **0**：该用例是时序敏感的 flaky（与本次改动无交集，
  分支上全量跑了两轮都过）。**分支不比基线差，实际更好。**
- `go vet ./...` 干净；`gofmt -l` 无输出。

## 6. 基准对比（P1 口径：148MiB / 2527 文件）

样本：`internal/client/push_stream_bench_test.go` 的 `benchWorkspace`，
按 P1 口径生成 **148MiB / 2527 文件**（浅目录层次、源码样内容），实际压出
**28.1MiB** tar.gz（5.3:1；P1 真实工作区是 148.0MiB → 31.4MiB ≈ 4.7:1，同量级）。
同一份样本、同一台执行端（Xeon 2.20GHz ×2 vCPU）、同一个 `httptest` 丢弃式对端。

### 6.1 分配量与耗时（`go test -bench . -benchtime 3x -benchmem`）

| 实现 | ns/op | 吞吐 | **B/op** | allocs/op |
|---|---|---|---|---|
| 旧：`PushDirBuffered`（整包内存） | 23.89 s | 6.50 MB/s | **70,026,725（66.8 MiB）** | 41793 |
| 新：`PushDirStream`（流式） | 19.76 s | 7.86 MB/s | **2,843,882（2.71 MiB）** | 41759 |

- 分配量 **-96%**（66.8MiB → 2.71MiB，约 25×）；与 P1 对旧实现的估算（翻倍扩容累计
  ≈63MiB）同一口径，说明基准抓到的正是那条链。
- 新的 2.71MiB/op 里 ≈1MiB 是 flate 窗口/哈希表（压缩本身的硬成本），其余是
  HTTP 传输缓冲与**同进程内**测试对端的拷贝缓冲。P1 报告里"约 63MiB → ~1MiB"
  指的就是"缓冲"这一项，现在是 ~1MiB。
- 耗时反而 **-17%**：旧实现的 `bytes.Buffer` 翻倍扩容要把已写内容反复 memmove。

### 6.2 整进程峰值 RSS（新进程单跑，`VmHWM`）

| 实现 | tar.gz | **VmHWM** | 备注 |
|---|---|---|---|
| 旧：`PushDirBuffered` | 28.1 MiB | **76.7 MiB**（两次 76.3 / 76.7） | 另一轮测得 95.3MiB；P1 生产实测 93.7MiB —— 差异来自 GC 时机（GOGC 默认、未强制 GC） |
| 新：`PushDirStream` | 28.1 MiB | **12.6 MiB** | 两次一致 |

- 平台高度 **-84%**，且**不再呈"平台"形状**：进程全程没有 60MiB 级长期存活缓冲，
  也就没有"推送结束后等一次 GC 才掉下去"的窗口。
- 对照 P1 的 GOMEMLIMIT 路线（§3 表：限 48MiB 时平台高度 47.0MiB、时长 32s）：
  流式化把平台直接从 93MiB 压到 12.6MiB，**不需要任何限值**、不引入 GC 次数代价，
  也不会出现"限值调小 → GC 抖动"的取舍。两条路线不冲突：本路治因，GOMEMLIMIT 是兜底。

### 6.3 `archive` 拷贝缓冲复用：逐字节 A/B 校验

把 `main` 的 `internal/archive/tar.go`（旧）与本分支的（新）编进同一程序，
对同一目录各打一次 tar.gz 比 sha256：

```
148MiB/2527 文件样本：old 3fab659c…e1875f7  29493714 字节
                     new 3fab659c…e1875f7  29493714 字节   identical=true
真实源码树（internal/）：old fe095d30…f2827  858213 字节
                     new fe095d30…f2827  858213 字节   identical=true
```

即：`sync.Pool` + `writerOnly/readerOnly` 只是不再重复分配 32KiB 缓冲，
**写进 tar 的字节流与 gzip 输出完全不变**，对端解包结果与旧实现逐字节一致。

## 7. 部署与回滚

### 7.1 部署

1. 只影响**控制面**（`cmd/acp-remote` 走的 `internal/client`）。执行端二进制可不动：
   协议未变，旧执行端照常收包。
2. 控制面 `/tmp` 需要有「压缩后体积」级别的可用空间（本样本 28MiB；`-sync-max-mb`
   默认 64MB 时上限 64MiB）。不想用 `/tmp` 就设
   `BRIDGE_SYNC_SPOOL_DIR=/var/tmp/bridge-push`（同分区、可写即可）。
3. 灰度建议：先在一台控制面替换 `acp-remote`，观察 `-verbose` 下
   `workspace pushed -> …` 与推送耗时、进程 RSS；再全量。
4. 观测口径：峰值看 `VmHWM`（应落在 ~15MiB 量级，而不是 ~90MiB）；
   若看到 `创建推送暂存文件失败` 说明暂存目录不可用，配 `BRIDGE_SYNC_SPOOL_DIR` 即可。

### 7.2 回滚

- 代码回滚：`git revert` 本分支两个提交（`a1ce458`、`56b6cea` 之后的报告提交），
  或把控制面二进制退回上一个构建。协议没变，**回滚不需要动执行端**。
- 无状态残留：暂存文件在 `CreateTemp` 后**立即 `unlink`**，只保留打开的 fd 上传；
  进程任何方式退出（含 SIGKILL 这类不执行 `defer` 的强杀）都**不留任何**
  `bridge-push-*.tar.gz` 名字残留（内核回收 fd）。修复前「SIGKILL 最多留一个」的旧
  表述已不成立，见 HIB-STREAM-PUSH-FIX。
- 兼容回退开关：`PushDirBuffered` 仍在（别名），任何外部调用方无需改代码即可回滚到
  「调用同一函数」的行为。

## 8. 纪律与自证

- 独占 clone：`/work/hib-stream-push-20261202-20261202-093212`
  （`--filter=tree:0 --sparse --no-checkout`，sparse = `cmd deploy docs internal reports scripts test`，
  **不含 `data/*`**；未做任何 `data/**` 整树列举）。执行端作业，未落本地。
- 基线核实：`git log --oneline -1` = `34fec3e merge: ROOTFIX-AUTHFIX …`，与派发一致。
- 分支：`feat/hibernate-stream-push-20261202`；只推分支，未合并 main。
- 提交（`main..HEAD`）：`a1ce458` 流式化 + 拷贝缓冲复用；`56b6cea` 真实 Handler 端到端回归。
- `ls-remote` 自证（写完代码、报告提交前抓取）：

```
$ git ls-remote origin refs/heads/feat/hibernate-stream-push-20261202
56b6cea4e41d5ccae04c138d65b32324405d1ae3	refs/heads/feat/hibernate-stream-push-20261202
```

- 本报告提交之后分支头会随之前进一次（报告自身无法包含自己的 sha）；
  最终值以 `git ls-remote origin refs/heads/feat/hibernate-stream-push-20261202` 为准，
  会话末行也复述一次。
- 报告提交本身的分支头（push 后立即抓取，即本文件开头那份快照所在的提交）：

```
$ git ls-remote origin refs/heads/feat/hibernate-stream-push-20261202
6e8f035742f9a036c85d945dd61205f4ccd5dfbb	refs/heads/feat/hibernate-stream-push-20261202
```

  追加这两行的收尾提交会让分支头再前进一次（`6e8f035` 的父提交链不变）。
- 未触碰：GOMEMLIMIT spec、`internal/sched` 记账、`pump.go` 队列、`-sync-max-mb` 默认语义。

HIB-STREAM-PUSH-DONE
