BRANCH-DELETE-EXIT-VERIFY-DONE

# Branch delete exit verify — bridge (2026-12-24)

- 分支: `fix/branch-delete-exit-verify-20261224`
- 仓库: `bridge`
- 工作目录: `/work/bridge`
- worktree: `/tmp/branch-delete-exit-verify-wt`
- 基线: `1802d1142b730596da76ff8fe59705e065b84f99` (live main)
- live beta: `b3e188cdee023ddb464f1ec80e4521012031fd0c`
- 性质: 核验 + 最小接线修复（true-delete 开关强制 six-gate enforce）；不真删任何远端分支。

## 1. Gate0

```text
hostname: iZt4ne9ksbcci0hfki66o3Z
pwd: /work/bridge
git remote -v:
origin  https://github.com/stickland1101/bridge.git (fetch) [tree:0]
origin  https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git (push)
ls-remote beta/main:
b3e188cdee023ddb464f1ec80e4521012031fd0c  refs/heads/beta
1802d1142b730596da76ff8fe59705e065b84f99  refs/heads/main
```

- 绑定校验: PASS（beta/main 头与 keeper 记录一致）。
- df: `/` 可用 371M (<20G)，仅写小文件/报告，未写大文件。

## 2. ① 接线面

| 项 | 判定 | 证据 |
|---|---|---|
| merged-only 真删代码/开关在 beta | PASS | `git grep b3e188cd -- internal/credbroker`: `EnvDeleteMerged` 默认 on；`EnvBranchDeleteTrue` 默认 off；`protectedDelete`/`deletableSourceRef` 存在 |
| merged-only 真删代码/开关在 main | PASS | `git grep 1802d11 -- internal/credbroker`: 同上 |
| 部署镜像 (sha 1802d11) 含代码 | PASS | keeper 记录 deployed sha = `1802d114...`，该提交含上述符号 |
| `BRIDGE_CRED_DELETE_MERGED` 现值 | UNKNOWN | 无只读 env 探针端点 (`/healthz` 仅 `{"ok":true}`)；代码默认 on (merged-only) |
| `BRIDGE_CRED_BRANCH_DELETE_TRUE` 现值 | UNKNOWN | 同上；代码默认 off |
| `BRIDGE_CRED_BRANCH_DELETE_GATE` 现值 | UNKNOWN | 同上；代码默认 shadow |

- 最小接线修复: `deleteGateModeFromEnv` 在 true switch 打开时强制 six-gate 进入 enforce，避免 true switch 绕过 PR/in-flight 保护；true switch 仍默认 off，不启用真删。

## 3. ② 真行面

| 项 | 判定 | 证据 |
|---|---|---|
| 已合未删分支清单长度 | PASS (4) | `git ls-remote --heads origin` = 367；本地 object 全在 (missing=0)；`merge-base --is-ancestor` 分类：main/beta 2 + protected 0 + merged-not-deleted 4 + unmerged 361 |
| merged-not-deleted 清单 | PASS | `fix/branch-delete-verify-20261224`, `fix/channel-health-consume-20261224`, `fix/eth-tx443-root-r2-20261224`, `fix/trunk-wiring-verify-20261224`（均在飞/待 PR，不删） |
| 真删已发生证据 | PASS | 历史报告 `fix/branch-delete-verify-20261224` @ `31f32f14`: 491 → 130 merged-only 真删 → 361，130/130 rc=0，删后 130 支 ls-remote 残留 0 |
| 保护名单永不删 | PASS | `protectedDeletePatterns` (credbroker) + `defaultKeepPatterns` (branchcleanup): main/master/beta/crawl*/backup*/live*；PR/in-flight 由 six-gate 保护 |

- 当前远端分支总数: **367**（含本分支推送前）。
- unmerged 保留: **361**（独有提交 >0，不删）。

## 4. 改动与冒烟

- 改动文件: `internal/credbroker/delete_gate.go`, `internal/credbroker/delete_merged.go`
- 构建: `go build ./...` → rc=0
- vet: `go vet ./...` → rc=0
- 模块冒烟: `go test ./internal/credbroker/ ./internal/branchcleanup/ ./internal/branchinventory/ ./internal/branchpolicy/ -count=1` → rc=0
- 存量红: 无（全绿）

## 5. 登记面清单（registry/env/双写/shadow 出口）

- registry/env: `BRIDGE_CRED_DELETE_MERGED` (默认 on), `BRIDGE_CRED_BRANCH_DELETE_TRUE` (默认 off), `BRIDGE_CRED_BRANCH_DELETE_GATE` (默认 shadow)
- 双写: 删除前 allow 审计行 + 删除后 verified 审计行 (`post=absent`)；shadow 行独立 event `use.branch-delete-gate`
- shadow 出口: 2026-12-24 18:00（gate 默认 shadow，之后切 enforce）
- 明文密钥: 无（仅 env 名与默认值）

## 6. 全流程

1. Gate0 校验 hostname/仓库绑定通过。
2. 读取 beta/main 头，确认部署 sha。
3. 只读 ls-remote 盘点 367 支，分类 merged/unmerged/protected。
4. 对照历史报告确认 130 支真删证据。
5. 检查保护名单与 six-gate。
6. 最小接线修复 + build/vet/test。
7. 推送本分支，不部署、不改现网 flag、不真删远端支。

## 7. 新问题

- 部署 env 实际值不可读（仅 healthz），标记 UNKNOWN；需主会话通过控制面读取确认。
- 真删启用 (BRIDGE_CRED_BRANCH_DELETE_TRUE=on) 归主会话认领单；截止: 合并后 30 分钟内由主会话决定。
- 无新增阻塞问题。
