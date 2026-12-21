# 6205 删除授权核查与 lane 自删验收（2026-12-19）

- 任务分支：`fix/cred-delete-grant-verify-20261219`
- Marker：`CRED-DELETE-GRANT-VERIFY-DONE`
- 性质：**纯报告 + 验收脚本**。未改权限、未删任何分支、未推 `main`/`beta`。
- 现网基线：`origin/beta` @ `432c671a2573a3d6371c01b816ec3f4eda33c918`
  （`git ls-remote origin refs/heads/beta` 自核）；`main` @ `7d80b3e09d0cbaac732ce4af0a2f5d51ea41911a`。
- 隔离目录：`/work/bridge-cred-del-0933`（从 `/work/bridge` 本地 clone，remote 改回 broker origin；
  未使用共享 checkout）。

## 0. Gate0

| 检查 | 结果 |
|---|---|
| 租约宿主 | `/work` 存在，任务在 `/work/bridge-cred-del-0933` 隔离目录执行 |
| 目标仓 | `git -C /work/bridge rev-parse --is-inside-work-tree` -> `true` |
| remote | `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git` |
| insteadOf | `https://code.stickland.top/v1/cred/v1/git/git/github/` <- `https://github.com/`、`git@github.com:`；cnb 同形 |
| credential.helper | `!cred-git-helper`（走 capability broker，未匿名直连 github.com 私仓） |
| 磁盘 | overlay 108G，Avail **104G** >= 20G |
| 主机名旁证 | `618299bb79fc`（12 位 hex）**未单独作为沙箱证据**；以 `/work` 租约目录、MCP `workspace_info`（control_host=`hcss-ecs-47d5`、remote_root=`/work/bridge`）与 broker remote 为旁证 |

结论：Gate0 通过。

## 1. beta 现头是否含 6205

**含。**

- `git merge-base --is-ancestor 00fdc40 origin/beta` -> rc=0（6205 的代码修复提交）。
- `git merge-base --is-ancestor b3415ea origin/beta` -> rc=0（6205 的结算报告提交）。
- 合入路径：`4da99a2 Merge remote-tracking branch 'origin/fix/merge-delete-branch-root-20261218' into beta`，
  随后 `b3415ea docs(report): settle MERGE-DELETE-BRANCH-ROOT-DONE`。
- 当前 beta 代码仍是 6205 后的语义：`internal/credbroker/capability.go:711`
  `checkDeleteGrant` 不再要求/消费 `Grant.Delete`，只强制 `fix/*`/`feat/*` 源支、
  非保护 ref、push op、`ref_allow`/`ref_deny`；动态 `checkAncestry` 仍要求 live source tip
  是 live beta tip 祖先。`gitrelay.go:412` 与 `bundle.go:158` 都调用该静态门。

## 2. 部署状态：现网行为与“已合 beta 未部署”前提不符（新发现）

任务前提称 6205 未部署、现网 lane 删支仍 403。用本 lane 现网 capability 做**非破坏性**
receive-pack 探针（删除一个不存在的 `fix/*` ref，不可能删掉任何分支）：

```
HTTP=403
{"code":"delete-denied","entry":"git/github","hint":"source branch is not present upstream; cannot prove it is merged into beta","op":"push","scope":"refs/heads/fix/cred-delete-accept-probe-..."}
```

6205 之前的代码（`fcf4b56:internal/credbroker/capability.go`）在同一路径返回的是：

```
{"code":"delete-denied","hint":"ref deletion requires an explicit delete grant for this push"}
```

再用双命令探针交叉确认“已合分支”也能越过静态门：第一条删除已合入 beta 的
`refs/heads/fix/merge-delete-branch-root-20261218`，第二条删除必然越界的
`refs/heads/backup/cred-delete-probe-0933`。broker 在全部命令通过前不会 forward，
响应为第二条的：

```
HTTP=403
{"code":"scope-exceeded","entry":"git/github","hint":"ref is outside ref_allow or the lane policy","op":"push","scope":"refs/heads/backup/cred-delete-probe-0933"}
```

随后 `git ls-remote origin refs/heads/fix/merge-delete-branch-root-20261218` 仍为
`b3415ea...`，未被删除。若现网仍是 6205 前代码，第一条就会返回 explicit delete grant，
不会走到第二条的 scope-exceeded。

