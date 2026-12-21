# Relay lease Kaggle 4:1 修复报告

## Gate0

- 远端（显式）：https://github.com/stickland1101/bridge.git
-  credential 准备：`mkdir -p ~/.config/git && cp /work/credstage ~/.config/git/credentials && chmod 600 ~/.config/git/credentials && git config --global credential.helper store` → rc=0；`~/.config/git/credentials` 权限 `-rw-------`。
- `git ls-remote https://github.com/stickland1101/bridge.git HEAD` 实测输出：

```text
19e635ccfc02edc3a7455453b29842e6d7c87986	HEAD
```

- ls-remote rc=0；远端 main 头与前提 19e635c 一致，无需重对齐。
- 本地 clone：`/work/bridge-relay-lease-4to1`，从 `origin/main` 切分支 `fix/relay-lease-kaggle-4to1-20261208`，分支头 `19e635ccfc02edc3a7455453b29842e6d7c87986`。
- 本段为骨架 checkpoint，仅验证推送通道；后续段落分段追加，每段推送一次。

## 前提 FAIL

- 自测环境原 PATH 无 `go`；为本分支自测安装 `/usr/local/go` (go1.27.4)，不改仓库、不改部署。
- 前提代码（HEAD 仍为 19e635c 代码树，仅新增测试文件）新增 `cmd/bridge/relay_lease_4to1_test.go`：
  `newRelayGroup` 生产接线 + `name=kaggle-probe` + `lease_file=kaggle-lease.json`，条目
  `backend=kaggle-balsercamps`、`id=K1`、`status=active`、`expires_at=now+1h`，注册 `{kaggle-probe,K1}`。
- 未改校验代码执行 `go test ./cmd/bridge -run '^TestRelayGroupLease4to1AcceptsSlotBackend$' -count=1 -v`，rc=1（预期红）：

```text
=== RUN   TestRelayGroupLease4to1AcceptsSlotBackend
2026/12/07 18:23:38 relay[18880] REGISTER lease reject name=kaggle-probe lease="K1": 无活跃租约
{"ts":1796667818,"level":"error","provider":"kaggle","backend":"kaggle-probe","kind":"leased","event":"error","msg":"registration rejected: lease check failed: 无活跃租约"}
    relay_lease_4to1_test.go:63: 4:1 活跃租约应放行，实际拒绝 reason="无活跃租约": wait register ack: websocket: close 1006 (abnormal closure): unexpected EOF
--- FAIL: TestRelayGroupLease4to1AcceptsSlotBackend (0.02s)
FAIL
FAIL\tgithub.com/stickland1101/bridge/cmd/bridge\t0.029s
FAIL
```

- 复现确认：旧 `verifyLease` 因 `Backend != name` 恒判「无活跃租约」，Kaggle 4:1 注册被拒。

## 设计抉择

- 映射构建点：`cmd/bridge/relaygroups.go:newRelayGroup`。它是 lease_file 从执行端策略进入 relay 的唯一生产接线；
  构建 `map[name][]lease_file`（同名多文件去重），随 `relay.Config` 传入 `Server`。不改 executors/sched，不硬编码 kaggle。
- 新字段：`Config.LeaseFilesByName map[string][]string`。非空时 `verifyLease(name, lease)` 只查 `LeaseFilesByName[name]`：
  - 该 name 无条目 → 直接「无活跃租约」，不回退组文件（防跨文件放行）。
  - 只比 `ID == lease && leaseActive(now)`；`Backend` 仅作租约槽位身份记录，不再要求等于隧道名。
  - 同 ID 存在但不活跃/过期 → 「lease 标识与活跃租约不符」；完全没有该 ID → 「无活跃租约」；读取/解析失败按旧优先级保留。
- 回退语义：`LeaseFilesByName` 为空时逐字保留旧路径（`LeaseFiles`/`LeaseFile` + `Backend==name` + ID + active），
  兼容直接构造 `relay.Config` 的旧调用方与 1:1 组；不是「任意文件任意活跃 ID 放行」。
- 动态后端热加载仍只更新白名单/端口；lease 映射与现有 `LeaseFiles` 一样在 group 创建时固定，残余风险见末段。

## 实现

- `internal/relay/relay.go`：`Config` 新增 `LeaseFilesByName map[string][]string`；`verifyLease` 分流：
  非空映射按 `name` 取文件并调用 `verifyLeaseInFiles(..., requireBackend=false)`；空映射保留旧路径 `requireBackend=true`。
- `verifyLeaseInFiles` 合并原遍历逻辑：新语义只要求 `ID==lease && leaseActive`，旧语义仍要求 `Backend==name`；
  `scopedSeen`（旧=backend 命中，新=ID 命中）保持「无活跃租约 / lease 标识与活跃租约不符 / 读取失败」三类原因可区分。
