# A2A 第二波：skills 注册表（2026-11-28）

分支：`a2a-skills-registry-20261128`，基于 `origin/main` =
`ef8296d693da2e34d76a1189874f014960b4ee38`。

本次只新增 `internal/skills/`（含测试），未改动任何现有文件：
`internal/piauth/piauth.go` 一行未动（含 `Files` 变量），未碰续接 P0 文件，
未碰第一波四路文件，未碰其他第二波包。未合 main、未部署、未重启服务、
未重建 dist。

## 提交

- 代码：`b746ddb462e50e94dab9f57e29ecfd0b50ceae15`
  `feat(skills): 注册表 + 卡用声明 + 租约重装 manifest（A2A 第二波）`
- 本报告：紧随其后的 `reports/` 提交，即分支头（以 `git ls-remote` 为准）。

## 交付物（internal/skills/）

| 文件 | 内容 |
|---|---|
| `doc.go` | 包边界：AgentSkill（广告）≠ SKILL.md（内容包） |
| `registry.go` | 来源类型、根目录扫描、frontmatter 解析（严格 YAML + 逐行宽松兜底）、contentHash、backend 过滤、Diff |
| `manifest.go` | 租约就绪重装清单 `ReinstallManifest` / `BuildReinstallManifest`、logicalPath 校验 |
| `card.go` | 卡用声明 `CardSkillDeclarations`（skills[] 五键 + metadata 版本/hash） |
| `configsync.go` | 待同步配置清单 `PendingConfigSync`（skills / mcp.json 归本包；认证三件归 piauth） |
| `crewai.go` | CrewAI 三字段形状 `BackendConfig{Skills,MCPs,A2A}` 与 `SkillRef`（Path/Skill/str）、`MCPRef`（server#tool） |
| `*_test.go` | 14 个用例，见下 |

### 记录形状

`Skill` 主字段：`id, name, description, tags, examples, source
(global-pi | global-claude | project-pi | project-claude), contentHash,
version, backendAllowList`，另带 `files[]`（逐文件 logicalPath/sha256/size）。

- `contentHash` = domain `bridge-skill-content-v1` + 按 relPath 排序的
  `relPath\0sha256` 序列；SKILL.md 与附属脚本/资源都计入，改任一文件即变。
- `version`：frontmatter 有则用；没有则回退为 contentHash 前 12 位。
- `backendAllowList`：frontmatter 的 `backends` / `backendAllowList`（列表或
  逗号标量均可）。**显式非空 → 必须包含目标后端；为空 → 只归来源原生后端**
  （pi 目录归 pi，claude 目录归 claude）。这样 `.claude/skills` 不会被装到
  Pi、也不会出现在 Pi 的卡上；要跨后端共享必须在 frontmatter 显式声明。
- 未知后端 token / 未知目标后端一律报错，不静默生成空清单。

### 逻辑路径（永不绝对）

| 来源 | 逻辑前缀 | 远端映射 |
|---|---|---|
| global-pi | `pi/skills/<dir>/…` | `~/.pi/agent/skills/<dir>/…` |
| global-claude | `claude/skills/<dir>/…` | `~/.claude/skills/<dir>/…` |
| project-pi | `.pi/skills/<dir>/…` | 工作区相对（随 tar） |
| project-claude | `.claude/skills/<dir>/…` | 工作区相对（随 tar） |
| mcp.json | `pi/mcp.json`（常量 `MCPConfigLogicalPath`） | `~/.pi/agent/mcp.json` |

项目内 skill 的 logicalPath 与 `archive.WorkspaceManifest` 的仓库相对路径
同口径（测试直接比对 `filepath.Rel(workspace, file)`，并断言 `.pi`/`.claude`
不在 `archive.SkipDirs` 里，保住“随工作区 tar 走”）。

## 实测扫描结果（2026-11-28，真实环境）

扫描 `DefaultRoots("/home/collin", "/work/bridge")`：

- 全局 `~/.pi/agent/skills`：**目录不存在**（missing）
- 全局 `~/.claude/skills`：**目录不存在**（missing）
- 项目内 `<repo>/.pi/skills`：1 项 `colab-heavy-task`（6 文件）
- 项目内 `<repo>/.claude/skills`：1 项 `colab-heavy-task`（6 文件，
  id 去重为 `colab-heavy-task@project-claude`）

控制面 `HOME=/home/collin` 与执行端 `/home/collin -> /work/bridge` 两侧都
没有全局 skill 目录；设计文档里的 18 项 / 7 项**在本环境无法复现**，按实际
扫到的 0 / 0 记录。真实主机若存在这些目录，同一扫描会自动纳入，无需改代码。

同环境生成物：

- 卡 `pi`：1 个 skill，版本 `c6397c3849b73138`；卡 `claude`：1 个，
  `e1f801d56d0206a8`。
- 重装 manifest `pi`：6 文件，hash 前缀 `768592f5a437`；`claude`：6 文件，
  `a200a1294844`。
- 未发现任何 `mcp.json`（控制面与执行端均无），故实测清单不含 mcp 条目；
  测试用临时 `mcp.json` 覆盖了该路径。

