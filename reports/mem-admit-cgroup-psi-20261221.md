# MEM-ADMIT-CGROUP-PSI-20261221

- 分支：`fix/mem-admit-cgroup-psi-20261221`
- marker：`MEM-ADMIT-CGROUP-PSI-DONE`
- 仓库：bridge；隔离目录 `/work/bridge-memadmit-1503`；会话目录 `/tmp/lane-memadmit-1503/`
- 基线：`origin/beta` = `a015bef7a73be2d433876340692c1ff3d6e44e93`（建分支时 fetch 后实核）。
  本分支**不**合 beta/main。收尾时 `git ls-remote` 显示 beta 已前进到 `402346e627d1f36a06bb71e3b1a52b61c66a3d58`、
  main 到 `53f7c50853d79db53b334b8c034315c16dfea26e`；按护栏保持基线冻结，不 rebase、不 merge。

## Gate0

| 检查 | 结果 |
|---|---|
| hostname 不是 `hcss-ecs-47d5` | `840e3cbf3571`（迁移前为 `3bc6c6226772`），通过 |
| `/work` 存在 | 通过 |
| 目标仓是 git 仓 | `/work/bridge`，通过 |
| remote 经 insteadOf 指向 `code.stickland.top` broker | github https/ssh、cnb https/ssh 四条 rewrite，通过 |
| df 充足 | overlay 108G，可用 106G，通过 |

结论：继续，非 BLOCKED。

## 会话迁移与恢复

执行中发生网关错误/会话迁移，`/work/bridge-memadmit-1503` 与 `/tmp/lane-memadmit-1503` 一度消失。
已推送的 checkpoint `484956cf` 在 origin 上；重建 worktree 后从该分支继续，未重做已完成工作。
迁移前最后一个未提交的小改动（别名在途预留合计）已重新落盘。所有验证证据均在迁移后重跑。

## rg 定位

- `mem_admit`：`internal/sched/colab.go`（`logMemAdmit`、`colabAdmission` 内存/负载门）。
- `sysinfo`：`internal/server/sysinfo.go`、`internal/proto/sysinfo.go`、`internal/client/client.go`、`internal/server/server.go`、`internal/sysprobe/*`。
- `7414` / `7411`：**仓库里没有这两个代码符号**。`rg 7414|7411` 只命中 reports 的 TSV/MD、无关十六进制串；只读参考仓 `/work/colab-lab` 代码里也没有。
  本报告按语义映射：**7414 帧** = `proto.SysInfo` + `/v1/health` 的 `telemetry` 快照；**7411 候选集** = `cmd/bridge/schedwire.go:buildSchedCandidates` 与 `internal/sched/colab_pool.go` 的池候选。

## 失败夹具（红）→ 修复（绿）

在基线 `a015bef7` 的临时 worktree 里用同一组合成夹具真跑，原文（已脱敏）：

```
{"time":"2026-12-21T08:20:03.381912584Z","level":"INFO","msg":"mem_admit","backend":"colab-a","kind":"colab","admitted":true,"used_mb":3085,"reserved_mb":0,"est_mb":4300,"projected_mb":7385,"limit_mb":9373,"mem_total_mb":11028,"max_mem_used_pct":85}
--- FAIL: TestRedMeminfoUndercount (0.00s)
    red_repro_test.go:19: meminfo undercount: admitted, projected=7385 limit=9373 (cgroup should reject)
{"time":"2026-12-21T08:20:03.382910235Z","level":"INFO","msg":"mem_admit","backend":"colab","kind":"colab","admitted":true,"used_mb":6000,"reserved_mb":0,"est_mb":700,"projected_mb":6700,"limit_mb":6800,"mem_total_mb":8000,"max_mem_used_pct":85}
{"time":"2026-12-21T08:20:03.384925714Z","level":"INFO","msg":"mem_admit","backend":"colab-e","kind":"colab","admitted":true,"used_mb":6000,"reserved_mb":0,"est_mb":700,"projected_mb":6700,"limit_mb":6800,"mem_total_mb":8000,"max_mem_used_pct":85}
--- FAIL: TestRedAliasDoubleCount (0.00s)
    red_repro_test.go:38: alias double-count: admitted=2, want 1
FAIL
FAIL	github.com/stickland1101/bridge/internal/sched	0.050s
FAIL
RED_RC=1
```

同一夹具在修复分支（别名候选带上 `instance_id`+`boot_id`）转绿：

```
ok  	github.com/stickland1101/bridge/internal/sched	0.022s
FIXED_RC=0
```

修复后的准入日志（截取）：

```
"msg":"mem_admit","backend":"colab-a",...,"admitted":false,"used_mb":6370,...,"projected_mb":10670,"limit_mb":10584,"mem_total_mb":12452,"max_mem_used_pct":85,"mem_source":"cgroup"
```

## 改动摘要

