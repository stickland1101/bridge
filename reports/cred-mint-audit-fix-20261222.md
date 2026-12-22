# 8021 cred-mint 审计退回修复（CRED-MINT-AUDIT-FIX-DONE）

- Lane: `fix/cred-mint-audit-fix-20261223`
- Marker: `CRED-MINT-AUDIT-FIX-DONE`
- Repo: `bridge`
- Base: `10491073ef6de4ad2d83e14bb10ed8abe7d47b44`（8021 cred-mint 原头）
- 审计来源：8041 `fix/audit-settle-20261223-0033@69d0c35`，报告 `docs/investigations/20261222/audit-settle0033-20261222.md`（判定 8021 **退回**）
- 隔离目录：`/work/bridge-credauditfix`；会话临时目录：`/tmp/cred-mint-audit-fix-20261223/`
- 日期：2026-12-22

## Gate0

| 条件 | 证据 | 结果 |
| --- | --- | --- |
| 落租约宿主 | 会话迁移后在新宿主重核，`hostname=7cc121d05c8e`；租约 `BRIDGE_CRED_LEASE=lease-cred-prod-20261214`，`BRIDGE_CRED_URL=https://code.stickland.top/v1/cred` | 通过（仅以租约环境与工作区实测为准，不以 12 位 hex 主机名单独证明） |
| `/work/bridge` 是 git 仓 | `git -C /work/bridge rev-parse --is-inside-work-tree` 为 true，HEAD=`fd61be5` | 通过 |
| remote 经 `insteadOf` 指向 broker | `/work/bridge` origin=`https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`；`url.https://code.stickland.top/v1/cred/v1/git/git/github/.insteadof` 覆盖 `https://github.com/` 与 `git@github.com:` | 通过 |
| `df >= 20G` | `/work` overlay 108G，可用约 105G | 通过 |
| 隔离目录与凭据 | 独立 clone `/work/bridge-credauditfix`（非共享 checkout）；临时目录 `/tmp/cred-mint-audit-fix-20261223/`；凭据仅由 capability broker 注入，本报告不含任何 token/私钥/凭据值 | 通过 |

> 会话迁移说明：上一租约传输中断后在新宿主恢复；`/work/bridge-credauditfix` 与 `/tmp` 临时日志未随快照保留，已按同一 base `1049107` 在新宿主隔离目录重建全部修改并重跑测试/构建/冒烟；本报告所有结果均来自重建后的实际命令输出。

## 结论

8021 cred-mint 的 3 项退回问题均已先写失败测试复现、后修复并验证；整树 build/vet、cred 相关包测试与真 CLI 冒烟全部通过。**已结算，待合并**。

| 退回项 | 修复前复现（失败测试） | 修复 | 验证 |
| --- | --- | --- | --- |
| 1. `AuthorizeOp` 无 ref 维度，`RefAllow`/`merge_ref` grant 被 mint 成整仓 `contents:write`（scope over-mint） | `TestDirectMintRejectsRefScopedGrants` 7 个 case（ref_allow fetch/push、ref_deny fetch、merge_ref push、force push、delete push、allow_integration push）修复前全部返回 `200` 并拿到 `contents:write`/`contents:read` token，期望 `403 scope-exceeded` | `internal/credbroker/directmint.go` 的 `storeAuthorize` 在 `AuthorizeOp` 通过后检查 grant：entry 不在 capability 返回 `entry-not-allowed`；凡携带 `RefAllow`/`RefDeny`/`MergeRef`/`AllowIntegration`/`Force`/`Delete` 任一维度即返回 `403 scope-exceeded`，提示 `direct mint cannot enforce ref-scoped or force/delete grants`，不调用上游、不签 token。installation token 是整仓权限，无法表达 ref 限制，故对受限 grant **fail-closed**；常规 lane push（带 `ref_allow`/`merge_ref`）继续走 ref-aware relay | `TestDirectMintRejectsRefScopedGrants` 7/7 PASS，且断言上游请求数为 0；`TestDirectMintRepoWideGrantsOnly` 验证仅无 ref 维度的仓级 fetch/push grant 可 mint（200） |
| 2. 缺少 `iss` 为数字类型的测试断言 | 新增 `TestSignDirectAppJWTCanonicalIssAndErrors`（raw JSON + `Decoder.UseNumber` 断言 `iss` 为 `json.Number`）与既有 fixture 的 `iss` 严格断言；修复前因非法 JSON 直接失败 `jwt payload is not valid JSON: unexpected end of JSON input ("")` | 既有 `signDirectAppJWT` 在修复前对合法数字 `iss` 输出 number；本次补齐类型断言测试，并配合第 3 项改为始终输出 `json.Number(canonicalAppID)` | `TestSignDirectAppJWTCanonicalIssAndErrors` PASS：raw `iss` 为 `123456`，解码类型为 `json.Number`；非数字/溢出 app id 返回错误 |
| 3. 前导零 app id 产生非法 JSON number，且 marshal 错误被吞 | 修复前 `NewDirectMint` 接受 `AppID="0123456"`；`Config.Validate` 接受 `DirectAppID="0123456"` / `DirectInstallID="0789012"`；`signDirectAppJWT` 对 `"0123456"` 生成非法 JSON（`json.Number` 不校验前导零），且 `head, _ := json.Marshal` / `payload, _ := json.Marshal` 吞错导致空 payload | 新增 `normalizeDirectID`（`strconv.ParseUint` 规范化并拒绝非数字/溢出）与 `canonicalDirectID`（额外拒绝前导零）；`NewDirectMint` 与 `Config.Validate` 使用 `canonicalDirectID`；`signDirectAppJWT` 用 `normalizeDirectID` 规范化 app id 后始终以 `json.Number` 序列化，并检查/返回 header 与 payload 的 marshal 错误 | `TestDirectMintRejectsLeadingZeroIDs` PASS（constructor 拒绝 `0123456`/`0789012`）；`TestDirectMintConfigRejectsLeadingZeroIDs` PASS（config 拒绝前导零，并验证自定义 `direct_key_ref` 合法）；`TestSignDirectAppJWTCanonicalIssAndErrors` PASS（`0123456` 规范化为 `123456`，非数字/溢出报错） |

