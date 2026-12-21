# ROOTFIX-L3FIX2：池内在途预留从不释放，colab 派发被满池拒绝

日期：2026-12-02
分支：`rootfix-l3fix2-inflight-release-20261202`（合入 `main`）
基线：`main` @ `0507e82`

## 现象

colab 派发全线阻塞：codeg 批量 cancelled（conv 1772–1778）。现场采样
colab-f **真实** `sessions=10` / `max_sessions=58`，健康、空闲，但池准入整池
`admitted=false`；同一时刻 `colab-inflight.json` 里有 49–56 条未过期预留。
手工清空该文件后派发立即恢复，约 8 分钟又涨回 49。

## 根因

池准入（`internal/sched/colab_pool.go` 的 `ColabAdmissionForPool`）给选中租约
记一笔在途预留（`+1`，60 秒 TTL，文件持久化），槽位门限把预留折进 Sessions
（`adj.Sessions = Sessions + inflight`）。但：

1. **从不释放**：`ReleaseInflight` / `ReleaseColabInflight` 全仓**只有测试调用**，
   P0-3 落地时没有接进 acp-remote 的 `runTargets` 热路径，只靠 TTL 兜底。
   而"准入成功 → 绑定失败"的尝试（retry / 队列重选 / 下游 bind 失败）每个都
   记一笔且不交还，重试速率远高于 1 笔/60 秒，TTL 压不住。
2. **一次派发记 7 笔**：`backends.json` 有 7 行 colab kind（colab、colab-a…colab-f，
   L2 动态枚举），`preflight.Choose` 对每行都调 `colabPoolTarget`，每个成功都
   `ReserveInflight +1`。实测过期节奏就是 5 秒一批 ×7。

于是 10 真实会话 + 48 笔幻影预留 ≥ 58，槽位门限（保留 1 槽）整池拒绝，
派发全部拿不到落点。这是记账生命周期缺陷，不是门限/打分问题。

## 改动

不动准入门限、不动打分公式。

- `internal/sched/colab_pool.go`
  - 新增 `ColabAdmissionForPoolReserved(cands, now, sessionSlots) (ColabAdmission, string)`：
    返回本决策**真正写进去**的那笔预留对应的租约名。拒绝路径返回空句柄，
    `ReserveInflight` 写失败也返回空（交还时不会误扣别人的预留）。
  - `ColabAdmissionForPool` 改为薄封装，语义、门限、排序全部不变。
- `internal/preflight/preflight.go`
  - `Target` 增加 `Inflight` 字段：非空表示"本次 Choose 为该租约记了一笔，
    调用方用完必须交还"；一次 Choose 最多一个 Target 带句柄。
  - 新增一次 Choose 内的池决策缓存 `poolCache`：7 行 colab 共用同一份池决策，
    池准入只评估/预留一次（一次派发 = 一笔预留），复用行不重复认领。
  - 胜出路径用 `ColabAdmissionForPoolReserved` 并挂句柄；`healthByLease`
    落空这种不该发生的路径先交还再退回老路径，不带着预留退出。
- `cmd/acp-remote/inflight.go`（新）
  - `inflightHold`：`hold` / `release` / `releaseAll` 全部幂等且 nil 安全，
    重选循环不会重复记账，交还也不会误扣别人的预留。
- `cmd/acp-remote/main.go`
  - `acpRunner` 持有 `inflight`；`runTargets` 每轮换端先交还上一笔再接手本轮，
    `defer releaseAll()` 兜底所有退出路径（成功/失败/换端/本地回退/取消/致命）。
  - 首个 `Welcome`（绑定成功）立即交还：会话从此由执行端 health 的 `sessions`
    计数，预留使命结束，不能在同一 60s 窗口里双重占槽。
- `cmd/acp-remote/migrate.go`
  - `migrateSession` 换租约前交还旧预留、接手新预留；成功/失败/再改选都交还。
  - `migrationTarget` 交还被试过或弃用目标上的预留（只有被选中的落点能承接）。
- `cmd/acp-remote/session_sync.go`（顺带，同域）
  - `sessionSyncer.syncOnce` 加 `runMu` 串行：ticker / `turn_end` 行 / 迁移后
    立即同步三个触发源会并发 `Pull`，`sessionfile.Puller` 的增量偏移不是并发
    安全的（基线 `0507e82` 上 `-race -count=3` 必现 DATA RACE）。

## 测试

新增（红→绿，均已验证）：

- `internal/sched/colab_pool_test.go`
  - `TestColabAdmissionForPoolReservedHandle`：准入返回句柄，交还后归零
  - `TestColabAdmissionForPoolRejectHasNoHandle`：拒绝不记账
  - `TestRepeatedBindFailureDoesNotSaturatePoolGate`：60 次"准入成功→绑定失败
    并交还"仍能持续准入
  - `TestPhantomInflightSaturatesPoolGate`：对照组，47 笔不释放必饱和（复现现场）
- `internal/preflight/preflight_inflight_test.go`
  - `TestChoosePoolReservesAtMostOncePerDispatch`：一次 Choose 总预留 ≤1
    （旧实现实测 7 笔，探针 `inflight=map[colab-f:7]`）
  - `TestChoosePoolRejectsWithoutReserving`：拒绝路径零记账
  - `TestChoosePoolRepeatedBindFailureKeepsAdmitting`：反复 Choose+release 不饱和
- `cmd/acp-remote/inflight_test.go`
  - `TestInflightHoldIdempotent`：hold/release 幂等、nil 安全、不误扣
  - `TestRunTargetsReleasesInflightOnBindFailure`：拨号失败也交还
  - `TestRunTargetsReleasesInflightOnBindSuccess`：首个 Welcome 后立即交还
    （会话仍活着时断言文件里 0 笔）
  - `TestRunTargetsReselectDoesNotDoubleCount`：换端不重复记账
  - `TestMigrationTargetReleasesUnusedInflight`：迁移改选交还弃用目标的预留

命令与结果：

```
go build ./...                 # exit 0
go test ./...                  # exit 0，47 个包全部 ok，无 FAIL
go test -race ./cmd/acp-remote/ ./internal/preflight/ ./internal/sched/
                               # 全绿（-count=2）
```

红态验证：把 `inflightHold.hold` 改成 no-op（等价于"未接线"）后，
`TestRunTargetsReleasesInflightOnBindFailure` / `...OnBindSuccess` /
`TestInflightHoldIdempotent` 立即失败（"实际还剩 1 笔"），恢复后全绿。

## 未做 / 后续

- `cmd/bridge`（`exec.go`、`artifacts.go`、`agent.go`）也调 `preflight.Choose`，
  同样只靠 TTL 交还。一次 Choose 现在最多 1 笔、且这些进程一次性短命，风险已
  大幅下降；彻底收敛需要在那些调用点也做 hold/release（本次文件域外）。
- 池决策缓存后，7 行 colab 会产出 7 个**同租约**的重复目标，runTargets 仍会
  逐个重试（绑定失败时 7 次无意义拨号）。预留已不会重复记账；若要进一步省，
  可在 `Choose` 里按租约去重 Ordered。
