# presync-manifest 包实施报告（A2A 第一波 4 路之一）

日期：2026-11-28
分支：`a2a-presync-manifest-20261128`
基线：`origin/main` @ `ef8296d`（dash: exclude colab pool members from server cards）

## 0. 环境与纪律

- 工作区 `/work/bridge-presync`（控制面拼写 `/home/collin/bridge-presync`）初始
  **没有 `.git`**。按纪律轮询约 2 分钟后仍缺失；为避免在无版本控制副本里干活，
  先浅克隆 `origin/main` 到临时目录，`diff -r --exclude=.git` 与工作区副本完全一致
  （HEAD `ef8296d`），再在副本内 `git init` + `fetch origin main` + 切出本分支。
  来源历史、远端与基线一致；未 force push，未改全局 git 配置（仅设本仓库
  `user.name/email` 以便提交）。
- 控制面 SSH（8.219.203.228:22）超时、codeg-mcp 中途断开；`~/workspace/` 下
  必读设计文档（a2a-bridge-cross-runtime-design、session-resume-design）在本执行器
  不可达，**未读到原文**。实现以派发单 §1–§4 的明确要求为准，并查阅仓库内既有
  文档（尤其 `docs/acp-remote-sync-cwd-fix.md`）。这是本包最大的一处信息缺口。
- Go 1.27.4 按会话安装于 `/tmp/goroot/go`；所有结论均来自实际 `go build/vet/test`。
- MCP 断开后全部操作走本地 Bash；未派发子 agent。

## 1. 提交与落点

| 提交 | 内容 |
| --- | --- |
| `2b95fa7` | feat(acp-remote): manifest 校验的工作区预同步（P0-4） |
| `c497fef` | feat(acp-remote): -sync 默认改为 push-if-manifest-mismatch |
| `3c9f360` | fix(agents): pi 渲染丢弃模板写死的 -cwd |
| 本报告 | docs: presync-manifest 报告 |

落点：remote（GitHub `origin` 分支 `a2a-presync-manifest-20261128`），未落 local 后端。

## 2. 任务一：manifest hash 校验

### 2.1 类型与算法

新增 `internal/archive/workspace_manifest.go`（与 `tar.go` 同包；`internal/agents/manifest.go`
是 remote-agents 注册清单，未复用也未混淆）：

```go
type WorkspaceManifestEntry struct {
    LogicalPath string `json:"logicalPath"` // 仓库相对路径，永不绝对
    SHA256      string `json:"sha256"`
    Size        int64  `json:"size"`
}
type WorkspaceManifest struct {
    Manifest []WorkspaceManifestEntry `json:"manifest"`
    Hash     string                   `json:"hash"` // entries 的规范化整体 hash
}
```

- 构建：`BuildWorkspaceManifest(root, Options{MaxFileSize: 256<<20})`，排除口径与
  `TarGz` 完全一致（`SkipDirs` + 根 `.gitignore` + 软链跳过 + 单文件上限），
  条目按 `logicalPath` 排序；单文件 sha256，按需流式读取。
- 整体 hash：`sha256("bridge-workspace-manifest-v1\n" + json.Marshal(sortedEntries))`，
  不依赖 map 遍历，跨机器稳定；域前缀给格式升级留位。
- 校验：拒绝绝对路径、`..` 越界、反斜杠、未规范化路径、重复路径、非法 sha256、
  负数大小，以及（存在时）整体 hash 与 entries 不自洽。
- 文件名：工作区根 `.bridge-workspace-manifest.json`（`WorkspaceManifestFile`）。
  计算时永远排除自身；`TarGz` 未改，若该文件被拉到本地并再次推送，会多带一个
  小文件，但下次 manifest 仍会忽略它，不产生自指死循环。

### 2.2 workspaceMissing → workspaceNeedsSync

`cmd/acp-remote/main.go:387` 用 manifest 判断替代“目录非空即已有”：

1. 远端不存在 / 不是目录 / 空目录 → 需要同步；
2. 本地清单为空 → 不同步（无内容可推）；
3. 远端无 manifest（旧执行端/从未按新协议推过）→ 需要同步；
4. 远端 manifest 损坏 / 整体 hash 与本地不一致 → **需要同步**（本次核心修复）；
5. 一致 → 跳过。