### 附带收口

- `direct_key_ref` 从 `cmd/cred-broker/main.go` 硬编码提升为配置字段 `Config.DirectKeyRef`（JSON `direct_key_ref`，默认 `git/bridge-cred-direct`）；启动检查、`EnableDirectMint` 与启动日志统一走 `credDirectKeyRefFor(cfg)`，旧配置不填时行为不变。
- `deploy/cred-broker.example.json` 补齐 `direct_app_id`、`direct_install_id`、`direct_entry`、`direct_key_ref`、`direct_api_base` 示例字段（默认 `direct_mint: false`）。
- 新增产品文档 `docs/cred-direct-mint.md`（marker `CRED-MINT-AUDIT-FIX-DONE`），说明启用前置条件、配置字段、fail-closed ref 边界、JWT 生命周期与审计事件。

## 改动文件

- `internal/credbroker/directmint.go`：ref/force/delete grant fail-closed；`normalizeDirectID`/`canonicalDirectID`；`iss` 始终 `json.Number`；marshal 错误不再吞。
- `internal/credbroker/config.go`：`DirectKeyRef` 字段；`direct_app_id`/`direct_install_id` 拒绝前导零/非数字/溢出。
- `cmd/cred-broker/main.go`：`credDirectKeyRefFor` 可配置 key ref，启动检查/日志使用。
- `internal/credbroker/directmint_test.go`：新增 5 组回归测试与 fixture 调整（原 fixture 默认带 `RefAllow`，改为仓级 grant；push token 用 `seedGrant` 构造仓级 push grant）。
- `deploy/cred-broker.example.json`：direct-mint 示例字段。
- `docs/cred-direct-mint.md`：direct-mint 行为/配置文档。
- `reports/cred-mint-audit-fix-20261222.md`：本结算报告。

## 测试与构建（实际执行）

| 命令 | 结果 |
| --- | --- |
| `go test ./internal/credbroker -run 'TestDirectMintRejectsRefScopedGrants\|TestDirectMintRepoWideGrantsOnly\|TestDirectMintRejectsLeadingZeroIDs\|TestDirectMintConfigRejectsLeadingZeroIDs\|TestSignDirectAppJWTCanonicalIssAndErrors\|TestDirectMint' -count=1 -v` | `rc=0`；新增 5 组与既有 direct-mint 测试全 PASS |
| `go build ./...` | `rc=0` |
| `go vet ./...` | `rc=0` |
| `go test ./internal/credbroker ./internal/credtools ./internal/credgate ./internal/credevents ./cmd/cred-broker ./cmd/cred-git-helper -count=1` | `rc=0`；`credbroker` ok 102.092s，`credtools` ok 20.400s，`credgate` ok 0.807s，`credevents` ok 1.332s，`cmd/cred-broker`/`cmd/cred-git-helper` 无测试文件 |
| `go test ./cmd/bridge -run 'Cred\|GitHelper\|DirectMint\|Helper' -count=1` | `rc=0`，`ok github.com/stickland1101/bridge/cmd/bridge 0.095s` |

修复前失败测试（同一组新增用例，base `1049107` + 仅新增测试）：
- `TestDirectMintRejectsRefScopedGrants` 7/7 失败：实际 `200` + token（含 `contents=write`/`contents=read`），期望 `403 scope-exceeded`。
- `TestDirectMintRejectsLeadingZeroIDs` 失败：`NewDirectMint accepted leading-zero ids: {AppID:0123456 InstallID:789012 ...}`。
- `TestDirectMintConfigRejectsLeadingZeroIDs` 失败：`config validation accepted leading-zero direct_app_id`。
- `TestSignDirectAppJWTCanonicalIssAndErrors` 失败：`jwt payload is not valid JSON: unexpected end of JSON input ("")`。

