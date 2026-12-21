# Attempt epoch / fencing 二期候选：交付报告

- 日期：2026-12-16；lane / trace：`e83dc1a6`
- 候选：`feat/epoch-fencing-gpt62sol-20261216`，保留原 beta 基线 `b41db797d66a673e11e2f1e572920466592a8429`。
- 范围：[二期设计与启停门禁](../docs/attempt-epoch-fencing-gpt62sol-20261216.md) + 存储接口与回归。不直推 `main`/`beta`，不部署、不重启，不接生产 receiver/keeper。

## 交付

- **发放与验证**：以 `ticket_id` / `dispatch_id` 定位一次逻辑派发，领取事务提升 epoch；接收侧使用领取时捕获的 epoch。epoch 是排序数据，不是认证凭据。Unified native claim 一次性发放 32 字节随机密钥、只存哈希，续约与终态写入校验密钥和 epoch。接收适配器需要另行认证，并从可信元数据绑定授权和规范化的资源键。
- **Legacy lane 仍是派发权威**：`AcceptDispatchStart` 在 SQLite 写事务中校验绑定、活跃 grant 和 pause，持久占用分支、worktree 及槽位；仅已确认提交的 `Fresh` 可启动。`GetDispatchStartStatus` / 同键重放不授予启动或恢复权限。`SettleDispatchStart` 在可信 verifier 确证后原子写入凭据、释放占用、完成 ticket 并登记补位。
- **Unified DB 隔离**：v4 保留原迁移校验和，只允许 `native` 行被 unified 领取或做 fenced worker 写入。`legacy_mirror`、`unclassified` 可读但无权派发；导入不能覆盖 native 或来源不明的行。镜像按 `(epoch, updated_at)` 严格前进；同 epoch 用逻辑单调时间，官方影子导出不带原始 prompt 或自由文本错误。切换前对账旧行，或另建 shadow 库；不猜来源。
- **回收 / resume**：不确定已投递时保留占用；TTL、`turn_end`、裸 `pending_review`、inbox 和 mtime 都不构成终止证据。转录字节增长是正向活动信号，不增长不等于停止。仅可通过可信 supervisor 附着同一执行代次；凭据必须证明该代次无法继续启动或写入。骨架没有 kill、强制释放、或新会话 resume 入口。启用前需完成认证 receiver/supervisor、持久 grant 截止时间、资源键规范化、停写凭据 verifier、单一派发权威；回滚不得绕过尚未解除的占用。

## 验收证据

| 指标 | 本地结果 | 仍需线上试点 |
| --- | --- | --- |
| 双派为零 | 两个 SQLite 句柄、12 个并发调用仅有 1 次 `Fresh`；重开重放无启动权；分支 / worktree 任一冲突都拒绝；与回收竞态不重新放行。 | 在真实接收器观察实际启动和代次，不用 HTTP 返回次数代替。 |
| 误杀为零 | 骨架不发 kill；暂停、过期、不确定送达和无效凭据不解除已接受占用。确证结算幂等，且只登记一次补位。 | 未测现有 runner/keeper 的误杀率；未来任何回收/停止路径都须对执行句柄及代次做独立验收。 |
| 确证完成 → 替补接受 p95 <60s | 模拟时钟 40 样本 p95/max **30s**。真实时钟、本地 file-backed SQLite、两批各 12 个替补：n=24，p95 **30.377876899s**、max **30.380278173s**，从 verifier 成功到替补接受提交确认。 | 两批是相关样本，使用本地 verifier；未包含生产接收、网络、容量、keeper、消息传递和跨机钟差。上线前须测同一端到端口径、逐槽关联，并计入超时。 |

补位设计保留目标 13 / 硬顶 18 / 下限 8、30s 限速和 pause/resume/rollback。已通过 `go test -p=2 ./...` 的稳定重跑、lanequeue/bridgedb/dispatch 定向回归、围栏/镜像定向 `-race -count=2`。墙钟重现：

```sh
BRIDGE_TEST_WALL_REFILL=1 go test ./internal/lanequeue -run '^TestFencedRefillWallClockPilot$' -count=1 -v
```

## 新问题与处置

| 发现 | 处置 / 状态 | lane inbox seq |
| --- | --- | --- |
| 首次 POST 无 epoch；只保留 `MAX(epoch)` 仍会让低 epoch 快照改写内容。 | 增加接收侧闩锁与镜像序对比较；旧 POST 未接线，不能声称其已被围栏。 | 1 |
| 旧授予超时或取消可能在已送达后写 `abandoned`；旧回收把读取错误或 receipt 当作安全重试；JSONL 缺失也不证明未送达。 | 受闩锁保护的占用不因 TTL/取消释放。旧 ledger 报错或已有送达证据保守归为不确定；启用、回滚前须隔离和对账所有旧未闩锁派发。 | 2, 11 |
| 60s trailing debounce 和 keeper 15min fallback 无法给出 <60s；触发可先于接受被消费；多 engine 可越过事务外槽位检查。 | 设计有界 wake、周期性按状态对账、限速重试及单一 fenced driver（或原子预留+领取）；未改线上执行路径。 | 3, 8 |
| 共表镜像可能被再次领取；v3 只读缺少 authority；续约在等待写锁前采时；错误文本可能回显 prompt。 | v4 来源隔离、v3 只读投影、锁内续约时钟以及官方镜像去错误文本，均有回归。 | 4, 9, 12 |
| 旧租约迁移丢失本地 checkout；首次 push 返回 `HTTP 400`，当时远端无 feature ref。 | 从已成功写入恢复；随后中断的重试实际写入 `66a5a25`，以 `ls-remote` 确认后直接恢复该提交。仅 feature ref 做持久 checkpoint，无 HTTP 403。早期通知暂不可用时向用户直接报告，恢复后补发。 | 5–7, 10, 13 |
| 全量首跑 `internal/server/TestOrphanScanMaxKillsTruncates` 预期 4 个 PGID、仅观察到 3。 | 本候选未改 server/runner 停止策略；基线定向重复 25 次通过，候选 server 重跑和稳定全量重跑通过。保留这次测试不稳定记录，不把它当作生产误杀或已修复。 | 14 |

**合入候选不等于启用。** 远端 feature HEAD 以结算时的 `git ls-remote` 为准；生产三项验收不得从本地结果外推。