普通 `git push --delete`（不存在的 ref）在客户端只显示：

```
error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403
send-pack: unexpected disconnect while reading sideband packet
fatal: the remote end hung up unexpectedly
```

结论：现网 broker 已经表现出 6205 后的 `checkDeleteGrant` 行为，**无法在现网复现
fail-before 403**。这不证明部署的具体 commit，只证明该行为已在线；lane 若仍见 403，
更可能来自 ancestry（源支未合入/不可证）、ref_allow/scope 或其它上游拒绝，而不是
“缺 Grant.Delete”。已用 `lane_notify` 发 milestone：`CRED-DELETE-GRANT-VERIFY-PREMISE-MISMATCH`。

## 3. capability `Grant.Delete` 发放路径代码现状

| 位置 | 现状 |
|---|---|
| `internal/credbroker/dispatch.go:85` | `DispatchSpec.validate` 明确拒绝 `g.Delete`：`dispatch grants are never delete` |
| `internal/credbroker/leasebootstrap.go:185` | `LeaseSpec` 校验明确拒绝 `g.Delete`：`lease grants are never delete` |
| `internal/credbroker/leasebootstrap.go:587` | lease 派生若带 `Force/Delete` 直接 `lease-scope-denied` |
| `internal/credbroker/leasebootstrap.go:694-695` | 派生时清空 `Force/Delete/AllowIntegration/MergeRef`，只可收窄 |
| `internal/credbroker/keystore.go:92-99` | lane entry 注释与字段：`AllowForce/AllowDelete` 对每个 lane entry 保持 false |
| `internal/credbroker/keystore.go:913` | 只有在 keystore entry policy 显式 `AllowDelete` 时，签发带 `Delete` 的 grant 才不被拒 |
| `internal/credbroker/capability.go:987-989` | `DefaultGrants` 固定 `Force:false, Delete:false` |

现网 `GET /v1/capability/self`（token 不回显）实测本 lane：

```
grant entry=git/github ops=['fetch', 'push'] delete=False ref_allow=['refs/heads/fix/*', 'refs/heads/feat/*', 'refs/heads/beta', 'refs/heads/crawl/*'] ref_deny=None grant_type=merge merge_ref=refs/heads/beta
```

即常规 lane 不会拿到 `Grant.Delete`；6205 的静态门修复正是让这类 capability 能删除已合
`fix/*`/`feat/*` 源支，而 ancestry 仍证明合入。

## 4. lane 自删验收脚本

脚本：`scripts/acceptance-cred-delete-grant-verify-20261219.sh`（默认非破坏性）。

- **默认 `--mode static`（安全，可现网直接跑）**：
  1. 读取 `/v1/capability/self`，打印 grant 坐标（无 token）；
  2. 对不存在的 `fix/cred-delete-accept-probe-<pid>` 发 receive-pack delete；
  3. 判据：HTTP 403 且 hint 不是 `explicit delete grant`，而是
     `not present upstream`/`cannot prove it is merged`/`cannot be verified` -> PASS。
  当前现网结果：

  ```
  PASS (post-6205): delete-less lane capability passed the static gate; ancestry refused the missing tip
  SCRIPT_RC=0
  ```

- **`--mode delete --source BRANCH --yes`（破坏性，只在确实要清理已合源支时跑）**：
  真实调用 `bridge branch cleanup -dir DIR -remote origin -source BRANCH -merged-into beta -json`。
  - 部署前（fail-before）判据：`rc=4`、`denial_code=delete-denied`、`delete_output` 含 HTTP 403；
  - 部署后（转绿）判据：`rc=0`、`status=deleted`、`verified_absent=true`。
  由于现网已表现 6205 后行为，本分支**没有**运行该破坏性模式，避免真删支。

历史 fail-before 原文（来自 `reports/merge-delete-branch-root-20261218.md`，非本次现网复现）：

```
403 {"code":"delete-denied","hint":"ref deletion requires an explicit delete grant for this push"}
deny code=delete-denied scope=refs/heads/fix/topic
delete merged source ... HTTP 403
```

## 5. 已合未删清单长度复核

