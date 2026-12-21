# 迁移保留隔离 worktree / clone — 20261218

- lane_id: `lane-migpreserve-2203`
- 分支: `fix/migration-worktree-preserve-20261218`
- 隔离工作区: `/work/bridge-migpreserve-2203`
- 临时/日志: `/tmp/lane-migpreserve-2203/`
- marker: `MIGRATION-WORKTREE-PRESERVE-DONE`
- 基线: 克隆时 `beta` @ `65208da`；收尾前 `ls-remote` 复核 `beta` 已前进到
  `1353794`，已 fetch 并合入本分支（`ad1db76`）后重跑相关测试与冒烟
- 约束：仅推本分支，不直推 `main`/`beta`，不删分支

## Gate0 实核

- 当前容器 hostname: `8b6c0c0cbb27`（12 位 hex 不单独作为沙箱证明）
- 正面核验：`pwd` = `/work/bridge-migpreserve-2203`，`/work` 存在可写；
  目标仓 `stickland1101/bridge` 可经 capability broker 克隆（`origin` =
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`）
- `git config --get-regexp insteadOf` 已确认 github/cnb 重写与
  `credential.helper !cred-git-helper`；未绕过 broker 直连 github.com 判定凭据
- 磁盘余量远高于 20G 阈值；`go build ./...` 通过

## 根因定位（现网 6159 crawl21 / 6183 complete25 丢 clone 与 /work/okx）

1. **生产事件协议 base64 未解码（新发现，主因）**：
   `cmd/acp-remote/migrate_preserve_source.go` 的 `isoExec` 直接把
   `client.Event.D` 当明文拼接；真实执行端 `server/exec.go` 的 `D` 是
   base64（客户端其它调用点都用 `Event.Bytes()` 解码）。因此真实迁移链路上
   发现脚本/仓库探针输出全是 base64，`parseIsolationDiscovery` 解析不到任何
   `DIR` 行，隔离目录被静默跳过——V3 修复虽有逻辑，但真实传输层没生效。
   该缺陷仅用 raw `Event.D` 的测试替身测不出，已由真实 `server.New` HTTP
   Handler + 真实 `client.Client` 冒烟 fixture 复现并钉死。
2. **发现与显式目录覆盖缺口**：发现只扫 `/work/*-*`，漏掉 `/work/okx`
   这类无连字符租约仓库目录；会话真实 cwd（`session/new` 的 `/work/...`，
   经 path map 转换到执行端拼写）未自动作为显式保留目录，mtime 早于会话就漏收。
3. **干净 clone 被当作零动作**：旧 `harvestOneDir` 在 `!d.dirty()` 时直接
   return，干净但含本地分支/独立提交的 clone 既不 tar 也不导出；6159
   两次迁移丢 clone 正符合“status 干净”的情形。
4. **整包恢复丢 `.git`**：`archive.TarGz` 默认 `SkipDirs` 跳过 `.git`，
   隔离目录恢复后只剩工作树，`git status`/分支/提交状态不可用；既有恢复探针
   只能降级导出 patch，不能保留 clone 本身。

## 本分支修复（最小面）

- `cmd/acp-remote/migrate_preserve_source.go`
  - `isoEventText` / `isoExec`：按真实协议解码 base64 stdout（测试替身明文
    场景回退原文），并新增单测 `TestIsoExecDecodesRealProtocolBase64`。
  - 发现范围补 `/work/*`（仍带去重与显式参数）；`isolationExplicitDirs`
    合并 `BRIDGE_PRESERVE_DIRS`、`remoteCwd`、`currentSessionCwd` 映射后的
    执行端工作区，过滤 `/work`、`/tmp` 等系统根。
  - 收获条件从 `!d.dirty() && !isExplicit` 改为 `len(d.Repos)==0 && !isExplicit`：
    有 git 仓库（含干净 clone）就整包收获；非仓库且未显式声明保持零动作。
  - `spoolSourceTar` 通过可选 `isoGitSource.GetTarWithGit` 请求带 `.git`
    的隔离目录包；旧执行端只实现 `GetTar` 时回退，既有恢复探针仍显式告警。
  - `isoRestoreNote` / 注释同步为“整包已带 .git；linked worktree 外部 gitdir
    仍按恢复指引降级”。
- `internal/archive/tar.go`：`Options.IncludeGit`（默认 false，普通同步继续
  跳过 `.git`）；true 时允许 `.git` 目录/文件（worktree `.git` 普通文件）入包。
- `internal/server/fs.go`：`GET /v1/fs/get` 支持 `include_git=1`（仅显式请求
  生效，默认行为不变）。
- `internal/client/client.go`：新增 `GetTarWithGit`（走同一 `/v1/fs/get`，
  附加 `include_git=1`）；`GetTar` 保持旧语义。
- `docs/executor-guides/execution-path-template.md`：更新默认覆盖范围、会话
  工作区自动显式、干净 clone 带 `.git` 与 linked worktree 外部 gitdir 降级说明。

## TDD / 回归测试

- FAIL_TO_PASS（先红后绿）：
  - 新 fixture 初次编译即红：`unknown field IncludeGit`（当时生产代码无该能力）。
  - 初始修复后旧 `TestHarvestCleanRepoZeroAction` 红（旧语义要求干净 repo
    跳过），按新契约改为 `TestHarvestCleanNonRepoDirZeroAction`（非仓库零动作）
    + `TestHarvestCleanRepoPreserved`（干净 clone 必须保留）。
  - 真实 server/client fixture 首轮红：repo discovery 403（测试 roots 配置）
    修正后继续红：收获 `Spool` 为空 / 告警空，定位到真实协议 `Event.D`
    base64 未解码；修复 `isoExec` 后转绿。
- 新增测试：
  - `cmd/acp-remote/migrate_clone_preserve_test.go`：
    `TestLiveShapeCleanClonePreservedAcrossTwoMigrations`（真实 git 干净 clone
    两次迁移）、`TestIsolationDiscoveryCoversPlainWorkRepoDirs`（`/work/okx`
    与发现脚本）、`TestIsolationExplicitDirsIncludeSessionWorkspace`（会话
    cwd + path map）、`TestIsoExecDecodesRealProtocolBase64`、
    `TestLiveShapeClonePreservedThroughRealServerClient`（真实 server/client +
    真实 git）。
  - `cmd/acp-remote/migrate_preserve_source_test.go`：更新非仓库零动作测试、
    新增干净 repo 保留测试与会话显式目录测试。
  - `internal/archive/tar_git_test.go`：默认跳过 `.git` / `IncludeGit` 带
    `.git` 目录与 worktree `.git` 文件。
  - `internal/server/fs_git_test.go`：真实 Handler + 真实 client 验证
    `GetTarWithGit` 带 `.git`、默认 `GetTar` 仍跳过。
- PASS_TO_PASS：
  - `go test ./internal/archive ./internal/server ./internal/client -count=1`
    全部 `ok`（server ~32s，archive/client 快）。
  - `go test ./cmd/acp-remote -count=1` 中迁移/保留/契约相关目标测试全部通过；
    全量运行时出现既有无关抖动 `TestDeferredSessionNewFrameIsSingleLineNDJSON`
    （`TempDir RemoveAll cleanup: directory not empty`），单独重跑及定向回归
    通过，本分支未改 deferred/session 逻辑。

## 冒烟（修改模块真实启动/真实调用关键路径）

- 模块：`cmd/acp-remote` + `internal/server` + `internal/client` +
  `internal/archive`（真实 `server.New` HTTP Handler、真实 `client.Client`
  鉴权 HTTP `/v1/exec`、`/v1/fs/get?include_git=1`、`/v1/fs/put`、真实 git
  clone/branch/commit/delete/restore）
- 命令 1：
  `go test -v -count=1 ./cmd/acp-remote -run 'TestLiveShapeClonePreservedThroughRealServerClient|TestLiveShapeCleanClonePreservedAcrossTwoMigrations|TestIsoExecDecodesRealProtocolBase64'`
- 原始结果（脱敏）：
  `--- PASS: TestLiveShapeCleanClonePreservedAcrossTwoMigrations`
  `--- PASS: TestLiveShapeClonePreservedThroughRealServerClient`
  `--- PASS: TestIsoExecDecodesRealProtocolBase64`
  `PASS` / `ok github.com/stickland1101/bridge/cmd/acp-remote 0.694s`，`rc=0`
- 命令 2：
  `go test -v -count=1 ./internal/server -run TestGetTarWithGitAgainstRealServer`
- 原始结果（脱敏）：`--- PASS: TestGetTarWithGitAgainstRealServer`、
  `PASS` / `ok github.com/stickland1101/bridge/internal/server 0.053s`，`rc=0`
- 命令 3：
  `go test -v -count=1 ./internal/archive -run TestTarGzIncludeGitKeepsGitMetadata`
- 原始结果（脱敏）：`--- PASS: TestTarGzIncludeGitKeepsGitMetadata`、
  `PASS` / `ok github.com/stickland1101/bridge/internal/archive 0.034s`，`rc=0`

## 新问题与后续边界

- **新问题（已修并上报）**：`isoExec` 真实协议 base64 解包缺失导致隔离目录
  发现/仓库分段解析在生产链路上为空，是 6159/6183 迁移丢 clone//work 工作区
  的直接传输层原因；已通过 `lane_notify`（milestone，marker
  `MIGRATION-WORKTREE-PRESERVE-NEWPROBLEM-BASE64-FIXED`）上报。
- 未根治边界：源租约在迁移瞬间完全不可达时仍无法收获（保持显式告警与恢复
  提示，靠任务书 WIP checkpoint 兜底）；旧执行端不认 `include_git=1` 时回退
  旧包并走 `.bridge-preserve` 降级导出；linked worktree 的 gitdir 指向的外部
  主仓若未同迁，仍按恢复包/恢复指引处理；超大目录（>128MiB）仍只导出 patch。
- 本分支未改 colab-lab 租约/调度侧（`harness/*` 只读审计确认不碰工作区）。

MIGRATION-WORKTREE-PRESERVE-DONE
