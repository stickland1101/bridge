# lane-brokerpol1503 结算报告 — BROKER-REF-POLICY-SYNC-DONE

- Lane: `lane-brokerpol1503`
- Branch: `fix/broker-ref-policy-sync-20261216`（基于 `origin/beta` `6e16ead`；派发基线 beta `a7e1e60` 已前移，以派发时 `ls-remote` 实值为准；`origin/main` `ad49480` 未动）
- Marker: `BROKER-REF-POLICY-SYNC-DONE`
- Gate0: hostname `880c0035d70a`（非 `hcss-ecs-47d5`），`/work` 可写，`df` 可用 105G > 20G。隔离 worktree `/tmp/lane-lane-brokerpol1503/repo`，未使用共享 `/work/bridge` checkout。

## 审计：三处口径与不同步点

| 位置 | 内容 | 状态 |
| --- | --- | --- |
| 代码 ref policy 定义 | `DefaultGrants`（`capability.go`）与 `normalizePolicy` git 条目默认（`keystore.go`）均为 `fix/*, feat/*, investigate/*`（`846a556` 已扩），但两处是独立字面量，无单一事实源；`deletableSourcePrefixes` 也是第三份手工字面量 | 值已同步、结构脆弱 |
| Mint ceiling | Keystore 条目持久化 `Policy.Refs`，经 `CheckGrant` 在 mint 时逐条比对声明 grant。生产形状条目为 `fix/*, feat/*, beta, main, crawl/*`，**缺 `investigate/*`** | **根因：investigate lane 在 mint 即 403 scope-exceeded，broker 本身却看似健康** |
| Declaration allow | `deploy/cred-lease.spec.example.json` 两条 grant 均为 `fix/feat/investigate + beta + crawl/*`（含 investigate，已同步，Python deploy 测试亦钉住）；但 Go 钉住的生产形状 `TestLeaseProductionBridgeRefAllowBootstrapsAndRenews` 缺 `investigate/*` | 示例已同步、Go 生产形状滞后 |

结论：403 的根源在 mint entry ceiling（持久化条目策略），不在代码默认 policy。代码层三份字面量 + 声明层生产形状的复制式维护是漂移的温床。

## 修复（单一事实源 + 启动 fail-loud）

1. **单一事实源**（`internal/credbroker/capability.go`）
   - 新增 `defaultLaneRefAllow`（`fix/*, feat/*, investigate/*`）与 `DefaultLaneRefAllow()`（返回副本）。
   - `BridgeLeaseRefAllow()` = lane 前缀 + `beta` + `crawl/*`，为 bridge 生产声明口径（与示例 JSON 一致）；`main/master` 永不在任何 allow 集内。
   - `DefaultGrants`、`normalizePolicy` git 默认、`deletableSourcePrefixes` 全部派生自该单一源。删除命名空间仍精确为 `fix/ feat/ investigate/`，`crawl/*` 与集成 ref 不可删，祖先证明逻辑不变。
2. **启动 fail-loud**（`internal/credbroker/keystore.go` + `cmd/cred-broker/main.go`）
   - 新增 `KeyStore.ValidateLaneRefSync(names...)`：被检 git 条目的持久化 `Policy.Refs` 必须覆盖 `DefaultLaneRefAllow()` 全部模式，否则返回点名条目、缺失模式、已存 refs 的错误。
   - `cmd/cred-broker` 启动时对配置引用的 `key_ref`（含 headers）条目执行校验，失败打日志 `ref-policy-sync check failed (fail-loud)` 并 exit 1，不再静默拖到 lane mint 时 403。
   - 范围刻意收窄：只查 git 条目对 lane 三前缀的**覆盖**（非相等）；lane-only 窄条目（如 CNB 的 fix/feat/investigate）合法通过，不要求 `beta/crawl/*`；非 git 条目跳过；未知条目名报错而非静默放行。校验**不**放在 `OpenKeyStore`/`normalizePolicy`，以免 `cred-key` 修复工具打不开 store、窄条目无法导入。
   - 显式写过的条目策略仍按原样存储（不静默加宽）；漂移由启动校验显式拒绝，修复走运维侧 `cred-key update -refs ...`（update 为整表替换语义，需带全量期望 refs）。
3. **声明层对齐**
   - Go 生产形状测试改为使用 `BridgeLeaseRefAllow()`，声明子集亦含 `investigate/*`。
   - 示例模板测试强化为与 `BridgeLeaseRefAllow()` 精确相等（集合相等），模板 JSON 与代码集任一侧改动都会被抓住。

