# capability 单仓绑定 live 修复 — 20261216

Lane: `lane-capbind1448` · Branch: `fix/capability-binding-live-20261216`
Marker: `CAPABILITY-BINDING-LIVE-DONE`
Baseline: `beta` @ `f90ea98ed15c70d6e429592dd79eea6bd8b04186`（派发时 beta；审计期间
beta 前进到 `f830afe`，`git diff --stat f90ea98..origin/beta` 在
`cmd/acp-remote`、`internal/credbroker`、`cmd/cred-lease`、`deploy/` 上为空，
capability 路径未变）

## 结论（根因分类）

**主因是代码缺口（CODE-GAP），不是纯部署问题；同时存在部署缺口（DEPLOYMENT-GAP）。**

- `59e624f`（fix/capability-repo-binding）确实已是 beta 祖先
  （`git merge-base --is-ancestor 59e624f f90ea98` 为真），其 folder 选仓逻辑
  本身存在。
- 但该逻辑读的是进程 `-cwd`（`r.cfg.localCwd`）。生产 codeg 派发 acp-remote
  的参数是 `-cwd /tmp` 占位（控制面 `custom-agent-pi-remote.json` 的 binary
  args，version 0.1.25）；真实 folder 只在 `session/new` 的 `params.cwd` 里，
  只被 `sessionNewHook`（mkdir/transcript）和 deferred 观察者用过，**从未被
  存下来供派发选仓**。于是任何 folder 的派发都读到 `/tmp`（非 git）→ 静默回退
  declaration 的 `bridge.git` → mint 成功（bridge 父 lease 覆盖 bridge 子仓）
  → lane 在正确的 `/work/colab-lab` 工作目录里启动 → agent 用 bridge 绑定
  capability 去 broker `ls-remote colab-lab.git` → relay 按仓授权拒绝 → HTTP 403。
  bridge 仓 ls-remote OK 与这一链路完全一致。
- 部署侧同样缺位：控制面配置（仅脱敏结构）只有一份 bridge 精确 lease。
  即便选仓正确，colab 派发也会在 token 选择处 fail-closed。两层都要修，
  本分支修代码层并给出可执行部署核查清单。

运行镜像版本无法从租约/本次可读配置证实（见「无法证实」），但根因分类不依赖它：
旧镜像缺 `59e624f` 时是同一症状；镜像等于 beta 时 `-cwd /tmp` 缺口同样复现。

## 全链审计（beta 代码）

| 环节 | 位置 | 结论 |
|---|---|---|
| mint（issue 模式） | `cmd/acp-remote/cred_dispatch.go` `Issue` | 无仓选择，直接用 declaration 仓 |
| lease derive（lease 模式） | 同文件 `DeriveFromLease` | spec.Repo 被选仓结果改写后才派生 |
| 选仓 | `cmd/acp-remote/cred_repo_binding.go` `selectDispatchRepo` | 只看进程 cwd 的 git origin；origin 解析失败静默吞掉回退 declaration |
| 父 lease 选择 | `leaseTokenFileForRepo` | folder 仓未映射时拒绝（已有）；但只覆盖 `folder` 来源，session/map 来源是本分支补齐的 |
| lease bootstrap | `internal/credtools/lease.go`、`cmd/cred-lease` | 每份 spec 文件精确单仓、拒 wildcard（已有）；每仓需独立 watcher（部署项） |
| broker derive 校验 | `internal/credbroker/leasebootstrap.go` `Derive` / `capability.go` | 父仓覆盖/精确仓/ref 子集校验齐全，本分支未动 |
| session cwd | `cmd/acp-remote/main.go` `parseSessionNew`/`sessionNewHook` | 只用于 mkdir/transcript，未回写 runner（缺口点） |
| 进程 cwd 来源 | `loadAcpConfig` ← `-cwd` flag | 生产为 `/tmp` 占位（`custom-agent-pi-remote.json` args） |

