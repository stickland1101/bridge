# cred-lease exact-repo 单仓绑定与 ref_allow 子集续期（v4，2026-12-16）

- Lane: `lane-credlease1103` · Branch: `fix/cred-lease-exact-repo-v4-20261216`
- Marker: `CRED-LEASE-EXACT-REPO-V4-1103-DONE`
- Baseline: `beta` @ `2e4202e1fd154d302cb239b836c54aece5efdc81`
  （开工时 `git merge-base origin/fix/cred-lease-exact-repo-v4-20261216 origin/beta`
  = `2e4202e1...`，即 v4 已基于最新 beta；本分支只推指定 fix 分支，不直推 main/beta）
- 隔离目录：worktree `/work/bridge-credlease1103`；会话专属 `/tmp/lane-credlease1103`

## Gate0（正面核实）

- `hostname` = `4e400f66033b`（12 位 hex，非 `hcss-ecs-47d5`；按规则不单独作为沙箱证明）
- `/work` 存在，且 `/work/bridge` 为真实 git 仓，`git -C /work/bridge remote -v`：
  `origin https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （fetch/push 同址）⇒ 经 capability broker 的 `github/stickland1101/bridge` 单仓代理，
  正面确认 origin 为 `stickland1101/bridge`
- `df -h /work /tmp`：可用约 107G（≥ 20G 门槛，通过）
- 凭据面：`bridge cred doctor` = `ready=true`（7/7 env、helper+lease、gitconfig 指向
  capability helper、无 staged PAT、无静态 token 变量、broker healthz HTTP 200）。
  全程未匿名克隆、未打印/落盘任何密钥值。
- 说明：本轮容器开局时 `/work/bridge` 尚未落盘（约 40s 后才出现，同 earlier turn
  观察一致），等待出现后才进入代码操作。

## v3 未推原因诊断（先诊断，再重做）

现象：`fix/cred-lease-exact-repo-v3-20261216` 已结算，但远端无此支。只读核查结果：

| 核查 | 命令 | 结果 |
|---|---|---|
| 远端分支 | `git ls-remote origin refs/heads/fix/cred-lease-exact-repo-v3-20261216` | 空输出（exit 0）⇒ 不存在 |
| 本地对象 | `git log --all --oneline --grep="cred-lease-exact-repo-v3"` | 无任何提交 |
| beta 合入史 | `git log origin/beta --oneline --grep="cred-lease-exact-repo-v3"` | 无合并记录 |
| 既有 v2/v4 | `git ls-remote origin 'refs/heads/fix/cred-lease-exact-repo-*'` | v2=`e7b2bf1`（未合 beta，beta10 报告记为冲突跳过）、v4=`4fa1a2b`；无 v3 |
| 报告中引用 | `grep -rn "cred-lease-exact-repo-v3" /work/bridge` | 仅 v2/v4，无 v3 marker/报告 |

结论（负证据）：v3 从未在 broker/远端成功创建 ref（`receive-pack` 无落地），
本地对象库也完全没有 v3 提交。可排除“能力/ref_allow 拒绝”——同一 capability 下
本 lane `ls-remote` 正常且 v4 推送成功，且 `fix/*` 在 `fix/feat/beta/crawl` 的
`ref_allow` 子集内。最可能原因是 v3 lane 的容器/工作区未持久化（本会话已被迁移两次，
每次 `/work/bridge` 均需重新落盘），结算发生在 push 未成功（或未执行）的状态，
即违反「done 只在分支已推 + ls-remote 核实后写」。故 v3 不可恢复，按任务书基于最新
beta 重做并作为 v4 交付。

## 代码变更（3 commits，均已在分支上）

| commit | 内容 |
|---|---|
| `2154f10` | fix(credbroker): fail loud on non-exact lease repo bindings |
| `bc3f50c` | test(credbroker): exact repo binding and declaration subset regressions |
| `4fa1a2b` | test(credbroker): pin production bridge exact-repo bootstrap and renew |
| `89a6f98` | merge: origin/beta 6a4fd55 into fix/cred-lease-exact-repo-v4-20261216 (retest after concurrent beta move) |

改动要点：

- `internal/credbroker/capability.go`：新增导出 `ValidateExactRepoBinding`——租约/派发
  声明必须为精确单仓 `owner/repo[.git]`，含 `*`/`?` 通配一律可读报错失败（不再让
  通配绑定以“被意外放宽”的形式到达 broker）。
- `internal/credbroker/leasebootstrap.go`：`LeaseSpec.Validate` 与 `Derive` 均改用
  精确单仓校验（含 merge grant 路径）；新增 `ValidateLeaseDeclaration`——生成侧复用
  broker derive 的 exact-repo + `ref_allow/ref_deny` 子集规则，越界声明本地报错、
  不先发 derive 等 broker 拒。
- `internal/credbroker/dispatch.go`：lease 派生模式下 grant 模式须落进租约词表
  （精确 ref 或单段前缀通配），`repo` 改走 `ValidateExactRepoBinding`。
- `internal/credtools/lease.go`：抽出 `ParseLeaseSpec` / `LoadLeaseSpecFile`，
  `cred-lease bootstrap/watch` 与派发侧共用同一校验，通配 repo 在调用 broker 前即报错。
- `cmd/acp-remote/cred_dispatch.go`：声明解析时校验 exact repo；若宿主设置了
  `BRIDGE_CRED_LEASE_SPEC`，则对 dispatch 声明再做一次本地的
  exact-repo + `ref_allow/ref_deny` 子集校验。
- `deploy/cred-lease.spec.example.json`：示例改为精确单仓
  `stickland1101/bridge.git` + `refs/heads/{fix/*,feat/*,beta,crawl/*}`，
  `beta` 配 `allow_integration: true`。
- `deploy/test_cred_ingress_config.py`：静态契约测试加断言并新增三组变异
  （通配 repo、越界 `investigate/*`、beta 缺 `allow_integration`）。
- `docs/cred-ingress-bootstrap-20261214.md`、`docs/cred-dispatch-lane-env-20261214.md`、
  `deploy/acp-remote.env.example`：同步 exact-repo 规则、`fix/feat/beta/crawl`
  子集与可选 `BRIDGE_CRED_LEASE_SPEC` 说明。

## 验收（命令与结果）

均在 worktree `/work/bridge-credlease1103`（HEAD=`4fa1a2b` + 本报告提交）实测：

| 命令 | 结果 |
|---|---|
| `go build ./...` | exit 0（BUILD_EXIT=0） |
| `go test -count=1 ./internal/credbroker/... ./internal/credtools/...` | `ok internal/credbroker 166.422s`、`ok internal/credtools 0.306s`，exit 0 |
| `go test -count=1 ./cmd/acp-remote`（整包） | `ok cmd/acp-remote 81.455s`，exit 0 |
| `python3 deploy/test_cred_ingress_config.py -v` | `Ran 6 tests ... OK`，exit 0 |

定向验收用例（`go test -count=1 -v ./internal/credbroker ./internal/credtools ./cmd/acp-remote -run '<上列>'`，全 PASS，exit 0）：

- `TestExactRepoBindingRegression` —— 通配 repo 在 `LeaseSpec`/`DispatchSpec`/客户端
  bootstrap 原生 admin 路由（HTTP 400，明文含 `exact single repo`）均被拒，且**不签发
  任何 capability**（`store.List()` 为 0）；精确单仓通过。
- `TestLeaseDeclarationRefAllowSubsetValidation` —— `ref_allow` 子集校验：beta 需
  `allow_integration`，越界/放宽声明被拒。
- `TestLeaseProductionBridgeRefAllowBootstrapsAndRenews` —— 钉死生产 bridge 形状：
  `repo=stickland1101/bridge.git`、`ref_allow=[fix/*,feat/*,beta,crawl/*]`、
  `allow_integration=true` ⇒ bootstrap 成功（cap.Repo 精确为 bridge）、派生声明子集通过、
  到点 renew 成功（`RenewCount=1`、`ExpiresAt=now+TTL`、repo 仍为精确 bridge）。
- `TestParseLeaseSpecExactRepoAndSubset`、`TestRunLeaseBootstrapWildcardRepoFailsBeforeBroker`
  —— `cred-lease` 在调用 broker 前本地拒绝通配 repo。
- `TestLeaseDeriveRejectsWildcardRepoBinding` / `TestLeaseDeriveNarrowsWildcardRepoBinding`
  / `TestLeaseDeriveRefusesRepoOutsideExactParent` / `TestLeaseDeriveMergeRepoBindingMustBeExactAndCovered`
  / `TestLeaseDeriveSameLaneNarrowedGrantsMintsChild` —— derive 侧精确单仓与子集语义。
- `TestEnvFileCredentialPlaneTriggersLeaseDerive`、
  `TestCredDispatchLeaseModeAcceptsIntegrationDeclaration`、
  `TestCredDispatchGenerationRejectsWildcardAndOutOfSubset` —— 派发生成侧。

分支推送与核实：

- 只推指定分支：`git push origin HEAD:refs/heads/fix/cred-lease-exact-repo-v4-20261216`
- 远端核实（结算前）：`git ls-remote origin refs/heads/fix/cred-lease-exact-repo-v4-20261216`
  返回的分支 tip sha 与本地 HEAD 一致（含本报告提交）；该 sha 见结算消息。
- 未直推 `main`/`beta`，未部署、未重启、未改控制面配置（未动 `beta` 合并与 broker 配置）。

## 并发 beta 移动与复测

- 本分支首次推送（`4fa1a2b..d107166`）后复核 `git ls-remote origin refs/heads/beta`：beta 由
  `2e4202e` 前进到 `6a4fd55`（MERGE-BRIDGE-BETA14-1148：合入 lane-notify-migrated-lease、
  broker-investigate-ref-allow、check-user-feedback-oserror 等）。
- `git fetch --filter=tree:0 --no-tags origin refs/heads/beta:refs/remotes/origin/beta`
  后在隔离 worktree `merge --no-ff origin/beta`（无冲突）得 `89a6f98`，分支仍只推本分支。
- 合并后复测发现一处与并发合入测试的文案交互：新 beta 的
  `TestInvestigateMergeGrantMainAndWildcardRepoStillRefused` 断言通配 repo 的 merge 租约错误
  需含 `exact repo binding`，而本分支 `ValidateExactRepoBinding` 的文案是
  `exact single repo binding ...`。已将文案统一为
  `repo binding %q uses a wildcard; exact repo binding required: exact single repo binding "owner/repo" (optional ".git" suffix)`
  （同时包含 beta 断言 `exact repo binding` 与本分支断言 `exact single repo`，语义不变；
  同步 `docs/cred-ingress-bootstrap-20261214.md`）。
- 合并后复测：
  - `go build ./...` exit 0。
  - `go test -count=1 ./internal/credbroker/... ./internal/credtools/...` →
    `ok internal/credbroker 46.261s`、`ok internal/credtools 0.189s`，exit 0。
  - `go test -count=1 ./cmd/acp-remote` → 首次命中既有 flake
    `TestDeferredSessionNewFrameIsSingleLineNDJSON`（`TempDir RemoveAll cleanup: ... directory not empty: .local/state/bridge`，
    与 `reports/merge-bridge-beta10-1018-20261216.md`、`reports/migration-cooldown-attempts0-1010-20261216.md`
    记录的 flake 同族，非本分支引入）；该用例单跑 PASS，整包 `-count=1` 重跑
    `ok cmd/acp-remote 93.243s` exit 0。
  - `python3 deploy/test_cred_ingress_config.py` → `Ran 6 tests ... OK`，exit 0。
  - 定向 14 用例（含 `TestInvestigateMergeGrantMainAndWildcardRepoStillRefused`）全 PASS。

## 新问题

- **v3 未推根因（流程面，非阻塞本次交付）**：v3 在远端/本地对象/beta 合并史均无痕迹，
  属“未成功 push 就结算”。建议控制面在 `done` 校验里强制比对 `branch` 在
  `git ls-remote origin` 存在且 sha 等于事件 `commit`，否则记 `blocked/unknown`。
- **lane 容器/工作区易失（非阻塞）**：本会话跨 turn 容器被重建（hostname 两次不同、
  `/work/bridge` 需等待落盘约 40s、`/work/bridge-*` worktree 与 `/tmp` 全部丢失）。
  已完成的代码提交因已推远端才未丢失；建议 lane 书继续保留「先推分支再长测/写报告」顺序。
- **`lane_notify` MCP 工具在当前执行面不可用（非阻塞）**：本机无
  `/usr/local/bin/codeg-mcp`，`/tmp/.pi/mcp.json` 指向的 `codeg-mcp` 不存在，
  无法调用 `lane_notify` 工具。按 `docs/lane-notify-inbox.md` 契约，直接原子写
  `~/.local/state/bridge/lane-inbox/lane-credlease1103/`（一事件一文件、含
  `v/lane_id/external_id/seq/kind/marker/summary/trace/branch/commit/ts/host`）。
- **既有 flake（非阻塞，本轮复现一次）**：`cmd/acp-remote/TestDeferredSessionNewFrameIsSingleLineNDJSON`
  在合并 beta 后首次整包跑中因 `TempDir RemoveAll cleanup`（目录非空）失败，单跑与整包
  `-count=1` 重跑均 PASS；与 `reports/merge-bridge-beta10-1018-20261216.md` 记录同族，
  建议后续单独加固该测试的临时目录清理/后台写入同步。
- **live broker 侧 bootstrap 未直接实测（范围外）**：本机无 admin socket / 租约声明文件，
  `BRIDGE_CRED_LEASE_BOOTSTRAP` 未注入，且任务禁止改控制面配置；bootstrap/renew
  的“不被新 broker 拒”以 broker 侧单测（含原生 admin HTTP 路由）与示例/契约测试钉死，
  live 仅核实 broker `healthz=200`、`cred doctor` 就绪、`ls-remote` 与分支 push 成功。
  部署后可由主会话按 `docs/cred-ingress-bootstrap-20261214.md` 以
  `deploy/cred-lease.spec.example.json` 做一次 canary bootstrap+renew。
