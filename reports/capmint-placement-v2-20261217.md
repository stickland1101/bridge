# Capability placement v2（2026-12-17）

目标：同一任务的首次放置、重试和迁移都使用目标仓的 exact-repo capability；每次签发仍绑定所选放置租约。此 lane 不部署、不重启、不修改 insteadOf/refresh 注入。

## 起点证据

- 执行端 `1027dd293406`，`/.dockerenv` 和 `/work` overlay 均存在；约 106 GiB 可用。`/work/bridge/.git` 与 GitHub `insteadOf` 均缺失。使用仅此会话的 broker rewrite 和隔离 partial clone，基线 `a25c80792c9c1c192459c2d7d9f36fec0c833e28`。
- 修复前，同一已派发 capability 经 broker 查询 `refs/heads/main`：`bridge` 返回 `a25c807`，`colab-lab`、`one-agent`、`newapi` 均返回 HTTP 403（Git rc=128）。没有在这三个仓执行写入。

## 新问题

- 基线共享默认 ref policy 含 `investigate/*`，lease 的空 grants 会继承父权限；该路径不能作为这次 dispatch 的安全默认值。
- 正常远端启动先放置并签发，再收到 ACP `session/new`；若进程 `-cwd` 只是占位，启动时不能依赖稍后才到的 `params.cwd` 作目标仓证明。
- 签名路由前，通用代理按连接换租，健康快照和 sticky trace 不能保证 PUT、checkout 探针和 WebSocket 落在同一租约。旧 gate 还在签发/上传私有 env 前探测 origin，workspace 归档又不含 `.git`。影响是下发丢失或误判认证；runner 应使用同一签名落点，先下发本次票，再做受认证的 origin 探针，缺 checkout 时保留明确的就绪失败。
- 网关中断、租约迁移后，未提交的 runner 草稿和旧隔离目录未保留。当前 `65075eb6c129` 有容器标记，`/work`、`/tmp` 均为 overlay（107 GiB 可用），无 `/work/bridge/.git`、无 GitHub rewrite；认证 `/v1/capability/self` 返回 `stickland1101/bridge.git / pi-remote / lease-cred-prod-20261214`。隔离树由认证远端恢复，不把丢失的草稿算作交付。后续按块推 checkpoint。
- `65075eb6c129` 的 `lane_notify blocked` 未送达，配置的 `/usr/local/bin/codeg-mcp` 缺失。下一租约 `e258c9f69d83` 已送达 seq 10 `CAPMINT-V2-0349-RUNNER-TREE-LOST` 和 seq 11 `CAPMINT-V2-0349-RUNNER-REPO-CHECKPOINT`（`milestone`）。再次迁移到 `c31598801ee0` 后旧隔离树不可见；有容器标记和 `/work` overlay（106 GiB 可用），无共享 `.git`、无 GitHub rewrite，认证自检仍只绑 `stickland1101/bridge.git / pi-remote / lease-cred-prod-20261214`。从认证远端恢复 `6d8e130609a6b88994d6c456eb08c5ecac339a05`。当前 `codeg-mcp` 和 `lane_notify` 再次不可用，配置入口缺失（未送达新通知）；按 `docs/lane-notify-inbox.md` 记录，请 keeper 核查迁移后的 wrapper 下发。
- Runner 首轮跨仓用例的失败是测试依赖了旧提示文本；broker 实际返回 HTTP 403 `lease-scope-denied`，无错仓票。现改为断言结构化拒绝码。
- `a9ca874528fb` 的隔离树在下一次网关中断（「会话迁移：旧租约传输中断」）后未保留，首放接线草稿未提交。新租约 `d7a42e167fcf` 已过只读 Gate0：容器标记、`/work`/`/tmp` overlay（107 GiB 可用），无共享 `.git`、GitHub URL 未被 rewrite，认证自检仍返回 `stickland1101/bridge.git / pi-remote / lease-cred-prod-20261214`。凭邻接 `0600` 配置单分支恢复并核头 `c2a7189bb56911bad2135202f59bea20eef4ffc4`。此租约 `lane_notify`/`codeg-mcp` 入口不可用；未送达新通知。上个租约 seq 12 `CAPMINT-V2-0349-CHECKOUT-TREE-LOST`、seq 13 `CAPMINT-V2-0349-RUNNER-BYPASS-FOUND` 有 MCP 回执。
- `ac6921e650cf` 再次迁移丢失旧隔离树，从认证 `b6fb769f038f370631864c39e5f721a01f2c5fb4` 恢复。Gate0：有容器标记和 `/work`、无 `/work/bridge/.git`，overlay 约 106–107 GiB 可用，GitHub 无 rewrite，认证自检只绑 `stickland1101/bridge.git / pi-remote / lease-cred-prod-20261214`。使用邻接 `0600` 会话配置；`lane_notify` 和 `codeg-mcp` 均不可用，未送达新通知。影响：未推草稿丢失；建议继续分块推送，请 keeper 核查迁移后的工具下发。
- 接线走查：`piauth.SyncAll` 会另建未绑定的池客户端；跨进程 resume 会 attach 到仍持旧环境的 adapter。严格模式不能沿用：Pi 配置只同步到已验签的目标，跨进程恢复应在新 adapter 上走 transcript/session/load；同一已放置 adapter 的传输续接不另行签发。
- `e32c605f734b` 和 `4e4e93ca6a5c` 只读 Gate0 均确认容器标记、`/work` overlay（分别 107/106 GiB 可用）、无 `/work/bridge/.git` 和环境 GitHub rewrite。各用邻接非软链 `0600` 配置恢复并认证核头 `b2aaaaec76ba251c695d668dc8c97e90534f1265`，自检均只绑 `stickland1101/bridge.git / pi-remote / lease-cred-prod-20261214`。两个租约均缺 `lane_notify`/`codeg-mcp` 入口；当前 `/usr/local/bin/codeg-mcp` 也缺失（不是仅 delegation socket 不可用）。未送达新通知，按 `docs/lane-notify-inbox.md` §10.1 记录。
- 投递证据旧实现在 PUT 后重读源转录来算指纹，而且仅按行数判断源是否改动；上传期间新增或同长度改写可能被误认成已投递。现在用实际上传快照算指纹，`session/load` 回执后重核源行数和内容，校验失败不推进游标、不报 `MIGRATE-TAKEOVER-OK`。