远端 hash 获取方式：推送成功后用 `PutFile` 把本地 manifest 写到远端工作区根，
下次预同步用 `GetFile` 读回、解析并重算整体 hash 比对。选它是因为实现最小、
可单测，且不新开常驻服务/后台循环。**局限**：旧执行端若无 `/v1/fs/file`
（health `fs_file=false`），`GetFile` 会退回“拉父目录 tar 再挑文件”，每个进程
首次比对会多一次整树 tar；client 会记住该能力，后续会话不再走。若必须彻底避免，
可改为 `Exec sha256sum`，但需再定义一份“整体 hash 文件”，本次未做。

### 2.3 同步触发纪律

`cmd/bridge/sync.go:16-20` 已写明“上一版每 60s rsync 打满磁盘 IO、codeg 卡死”的
教训，并明确只做显式触发；本次未新开任何周期同步，无需改动，保持原注释。

### 2.4 `-sync` 默认值（独立提交 `c497fef`）

`-sync` 默认从 `none` 改为会话级 `push-if-manifest-mismatch`（设计 §3.3）。
`push|pull|both` 语义不变；`-sync-if-missing=false` 仍可关闭清单检查。
默认值断言加入 `TestParseAcpFlagsDefaults`；全量 acp-remote 测试未出现反对。

## 3. 任务二：租约就绪预同步

- 钩子位置：`cmd/acp-remote/main.go:2016`，`runTargets` 在 preflight 选后端/租约
  通过之后、`buildArgv` + `runSession` 之前调用 `maybePushWorkspace`——即
  “新租约 healthy 后、接会话前”的自然插入点，无需改 colab-lab。
- 推送流程（`main.go:2056`）：manifest 判定 → `PushDirBuffered` → 写远端 manifest
  → `verifyRemoteWorkspace`（`main.go:2133`）远端 `ls -A "$1"` 非空 + 读回 manifest
  hash 一致。ls 脚本是常量，`remoteCwd` 仅经 `$1` 传入，不拼接。
- 失败语义：ls 失败/为空或读回不一致 → 返回错误，交给既有 `handleStepError`
  （换后端或本地回退），与 shim AutoPush 解包失败时废弃该后端一致。
- **未接线/待办**：`cmd/bridge/shim.go:539-562` 的 `AutoPush` 仍是“非空即已有”，
  本包按约束未动 shim；若要走 bridge shim 路径，应复用同一 manifest 口径（建议
  后续把判定抽到 `internal/archive` + 小接口，供 shim 与 acp-remote 共用）。
  另外 colab-lab 内的“租约就绪”事件属禁碰文件，未挂接；本包的 presync 入口
  以 acp-remote 会话启动为准。

## 4. 任务三：pi spec 去写死 -cwd

### 4.1 验证结论（仅验证）

- `-cwd` 缺省逻辑（`cmd/acp-remote/main.go:1342-1365`）：为空取 `os.Getwd()`；
  结果为 `/` 时用 `$HOME` 占位，path_map 映成 `/work`；绝不把 `/` 发远端。
- adapter 进程 cwd 是否会话 cwd：按仓库既有实测记录
  `docs/acp-remote-sync-cwd-fix.md:37-49`（codeg v0.48 `connection.rs`：
  `process cwd == session cwd`），codeg 启动 adapter 时把子进程 cwd 设为
  `acp_connect` 的 `workingDir`，并已有一次真实会话核验（同文档 §验证）。
- 本环境无法再做一次真实会话核对：控制面/codeg 不可达且禁止部署。结论为
  代码逻辑 + 既有文档实测证据，**实时复验待控制面可用时补做**。

### 4.2 源头定位与修复

- `-cwd /home/collin/bridge` 不在任何 Go 字面量里；它来自 opencode-remote spec
  模板（`DefaultTemplatePath()` 指向控制面 state JSON）或旧
  `custom-agent-pi-remote.json`。`create.go` 读模板 → `RenderSpec` →
  `rewriteArgs` 把 `-fallback` 之前的外壳原样保留，因此模板里的 `-cwd` 会被
  原封不动渲染进 pi。