**未放宽的边界**：`main` 不进任何 allow 集、永不是合法 merge 目标（`protectedPushRefs` + 闭合 `allowedMergeRef` 不变）；`beta/crawl/*` 仍需 `allow_integration`/merge binding；default grant 仍 lane-only 且 `force=false, delete=false`；删分支仍仅限 lane 命名空间且需祖先证明。ceiling 里存有 `main`（现网形状）本身不授权任何东西，同步校验按覆盖语义放行，最终由 mint/authorize 层拒绝。

## 测试

新增 `internal/credbroker/refpolicy_sync_test.go`：

- `TestLaneRefAllowSingleSource`：`DefaultLaneRefAllow` == `DefaultGrants.RefAllow` == `normalizePolicy` 默认；删除命名空间恰为三 lane 前缀（`crawl/beta/main` 不可删）；返回值副本防污染。
- `TestBridgeLeaseRefAllowIsLanePlusIntegrationOnly`：并集精确为 `fix/feat/investigate+beta+crawl/*`，无 main/master；default grant 不含集成 ref。
- `TestValidateLaneRefSyncFailsLoudOnStaleCeiling`：现网形状缺 investigate 时同步校验点名失败；对照组证明 fix grant 仍可过 `CheckGrant`、investigate 仍被拒；补 `investigate/*` 后校验与 mint 均通过；main merge 绑定仍被 `mergeGrantTarget`/`validateGrant`/`CheckGrant` 拒绝。既有的 `refallow_investigate_mint_test.go` 覆盖端到端 bootstrap 403→加宽后 mint/push 成功、main 受保护。
- `TestValidateLaneRefSyncScope`：lane-only git 条目通过、bridge 并集条目通过、非 git 跳过、未知条目名 `ErrKeyNotFound`。

执行结果：

- `go test ./internal/credbroker/ ./cmd/cred-broker/ ./cmd/cred-key/ ./internal/credtools/ -count=1` — PASS（credbroker 全包通过；cred-broker 无测试文件）
- `go build ./...` — PASS
- `python3 -m unittest deploy.test_cred_ingress_config` — 6 tests OK（基线无关额外校验）

## 合并后运维前置（keeper/supervisor）

本 lane 只改 bridge 仓代码，未动任何生产配置。按新启动校验，**部署合入 beta 的 broker 前，运维必须先把现网 git 条目（配置所引用的 `key_ref`，如 `git/github`）的 `Policy.Refs` 补上 `refs/heads/investigate/*`**（保留现有 `beta`、`crawl/*` 等其余项，用 `cred-key update` 带全量 refs 列表），否则新 broker 将按设计 fail-loud 拒绝启动，错误日志会点名条目与缺失模式。修复条目不需要重启以外的新动作；`cred-key` 不受启动校验影响，可直接用于修复。部署后回测（investigate lane mint + push、main 拒绝）归 keeper/supervisor。

## 新问题

1. **【部署前置，阻塞部署顺序而非本 lane】现网持久化条目 ceiling 仍缺 `investigate/*`。** 现象：代码默认与声明示例均含 investigate，但持久化条目为 `fix/feat/beta/main/crawl/*`。证据：`refallow_investigate_mint_test.go` 的 `liveEntryRefs()` 现网形状与 `CheckGrant` 行为；本次新增同步测试复现。影响：合入 beta 并部署 broker 后，若未先扩条目，broker 启动即 exit 1（fail-loud 生效），investigate lane 恢复的前提是运维先完成上述扩条目。建议 executor 段（keeper）：部署前用 `cred-key update` 将所引用 git 条目 refs 补 `refs/heads/investigate/*`，再部署新 broker，并按上节做部署后回测。
2. **【文档滞后，非阻塞】`docs/cred-broker-cnb-20261216.md` 与示例 JSON 不一致。** 现象：文档称 CNB grant 仅 `fix/feat/investigate`，而 `deploy/cred-lease.spec.example.json` 的 `git/cnb` grant 实际为完整并集（含 `beta`、`crawl/*` 与 `allow_integration: true`）。影响：仅文档误导，不影响运行口径（JSON 与 Python/Go 测试一致）。建议：后续由文档 lane 订正该句；本 lane 未顺手改动以保持范围。
3. **【环境观察，非阻塞】`check_user_feedback` 在 Gate0 调用失败一次**（`broker round-trip failed: No such file or directory (os error 2)`）。后续流程未受影响，`lane_notify` 正常。建议 supervisor 空闲时排查沙箱内该 broker 通道；若持续失败，可能漏收用户中途纠正信息。

除上述外无新问题。
