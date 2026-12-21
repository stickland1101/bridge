# HIB-WAKE-MERGE：HIB-WAKE-FIX 合并入 main（仅合推，未部署）

日期：2026-12-02（UTC 生成于 22:26Z）
合并 lane：qoder-cn-remote（Colab 租约执行，remote 优先）
会话（conv 代理标识）：`21eb60dd-1713-491d-8d96-4bcbf76e8187`；任务 `ab468e40`
工作目录：`/work/bridge/hib-wake-merge-21eb60dd`（独占目录，含本会话 id）
工具链：go1.27.4（安装于 `~/.local/go`，PATH 已含 `~/.local/go/bin`）

## 结论

`fix/hibernate-wake-rebind-20261202`（WAKE-FIX，五项唤醒根因修复）已 rebase 到当刻
`main` 并以 `--no-ff` 合入 `main` 后推送远端。全量 `go test ./...` 合前/合后基线一致
（47 ok / 0 FAIL / 4 无测试 / RC=0，新增 FAIL=0）。回滚点经 `revert -m1` 树等价自证。

**本文按规定仅完成“合并 + 推送 main”。未部署、未改 spec、未动 acp-remote 分发**——这些归后续监督/部署步。

## G0 门禁（双钉，漂移检测）

| 分支 | 期望 | 实测（ls-remote） | 结果 |
|---|---|---|---|
| `main` | f03989c | `f03989c704eec89bd934687abaa5b7e4d4179e2d` | PASS（无漂移） |
| `fix/hibernate-wake-rebind-20261202` | 85d8d37c | `85d8d37cf93e792b22b088692189b30d0feed055` | PASS（无漂移） |

双钉均与任务给定头一致，无漂移，继续。

## G1 Rebase（fix → f03989c）

- 取树：`git clone --filter=tree:0 --no-checkout`（禁 blob:none；无 checkout）；再 `fetch --filter=tree:0` fix 分支。
- 开工自证检查点：工作分支 `merge/hib-wake-21eb60dd`，提交 `3d1ea48`（含 UTC + main 头 + 被测分支头 + 会话 id），已 push 并 `ls-remote` 自证。
- Rebase 基：`main` @ `f03989c704eec89bd934687abaa5b7e4d4179e2d`（merge-base 原为 `34fec3e`）。
- **冲突：0**（`Successfully rebased`）。与 main 并发改动重叠的文件仅两处，均**按 hunk 自动合并、无冲突**，未做人工改写：
  - `cmd/acp-remote/deferred.go`：+30 / −0 —— WAKE-FIX 的 `loadRequested`/`markLoad`/`loadWasRequested` 与 main 的 DEFERFRAME `compactJSON`/`compactRaw` 单行拼帧**共存**（已逐段核对：head 中两者标记同时存在）。
  - `cmd/acp-remote/main.go`：+150 / −11 —— 变更量为原 fix 集（161）一致，未吞 main 的 DEFERFRAME 内容。
- Rebase 后历史（线性于 f03989c）：

| 原提交 | rebase 后 | 说明 |
|---|---|---|
| 531ade2 | 095f0db | fix(hibernate): re-bind parked sessions instead of silent new-session |
| 69e6f65 | 7033e4f | fix(hibernate): make cross-process thaw offset-safe; defer empty resume |
| 58937da | 0697961 | fix(sessionclient): always rebase attach input to executor stdin offset |
| 8082fb4 | e04009c | docs: HIB-WAKE-FIX report |
| 8698928 | 6cb1acf | fix(wake): wait for token thaw before Pi session-file pre-sync |
| 85d8d37 | bd9f676 | docs: refresh HIB-WAKE-FIX report for final code commit |

- rebased 分支头 `bd9f6760a11e619e3371de3e0ea9a83403e68a4e`，已 push 为检查点分支
  `merge/hib-wake-21eb60dd-rebase` 并 `ls-remote` 自证。
- 变更面（与 main 相对）：15 文件 +1668 / −16（与分支原始改动集一致）。

### Rebase 后构建与相关包测试（G1 测试阶段）

```
$ go build ./...                         # BUILD_RC=0
$ go test ./internal/sessionclient ./internal/dispatch ./internal/archive ./cmd/acp-remote
ok  internal/sessionclient   10.980s
ok  internal/dispatch         0.163s
ok  internal/archive          0.139s
ok  cmd/acp-remote           66.381s
PKGTEST_RC=0   # 0 FAIL
```