现场复现（派发单给定的 14:47 `lane-kagglestag1433`、14:48
`lane-mergecolab1433`）：broker ls-remote colab-lab HTTP 403、bridge OK、
`/work/colab-lab` 非 git、capability 只绑 bridge.git。与上表链路逐条对应：
执行端 `/work/colab-lab` 非 git 是因 workspace 同步不带 `.git`，agent 必须用
capability clone，mint 在控制面、与执行端目录是否 git 无关。

控制面脱敏配置核查（只读结构，未读任何 token 值）：

- `acp-remote.env`：`BRIDGE_CRED_DISPATCH=on`、`MODE=lease`、
  `CAPABILITY_ONLY=on`、单一 `BRIDGE_CRED_LEASE_TOKEN_FILE`；无
  `BRIDGE_CRED_LEASE_TOKEN_MAP`、无 `BRIDGE_CRED_REPO` pin。
- `cred-lease.json` 与 `lease-dispatch.json`：`repo` 均为
  `stickland1101/bridge.git`，grants 为 `git/github` fetch+push、
  `ref_allow` 含 `fix/*`、`feat/*`、`beta`、`crawl/*`（main 不在 push 面）。
- `cred-broker/` 下只有一份 `lease.token`，无按仓 token 文件。
- folder 实体：`/home/collin/colab-lab`、`/home/collin/one-agent`、
  `/home/collin/bridge` 为 git 工作树（origin 分别为同名仓）；`/home/collin/newapi`
  非 git（仅占位与 `.secrets/`），其派发必然走回退——第二类静默误绑。

## 本分支修复

1. **session cwd 捕获**：`OnRawLine` 在 deferred 分支之前无条件解析
   `session/new`/`session/load` 的 `params.cwd` 并存入 runner
   （`noteSessionCwd`，`dispatchMu` 保护）；延迟绑定排队期同样捕获。
2. **选仓候选顺序**：`selectDispatchRepoFromCandidates(sessionCwd, processCwd, …)`
   —— pin > session cwd 的 git origin > 进程 cwd 的 git origin >
   folder-map 前缀 > declaration。来源枚举新增 `session`、`folder-map`，
   并统一纳入 `isFolderRepoSource`（未映射父 lease 时拒绝用别仓 token）。
3. **folder->repo map**（`BRIDGE_CRED_FOLDER_REPO_MAP`，0600 JSON，沿用 token
   map 的严格校验；示例 `deploy/folder-repo-map.example.json`）：非 git folder
   按最长目录前缀精确绑定，仓必须通过 `NormalizeRepoBinding`（拒 wildcard），
   owner guard 与 git origin 来源一致。
4. **多仓模式拒静默回退**：配了 token map 或 folder map（多仓部署信号）时，
   folder 候选存在但解析不出仓 → 直接拒派并报明 folder 与 declared repo；
   日志新增 `CRED-DISPATCH-REPO-FALLBACK`（legacy 单仓回退也打日志，不再静默）。
5. **派发前仓探针**（`cred_repo_probe.go`，`BRIDGE_CRED_REPO_PROBE`）：
   mint 成功后用新 capability 调 broker git relay 的
   `GET /v1/git/git/github/{repo}/info/refs?service=git-upload-pack`，
   非 200 即 `CRED-DISPATCH-REPO-PROBE-ERR repo=<仓名>` 并在
   capability-only 下拒派（非 cap-only 记响亮日志并撤销返回）。默认：
   显式 on/off 优先，未设时 capability-only 默认 on。

安全不变量未放松：broker 侧 `Derive` 的父仓覆盖、grants 子集、
`ValidateLeaseDeclaration` 本地子集校验一字未动；folder map 只选仓、
不授分支，main 不进任何 grant（生产 lease 的 push 面仍不含 main，
merge grant 仍要求精确仓，见 broker 既有校验）；分支删除策略路径未触碰；
所有选仓结果均为精确仓（拒 `*`），跨 owner folder 仍拒绝。

## 测试