- `internal/sysprobe/memframe.go`（新）：`MemoryFrame`/`ReadMemoryFrame`。cgroup 优先（Colab 先探 `/var/colab/cgroup/jupyter-children`，再 `/proc/self/cgroup`+mountinfo，再根路径），记录 `Source`/`SourceDetail`/`Note`；含 memory/CPU PSI、`load_per_cpu`、`boot_id`。`DiskGate` 对 UNKNOWN 放行。
- `internal/sysprobe/cgroup.go`：拆出 `readCgroupDir` 复用；`PressureOK` 区分“PSI 真 0”与“没有文件”。
- `internal/sysprobe/telemetry.go`：`ReadExecutorTelemetry` 改用内存帧（cgroup 硬限优先），带来源/PSI/每核负载/boot_id。
- `internal/server/{server,sysinfo}.go`：health 帧与 sysinfo 帧带 `mem_source`、CPU PSI、`load_per_cpu`、`boot_id`、`disk_source`；Kaggle 磁盘标 UNKNOWN 并清零（路径保留），硬门放行。
- `internal/proto/sysinfo.go`、`internal/client/client.go`、`internal/telemetry/telemetry.go`：帧字段贯通（可空字段保持“缺失≠0”）。
- `internal/sched/{mem_account.go(新),colab.go,decide.go,colab_pool.go,probe.go}`：准入内存口径 cgroup 硬限优先；stale/缺失=UNKNOWN 保守放行；候选集按 `instance_id`+`boot_id` 去重，backend 名只进 `Aliases`；别名在途会话/MB 预留仍合计。
- `cmd/bridge/{schedwire.go,shim.go}`、`internal/preflight/preflight.go`：装配身份/来源/stale 字段；shim 对磁盘 UNKNOWN 打 `DISK-UNKNOWN` 并跳过硬过滤。

## PASS_TO_PASS

| 项 | 结果 |
|---|---|
| Kaggle cgroup 可信口径不回退 | PASS：`TestMemoryFrameKaggleCgroupTrusted`（total 取 cgroup 32983，不取 meminfo 16384）、`TestMemAdmissionKaggleCgroupNoRegression` |
| Colab cgroup 优先 | PASS：`TestMemoryFrameColabCgroupBeatsMeminfo`（total 12452 / used 6370，非 meminfo 11028/3085） |
| Windows 可信口径 | **UNKNOWN**：`GOOS=windows` 交叉编译相关包 RC=0；本机无 Windows，未真跑。不能记为 PASS |
| 7411/7414 shadow | 语义映射见上；帧/候选集相关测试 PASS。仓库无同名 shadow 代码，无法按编号跑专门用例 |
| 受影响包回归 | PASS：`internal/sysprobe sched telemetry router client server`、`cmd/bridge`、`internal/preflight` 全部 ok，RC=0 |
| `cmd/acp-remote` | PASS：`env -u BRIDGE_SESSION_TMP go test ./cmd/acp-remote -count=1` → `ok ... 106.135s`，RC=0。注：不 unset 时 `TestEnvPairsForSessionTmpFallback` 会因宿主 `BRIDGE_SESSION_TMP` 污染失败，该失败在未改动的 main 上同样复现 |

## 冒烟（模块 + 确切命令 + rc 原文）

脚本 `scripts/acceptance/mem-admit-cgroup-psi-20261221/smoke.sh`，在仓库根执行：

```
./scripts/acceptance/mem-admit-cgroup-psi-20261221/smoke.sh
```

覆盖：帧（Colab cgroup vs meminfo、Kaggle cgroup、磁盘 UNKNOWN）、候选集去重、内存准入（cgroup 硬限、stale、缺失）。原文尾部：

```
--- PASS: TestMemoryFrameColabCgroupBeatsMeminfo (0.02s)
--- PASS: TestMemoryFrameMeminfoFallbackAnnotated (0.00s)
--- PASS: TestMemoryFrameKaggleCgroupTrusted (0.01s)
--- PASS: TestDiskGateUnknownIsNotHardFilter (0.00s)
--- PASS: TestDedupeCandidatesByInstanceAndBoot (0.00s)
--- PASS: TestPoolAdmissionEvaluatesAliasOnce (0.00s)
--- PASS: TestMemAdmissionUsesCgroupHardLimit (0.00s)
--- PASS: TestMemAdmissionKaggleCgroupNoRegression (0.01s)
--- PASS: TestMemAdmissionUnknownDoesNotReject (0.00s)
--- PASS: TestMemAdmissionStaleDoesNotReject (0.00s)
--- PASS: TestMemAdmissionMissingAvailDoesNotReject (0.00s)
SMOKE_RC=0
```

## 全流程节

- 碰的资源：bridge 仓一个隔离 worktree；`origin/fix/mem-admit-cgroup-psi-20261221` 分支；`/tmp/lane-memadmit-1503/` 下的临时夹具/证据与一个临时基线 worktree（已 remove）。未碰部署、merge queue、promoter、defaults、其它 lane 的 configload 载荷。
- 不存在：cgroup 路径/文件不存在 → `Unknown` 非空，整体 UNKNOWN，不返回全 0；`instance_id` 或 `boot_id` 任一缺失 → 不参与去重（宁可不合并）。
- 空：`memory.high/max` 为 `max` → 有效的“无上限”，不用它伪造硬限；cgroup 无上限时总量退回 meminfo 并标注。
- 旧：旧执行端不报新字段 → 空串/零值，read 侧保持旧口径；telemetry 无时间戳不标 stale（避免把旧执行端一刀切变成 UNKNOWN）。
- 坏：cgroup 读坏/meminfo 读坏 → Source=unknown，准入保守放行，绝不拒绝；磁盘 UNKNOWN → 不进硬过滤。
- 欠账：Windows 运行时口径未真跑（仅交叉编译）；`./...` 全量门在迁移前因宿主并发 lane 资源竞争超时，迁移后按受影响包 + acp-remote 分组跑完，未再跑完整 `./...`；PSI 只进帧/观测，未新增为准入硬门；健康/冷却仍主要按 backend 名键控，身份去重目前覆盖候选集内存记账。

## Sequencing

只推自己的分支；未合 beta/main、未部署、未进本班、未碰 7483/7454/7482/7461/7494/7495/7491/7487 的载荷文件。
checkpoint 在 cred 窗口（本地 15:59–16:14，UTC 07:59–08:14）之前推送（07:47Z）。

## Done 自核

推送后 `git ls-remote origin refs/heads/fix/mem-admit-cgroup-psi-20261221` 复核分支头。
