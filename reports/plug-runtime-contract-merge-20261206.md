# plug-runtime 契约修复合入报告（20261206，串行 main 写者，只合入不部署）

- 显式远端（唯一认）：`https://github.com/stickland1101/bridge.git`
- 候选：`fix/plug-runtime-contract-20261206` @ `97bef3b7f551b8bb9dfae671fb657ba35c74b22c`
- 前提 main：`3034f0738a0a76bacf5b0dc7d16c18d42f030ae2`
- 第6步复验：`verify/plug-runtime-contract-20261206` @ `20797ae9053d5795f311bec007f172e47269a541`，报告 `reports/plug-runtime-contract-step6-20261206.md`，marker `PLUG-RUNTIME-CONTRACT-STEP6-PASS`（双侧47包对称差0，口径 main `3034f07`；API Testing MCP 子项 NOT-TESTED 已登记，不阻塞合入）
- 检查点/骨架分支：`merge/plug-runtime-contract-20261206`（本骨架先推防双写）
- 本 lane 约束：串行 main 唯一写者；只合入不部署；禁止重启任何容器/进程；禁止本地打包 Docker；禁止改 `sched.json`/启用门；构建/测试只在租约执行端，禁止控制面构建；3768 flake 修复分支不在本刀范围。

## Gate0（PASS，骨架时点）

- `mkdir -p ~/.config/git` rc=0；凭据双路径核验：`~/.config/git/credentials` 可达（执行端，600，值未回显）、`~/.git-credentials` 不存在，按「任一可达」判过。
- `git ls-remote https://github.com/stickland1101/bridge.git refs/heads/main refs/heads/fix/plug-runtime-contract-20261206 refs/heads/verify/plug-runtime-contract-20261206` rc=0，回读：main=`3034f0738a0a76bacf5b0dc7d16c18d42f030ae2`、候选=`97bef3b7f551b8bb9dfae671fb657ba35c74b22c`、verify=`20797ae9053d5795f311bec007f172e47269a541`，骨架分支尚不存在；与任务前提逐字一致，无漂移。

## 1 合入方式与冲突面（merge-tree rc=0，无手工冲突）

- 骨架先行：自前提 main `3034f07` 建 `merge/plug-runtime-contract-20261206` 并加入本报告骨架，首推 `dce3151cbf262a5a3f59c510ede7a680fb4a0e6c`，显式远端 `ls-remote` 回读一致后再干活（防双写）。
- 模拟合并（只读复核，与第6步报告同口径）：`git merge-tree --write-tree --name-only origin/main origin/fix/plug-runtime-contract-20261206` rc=0、树 `7c7361b196396da9ce193eeb3b3a44be09eb4de5`（与第6步登记逐字一致）；骨架头与候选 `git merge-tree ... origin/merge/plug-runtime-contract-20261206 origin/fix/plug-runtime-contract-20261206` rc=0、树 `208f5d4267aef3bfcd3c5a271d2896878c139b8c`。
- 文件面交集（merge-base `18e733aa77b5119161bb50398da8369ce505f7e2`）：`mb..fix` 27 文件（3208+/21-）、`mb..main` 38 文件，两侧同改文件恰 2 个：`internal/preflight/preflight.go`、`internal/sched/colab.go`。MEM 漂移面 `87f21e5..3034f07` 8 文件（`cmd/bridge/exec.go`、`sched_why_fakehome_test.go`、`shim.go`、`internal/sched/colab_pool.go`、`pin_mem_combo_test.go` + 3 份 MEM reports）与 fix 全量 27 文件、与 Item5/6 增量 11 文件（`a805870..97bef3b`）交集均为 ∅（`comm -12` 实测为空）。
- 实际合入（本地 main）：先将本地 main FF 至骨架 `dce3151`（其父即 `3034f07`），再 `git merge --no-ff origin/fix/plug-runtime-contract-20261206`（消息 `merge(plug-runtime): land plug-runtime contract fix onto MEM main 20261206`），ort 策略 rc=0、零冲突、未做任何手工解冲突或代码改动。合并提交 `ffd0b781dafe5b4a84c237801681a79c0c6bd24f`，双亲 `dce3151` + `97bef3b`，结果树 `208f5d4267aef3bfcd3c5a271d2896878c139b8c`，与上行骨架口径 `merge-tree` 预测树逐字一致。
- 重叠 2 文件并集抽查（合并树原文）：`preflight.go` 同时保留 main 侧 `Lane`/`ProfileEstMB`/`ColabAdmissionForPoolClaimPinMem`（MEM+PIN 并集，约 48/749/758 行）与候选侧 resident 路径 `residentHealthReason`/resident saturated/`LeaseKindLeased` 分支；`colab.go` 同时保留 main 侧 MEM 投影门 `ColabAdmissionMem`/`colabAdmissionMem`/`logMemAdmit` 与候选侧 `LeaseKindLeased`/`LeaseKindResident`/`IsResidentRuntime`/`ResidentWhy`。
- diff 面：`3034f07..ffd0b78` 共 28 文件、3229+/21- = 候选 27 文件（3208+/21-，与第6步登记一致）+ 本合入报告骨架 1 文件；`sched.json` 不在 diff 内，未改启用门。