## 冒烟节

| 模块 | 确切命令（节选） | 结果（脱敏） |
| --- | --- | --- |
| cred-broker CLI 配置校验 | 构建 `go build -o <tmp>/cred-broker ./cmd/cred-broker`；运行 `<tmp>/cred-broker -config <tmp>/bad-direct.json`（`direct_mint=true`、`direct_app_id="0123456"`、`direct_install_id="789012"`） | `rc=2`；输出 `cred-broker: cred-broker: direct_mint requires numeric direct_app_id without leading zeros`（真实 CLI 入口拒绝前导零配置） |
| bridge cred git-helper direct-mint 真调用 | 构建 `go build -o <tmp>/bridge ./cmd/bridge`；本地 loopback stub `python3 mint_stub.py 18094 <tmp>/mint_stub_requests.jsonl &`；`printf 'protocol=https\nhost=github.com\npath=stickland1101/bridge.git\n\n' \| env BRIDGE_CRED_TOKEN=<redacted> BRIDGE_CRED_URL=http://127.0.0.1:18094/v1/cred BRIDGE_CRED_DIRECT=on BRIDGE_CRED_DIRECT_OP=fetch <tmp>/bridge cred git-helper get` | `rc=0`；stdout `username=x-access-token`、`password=<redacted>`；stub 收到 `POST /v1/cred/v1/git/mint`，`Authorization: Bearer cbt_<redacted>`，body `{"repo":"stickland1101/bridge","op":"fetch"}` |

> stub 返回的是测试夹具 token（非真实 GitHub 凭据），报告中仍按脱敏口径记录；未读取或打印真实 broker 凭据值。

## 登记面清单

| 面 | 登记项 | 状态/说明 |
| --- | --- | --- |
| config / JSON 配置面 | `direct_mint`、`direct_app_id`、`direct_install_id`、`direct_entry`、`direct_key_ref`（新增）、`direct_api_base` | `Config`/`DirectMintConfig` 与 `deploy/cred-broker.example.json` 同步；`direct_key_ref` 默认 `git/bridge-cred-direct`，旧配置不填行为不变；`direct_mint` 默认 `false` |
| keystore key ref 面 | `git/bridge-cred-direct`（默认，可经 `direct_key_ref` 覆盖） | 启动缺失 key fail-fast；私钥仅内存解码，不写日志/审计/报告 |
| HTTP 数据面 | `POST /v1/git/mint`（`direct_mint=true` 才挂载，默认 404） | 新增 fail-closed：带 ref/force/delete/allow_integration 维度的 grant 返回 `403 scope-exceeded`；仓级 fetch/push grant 仍可 mint；响应 `Cache-Control: no-store` |
| 审计事件面 | `use.git.mint`（成功/上游失败）、`deny`（授权/范围拒绝） | 沿用既有事件名；拒绝原因进入 denial hint/code，不记录 token/私钥 |
| schema / migration | 无 | 零 DDL，无迁移、无表结构变更 |
| env 面 | 无新增 | `BRIDGE_CRED_DIRECT`、`BRIDGE_CRED_DIRECT_OP` 等 helper 侧既有 env 未变；`BRIDGE_CRED_URL`/token 仍走 capability broker |
| 双写 / 冲突面 | 无 | 不涉及 DB 双写；无配置迁移 |
| shadow / 出口 | 无 | 无 shadow 开关；`direct_mint` 本身默认关闭，配置校验/constructor 对前导零 fail-fast |
| 文档/示例面 | `docs/cred-direct-mint.md`（新）、`deploy/cred-broker.example.json`、本报告 | 文档与实现一致：JWT `iat=now-60s`、`exp=now+9m`（总寿命 10 分钟）、`iss` 规范 JSON number、ref fail-closed |
| 分支/合并面 | 仅推 `fix/cred-mint-audit-fix-20261223`；merge lane 最多推 beta 一次 | 不推 main/beta（merge lane 单次尝试除外）；不删分支 |

## 新问题节

无。

## 分支与自核

- 仅提交并推送本 fix 分支 `fix/cred-mint-audit-fix-20261223`；不推送 main，不删除任何分支。
- 合并尝试（仅此一次，未 force、未重试）：`git push origin HEAD:refs/heads/beta` -> `rc=1`，`! [rejected] HEAD -> beta (non-fast-forward)`；推送后 `git ls-remote origin refs/heads/beta` = `65f01cae4bc65b455ecce0aa336663b3e07cf82f`（未变）。未发生写入；交 keeper/merge lane 合批。
- 分支头自核：`git ls-remote origin refs/heads/fix/cred-mint-audit-fix-20261223` 与本地 `git rev-parse HEAD` 对照一致（最终头见 lane_notify done 的 commit 字段）。
- 合并状态：**已结算，待合并**（合批由 keeper/merge lane 处理）。
- Marker: `CRED-MINT-AUDIT-FIX-DONE`。
