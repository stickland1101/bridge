# lane-brokerpolsync1918 结算报告

- Lane: `lane-brokerpolsync1918`
- 分支: `fix/broker-policy-beta-sync-20261216`
- 代码提交: `b296976`（本报告为分支 tip 的第二个提交；推送后以 `ls-remote` 核实）
- 基线 beta: `1977153`
- Marker: `BROKER-POLICY-BETA-SYNC-1918-DONE`

## Gate0 / 环境

- hostname `11495c324f2d`，**不是**要求的 `hcss-ecs-47d5`。`/work` 存在可写，磁盘可用 107G（≥20G）。
- `/work/bridge` 存在但**没有 `.git`**（只有 `.pi/mcp.json`），无法作为可验证 checkout。按派发约定在会话隔离目录工作：`/work/bridge-polsync-1903`（经 capability 重新 clone 的 beta），未改动共享 `/work/bridge`。
- 上述两点是环境偏差，不是本 lane 的代码结论；已在此如实记录。
- `check_user_feedback` 在 Gate0 往返失败：`broker round-trip failed: No such file or directory`。后续流程未受影响，`lane_notify` 正常。

## 审计：各层 ref policy 与同步状态

| 层 | 位置 | 观测值 | 结论 |
| --- | --- | --- | --- |
| 代码 lane 默认 | `capability.go` `DefaultGrants` / `keystore.go` `normalizePolicy` / `deletableSourcePrefixes` | `fix/*, feat/*, investigate/*` | 值相同，但原为三份独立字面量 |
| 声明模板 | `deploy/cred-lease.spec.example.json`、`deploy/test_cred_ingress_config.py` | `fix/*, feat/*, investigate/*, beta, crawl/*` + `allow_integration` | 与 bridge 并集一致 |
| Go 生产形状 | `exact_repo_binding_test.go` `TestLeaseProductionBridgeRefAllowBootstrapsAndRenews` | 原 `fix/*, feat/*, beta, crawl/*`（缺 investigate） | 已改为 `BridgeLeaseRefAllow()` |
| 本 lane 的 capability self | `/v1/capability/self`（本次会话实测） | `ref_allow=[fix/*, feat/*, beta, crawl/*]`、`merge_ref=refs/heads/beta`、`allow_integration=true`、`force=false`、`delete=false`、lease `lease-cred-prod-20261214` | investigate 不在本 lane grant；这是声明/租约层，不是 keystore entry |
| 持久化 keystore entry ceiling | 加密 `keys.json`（lane 无法直接读取） | 既有测试 fixture `liveEntryRefs()`：`fix/*, feat/*, beta, main, crawl/*` | 缺 investigate；由启动校验显式拒绝 |
| 线上 broker 构建 | 部署代际 | 早于 `78710bc`（probe v4 的 403 hint 已证明） | 合并后源分支删除仍 403，属部署滞后 |

## 缺口 / 修法

1. **lane ref 集合三处复制。** `DefaultGrants`、`normalizePolicy` 的 git 默认、删除命名空间各写一份字面量，已发生漂移。
   修法：`DefaultLaneRefAllow()` 成为单一事实源；删除命名空间由它派生（仍精确为 `fix/ feat/ investigate/`，`crawl/*`、`beta`、`main` 永不可删）。
2. **声明侧生产形状滞后。** Go 测试仍钉住不含 investigate 的旧形状，与示例 JSON 不一致。
   修法：新增 `BridgeLeaseRefAllow()`（lane 三前缀 + `beta` + `crawl/*`）；生产形状测试改用它，示例模板测试改为集合精确相等，任一侧改动都会失败。
3. **持久化 entry ceiling 漂移不可见。** 条目仍是 `fix/feat/beta/main/crawl/*` 时，broker 看起来健康，investigate lane 到 mint 才收到不透明的 403 `scope-exceeded`。
   修法：`KeyStore.ValidateLaneRefSync` 在启动时检查配置引用的 git 条目；覆盖语义（不要求相等），非 git 条目跳过，未知条目名报错而不是静默放行。`cmd/cred-broker` 失败时打印条目、缺失模式与已存 refs 并 `exit 1`。校验刻意不放进 `OpenKeyStore`/`normalizePolicy`，以免 `cred-key` 无法打开 store 进行修复。