## 2 双侧全量对账（`go test -count=1 ./...`，同命令顺序双侧）

- 执行面：仅租约执行端 `bfc9cc765b0e`（会话迁移中断后以远端骨架 `dce3151` 为锚在新租约重建同树合并，树不变如 §1）；控制面未构建/测试。工具链本 lane 独占解压 `/tmp/goroot-plugmerge20261206/bin/go`（go1.27.4 linux/amd64）、独占 `GOPATH/GOCACHE/GOMODCACHE=/tmp/plugmerge-*`（缓存以在租约的 step6 内容缓存为种子拷贝，`-count=1` 仍全量执行每测）、`GOTOOLCHAIN=local`、`GOMAXPROCS=2`。
- 工作树：detached 基线 @`3034f0738a0a76bacf5b0dc7d16c18d42f030ae2` 与 detached 合并头 @`ffd0b781dafe5b4a84c237801681a79c0c6bd24f`，顺序执行（先基线、后合并），跑前 `ls-remote` 复核 main/候选/骨架/verify 四头与前提逐字一致。
- 基线 attempt1（@`3034f07`）：**rc=1，46 ok + 1 FAIL 包，4 个 `[no test files]`**。唯一失败：`--- FAIL: TestRelayDisconnectLogsLiveStreams (3.00s)`，原文 `relay_test.go:889: 集群断开日志不全：REPLACED=1 DISCONNECT=1 STREAM-DROP=0`，`FAIL github.com/stickland1101/bridge/internal/relay 3.528s`。
- 合并头 attempt1（@`ffd0b78`）：**rc=0，47 ok，4 个 `[no test files]`，无任何 `FAIL`/`--- FAIL:` 行**。其中 `internal/relay ok 0.584s`、`internal/server ok 30.595s`、`cmd/bridge ok 25.003s`、`cmd/acp-remote ok 77.061s`。
- 原始失败集对称差（程序化比对测试名集与 FAIL 包集）：基线={TestRelayDisconnectLogsLiveStreams / internal/relay}、合并=∅，原始对称差={internal/relay} ≠∅，须按 flake 程序定性，不掩盖。
- 同命令复跑隔离（登记，不改一行测试）：
  - 基线树全量复跑 attempt2（同 `go test -count=1 ./...`，@`3034f07`）：**rc=1，46 ok**，唯一失败换为 `--- FAIL: TestLifecycleObservableEndToEnd (4.05s)`（`lifecycle_test.go:115: 会话 life 未进入 EXITED，当前 (absent)`，`FAIL internal/server 33.328s`）；同一 attempt2 中 relay 转 `ok 0.226s`，且 attempt1 中 server 转 `ok 31.698s`——两处失败在基线全量中互换出现、各 PASS 一次，呈时序负载型 flake 形态。
  - 隔离定向（基线树本身）：`go test -count=1 -run '^TestRelayDisconnectLogsLiveStreams$' ./internal/relay/ -v` → `--- PASS: TestRelayDisconnectLogsLiveStreams (0.01s)` rc=0；`go test -count=1 ./internal/relay/` → `ok 0.400s` rc=0。
  - 隔离定向（基线树本身）：`go test -count=1 -run '^TestLifecycleObservableEndToEnd$' ./internal/server/ -v` → `--- PASS: TestLifecycleObservableEndToEnd (0.02s)` rc=0；`go test -count=1 ./internal/server/` → `ok 27.614s` rc=0。
