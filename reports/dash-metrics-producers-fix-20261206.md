# dash 指标数据生产者补齐：END 事件 + lease-params.json（2026-12-06）

- 分支：`fix/dash-metrics-producers-20261206`（基于 `origin/main` `067535629177905b5d0bd825dbadff720d260dc2`，骨架检查点 `eaab576978707a96b2c210b338950aff94d33993`）
- 实际后端/hostname：pi-remote（迁移后续作，hostname `f5c2db855c17`；骨架检查点在原租约 `bfc9cc765b0e` 完成，Gate0 双租约均复核 `main=0675356` rc=0）
- 纪律：分支-only，不合 main、不部署；不改 sched 打分/准入（只新增只读生产者）。

## 1. 背景（2026-12-06 实查，已钉死）

- `sessions.jsonl` 近 24h：END 仅 10 条且全 `fail=true`。END 写者只有失败路径（acp-remote coldstart expired / queue exhausted、shim 拒绝/信号），正常 remote 会话完成（TypeExit code 0）不写 END → dash 完成率分母只有失败 → 恒 0%。
- dash 租约表 S(H)/RUL/busy 与 24h RUL 全空：消费者读 `~/.config/bridge/lease-params.json`，但该文件不存在，bridge 与 colab-lab 均无生产者。

## 2. END 事件补齐（恰好一次）

设计：`acpRunner.emitEndOnce`（`cmd/acp-remote/session_sync.go`）用 `endMu+endEmitted` 守卫同一 acp-remote 调用内的 END 至多一条；sesslog 为 nil 时不消费守卫（纯测试构造不写）。落点分三层：

1. **显式终局点**（`handleSessionResult`，`cmd/acp-remote/main.go`）：
   - `res.Exited`：`emitEnd(res.Code, res.Reason, res.Code!=0)` — 正常/异常退出各记真实退出码（此前 `sessionEvent` 恒写 code=0，不可用）。
   - 传输死亡/重连耗尽等不可回退异常结束（stepFatal 尾）：`emitEnd(1, res.Reason, true)`（pump 的 255 未知哨兵不进 END code）。
   - 本地回退完成：`emitEndOnce(code, "local", "local fallback: "+ErrorCode, code!=0)`，backend 如实记 `local`（与 shim `finishRemoteSession` 的 remote-fallback END 口径一致）。
2. **既有失败路径改走守卫**：coldstart teardown（`coldstart.go`，code=1 fail=true）、queue exhausted（`deferred.go`，code=1）替换原 `sessionEvent(KindEnd, ..., true)`（原写 code=0），与后续终局互斥不重复。
3. **runAcp 兜底 defer**：runner 建好后注册，任一终止路径（handleStepError 致命、迁移耗尽、无可用后端等）抵达时按最终 `(code, fatalMsg)` 补一条 END；已写过则被守卫挡下。

不写 END 的路径（会话未终局）：

- 换端 `stepNext`（本后端失败、下一后端继续）：per-attempt 的 `endAttempt` 只记任务日志，不碰 END 守卫。
- 迁移续跑 `stepMigrate`（takeover/migrate，`stdin_offset_gap` 或迁移开启）：会话在新租约以同 sid 继续，END 只能在最终终局写；迁移耗尽走 fatal → runAcp 兜底补 END。

与 shim 的关系：shim 用自身 sesslog 会话 ID 写 END（`cmd/bridge/shim.go`），acp-remote 用本进程 sesslog ID 写 END，两条 ID 各自成行，同一会话 ID 上不重复。dash `measureSession` 按 ID 聚合计数，END 的 code/fail 正确进入完成率分子分母。

单测（`cmd/acp-remote/end_event_test.go`，全部断言**恰好一条**，读回真实落盘的 sessions.jsonl 按 KindEnd 计数）：