```
go build ./...                          # OK
go vet ./cmd/acp-remote/                # OK
go test ./cmd/acp-remote/ ./internal/credbroker/ ./internal/credtools/ ./internal/credgate/ -count=1
# ok cmd/acp-remote          83.8s
# ok internal/credbroker     48.1s
# ok internal/credtools       0.1s
# ok internal/credgate        0.0s
```

新增回归（`cred_capbind_live_test.go`）：

- `TestSelectDispatchRepoSessionCwdBeatsPlaceholderProcessCwd`：
  进程 cwd=`/tmp`、session cwd=colab 工作树 → `colab-lab.git`/`session`
  （即本次 live 缺陷）。
- `TestSelectDispatchRepoFourRepos`：bridge/colab-lab/one-agent 走 git
  origin 精确绑定；newapi 非 git folder 走 folder-map（含子目录前缀）；
  无 session cwd 时进程 cwd 候选仍工作。
- `TestSelectDispatchRepoRefusals`：跨 owner folder 拒绝；多仓模式未解析
  folder 拒绝静默回退并报明 folder+declared 仓；单仓 legacy 回退保留。
- `TestLeaseTokenFileForRepoSessionAndFolderMapSources`：四仓映射命中；
  未映射的 session/folder-map 仓拒绝借用回退 token（越权仓拒绝）。
- `TestParseFolderRepoMapFile`：归一化、前缀匹配；0644/相对/不洁净路径/
  wildcard 仓/空 map/未知字段/尾随 JSON 全部拒绝。
- `TestIssueDispatchSessionCwdSelectsRepoDespitePlaceholderLocalCwd`：
  端到端（stage7 broker）进程 cwd=`/tmp`、session folder=colab →
  capability `Repo=owner/colab-lab.git`。
- `TestIssueDispatchFolderMapSelectsNonGitRepo`：端到端非 git folder →
  `owner/newapi.git`。
- `TestRepoProbeRefusesDispatchOnNon200` / `TestHTTPRepoProbeShape`：
  探针 403 时 capability-only 拒派且错误含仓名与状态码；请求路径/Bearer/
  `service=git-upload-pack` 形状锁定；wildcard 仓在探针构造期被拒。
- `TestParseCredDispatchConfigFolderMapAndProbeDefaults`：启动解析 folder
  map；探针默认规则（cap-only 默认 on、显式 off 优先）；相对路径启动即拒。
- 既有 `cred_envfile_test.go` 一处适配：capability-only 默认开探针后为其
  注入 200 探针 stub（该用例测 env 文件接线，探针行为由上行用例覆盖）。

## 可执行部署核查清单（ops lane 执行；本分支不部署、不重启、不改配置）

前提：本分支合入 beta 且镜像同时包含 `59e624f` 与本修复。

1. **per-repo 精确 lease**：除既有 bridge 外，为 colab-lab/one-agent/newapi
   各建一份 `cred-lease-<repo>.json`：`repo="stickland1101/<repo>.git"`，
   grants 用 `git/github` + `fetch,push`，`ref_allow` 放 `fix/*`、`feat/*`、
   `crawl/*`（仅需集成的仓再放 `beta`），`ref_deny` 含 `main`；不要用
   `stickland1101/*.git`。merge 需求走单独精确 merge grant（`merge_ref` 精确）。
2. **逐仓 watcher**：每仓一个 `cred-lease watch`，各自独立的 spec / env 输出 /
   token 输出（0600），token 文件不共用。
3. **两份 0600 map**（绝对路径、非 symlink）：
   - `lease-tokens.json`：照 `deploy/lease-token-map.example.json` 四仓四 token；
   - `folder-repos.json`：照 `deploy/folder-repo-map.example.json`，至少含
     newapi，建议四仓全列（`/home/collin/{bridge,colab-lab,one-agent,newapi}`）。
4. **acp-remote.env** 增加 `BRIDGE_CRED_LEASE_TOKEN_MAP`、
   `BRIDGE_CRED_FOLDER_REPO_MAP`、`BRIDGE_CRED_REPO_PROBE=on`；
   保持 `BRIDGE_CRED_REPO` 未设（pin 会压过按 folder 选仓）。
