# A2A Artifact Sync 包实施报告（2026-11-28）

- 分支：`a2a-artifact-sync-20261128`（基线 `origin/main` = `ef8296d693da2e34d76a1189874f014960b4ee38`）
- 检出：`/work/a2a-artifact-sync-checkout`（带 `.git` 的独立 clone；未在无版本控制的 `/work/bridge` 里改代码）
- 实际执行后端：`qoder-cn-remote` / mode `yolo`；执行端为 **colab-c** 租约/会话 `e64a2f73767c1a5b`（trace `6ad71bd6`，`/tmp/bridge-serve.log` 07:28:09 `session start backend=colab-c` 对得上）
- 范围：只新增 `internal/a2a/` 与对应测试，`go.mod`/`go.sum` 仅因引入 `github.com/a2aproject/a2a-go/v2` 及其传递依赖而变动；未改 `cmd/acp-remote/main.go`、`internal/archive`、`internal/pathmap`、`internal/piauth`、`internal/artifact`，未碰 rotation/pool/proxy 与其余 7 个 A2A 包文件。

## 1. 输入文档

`~/workspace/...` 与控制面 `/home/collin/workspace` 在本次租约内不存在；设计文档与研究全文位于控制容器 `/tmp`（经 `workspace_control_bash`/`workspace_read` 读取）：

- 设计：`/tmp/a2a-bridge-cross-runtime-design-20261128.md`（§3.3 文件系统、§5 P1）
- 研究：`/tmp/a2a-research-report-20261128.md`（§6.3 Artifact as the file-sync unit）

执行端内 `workspace_bash` 的 rsync 预同步到控制面 `8.219.203.228:22` 超时，故文件与 shell 操作均直接在执行端完成；这不影响代码或推送（GitHub 推送正常）。

## 2. 实现内容

### 2.1 一文件一 Artifact（`artifact.go`）

- `FileMeta{logicalPath, sha256, size, mtime, backend, taskId}`；`Apply`/`FileMetaFromArtifact` 负责与 A2A Artifact metadata 互转（含 JSON float64 size、RFC3339Nano mtime 兼容）。
- `ValidateLogicalPath`：只接受规范化的仓库相对路径；绝对路径（`/…`、`C:/…`、`C:\…`）、反斜杠、`..` 逃逸、`.`、空路径、NUL 一律拒绝，绝不改写。`ResolvePath` 再做一次 `filepath.Rel` 逃逸检查。
- `FileMetaFromFile(root, hostPath, backend, taskID)`：允许本地绝对路径读盘，但只产出 root 下的逻辑路径；root 外文件拒绝。

### 2.2 分块流式（`artifact.go`）

- `ChunkEncoder`：按 `append=false` → `append=true` 发送 `TaskArtifactUpdateEvent`，最后一块 `lastChunk=true`；每块带 `chunkIndex`；发送端边读边算 sha256/size，与 metadata 不符直接报错、不产出事件；空文件产出单个空 last chunk。
- `ChunkReceiver`：写 `Root/.a2a-chunk-*` 临时文件，`lastChunk` 时校验 size+sha256 后才 `MkdirAll` + rename 落盘并恢复 mtime；任何错误删除临时文件、目标不出现。支持 chunk 序号/append 标志/artifactID/taskID 一致性检查，限制单块大小（默认 8 MiB）。

### 2.3 小文件内联 / 大文件签名 URL（`artifact.go` + `filestore.go`）

- `< 1 MiB`（`DefaultInlineThreshold`）用 `a2a.Raw` 内联（A2A v0.3 FileWithBytes 语义）；`>= 1 MiB` 存 FileStore 后给 `a2a.URL` 签名短效地址（FileWithUri 语义）。a2a-go v2.9 的 part 模型是 `Text/Raw/Data/URL`，没有旧的 `FileWithBytes/FileWithURI` 类型，映射已在代码注释与本节写明。
- `FileStore.SignedURL`：HMAC-SHA256(hash + expires)，默认 TTL 由调用方给；`VerifyURL` 校验 scheme/host、内容 hash 格式、过期（`ErrURLExpired`）与签名（`ErrURLSignature`，常数时间比较）。过期/篡改/换 hash 均有测试。

### 2.4 Manifest（`manifest.go`）

- `Manifest{manifest:[{logicalPath,sha256,size}]}`，`Part()` 生成 `DataPart`（media type `application/vnd.bridge.manifest+json`），`ManifestFromArtifact` 反解并校验。
- `Validate` 拒绝重复路径、非法路径/哈希、负 size；`ManifestFromFileMetas` 按路径排序稳定输出。
- `MissingEntries(local, want)`：本地缺失或 sha256 不一致的条目按 want 顺序返回，供“只拉缺失文件”。

### 2.5 FileStore / TaskStore 分离（`filestore.go` + `taskstore.go`）

