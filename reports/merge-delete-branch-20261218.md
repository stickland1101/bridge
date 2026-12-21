# merge lane 合入后未删源分支根治（2026-12-18）

- lane: `fix/merge-delete-branch-20261218`
- marker: `MERGE-DELETE-BRANCH-DONE`
- base: `main` @ `4c29f40`（隔离 clone `origin/main`）
- 前置核查：旧支 `@78710bc`（`fix: allow deleting beta-merged source branches via broker capability`）已包含在 `main` 历史中（`git branch -a --contains 78710bc`），无需重做；broker 侧 capability/relay 未改动。

## 根因

1. 现行 `internal/branchcleanup` 虽然用 `ls-remote` 读取**源**分支 tip，但合入证明仍用本地 `-merged-into` ref（默认 `refs/heads/beta`）跑 `merge-base --is-ancestor`。merge lane 常在共享 checkout 的其他分支上合入并推送 beta，本地 `refs/heads/beta` / `origin/beta` 陈旧甚至缺失，导致已合入源分支被判 `skipped-not-merged`（exit 2）或因对象缺失报错，源分支因此未被删除。
2. 另一 checkout 完成合入并推送后，本 checkout 可能没有合入提交对象；仅读本地 ref 无法证明祖先关系，需要按 `ls-remote` 实测实时 tip 并 fetch 缺失对象后重试。
3. 保护名单只覆盖 `backup*` 前缀，未覆盖实际存在的 `*-backup-*` 命名（如 `colab-lab-backup-20261207`）。
4. CLI `error` 路径的 JSON 丢弃了 `report_marker` / `report_action` / `delete_output` 等显式上报字段；人类可读错误路径未打印 marker/action，删除失败的人类输出未打印删除详情，存在“失败信息不显式”缺口。

## 改动

- `internal/branchcleanup/branchcleanup.go`
  - 合入证明改为实时远端：`ls-remote --heads <remote> refs/heads/<target>` 读取目标分支 live tip（`refs/remotes/<remote>/<target>` 归一化映射回远端目标），用源 live tip 与目标 live tip 做 `merge-base --is-ancestor`。
  - 本地缺少 live tip 对象（merge-base exit 128 等非 0/1）时，执行 `git fetch --no-tags <remote> refs/heads/<target> refs/heads/<source>` 后重试一次；不修改本地分支；失败显式 `error`。
  - 结果新增 `integration_tip` 作为 `ls-remote` 实时判据证据。
  - 保护名单补齐 `backup_*` / `*-backup` / `*-backup-*` / `*-backup.*` / `*_backup` / `*_backup-*`、`live_*`；`main`/`beta`/`backup*`/`live*` 仍永不删除。
  - 删除仍严格为 `git push <remote> --delete <refs/heads/...>`，绝不 force；删除后必须 `ls-remote` 复核为空；拒绝/失败状态与 marker 保持显式。
- `cmd/bridge/branch.go`
  - error 路径 JSON 通过嵌入 `Result` 保留 `status`/`ok`/`error`/`report_marker`/`report_action`/`delete_output` 等全部字段；人类错误输出打印 marker/action/delete_output；正常人类输出新增 `integration_tip` 与 `delete_output`。
- `internal/branchcleanup/branchcleanup_test.go`、`cmd/bridge/branch_test.go`
  - FAIL_TO_PASS（先写并保存现行 main 失败输出）：
    - 本地 `beta` 陈旧但远端 `beta` 已合入源分支 -> 必须删除并复核；
    - 另一 checkout 完成合入推送、本 checkout 无实时合入对象 -> fetch 重试后必须删除并复核；
    - `colab-lab-backup-20261207(-local)` 必须受保护；
    - CLI error JSON 必须保留 `report_marker`。
  - 更新现有 fake 用例匹配实时 `ls-remote` 目标 tip 协议，保留全部 PASS_TO_PASS 覆盖。
- `docs/merge-branch-cleanup-20261216.md`：同步实时目标 tip + fetch 重试协议、保护模式、JSON 字段与上报要求。

## 验证

- 现行 main FAIL_TO_PASS 失败输出：`fail-to-pass-before-branchcleanup.log`、`fail-to-pass-before-cli.log`（保存于 `/tmp/lane-merge-delete-branch-20261218-evidence/`）。
- 修复后（日志保存于 `/tmp/lane-merge-delete-branch-20261218-evidence/`）：
  - `go test ./internal/branchcleanup -count=1` -> ok
  - `go test ./cmd/bridge -run TestBranchCleanup -count=1` -> ok
  - `go test ./internal/lanequeue ./internal/dispatch -count=1` -> ok
  - `CGO_ENABLED=0 go build -o ... ./cmd/bridge` -> ok
  - 说明：全量 `go test ./cmd/bridge` 存在与本次改动无关的环境基线失败（`TestRelayEntrypointFailsLoudWhenPolicyDirUnreadable`，权限测试在容器环境下报 Permission denied；本 lane 未改 relay/脚本）；本次相关用例 `TestBranchCleanup*` 全部通过。

## 合入后删源分支

- 本 lane 源分支为 `refs/heads/fix/merge-delete-branch-20261218`，须在本 lane 结算并由合入方按上述工具在合入后删除；`main`/`beta`/备份/`live` 不在删除范围。
- 删除命令约定：`bridge branch cleanup -dir <checkout> -source fix/merge-delete-branch-20261218 -merged-into <target> -json`（先 `ls-remote` + 祖先确认，再 delete，删除后再 `ls-remote` 复核；失败显式 `BRANCH-DELETE-FAILED` / `BRANCH-DELETE-PENDING` + `lane_notify` + 结算报告，不静默）。

## 新问题

无