- `cmd/bridge/relaygroups.go`：构建 `leaseFilesByName[p.Name] = append(..., p.LeaseFile)`（按 name 去重），
  与既有 `LeaseFiles` 一起写入 `relay.Config`；只改 relay 校验接线，未改 executors/sched/部署。
- 原前提 FAIL 测试在改后同一命令转绿：rc=0，`REGISTER OK name=kaggle-probe ...`。

## 测试矩阵

- 命令：`go test ./cmd/bridge -run 'TestRelayGroupLease' -count=1 -v`，rc=0，8/8 子用例 PASS。
- 全部经 `newRelayGroup` 生产接线；Kaggle/MS 同组双文件，grace 关。结论：

```text
--- PASS: TestRelayGroupLease4to1AcceptsSlotBackend (0.01s)
    --- PASS: TestRelayGroupLeaseValidationMatrix/4to1-正例 (0.00s)
    --- PASS: TestRelayGroupLeaseValidationMatrix/错误ID (0.00s)        reason=无活跃租约
    --- PASS: TestRelayGroupLeaseValidationMatrix/过期条目 (0.00s)      reason=lease 标识与活跃租约不符
    --- PASS: TestRelayGroupLeaseValidationMatrix/跨文件ID (0.00s)      reason=无活跃租约
    --- PASS: TestRelayGroupLeaseValidationMatrix/空lease (0.00s)       reason=缺少 lease 标识
    --- PASS: TestRelayGroupLeaseValidationMatrix/MS-1to1-正例 (0.00s)
    --- PASS: TestRelayGroupLeaseValidationMatrix/Colab-1to1-正例 (0.00s)
PASS
```

- 跨文件 ID 用 `name=kaggle-probe` 注册 MS 文件里的 `M1` 被拒，证明未放宽为「任意文件任意活跃 ID」。
- `internal/relay/relay_lease_test.go` 既有 1:1 / grace / 多文件回退用例未改，仍由全量 `go test ./...` 覆盖（见双侧对账）。

## 双侧对账

- 前提侧：`git worktree add --detach /work/bridge-main-premise 19e635c`，head=`19e635ccfc02edc3a7455453b29842e6d7c87986`，tree=`48e65835104130053a8f83c04d075262f1536301`；
  仅额外放入新测试文件（不改测试外代码）。分支侧 head=`dc5f03498fc4d5f77134b49f397081641c2ed3f3`，tree=`ad1b9272438b9db9736ece102c5eea61a18c9fab`。
- 两侧分别后台跑 `go vet ./...` 与 `go test ./... -count=1`（轮询日志，不前台干等）。最终一轮 rc：

```text
premise vet rc=0  premise test rc=1
branch  vet rc=0  branch  test rc=0
```

- 前提侧 FAIL 集原文（仅新测试预期红→绿，单独标注、不计入 symdiff）：

```text
--- FAIL: TestRelayGroupLease4to1AcceptsSlotBackend
--- FAIL: TestRelayGroupLeaseValidationMatrix
--- FAIL: TestRelayGroupLeaseValidationMatrix/4to1-正例
--- FAIL: TestRelayGroupLeaseValidationMatrix/过期条目
```

- 剔除上述 4 条后失败集对称差原文（`diff -u premise_clean branch_clean`）：

```text
```

- symdiff rc=0（`comm -3` 亦无输出，rc=0）。首轮全量曾见分支侧 `TestRelayDisconnectLogsLiveStreams` 偶发超时；
  两侧定点各跑 5 次全 PASS，最终一轮全量干净，判定为负载相关 flake、与本改动无关。

## 残余风险

- name→lease_files 映射在 `newRelayGroup` 创建时固定；策略热变更 `lease_file` 或新增 name 不会即时刷新
  （与既有 `LeaseFiles` 同生命周期），需重建/重启 relay group 后生效。
- 执行端并行 lane 必须以 `-name kaggle-probe` + 租约 ID 注册；若仍用旧 name 或缺 lease，仍按既有语义拒绝。
  本 lane 未做真实部署/端到端联调验证。
- 同一租约文件内复用同一 ID 的多槽位按 ID 视为同一身份（目标语义：ID 即绑定凭证），Backend 仅作槽位身份记录。
- `LeaseGrace` 仍由 `BRIDGE_RELAY_LEASE_GRACE` 全局控制；本次仅验证关态，开态缺省 lease 放行逻辑未改。
- 落点后端：pi-remote 租约名 `colab-a`，hostname `62a424b03b68`（本机 `hostname` 自证；与并行 lane 同落点）。
- 纪律：未合 main、未部署、未重启控制器；只改 relay 校验代码/测试与分支报告。

BRIDGE-RELAY-LEASE-4TO1-DONE