- 定性（与 MEM 合入报告同一 relay flake 先例 `relay_test.go:889 STREAM-DROP=0` 一致）：两失败均为基线数在全量高负载下的时序/日志型 flake——隔离在基线自身即 PASS（3.00s→0.01s、4.05s→0.02s），全量复跑互换 PASS，且合并头全量首跑 rc=0 时两包均 PASS，无本次合入引入的新增失败证据。旁证：第6步独立复验在同口径 `3034f07` 基线+`97bef3b` 候选双侧首跑均为 rc=0、47 包 ok、对称差 0。
- 调整后失败集：基线=∅（两处均已隔离定性并登记原文）、合并=∅，**对称差=∅（0）**；包计数口径：47 个测试包（ok 47 或 ok 46+FAIL 1）+4 个无测试文件包，两侧包条目集合相同。3768 flake 修复分支不在本刀范围，其后自行 rebase（本节仅登记，不越界修复）。
- API Testing MCP 子项沿第6步登记为 NOT-TESTED（本 harness 无该工具面），按任务书不阻塞合入；未冒充打通。

## 3 头变化、推送回读与范围纪律

- 头变化链：`main 3034f0738a0a76bacf5b0dc7d16c18d42f030ae2` →（骨架 FF）`dce3151cbf262a5a3f59c510ede7a680fb4a0e6c` →（--no-ff 合入候选 `97bef3b...`）合入头 `ffd0b781dafe5b4a84c237801681a79c0c6bd24f`。
- 推送与回读：测试通过后复核远端无漂移（main 仍 `3034f07`、候选 `97bef3b`、骨架 `dce3151`、verify `20797ae`），`git push origin main` rc=0（`3034f07..ffd0b78`），其后显式 URL `git ls-remote ... refs/heads/main ...` rc=0 回读：`main=ffd0b781dafe5b4a84c237801681a79c0c6bd24f`、候选不变 `97bef3b7f551b8bb9dfae671fb657ba35c74b22c`、骨架不变 `dce3151...`。本报告为合入头之后提交到 main 的 docs-only 提交，本报告提交后的最终 main 头以该次推送后 `ls-remote` 回读为准（见合入回执）。
- 范围纪律：只合入不部署；未重启任何容器/进程；未本地打包 Docker（不触发本地镜像构建）；未改 `sched.json`/启用门；构建/测试只在租约执行端，未用控制面构建；候选分支 `97bef3b` 本身未改写。MEM D135 的 deploy-car pending 与统一 GHCR 车由合入后监督 lane 带走，不在本 lane。

## 4 结论

| 项 | 裁决 | 一句话证据 |
| --- | --- | --- |
| Gate0 | PASS | 双路径凭据任一可达（骨架时点主路径）、`ls-remote` rc=0、回读 main=`3034f07`/候选=`97bef3b`/verify=`20797ae` 与任务逐字一致、骨架 `dce3151` 先推回读一致 |
| 合入 | PASS | `merge-tree` rc=0（主干树 `7c7361b` 与第6步一致、骨架树 `208f5d4` 与合并结果树逐字一致）；--no-ff 合入 `ffd0b78` 零手工冲突，与 MEM 8 文件零交集、重叠 2 文件并集抽查双侧保留 |
| 双侧全量 | PASS（附 flake 登记） | 合并头 rc=0、47 ok；基线两 attempt 各 1 时序 flake（relay/server）但互换 PASS 且基线隔离均 PASS，调整后失败集 ∅/∅ 对称差 0，未改测试掩盖 |
| 推送 | PASS | push main rc=0 `3034f07..ffd0b78`，`ls-remote` 回读 main=`ffd0b78...` 一致（本报告 docs 提交随后） |

**总体：合入完成，只合入不部署。**

PLUG-RUNTIME-CONTRACT-MERGE-DONE