- `TestEndEventNormalExitZeroExactlyOnce`：exit 0 → END code=0 fail=false；二次终局不重复。
- `TestEndEventAbnormalExit`：exit 3 → END code=3 fail=true。
- `TestEndEventTransportDeath`：不可回退传输死亡 → END code=1 fail=true，reason 保留。
- `TestEndEventNotOnNextOrMigrate`：换端 0 条 → 新后端 exit 0 后恰好 1 条；迁移 0 条。
- `TestEndEventLocalFallback`：本地回退 → END backend=local code=本地码 fail=(code!=0)。
- `TestEndEventColdStartExpiredExactlyOnce`：coldstart teardown → END code=1 fail=true reason 含 `coldstart expired`；二次 teardown 不重复。

## 3. lease-params.json 生产者

落点：计算与写作在 `internal/sched/leaseparams.go`（与 `leaseHazard` 同包常量同分段，纯只读，不回写 sched 状态）；接线在 dash 进程（`internal/dash/leaseparams_writer.go` + `cmd/bridge/dash.go` 的 `col.StartLeaseParamsWriter(ctx)`），30s 一轮（≤60s 要求），原子写 tmp+rename，失败保留旧文件，目录不存在时 MkdirAll，权限 0600。路径与 dash `defaultLeaseParamsPath` 同口径（`BRIDGE_LEASE_PARAMS` 或 `~/.config/bridge/lease-params.json`；sched 侧 `LeaseParamsPath()` 常量同步，dash 侧行为不变）。

快照来源（只读）：租约文件与 `collectThreePool` 同四源（colab/kaggle/modelscope-cn/modelscope-ai，provider 键映射 colab/kaggle/modelscope）；busy 的 Sessions 来自 `sessions.jsonl` 的 `BuildSessionsAt` 运行中会话按 Backend 精确计数，只计 LastActive 在 5 分钟内仍 running 的会话（防无 END 残会话永久 busy）。events 文件不可读时 `SessionsKnown=false`：不写 busy、samples=0。

只写当前活租约：status ∈ {active, starting}（含 draining 标记的行）且未过期。历史/终态（stopped/lost/过期）不写 —— 联调测试断言 stopped 行在 dash 仍有行（来自租约文件）但 params 全空。

### 危害积分（分段，不是单一 hazard×H）

与 `leaseHazard` 同分段：年龄 <15min 用 busy（λ=1/226.7/min）/idle（λ=1/6.1/min）段，≥15min 用长寿段 λ=0.0015/min（busy 护栏段同值）。跨越 15min 年龄边界时分段积分：

```
Λ(H) = h_now·min(H, 15-年龄) + 0.0015·max(0, H-(15-年龄))   （年龄<15min）
S(H) = exp(-Λ(H))
```

假设：快照时刻 busy 状态在整个 H 内冻结（未来不建模 busy/idle 切换），代码与本报告同口径。

剩余时间截断：有到期时刻时有效视界 `min(H, 剩余)`，S 报「活到 min(H,剩余)」的概率，绝不声称超过租约剩余寿命的存活；`rul_median_s` 按 Λ(T)=ln2 分段求解后封顶剩余时间。不编造 H1 常数：危害常数直接复用 sched 包内 `hazardIdleMedianMin/hazardBusyMedianMin/hazardSurvivorPerMin/survivorAgeMin`。

### samples 口径（model-based，已实证出处）

逐租约真实生命周期历史在 bridge 侧不可得。samples 写 colab-lab H1 KM 校准样本数并全程标注 model-based（文件顶层 `samples_basis` 字段，dash 忽略未知字段；代码注释同步）：

- 出处实查：`colab-lab harness/lease_params.py`：`COLAB_IDLE_N = 114`、`COLAB_BUSY_N = 66`（2026-12-03 日志提取，KM 分段危害；`reports/lease-params-h1-20261203.md` §3.1 同）。
- busy 已知：busy→66、idle→114；colab kind 为空的历史文件按 colab 处理。
- kaggle/modelscope 的 H1 参数为占位（`measured=false`），samples 写 **0**；Sessions 未知同样写 0 —— dash 按 samples<5 隐藏数值、页面显示样本不足（见第 4 节），不冒充逐租约样本。