5. **重启后启动校验**：map 结构/权限错误应在启动期 fail-closed（先看启动日志，
   不要等首个 dispatch）。
6. **派发核验**（控制面日志）：bridge folder 派发应出现
   `CRED-DISPATCH-REPO … selected=stickland1101/bridge.git binding=session` 与
   `CRED-DISPATCH-REPO-PROBE-OK repo=stickland1101/bridge.git`；colab folder
   同理为 `colab-lab.git`；newapi folder 为 `binding=folder-map`。
   任一 `CRED-DISPATCH-REPO-PROBE-ERR … repo=<仓名>` 即该仓 lease/entry 未通，
   按仓名定位，不要改走 wildcard。
7. **lane 内回测**：colab lane 内 `git ls-remote` 目标仓应 200（不再 403）；
   负向：未映射的明文 folder 在多仓模式应收到派发拒绝而非 bridge capability。
8. **回滚**：去掉两个 map 的 env 并置 `BRIDGE_CRED_REPO_PROBE=off` 即回到
   legacy declaration 行为（只适用于单仓 bridge 派发）。

## 无法证实（如实声明）

- **运行镜像版本**：本次只读了配置结构与代码，未能从租约/配置证明控制面正在
  运行的 acp-remote 二进制是否包含 `59e624f`（也不做部署）。分类不依赖此点
  （见结论）。ops 部署时请以镜像 tag/`bridge version` 核对二者皆含。
- folder 91 的 codeg 记录本身未读（无 session id 给定）；机理证据来自生产 spawn
  参数（`-cwd /tmp`）+ 代码路径 + 两条 lane 的给定症状，三者互相印证。
- 执行端 `/work/colab-lab` 的实时状态未在本租约内复核（派发单给定为非 git）。

## Gate0 / 隔离

- hostname `f23b6b34a5f3`（非 `hcss-ecs-47d5`）、`/work` 可写、df 可用约 106G
  （>20G），Gate0 通过。
- 隔离 worktree：`/tmp/lane-lane-capbind1448/repo`，分支
  `fix/capability-binding-live-20261216`，自 beta `f90ea98` 切出
  （与现存 `/work/bridge-brokeranc1433` 隔离，共享本地对象未做匿名 clone）。
- 未读真实密钥/token 值（仅代码与脱敏配置结构）；未直推 main/beta；
  未部署、未重启、未改生产配置。推送仅本分支，`ls-remote` 核头见提交记录。

## 新问题

1. **部署仍未完成**：四仓精确 lease、逐仓 watcher、两份 map 与探针开启都需
   ops 按清单执行后，colab/newapi/one-agent lane 才会真正可用；在此之前多仓
   配置一旦启用就会响亮拒派（预期行为，但需同批上线）。
2. **探针是 fetch 面**：探针用 `git-upload-pack` 广告请求；假定各仓 lease 含
   fetch（生产 lease 现状如此）。若将来有 push-only lease，探针会响亮误拒，
   需在部署时核对每仓 grants 含 fetch。
3. **session cwd 捕获竞态窗口**：若 mint 发生在首个 `session/new` 行被输入泵
   处理之前，仍回退进程 cwd/declaration（会打 `CRED-DISPATCH-REPO-FALLBACK`）。
   延迟绑定模式下排队在先、mint 在后，窗口实际不存在；普通模式下为毫秒级。
4. **`gitOriginURL` 静默失败面收窄但未根除**：如 safe.directory 属主问题导致
   origin 读不到时，多仓模式会拒派、单仓模式会打 FALLBACK 日志。ops 若见
   FALLBACK 频发，先查控制面 folder 属主，不要放宽选仓。
5. **旧镜像 promisor/`tree:0` 400**（前案遗留）：与本修复无关，部署新镜像后
   需在 colab 回测中单独确认，不当作授权失败处理。
