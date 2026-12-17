# cred-multirepo-v2-0349 结算报告

状态：分支结算完成，`CRED-MULTIREPO-V2-0349-DONE`。本路只更新 `fix/cred-multirepo-v2-20261217`，不推 `main`/`beta`，不部署；合入、部署与部署后线上四仓回测由主会话负责。

## Gate0 与隔离

- 执行器 hostname `8d0a231f43ec`（12 位 hex，但不是控制面主机 `hcss-ecs-47d5`）；`/work` 存在，`/work/bridge/.git` 不存在；`/work` 与 `/tmp` 可用约 107 GiB（>20G）。12 位 hex 未单独作为沙箱证据。
- 本沙箱全局 Git 配置没有 insteadOf rewrite。按任务书绕行方案，使用会话专属 `GIT_CONFIG_GLOBAL=/tmp/lane-cred-multirepo-v2-0349/gitconfig` 补 `url."${BRIDGE_CRED_URL}/v1/git/git/github/".insteadOf=https://github.com/` 与 `credential.helper=!cred-git-helper`；前缀由 `BRIDGE_CRED_URL` 派生。未读取、输出或提交 token。
- capability：`BRIDGE_CRED_ID=2fadf4c0b73b`、`BRIDGE_CRED_LEASE=lease-cred-prod-20261214`、lane `321ff611`、expires `2026-12-17T06:32:49Z`。当前 token 只绑定 `stickland1101/bridge.git`：bridge `git ls-remote` 成功（163 refs），`colab-lab`/`one-agent`/`newapi` 均 HTTP 403。
- 隔离 checkout：`/tmp/lane-cred-multirepo-v2-0349/repo`（唯一后缀 0349）；未写共享 `/work/bridge`。

## 续接说明

上一 turn 的 checkout 在会话迁移后已不可见。按“以磁盘现状为准”，本 turn 从磁盘上的会话记录恢复上下文后重新隔离 clone，没有未提交工作树可恢复；此前 checkpoint 的 `git status` 是干净的。

`fix/cred-multirepo-v2-20261217` 已被 v3-0433 路在同一分支上完成并经 PR #21 合入 `main`（`4d1b072`），远端分支随后删除。v3 路已落地逐仓 exact-repo 多仓实现、四仓端到端测试 `116eeac` 与结算报告 `68ceb3f`。本路不重复实现，只在合入后的 `main` 上核验并结算。

## 核查结论（基于 `main` @ `4d1b072`）

- 四仓 exact-repo capability 的签发与校验：`TestExactRepoFourRepoLeaseReadWriteE2E` 通过真实数据面覆盖 bridge、colab-lab、one-agent、newapi 的 lease bootstrap、lane child 派生、认证 clone/fetch/push（`refs/heads/fix/four-repo`），并验证 bridge 的 child 对另外三仓 fetch/push 均被 `repo-not-allowed` 拒绝。
- ref_allow 子集不变：默认写范围 `DefaultLaneRefAllow()` 为 `fix/*`、`feat/*`；显式 ceiling `BridgeLeaseRefAllow()` 仅额外覆盖 beta/crawl；`investigate/*` 与 `main` 直推仍拒，删 ref 仍需显式 Delete grant 且受 namespace/已合入校验。上述由 `internal/credbroker` 全量测试覆盖。
- 四仓 push 回测路径已以 Go 端到端代码 + 单测形式存在（`internal/credbroker/four_repo_exact_e2e_test.go`），故未另加脚本，避免与 capmint 路重复/冲突。

## 测试结果

全量相关包（通过）：

```text
go test ./internal/credbroker/... ./internal/credtools/... -count=1
ok  github.com/stickland1101/bridge/internal/credbroker  172.240s
ok  github.com/stickland1101/bridge/internal/credtools    0.777s
```

定向四仓回归（通过）：

```text
go test ./internal/credbroker -run 'TestExactRepoFourRepoLeaseReadWriteE2E|TestExactRepoBindingRegression' -count=1 -v
--- PASS: TestExactRepoBindingRegression (0.04s)
--- PASS: TestExactRepoFourRepoLeaseReadWriteE2E (2.49s)
```

`go test ./cmd/acp-remote -count=1` 有一个与本任务无关的 flaky 失败：`TestDeferredSessionNewFrameIsSingleLineNDJSON` 的 `TempDir RemoveAll cleanup: ... directory not empty`；单独 `-count=3` 复跑为 1 失败 2 通过。

## 已验证 / 未验证

已验证：

- 合入后的 `main` 代码在隔离 checkout 中通过 credbroker/credtools 全量测试与四仓 E2E。
- 当前执行器对 bridge 仓的 capability 读写通路可用；另外三仓在当前 token 下确实 403。

未验证：

- 线上四仓实推回读：当前 token 只绑定 bridge，colab-lab/one-agent/newapi 在部署和逐仓 capability/token 映射补齐前仍会 403。这是凭据绑定层的环境阻塞，不是分支代码缺口。
- 未部署、未重启、未做主会话的部署后回测。

## 新问题

- `cmd/acp-remote` 的 `TestDeferredSessionNewFrameIsSingleLineNDJSON` 存在 TempDir 清理竞态（会话目录未空时 RemoveAll 失败），与本凭据面改动无关，建议单独修复或加容错清理。
- 分支合入后被删除，结算需要在本分支上重建并推送报告 commit；未改动 `main`/`beta`。

`CRED-MULTIREPO-V2-0349-DONE`