## 4. 消费端联调与页面样本不足

- 页面小修复（`internal/dash/page.go`）：`survivalValue(v,n,suffix)` 已定义但租约行未使用 — S(H)/RUL 三格改为 `survivalValue(l.s_h_30m, l.s_h_30m_samples)` 等，值为 nil 时显示 `样本不足（n）` 而非 `暂无数据` 空白。
- 联调测试 `TestLeaseParamsProducerFeedsCollectThreePool`（`internal/dash/leaseparams_producer_test.go`）：真实形状四源租约文件 + sessionlog（colab-a 运行中会话、colab-b 已 END）→ `leaseParamInputs` 快照 → 生产者写文件 → `collectThreePool` 真实读回路径。断言：colab-a Busy=true、SH30m/SH2h/RUL 非空且 samples≥5；colab-b Busy=false 且值非空；kaggle-a samples=0 → SH/RUL 为 nil（样本不足语义在数据层）；stopped 租约不进 params；Page 源码含三处 `survivalValue(...)` 调用。

## 5. 双侧基线对账

Go：执行面自备 `/tmp/goroot-dash/bin/go`，`go version go1.27.4 linux/amd64`（禁控制面构建，全程未在控制面构建）。

- 分支：`/tmp/dashwork/bridge`（HEAD 含本提交前工作树 = `eaab576` + 本次改动），`go test ./...` rc=**0**，日志 `/tmp/dashwork/branch-test.log`，`--- FAIL` 计数 0。
- 基线：干净 worktree `/tmp/dashwork/main-baseline` @ `067535629177905b5d0bd825dbadff720d260dc2`（origin/main），`go test ./...` rc=**0**，日志 `/tmp/dashwork/main-test.log`，`--- FAIL` 计数 0。
- 对称差：`diff <(grep -oE "^--- FAIL: [^ ]+|^FAIL.*$" main-test.log | sort -u) <(grep ... branch-test.log | sort -u)` → 无输出，rc=0。失败集双侧皆空，对称差 0。

新增单测（定向）：

- `internal/sched`：`TestComputeLeaseParamsPiecewiseSurvival` / `TestComputeLeaseParamsRemainingTruncation` / `TestComputeLeaseParamsLiveFilterAndSamples` / `TestWriteLeaseParamsAtomicAndWriter` — PASS（rc=0）。
- `internal/dash`：`TestLeaseParamsProducerFeedsCollectThreePool` — PASS（rc=0）。
- `cmd/acp-remote`：`TestEndEvent*` 六个 + 既有 `TestHandleSessionResult*`/`TestColdStart*`/`TestRunner*` — PASS（rc=0）。
- 触及四包全量：`go test ./internal/sched/ ./internal/dash/ ./cmd/acp-remote/ ./cmd/bridge/ -count=1` 全部 ok（rc=0）。

## 6. 纪律核验

- 改动文件（提交前 `git status`/`git diff` 自查）：`cmd/acp-remote/{main,session_sync,coldstart,deferred}.go`、`cmd/bridge/dash.go`、`internal/dash/{page.go,leaseparams_writer.go,leaseparams_producer_test.go}`、`internal/sched/{leaseparams.go,leaseparams_test.go}`、`cmd/acp-remote/end_event_test.go`、本报告。无凭据/密钥/生成物入库（凭据文件 chmod 0600 留在执行面 `~/.config/git/credentials`；迁移租约 `/work/credstage` 不存在，凭据自控制面暂存 `/tmp/credstage/.config/git/credentials` 同源文件写入，未回显、未提交）。
- Gate0（双租约复核）：`git ls-remote https://github.com/stickland1101/bridge` rc=0，`main=067535629177905b5d0bd825dbadff720d260dc2`，骨架检查点 `eaab576978707a96b2c210b338950aff94d33993` 已先行推分支。
- 不改 sched 打分/准入（生产者仅读快照写文件）；不合 main；不部署。
