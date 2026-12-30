# reports/ 已归档出仓（指针）

本目录原有 1010 个结算/证据报告文件（约 11.6MB），已于 2026-12-27 出仓，
2026-12-28 经 PR #145 合入 main（merge 4cb32bae）。仓内只保留本指针，
禁止再往 reports/ 写报告（.gitignore 已封，internal/kernel/reports_guard_test.go 守卫）。

去向与取回：

- 完整出仓清单：`docs/security/reports-removal-manifest-20261227.txt`
  （基线 main b884573，共 1010 文件，逐路径列明）。
- 文件内容仍在 git 历史中（出仓前提交），按清单路径从历史取回，例如
  `git show <出仓前提交>:reports/<path>`；历史瘦身（filter-repo）另行裁决，未执行。
- 新的结算/证据报告不要入仓：走 task-table envelope / hidden_files 归档，
  仓内只留可复查句柄（commit/run_id/manifest）。

行：bridge-tdd-1-reports-out。