- FileStore：内容寻址（`objects/<sha256[:2]>/<sha256>`），`Put/PutReader/PutFile/Open/Read/Stat/Has`，同内容去重、临时文件+rename 原子写入；`Summarize` 策略：阈值内文本全量，超限只给 head+tail+省略字节数并标注“走签名 URL、不要塞模型上下文”，二进制不返回字节。
- TaskStore：直接使用官方 `a2asrv/taskstore.Store` 接口（类型别名 `TaskStore = taskstore.Store`，不新增任务存储抽象）。`FileTaskStore` 为控制面持久实现：每任务一个 0600 JSON、原子 rename、版本号 CAS（`ErrConcurrentModification`）、`ErrTaskAlreadyExists`/`a2a.ErrTaskNotFound`、按用户隔离、List 分页/过滤/历史截断，行为与 SDK `InMemory` 对齐。SDK `InMemory` 只在测试中作为 test double（`TestTaskStoreContract` 同时跑 file 与 inmemory）。

### 2.6 三处快照点（`snapshot.go`）

- `Snapshotter.Snapshot(ctx, taskID, reason)`；`SnapshotReason` 三值：`input_required` / `task_completed` / `periodic`；`TriggerSnapshot` 校验 reason/taskID 后调用。
- 调用点文档写在常量注释中：进入 `TASK_STATE_INPUT_REQUIRED` 时、任一终态（completed/failed/canceled/rejected）释放运行时时、长任务定时器。稳定钩子名：`a2a.snapshot.input_required`、`a2a.snapshot.task_completed`、`a2a.snapshot.periodic`。本包不改 acp-remote 主循环（按分工）。

## 3. 与其他包的接口约定

### 3.1 给 presync-manifest 包

```go
a2a.ValidateLogicalPath(p string) error
a2a.FileMetaFromFile(root, hostPath, backend, taskID string) (FileMeta, error)
a2a.ManifestFromFileMetas([]FileMeta) (*Manifest, error)
m.Validate() error
m.Part() (*a2a.Part, error)            // DataPart {"manifest":[...]}
m.Artifact(id a2a.ArtifactID) (*a2a.Artifact, error)
a2a.ManifestFromArtifact(*a2a.Artifact) (*Manifest, error)
a2a.MissingEntries(local []ManifestEntry, want *Manifest) ([]ManifestEntry, error)
a2a.FileArtifact(meta FileMeta, data []byte, store *FileStore, ttl time.Duration) (*a2a.Artifact, error)
(&a2a.ChunkEncoder{...}).Encode(io.Reader) ([]*a2a.TaskArtifactUpdateEvent, error)
a2a.NewChunkReceiver(root string, expected FileMeta) (*ChunkReceiver, error)
```

### 3.2 给 a2a-server 包

```go
// TaskStore：直接传给 a2a-go server，不要另造抽象
type TaskStore = taskstore.Store
a2a.NewFileTaskStore(dir string, auth taskstore.Authenticator) (*FileTaskStore, error)

// FileStore：控制面持久化 + 签名 URL
a2a.NewFileStore(a2a.FileStoreConfig{Root, SigningKey, BaseURL, Now}) (*FileStore, error)
fs.Put/PutReader/PutFile/Open/Read/Stat/Has
fs.Summarize(hash string, maxInline int64) (FileSummary, error)
fs.SignedURL(hash string, ttl time.Duration) (string, error)
fs.VerifyURL(raw string) (hash string, err error)   // HTTP handler 在服务字节前必须调用
```

### 3.3 快照钩子

`a2a.Snapshotter`、`a2a.SnapshotReason`、`a2a.TriggerSnapshot`、钩子名常量见 §2.6。

## 4. 验证（真实运行结果）

Go 1.27.4（本会话安装于 `/tmp/go-sdk`，`go version go1.27.4 linux/amd64`）。a2a-go 版本以 `go list -m -versions` 核对后取最新 `v2.9.0`。

```text
$ go build ./...                 # exit 0
$ go vet ./internal/a2a/...      # 无输出
$ go test ./internal/a2a/...
ok  github.com/stickland1101/bridge/internal/a2a  0.356s
$ go test -race -count=1 ./internal/a2a/...
ok  github.com/stickland1101/bridge/internal/a2a  1.389s
```

- 29 个顶层测试函数全部通过，0 失败（`--- PASS` 29，含 `TestTaskStoreContract/file`、`/inmemory-testdouble` 两个子测试）。
- 负向用例均在实跑中覆盖：绝对/逃逸路径拒绝、分块损坏（改字节）后 hash 不符且目标文件不落盘、发送端源 hash 不符、接收端声明 hash 被篡改、跳块/重复块顺序拒绝、manifest 重复/非法/缺失文件、签名 URL 过期与签名篡改、TaskStore 版本冲突与跨用户隔离。

## 5. 未完成 / 后续

- `periodic` 快照的定时策略未实现（按分工属于 `cmd/acp-remote` 主循环；本包只给接口与钩子名）。
- FileStore 只提供 `VerifyURL` 判定与对象读取，未接 HTTP 路由（由 a2a-server 包挂 handler）。
- `FileTaskStore.List` 通过扫描目录实现；控制面单机规模足够，量级上来后可换索引。
- `go.mod` 除 a2a-go v2.9.0 外被 `go mod tidy` 引入传递依赖 `github.com/google/uuid v1.6.0`，并把 `golang.org/x/net` 从 v0.26.0 升到 a2a-go 要求的 v0.60.0。
- 未合并 main、未部署、未重启服务、未重建 dist；未 force push。