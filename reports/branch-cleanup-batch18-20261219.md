# 分支清理 batch18 结算（20261219）

## 合入后删源分支

- source_ref: refs/heads/fix/canary-2f16d16-bridge-20261219
- integration_ref: refs/heads/beta
- integration_tip: febb07a3468fa3a2e53acca676675f110266f853 （ls-remote 实测 beta 实时头）
- merged_commit: d8dbf4c3f18d4af72b8efc6891c56318ec0991ac （main 头，同 beta 祖先）
- cleanup_status: deleted
- delete_command: git push origin --delete refs/heads/fix/canary-2f16d16-bridge-20261219
- delete_result: 成功；remote ref 已删除，未使用 --force / -f / +refspec
- ls-remote_verify: 空输出（git ls-remote --heads origin refs/heads/fix/canary-2f16d16-bridge-20261219 无匹配，verified_absent=true）
- report_marker: BRANCH-DELETE-VERIFIED refs/heads/fix/canary-2f16d16-bridge-20261219
- lane_notify: n/a（删除成功，无 blocked/pending）
- pending_cleanup: 无

## 远端分类扫描（ls-remote 全扫）

远端非保护分支共 121 个（排除 main/beta）。分类结果：

- merged-not-deleted（已合并未删，经祖先核实后删除）：1 个
  - fix/canary-2f16d16-bridge-20261219（d8dbf4c，已主 beta 与 main 祖先）
- unmerged-valuable（未合并，保留）：其余 120 个（fix/* / feat/* / investigate/*）
- conflict：无（merge-base 祖先检查均未出现冲突）
- superseded：未见被新版分支取代的明确候选
- reported-logged：无新增需入账报告
- protected（永不删）：main、beta

## 冒烟测试

- go test ./internal/branchcleanup ./cmd/bridge -count=1：PASS
- CGO_ENABLED=0 go build ./cmd/bridge：PASS
- git ls-remote --heads origin | grep canary-2f16d16：无匹配（验证远端分支已不存在）
