# capability per-task target repo minting（CAPABILITY-PER-REPO-MINT-1745）

- Lane: `lane-capmint1745` · Branch: `fix/capability-per-repo-mint-20261216`
- Marker: `CAPABILITY-PER-REPO-MINT-1745-DONE`
- Baseline: `beta` @ `1977153`（`Merge fix/gitrelay-nginx-expose-v3-20261216 into beta`）
- 隔离目录：`/tmp/lane-capmint1745/bridge`（会话专属；未共用 checkout）

## Gate0（正面核实）

- `hostname` = `039c2fba5eb2`（12 位 hex，非 `hcss-ecs-47d5`；按规则不单独作为沙箱证明）。
- `/work` 存在且可写（`test -w /work` 通过）；`df -h /work` = 108G 总量、107G 可用（≥ 20G 门槛）。
- `/work/bridge` 无 `.git`（只有 `.pi/`），因此走空仓 fallback：用 `cred-git-helper`
  在 `/tmp/lane-capmint1745/` 内克隆 bridge beta（`--filter=blob:none --single-branch --branch beta`）。
- 凭据面：`bridge cred doctor` = `ready=true`（helper+lease、gitconfig 指向 capability helper、
  无 staged PAT、无静态 token 变量、broker healthz HTTP 200）。全程未匿名克隆、未打印密钥。

## 问题与改动

背景：capability 原先单仓绑定 bridge，colab-lab/newapi/one-agent lane 克隆自己的仓时被 broker
403 `repo-not-allowed`（`capability is bound to a different repository`）。

改动（`cmd/acp-remote`）：

- `main.go`：在 stdin 的 `OnRawLine` 捕获 `session/new` / `session/load` 的 `params.cwd`
  （互斥保护）。生产 codeg 的进程 `-cwd` 可能只是 `/tmp` 占位符，session cwd 才是任务真实
  workspace；该值只用于 repo 选择，不改变工作区同步/路径映射。
- `cred_repo_binding.go`：
  - `selectDispatchRepo` 先试 session cwd，再试进程 cwd。git workspace 用
    `remote.origin.url` 解析精确 `owner/repo`；非 git workspace 用显式 folder→repo map。
  - 新增 `BRIDGE_CRED_FOLDER_REPO_MAP`（inline JSON，
    `{"version":1,"folders":{"/abs/folder":"owner/repo.git"}}`），值为精确单仓，
    通配由 `credbroker.NormalizeRepoBinding` 拒绝；最长前缀匹配。
  - 配了 per-repo lease token map 或 folder map 时，无法解析 workspace 就 fail closed，
    不再静默回退到 declaration 的 bridge；legacy 单仓部署保留原回退。
  - `leaseTokenFileForRepo` 对 folder / folder-map 来源同样强制 exact token 选择。
- `cred_dispatch.go`：解析 folder map；签发时把 session cwd、folder map 和
  “多仓部署不可回退 declaration” 传入选择器。
- `deploy/acp-remote.env.example`：记录 session cwd 优先、folder map 与 exact-repo 约束。

`ref_allow` 仍来自 declaration/父租约，保持 policy 子集（`fix/feat/beta/crawl`）；
未放宽任何租约为通配，broker 侧 exact single-repo 校验未改。

## 验收（命令与结果）

均在 `/tmp/lane-capmint1745/bridge` 实测：

| 命令 | 结果 |
|---|---|
| `go test ./cmd/acp-remote ./internal/credbroker -count=1 -timeout=20m` | `ok cmd/acp-remote 80.097s`、`ok internal/credbroker 27.201s`，exit 0 |
| `go vet ./cmd/acp-remote ./internal/credbroker` | exit 0 |

定向用例（`go test ./cmd/acp-remote -run 'TestSessionCwdFromSessionFrames|TestSelectDispatchRepo|TestParseFolderRepoMap|TestLeaseTokenFileFor|TestIssueDispatchFourRepos|TestIssueDispatchCrossRepo|TestIssueDispatchFolderSelectsExactRepo|TestRepoFromRemoteURL|TestCredDispatchLeaseModeConfig' -count=1 -v`）：

- `TestIssueDispatchFourReposBindTheirOwnLease` PASS：bridge / colab-lab / one-agent / newapi
  四个 exact 父租约存在、declaration 为 bridge 时，各任务 folder 分别拿到绑定自己仓的
  capability（`h.Repo` 精确等于目标仓，无通配）。
- `TestIssueDispatchCrossRepoLeaseRejected` PASS：colab-lab 任务即使被错误配上 bridge 租约
  token，derive 仍被 broker 拒绝（`outside the lease binding`），不签发 capability。
- `TestSelectDispatchRepoPerTaskTargets` PASS：四仓 + newapi folder map 均解析到各自精确仓；
  session cwd 胜过 `/tmp` 占位符。
- `TestSessionCwdFromSessionFrames`、`TestParseFolderRepoMap`、
  `TestLeaseTokenFileForFolderMapSource`、`TestCredDispatchLeaseModeConfig` PASS。

## 推送与边界

- 只推本 lane 的 fix 分支；合入目标 `beta`，未直推 `main`/`beta`。
- 未部署、未重启、未改控制面配置。
- 远端核实：`git ls-remote origin refs/heads/fix/capability-per-repo-mint-20261216`
  返回的分支 tip 与本地 HEAD 一致（sha 见结算消息；报告提交在 HEAD 内）。

## 新问题

- **会话迁移会清空 `/tmp`（非阻塞，已绕过）**：本任务跨 turn 发生多次容器迁移
  （hostname 从 `e16d48fb777f` → `039c2fba5eb2` 等变化），每次 `/tmp/lane-capmint1745`
  都不存在，未推送的代码改动随之丢失，只能从对话记录重建并重跑测试。
  证据：新容器 `ls /tmp` 无本 lane 目录；`/work/bridge` 仍为空。影响：长测试/写报告前
  若未推送，工作可能丢失。建议 executor：lane 书保留“先 commit+push，再做长测/报告”的顺序，
  或给 lane 提供跨迁移持久化的会话目录。
- 无其他新问题。
