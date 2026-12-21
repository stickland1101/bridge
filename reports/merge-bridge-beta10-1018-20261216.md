# Bridge beta 批合报告（MERGE-BRIDGE-BETA10-1018-DONE）

- lane_id: `lane-mergebridge101018`
- 目标分支: `beta`
- marker: `MERGE-BRIDGE-BETA10-1018-DONE`
- 基线 beta: `964fb22699c7884eb5d3f9e5e047ce8659c1ed23`（首次 `ls-remote` 实测）；push 前复核发现已前进至 `66d7b0ecdf4c0f1f97379c58d8273e950da17245`，已 fetch 新头重新 merge 并重测
- 隔离目录: `/work/bridge-merge10-1018-Wk9whx`
- 临时目录: `/tmp/lane-mergebridge101018`
- 约束: 只合 beta、只 push 一次非 force、不推 main、不部署/重启/改生产配置

## Gate0

- hostname: `c7f73a69c8ba`（12 位 hex，未单独作为沙箱证明）
- 正面核验: `/work/bridge` 存在；隔离 clone 的 `origin` 指向 capability broker URL
  `https://code.stickland.top/v1/cred/v1/git/git/github/stickland1101/bridge.git`
  （目标仓 `stickland1101/bridge`），`ls-remote` 可达
- 磁盘预检: `df -BG /work` 可用约 105G（>=20G）
- 凭据: 走 capability broker（`cred-git-helper`），未匿名克隆私仓，未读取/打印真实密钥
- 抓取方式: 单分支显式 refspec `fetch --filter=tree:0 --no-tags origin refs/heads/<branch>:refs/remotes/origin/<branch>`；
  未使用 `--no-filter` / `--unshallow` / `--find-object`，未做批量 blob 比对

## 分支核查与合并

逐支 `git ls-remote origin refs/heads/<branch>` 核头（初始实测均与任务指定短 sha 一致），并以
`git merge-base --is-ancestor` 判定是否已是 beta 祖先（beta 基线 `964fb22`）：

| # | 源分支 | 远端头 | beta 祖先判定 | 处置 |
|---|---|---|---|---|
| 1 | `fix/broker-ref-policy-20261216` | `ade5aa0d28a17035ccb7f602152afd4525e312e6` | NOT_MERGED | 无冲突合入 `d7d4173eca9eb34a68a581cd03f2e6eea88c2025` |
| 2 | `fix/capability-repo-binding-20261216` | `59e624f3157e027648e32f7e7a1c13e150c4331e` | NOT_MERGED | 无冲突合入 `ac8b7b173a667772f3cbbc93125d5d584f1a7260` |
| 3 | `fix/cnb-cred-broker-20261216` | `d5b273a1f13f4def8658bc920178736cf1871da9` | NOT_MERGED | 无冲突合入 `b51e866e2a473bb8869460794004c464c9527d59` |
| 4 | `fix/cred-lease-exact-repo-v2-20261216` | `e7b2bf107a1dbd7434e4959767340f22d75aa036` | NOT_MERGED | 冲突，已 abort 跳过，未强解 |

- 冲突支详情（`fix/cred-lease-exact-repo-v2-20261216@e7b2bf1`）:
  冲突文件 `cmd/acp-remote/cred_dispatch.go`、`deploy/cred-lease.spec.example.json`、
  `docs/cred-ingress-bootstrap-20261214.md`；按规则执行 `git merge --abort` 后跳过该支，
  未强制解决、未回滚其他分支。
- 本批实际新增合入 3 支（无冲突），合并后本地 HEAD 为 `b51e866`（报告提交前）。

## 并发 beta 移动与重新合并

报告提交后、首次 push 前复核 `ls-remote origin refs/heads/beta`，发现远端 beta 已由
`964fb22` 前进到 `66d7b0ecdf4c0f1f97379c58d8273e950da17245`（`fix/container-memory-impl-v2-20261216`
批次，改动 container memory 相关 deploy/docs/internal metrics/relay/server/sysprobe）。按规则未 force、未直接 push：

1. 显式 refspec `fetch --filter=tree:0 --no-tags origin refs/heads/beta:refs/remotes/origin/beta` 获取新头
2. `git merge --no-ff --no-edit refs/remotes/origin/beta`，无冲突，生成同步合并提交 `bd64130c01baae10d68f1bf57fd9164c17844e25`
3. 在同步后的工作树上重新执行 `go build ./...`、`go vet ./...`、全量 `go test -count=1 ./...`，全部通过后才 push

## 验收与回测

环境：`go version go1.27.5 linux/amd64`；工作树 `/work/bridge-merge10-1018-Wk9whx`。

```bash
go build ./...
go vet ./internal/credbroker/... ./internal/credtools/... ./internal/auditredact/... ./cmd/audit-redact/... ./cmd/acp-remote/...
go test ./...
# 同步新 beta 后复测
go build ./...
go vet ./...
go test -count=1 ./...
```

结果：

```text
首次三支合并后（b51e866 + 报告提交 7238894）: BUILD_RC=0, VET_RC=0, TEST_RC=0（64 ok / 9 no-test / 0 fail）
同步新 beta 后（bd64130）: BUILD_RC=0, VET_ALL_RC=0, FINAL_TEST2_RC=0（64 ok / 9 no-test / 0 fail）
```

说明：同步后首次全量测试出现 1 例非阻塞 flake——`cmd/acp-remote` 的
`TestDeferredSessionNewFrameIsSingleLineNDJSON` 在 `t.TempDir` 清理时报
`directory not empty: .local/state/bridge`（日志 `final-test.log:46-47`）；该包其余测试通过。
聚焦 `-count=20` 复跑 PASS，随后 `go test -count=1 ./...` 全量无缓存复跑 PASS，确认非代码合并失败。
完整日志见 `/tmp/lane-mergebridge101018/logs/{gate0,fetch,merge,build-vet,test-all,sync-merge,final-build-vet,final-test,final-test2}.log`
（本机临时目录，不随仓库交付）。

## 推送与源分支清理

- push 前复核 `ls-remote origin refs/heads/beta`；若已前进则 fetch 新头、重新 merge、重测后再推
- 只向 `beta` 执行一次非 force push；未推 `main`，未部署、未重启、未改生产配置
- push 后 `ls-remote` 核验 beta 新头（见结算消息 / `lane_notify`）
- push 后对已合源分支尝试删除；403/无 delete 权限记录 `BRANCH-DELETE-PENDING` 不阻塞，
  `main` / `beta` 不删除；逐支结果见结算消息「合入后删源分支」节

## 新问题

- 非阻塞：`fix/cred-lease-exact-repo-v2-20261216@e7b2bf1` 与当前 beta（含本批已合三支）存在
  3 文件冲突（`cmd/acp-remote/cred_dispatch.go`、`deploy/cred-lease.spec.example.json`、
  `docs/cred-ingress-bootstrap-20261214.md`）。已按规则 abort 跳过并上报 milestone，未强解；
  建议该支作者基于最新 beta rebase/解冲突后重提。
- 非阻塞 flake：同步新 beta 后首次全量测试中 `cmd/acp-remote` 的
  `TestDeferredSessionNewFrameIsSingleLineNDJSON` 出现 `t.TempDir` 清理竞态
  （`directory not empty: .local/state/bridge`），聚焦 20 次与全量无缓存复跑均 PASS；
  建议后续单独加固该测试的清理/后台写入同步。
- 并发 beta 移动（`964fb22` -> `66d7b0e`）已按流程 fetch 新头、重新 merge、重测，不属于阻塞问题。
- 无其他新的阻塞问题。