## 已恢复的检查点

- Broker：`178579487a5cacc9b84060ba423b68c57d77f951`（exact repo 和落点签发）。历史实跑 `go test ./internal/credbroker -run 'Placement' -count=1` 通过。
- Transport：`e41a88996639b8d9dde3740ef4c19f356f978eb2`（签名 backend/lease 约束）。本轮通过认证 `git ls-remote` 从该头恢复。历史测试日志有 `internal/server` `ok`；摘录没有完整命令，本轮会重新回归。
- Runner 锁仓 / 签发检查点：认证远端 `6d8e130609a6b88994d6c456eb08c5ecac339a05`。本轮实跑 `go test ./cmd/acp-remote ./internal/router -run 'TestPlacement|TestCapabilityOnly|TestCredCanaryGateEmptyGrants|TestResolveTokenFile|TestLeaseDirect' -count=1`，两包均 `ok`（退出 0）。包含四仓策略、改仓拒绝、仅用落点自己的 HMAC 密钥、健康正确但签名错绑被拒（409）、密钥错误被拒（401）、共用直连端口被拒。
- 私有 env/checkout：认证远端 `c2a7189bb56911bad2135202f59bea20eef4ffc4`。在 `c31598801ee0` 实跑 `go test ./cmd/acp-remote -run 'TestPlacement|TestCheckoutGate' -count=1`，`ok`（0.206s）；覆盖 `0600` 上传后才用本次票验 origin、错仓不访问、按文件回收。该 checkpoint 尚未接到真实 runner。
- Runner 首放接线：`BRIDGE_CRED_PLACEMENT` 默认关闭，开启后锁仓并验证直连，先下发私有 env 再探测 checkout；禁止本地回退与跨进程旧 adapter attach。此阶段严格迁移及延迟绑定尚未接线，显式拒绝而非走 legacy 路径。实跑 `go test ./cmd/acp-remote -run 'TestPlacement|TestCapabilityOnly|TestCredCanaryGateEmptyGrants|TestCheckoutGate' -count=1`，`ok`（0.273s，退出 0）；`git diff --check` 通过。首轮工具调用在冷编译时达到 120s 限制，无测试结果；上述命令另行重跑成功。
- 两次恢复的同一首放基线：`go test ./cmd/acp-remote -run 'TestPlacement|TestCapabilityOnly|TestCheckoutGate|TestMCP' -count=1`，`e32c605f734b` `ok`（0.185s，退出 0），`4e4e93ca6a5c` `ok`（0.242s，退出 0）。不是严格迁移或 deferred 验收。
- 投递回执：`go test ./cmd/acp-remote -run 'TestDeliveryProof|TestRunTakeoverSequence|TestMigrationRejectsGrownTranscriptUntilGapIsRepushed' -count=1`，`ok`（2.236s，退出 0）。覆盖上传时源增长、同长度内容变化、错 SID 和 legacy 双端 gap 补传；此 checkpoint 未开启严格迁移。
- 四仓现网：`bridge` 以旧票通过认证读和本 fix branch checkpoint push；`colab-lab`、`one-agent`、`newapi` 旧票均为 `repo-not-allowed`，未写这三仓。新票四仓 clone、`fix/*` push 及真实迁移均待 keeper 部署回测；fixture 不作为现网验收。