4. **启动校验的输入收集散落在 main 中且无测试。** 空的或拼错的 `key_ref` 会让校验静默跳过。
   修法：抽出 `Config.KeyRefs()`（entry/header key_ref，trim、去重、保序、丢空），main 调用它，并新增 `TestConfigKeyRefsForSync`。
5. **删除命名空间独立维护。** 修法见 1；ancestry 证明、protected ref 拒绝逻辑不变。

未放宽的边界：`main`/`master` 不在任何 allow 集内，也永不成为合法 merge 目标；`beta`/`crawl/*` 仍需显式 `allow_integration`/merge binding；默认 grant 仍 lane-only 且 `force=false, delete=false`。

## 测试

- `go build ./...` — PASS
- `go vet ./internal/credbroker/ ./cmd/cred-broker/` — PASS
- `go test ./internal/credbroker/ ./cmd/cred-broker/ ./cmd/cred-key/ ./internal/credtools/ -count=1` — PASS（credbroker 约 71s；新增同步测试与既有全包均通过）
- `python3 -m unittest deploy.test_cred_ingress_config` — 6 tests OK

## 需部署后探测的项

1. **部署顺序（阻塞）**：先由运维用 `cred-key update -refs ...` 把配置所引用 git 条目的 `Policy.Refs` 补上 `refs/heads/investigate/*`（保留 `beta`、`crawl/*` 等全量列表），再启动新 broker；否则新启动校验按设计 `exit 1`。
2. **租约/声明同步**：keystore entry 放宽不会自动放宽已安装的 lease declaration 及各级父租约。需让声明显式命名 `investigate/*`，然后探测：investigate lane 能 mint 并 push `investigate/...`。
3. **删除探测**：新构建上删除一条已合入 beta 的 `fix/*` 源分支应成功；未合入源分支应 `delete-denied`；`crawl/*`/`beta` 应 `delete-denied`。新构建上线后再清理残留 probe 分支 `fix/broker-delete-branch-probe-v4-20261216`（`868dc7c`）——旧构建上它不可删。
4. **二次 push / FF 更新**：同一新分支第二次 push（fast-forward）应成功；force 应 `non-fast-forward`。probe v4 曾观测到 FF 成功，但仍有二次 push 403 的个案，需复测。
5. **main 边界**：entry 放宽后，直接 push `main` 与 `main` merge binding 仍必须被拒。
6. 部署后查看 `/v1/capability/self`：investigate 声明的 `ref_allow` 应出现 `refs/heads/investigate/*`。

## 新问题

1. **【部署前置，阻塞顺序】线上 keystore entry ceiling 仍缺 `investigate/*`。** 本 lane 无法读取加密 store，直接证据来自既有 fixture 与 probe 报告；新启动校验会在部署时点名该条目。先扩条目再部署，否则 broker 拒绝启动。
2. **【独立 ceiling】线上/已安装的 lease declaration `ref_allow` 只有 `fix/feat/beta/crawl`，没有 investigate。** 与 entry 是两层不同的 mint 门；只扩 entry 不足以恢复 investigate lane。需同步声明与父租约。
3. **【部署代际】线上 broker 构建早于 `78710bc`，已合入源分支的删除仍 403。** 非代码缺口，部署当前 beta 后复测；不要为绕过而放宽 ancestry 保护。
4. **【环境偏差】Gate0 hostname 非 `hcss-ecs-47d5`，且 `/work/bridge` 无 `.git`。** 本 lane 在隔离 clone 中完成工作；共享挂载/空 lease 形态值得 supervisor 复核。
5. **【信道】`check_user_feedback` 往返失败一次**（非阻塞）；持续失败会漏收用户中途纠正。
6. **【文档滞后，非阻塞】** `docs/cred-broker-cnb-20261216.md` 称 CNB grant 仅 lane 三前缀，而 `deploy/cred-lease.spec.example.json` 的 `git/cnb` grant 含 `beta`、`crawl/*` 与 `allow_integration`；`docs/cred-ingress-bootstrap-20261214.md` 对 investigate 的描述也需随部署口径更新。

以上代码侧缺口已修复并有测试；运行时条目/租约放宽与部署后探测归运维面。

BROKER-POLICY-BETA-SYNC-1918-DONE