- 源头修复：`Driver` 新增 `DropCwd`（`internal/agents/driver.go`，注释写明仅 pi
  置位与事故背景）；`rewriteArgs`（`internal/agents/spec.go`）遇到 `-cwd` 且
  `DropCwd=true` 时连同值丢弃，其余驱动行为不变。claude/opencode/qoder/
  antigravity 未改 spec，测试逐一确认仍保留模板 `-cwd`。
- **注意**：基线没有 pi 的 Go Driver（只有 codebuddy/codex/command-code/
  antigravity）。本修复是“源头渲染能力”；待 pi Driver 落地时必须置
  `DropCwd: true`。线上 `custom-agent-pi-remote.json` 仍需删 `-cwd` 两 token、
  重新渲染并重新注册（部署步骤，本包未做）。

## 5. 验收

- `go build ./...`：OK
- `go vet ./cmd/acp-remote/ ./internal/archive/ ./internal/agents/`：OK
- `go test`（`-count=1`）：
  - `cmd/acp-remote`：51 passed
  - `internal/archive`：17 passed
  - `internal/agents`：49 passed
- 新增用例覆盖验收要求：
  - ① 远端非空但 manifest 不符仍触发同步：
    `TestMaybePushWorkspacePushesOnManifestMismatch`
  - ② manifest 相符跳过：
    `TestMaybePushWorkspaceSkipsOnManifestMatch`
  - ③ pi 渲染不含 `-cwd`、其余驱动不变：
    `TestRenderSpecPiDropsCwd`
  - 附加：缺远端 manifest 触发同步、远端 ls 为空拒绝启动、
    manifest 构建/漂移/非法输入（`internal/archive`）。

## 6. 与 artifact-sync 的 manifest 对齐点

并行包（`/work/a2a-artifact-sync-checkout`，未提交工作区）已有
`internal/a2a/manifest.go`，本包未改其文件。约定对齐情况：

- 相同：JSON 键 `logicalPath` / `sha256` / `size`；manifest 数组键 `manifest`；
  logicalPath 为仓库相对路径、禁止绝对与 `..`；条目按路径排序。
- 差异/待对齐：
  1. 本包在顶层多一个 `hash`（整体摘要）用于 O(1) 比对；artifact-sync 目前
     没有整体 hash。若其后续要互读，需接受该可选字段或另行约定摘要位置。
  2. 文件名：本包固定 `.bridge-workspace-manifest.json`（工作区内）；
     artifact-sync 以 A2A DataPart 承载，无文件名概念。
  3. 摘要域前缀 `bridge-workspace-manifest-v1\n` 为本包内部约定；若跨包比对，
     必须统一“对什么字节求 hash”，否则同一棵树会得到不同整体摘要。
  4. 构建排除口径：本包严格复用 `archive.TarGz`（SkipDirs/.gitignore/软链/
     单文件上限），artifact-sync 的 FileMeta 来源可能不同；跨包互认前需统一。
- 建议后续：把 `WorkspaceManifestEntry` 的 JSON 形状作为唯一契约，整体 hash
  作为可选字段；artifact-sync 若加整体 hash，采用同一 canonical JSON + 域前缀。

## 7. 未完成项 / 风险

1. 设计文档原文未读到（`~/workspace/*-20261128.md` 不可达）；§3.3/§5 P0-4 的
   细节可能与本实现有偏差，需派发方核对。
2. 真实会话核对 “adapter cwd == session cwd” 未做（控制面不可达 + 禁部署）；
   仅代码与既有文档证据。
3. pi Driver 不在基线：`DropCwd` 需在 pi Driver 落地时置位；线上 pi spec 的
   `-cwd` 删除 + 重新注册是部署步骤。
4. `cmd/bridge/shim.go` AutoPush 仍为存在性判断，未改（约束内）。
5. 旧执行端无 `/v1/fs/file` 时，远端 manifest 读取会退回一次父目录 tar。
6. 工作区初始缺 `.git`，已按“先验证副本与 ef8296d 完全一致再恢复版本控制”处理；
   若派发方的 worktree 机制随后补建 `.git`，需避免重复初始化冲突。