## 续跑结论 CAPMINT-V2-0349-DONE

- 起点仍是远端目标分支 `0cfb7a6`（未越过，无需 rebase/停线）。网关中断导致上一隔离树丢失；在新宿主 `98064d75a9f3` 经 broker 单分支 clone 恢复，并按磁盘/对话现状续跑，未从零重做前任工作。Gate0：容器标记存在、`/work` 存在、overlay 约 107 GiB 可用、hostname 非 `hcss-ecs-47d5`；GitHub 到 broker 的 insteadOf 仅在会话专属目录注入。`main` 已从 `58967bb` 前进到 `4d1b072`，本 lane 未合并 main，仍由主会话走 PR。
- 根因修复（代码检查点 `c121d19`）：
  - 严格放置模式不再在租约死亡时提前判死：`handleSessionResult` 统一进入迁移，由 `migrateSessionRound` 按 `strictGitPlacement()` 选择路径。
  - 新增 `prepareMigrationPlacement`：先验证具体 backend+lease，再推工作区/装 MCP 隧道，随后才经 `prepareGitPlacement` 向该已验签租约同步 Pi 认证、签发 exact-repo capability、上传私有 env 并做受认证 checkout 探针。准备期不发布 client/credential/MCP wrapper；失败即 `discardGitPlacement`，成功接管后才 `activateGitPlacement`。
  - 严格迁移不调用 `piauth.SyncAll`（不会另建未绑定的轮转池客户端），只调用 `piauth.Sync` 到已验签租约；旧租约路径保持不变。
  - 迁移投递回执测试的种子转录 header 现与 runner 实际服务的 sid 对齐；两个用例原先用错 `sid-resume`（adapter 实际回 `sid-int`），导致投递回执拒绝并误报预算耗尽。
  - 延迟握手单行 NDJSON 测试改为在 `TempDir` 回收前等待 dispatch 循环结束，消除后台写者造成的 `directory not empty` 清理 flake。
- 验证（本检查点实跑）：`go test ./... -count=1` → 全部包 `ok`，退出 0。重点包：`cmd/acp-remote`、`internal/credbroker`、`internal/server`、`internal/router`、`internal/piauth`、`internal/sessionfile`。新增 `TestStrictPlacementMigratesOnLeaseDeath` 覆盖严格模式仍选择迁移。
- 范围内核查：放置 capability 的空 grants 从父租约继承时仍被 placement 策略收窄（父含 `investigate/*`，子只剩 `fix/*`，已有 `TestPlacementNarrowsParentAndBindsDestination`）；非 lease 静态父 token 不能 Derive（已有 `TestLeaseDeriveOneHopOnly`）；exact-repo/ref_allow 护栏未放宽（fix/feat/beta/crawl，main/master 拒绝，delete/force 拒绝）。
- 未完成的外部验证：四仓现网 capability 仍需 keeper 部署后回测；本 lane 不部署、不重启、不合并 beta。`lane_notify`/`codeg-mcp` 在部分租约仍缺失，属已记录的环境问题。
- 新问题：无。