## 测试与静态检查（真实跑过）

```
go build ./...                      → OK
go vet ./internal/skills/...        → OK
go test ./internal/skills/... -count=1
  ok  github.com/stickland1101/bridge/internal/skills
  14 个 Test 全部 PASS
```

用例覆盖任务要求：

- 目录生成清单：`TestScanFromDirectories`、`TestProjectSkillLogicalPathIsWorkspaceRelative`
  （临时目录搭 4 个假 skill，验扫描、frontmatter、来源、逻辑路径）。
- 宽松 frontmatter：`TestFrontmatterLenientFallback`（真实 SKILL.md 的未加
  引号 `Examples: …` 冒号场景）。
- hash 变化可检出：`TestContentHashChangeDetected`（改附属文件 → hash 变 →
  Diff 报 changed；增/删 → added/removed；自比较为空）。
- allow-list 过滤：`TestReinstallManifestOnlyIncludesAllowedSkills`、
  `TestReinstallManifestRejectsUnknownBackend`、`TestNativeSourceRestrictsBackend`、
  `TestReinstallManifestSkipProject`。
- 绝对路径拒绝：`TestManifestRejectsUnsafeLogicalPath`（`/etc/passwd`、
  `../`、`pi/../x`、反斜杠、空串全部拒绝；序列化产物不含绝对路径）。
- 卡声明：`TestCardSkillDeclarations`（skills[] 只含五键；版本/hash 在
  metadata；内容变 → 卡版本变）。
- 待同步清单：`TestPendingConfigSync`、`TestPendingConfigSyncSkipProject`
  （认证三件与 `piauth.Files` 一一对应、owner=piauth；skills/mcp 归本包）。
- CrewAI 形状：`TestBackendConfigCrewAIShape`、`TestSkillRefAndMCPRefEdgeCases`。

## 与其他包的接口约定

### → presync-manifest 包（a2a-presync-manifest-20261128，只读参考）

类型映射（字段名与语义一致，可直接并排消费）：

| 本包 `ReinstallFile` | `archive.WorkspaceManifestEntry` |
|---|---|
| `logicalPath`（仓库/配置相对，永不绝对） | `logicalPath` 同义 |
| `sha256` | `sha256` 同义 |
| `size` | `size` 同义 |
| `kind`（`skill` / `mcp`） | 无（扩展字段） |
| `skillId`（skill 来源 id，mcp 为空） | 无（扩展字段） |

- 外层：`ReinstallManifest{backend, files[], hash}`；`hash` = domain
  `bridge-reinstall-manifest-v1` + 排序后 files 的 JSON。与工作区 manifest 的
  domain（`bridge-workspace-manifest-v1`）**故意不同**，两种清单的 hash 不可
  互换比较，避免误判。
- 入口：`skills.BuildReinstallManifest(reg, skills.ReinstallOptions{Backend,
  MCPConfigPath, SkipProject})`。项目内 skill 的 logicalPath 与工作区
  manifest 可直接比对/合并；`SkipProject=true` 时只出全局 skill + mcp.json。
- 未改动 presync 分支任何文件；本包不触发预同步，只产类型与生成逻辑。

### → a2a-server 包

`skills.CardSkillDeclarations(reg, backend) (*AgentCardSkills, error)`：

- `AgentCardSkills.Skills[]` = `{id, name, description, tags, examples}`——
  直接落到 AgentCard `skills[]`；不含代码/内容字段。
- `AgentCardSkills.Version` = 16 位 hex，按 id 排序的 `{id, contentHash}` 合
  成；任一 skill 内容变化即变，客户端可据此决定重拉 skill 内容。
- `AgentCardSkills.Metadata` 键：
  `skills.<id>.contentHash`、`skills.<id>.version`、`skills.<id>.source`、
  `skills.version`（与 `Version` 相同）。卡 `metadata` 直接放这些键。

### → 配置同步（piauth 边界）

`skills.PendingConfigSync(reg, skills.ConfigSyncOptions{Backend,
MCPConfigPath, AgentConfigDir, SkipProject})` 返回 `[]ConfigSyncItem`：

- `auth.json` / `models.json` / `settings.json`：`owner=piauth`，逻辑路径
  `pi/<name>`，来源直接迭代 `piauth.Files`；**实际同步仍在
  `internal/piauth.Sync`，本包不改也不搬运**。给 `AgentConfigDir` 时只补
  内容 hash 供观测。
- `skills`：每个 skill 一项，`owner=skills-registry`，sha256 = contentHash。
- `mcp.json`：`owner=skills-registry`，逻辑路径 `pi/mcp.json`。

## 未完成 / 说明

- 未接线到 cmd（按任务边界只做包）；预同步触发、a2a-server 实际发卡不在本包。
- 本环境无全局 skill 目录与 mcp.json，实测数为 0 / 0；设计文档 18/7 属旧数，
  此处如实记录实际扫描结果。
- `backendAllowList` 的“空 = 来源原生后端”是本包对设计 §3.4 的落地决定
  （避免 `.claude` skill 装到 Pi）；若消费方需要不同默认，改
  `Registry.FilterBackend` 一处即可。