方法（可复现）：`git ls-remote --heads origin` 取 329 个 head；对本地已有对象的 tip 跑
`git merge-base --is-ancestor <tip> origin/beta`，排除 `main`/`beta`。shallow 仓下这是**下界**。

| 项目 | 上轮 audit2 | 本轮 |
|---|---:|---:|
| 远端 heads | 327 | **329** |
| 已合未删（可证 beta 祖先，不含 main/beta） | 204 | **205** |
| 不明保留/未合 | 114+4 保护等口径 | **122**（含无本地对象） |
| 保护 | 2 | **2**（main、beta） |

- 6330 基线的 **193** 个“确已合”分支全部仍在、tip 未变、仍为 beta 祖先（missing=0、tip_changed=0、not_merged=0）。
- 相对上轮 204：**+1**；相对更早 6330 的 193：+12。heads +2，beta 从 `4ae72f7` 前进到 `432c671`。
- 205 是下界：shallow 边界外或本地无对象的已合分支不会计入；未做懒取回/全量比对。

## 6. 测试与冒烟

在本分支（`origin/beta@432c671` 基础上）：

| 模块 | 确切命令 | 结果原文（脱敏） |
|---|---|---|
| `internal/credbroker` 定向删除矩阵 | `go test ./internal/credbroker -run 'TestE2EDeletePolicy\|TestE2EStrictUpstreamCreateFFDelete\|TestBundleDeleteMergedSource\|TestBundleDeleteUnmergedDenied\|TestBundleDeleteDenials\|TestProtectedDeletePatternsMirrorBranchCleanup\|TestDeleteCandidateDoesNotNeedDeleteFlag\|TestDeleteGrantKeystoreAndIssuanceGates' -count=1` | `ok github.com/stickland1101/bridge/internal/credbroker 10.136s`，rc=0 |
| `internal/credbroker` 全包 | `go test ./internal/credbroker -count=1` | `ok github.com/stickland1101/bridge/internal/credbroker 31.933s`，rc=0 |
| `internal/branchcleanup` | `go test ./internal/branchcleanup -count=1` | `ok github.com/stickland1101/bridge/internal/branchcleanup 1.211s`，rc=0 |
| `cmd/bridge` CLI 定向 | `go test ./cmd/bridge -run 'TestBranchCleanupCLI' -count=1` | `ok github.com/stickland1101/bridge/cmd/bridge 0.013s`，rc=0 |
| `cmd/bridge` 全包 | `go test ./cmd/bridge -count=1` | `ok github.com/stickland1101/bridge/cmd/bridge 43.950s`，rc=0 |
| broker CLI 真调用 | `bridge cred doctor -json -capability-only` | rc=0；`ok True mode full ready True`；`broker ok= True detail= healthz HTTP 200`；无 token 输出 |
| 现网删除静态门探针 | `scripts/acceptance-cred-delete-grant-verify-20261219.sh` | `PASS (post-6205)...`，SCRIPT_RC=0（详见 §4） |

说明：探针是真实 broker HTTP + 真实 lane capability + 真实 receive-pack 命令解析；
`bridge cred doctor` 是真实 CLI。破坏性真删支路径未执行（现网已可能真删，见 §2）。

## 7. 新问题

| 现象 | 证据 | 影响 | 建议 |
|---|---|---|---|
| 现网已表现 6205 后行为，与任务“未部署”前提不符 | §2 的 403 JSON 对比与双命令探针；源支仍在 | 无法现网复现 fail-before；直接跑删除验收可能真删已合支 | executor 核对部署版本/前提；删除验收只在明确要清理的分支上跑 |
| `internal/credbroker/keystore.go:92-94` 注释仍称 relay “only honours a deletion when the grant carries Delete” | 与 `capability.go:711` 现语义不一致 | 仅文档漂移，无运行时影响，易误导排障 | 后续顺手更新注释为 6205 后语义 |
| 已合未删计数在 shallow 仓下只能给下界 | `git rev-parse --is-shallow-repository` -> `true` | 可能低估 | 需精确清单时在完整对象库会话复算 |

## 8. 结算

- 只推本分支 `fix/cred-delete-grant-verify-20261219`；不推 `main`/`beta`，不删分支。
- Marker：`CRED-DELETE-GRANT-VERIFY-DONE`
- 状态：已结算，待合。