## G2 唤醒复现/复测（重绑保真，CODEWORD 等价断言）

仓库内**无独立 shell 复现脚本**（分支报告 §验收 明确原控制面脚本不在租约，以等价集成测试替代）。
按“若在仓内”跑分支自带等价复现/复测，断言重绑保真：

```
$ go test ./cmd/acp-remote -run TestPrepareSessionLoadPushesPiCodeword -v
=== RUN   TestPrepareSessionLoadPushesPiCodeword
--- PASS: TestPrepareSessionLoadPushesPiCodeword (0.02s)     # CODEWORD ORCHID-7788 落在推送的 tar.gz；header id==sid

$ go test ./internal/sessionclient -run TestPumpResumeFrom -v
--- PASS: TestPumpResumeFromCarriesPersistedCredentials        # Hello 携带持久 exec/token，无 create-*
--- PASS: TestPumpResumeFromUnknownSessionFailsExplicitly      # unknown_session → resume_expired，不新建
```

等价于原 repro 的 `CODEWORD FOUND`：**绿**。重绑保真成立，继续合并（未触发 PARTIAL）。

## G3 合并 + 全量对照 + 推送

- 合并方式：`git merge --no-ff fix-rebased`。
- 合并提交：`8f8493731f07b55eebd75f8430196a25e7e59c73`
  - parent1（-m1）= `f03989c704eec89bd934687abaa5b7e4d4179e2d`（main 合前）
  - parent2 = `bd9f6760a11e619e3371de3e0ea9a83403e68a4e`（rebase 后 fix 头）

### 全量 `go test ./...` 基线 vs 合并后（逐包对差）

| 指标 | 合前基线（main=f03989c） | 合并后（8f84937） |
|---|---|---|
| ok 包 | 47 | 47 |
| FAIL 包 | 0 | 0 |
| 无测试包 | 4 | 4 |
| 退出码 | 0 | 0 |

逐包集合对差：`only-in-baseline` 与 `only-in-merged` **均为空**。
**新增 FAIL = 0** → 满足推送门槛。

### 推送与自证

- 推前双钉：`ls-remote origin main` 复核仍为 `f03989c…`（未被他人推进，无漂移）。
- 推送：`git push origin main`（fast-forward `f03989c` → 本报告所在 main 头）。
- 推送后：`ls-remote origin main` 自证新头（见会话末 ls-remote 输出，与本地 `main` 一致）。

## G4 回滚点（revert -m1 树等价自证）

在临时分支对合并提交做 `revert -m1`：

```
$ git revert -m1 8f8493731f07b55eebd75f8430196a25e7e59c73
revert_tree  = f90fdb1a0d01c63fdb1025e6cc62a5cb8a2a243c
parent1_tree = f90fdb1a0d01c63fdb1025e6cc62a5cb8a2a243c    # == f03989c 的树
ROLLBACK_TREE_EQUAL = YES
$ git diff --stat f03989c HEAD   # 空
```

即 `git revert -m1 8f84937` 可精确回到合前 `f03989c` 的树（无残留）。临时分支已删除，未推送。

## 变更文件清单（合入 main）

`cmd/acp-remote/{deferred.go,main.go,resume_state.go,resume_state_test.go,session_load.go}`、
`internal/archive/{tar.go,unreadable_test.go,workspace_manifest.go}`、
`internal/dispatch/{ledger.go,stale_test.go,stale_time_test.go}`、
`internal/sessionclient/{input.go,pump.go,resume_test.go}`、
`reports/hibernate-wake-fix-20261202.md`、本报告。

## 检查点与远端分支

- `merge/hib-wake-21eb60dd` —— 开工自证检查点（`3d1ea48`）。
- `merge/hib-wake-21eb60dd-rebase` —— rebase 后 fix 头（`bd9f676`）。
- `main` —— 本报告落地后推进到合并提交 + 本报告。

## 边界声明

- 仅合并并推送 `main`；**未部署、未改 acp-remote spec/分发、未做任何服务变更**（归后续监督/部署步）。
- 未打印任何凭据；git 全程 `timeout 120`；取树使用 `--filter=tree:0` + no-checkout。

HIB-WAKE-MERGE-DONE
