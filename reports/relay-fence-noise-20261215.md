# RELAY-FENCE-NOISE-DONE

分支：`fix/relay-fence-noise-20261215`（从 bridge `beta` `2f7a154` 切出）
目标：bridge `beta`（只推修复分支；不合入 beta/main、不部署）
Marker：`RELAY-FENCE-NOISE-DONE`

## 问题（问题扫描 #48）

relay 日志长期高频出现：

- `FENCE-REJECT op=forward name=colab/colab-b/c/f/h ... gen=0 token=`
- `RELAY-STREAM-DROP ... err=<nil>`

09:47-09:49 仍约 5 + 9 条/分钟，淹没真故障。

## 根因

1. **空载不等于 fencing 冲突**：`ServeBackend` 接受探活连接时按当前 `agents`
   快照 fence；空载后端没有持有者，快照到零值 `gen=0 token=`。随后
   `handleConn` 走 `agentForFence`，把零 fence 与“当前无持有者”也当成
   FENCE-REJECT 记录。面板/探活对每个空载 backend 每 5 秒打一次，5 个空载
   colab 名字（colab/colab-b/c/f/h）在 60s 窗口下正好持续 ~5 条/分钟；
   另外 `logEmpty` 的 30s 窗口还会额外刷空载日志。
2. **注册竞态误报**：accept 时无持有者、随后执行端恰好注册上来时，连接仍带
   零 fence，旧逻辑同样记 FENCE-REJECT。
3. **正常关闭被当故障刷屏**：健康探活/请求结束导致执行端正常关闭流
   （`err=<nil>`），旧路径逐条按 backend 记 `RELAY-STREAM-DROP`；已有 60s
   抑制在 9 个后端上仍形成 ~9 条/分钟。

## 改动文件

- `internal/relay/fencing.go`
  - `agentForFence` 区分空载 / stale：当前无持有者返回 `empty=true`，不记
    FENCE-REJECT；当前有持有者但来者是零 fence（accept 后刚注册的竞态）时
    采用当前持有者转发；只有“当前确有持有者 + 非零旧凭证不匹配”才记
    FENCE-REJECT。
  - `FENCE-REJECT` 抑制窗口 60s → 5 分钟。
- `internal/relay/relay.go`
  - `handleConn` 仅在 `empty` 时走 `logEmpty` 快速 503，不调用 fence 拒绝
    日志、不产生 stream-drop。
  - `emptyLogWindow` 独立提取为 5 分钟（原 30s）。
  - `streamDropLogWindow` 60s → 5 分钟（仅 `err=<nil>` 分类；`err != nil`
    真异常仍逐条记录、不抑制）。
- `internal/relay/relay_fence_noise_test.go`（新增）
  - 空载探活 20 次：503、零 FENCE-REJECT、零 RELAY-STREAM-DROP、杀流计数 0、
    空载日志聚合 1 条。
  - 空载日志窗口聚合：首条立即记、窗口内只累计、过期带出“此前 19 次未记录”、
    不同 backend 独立计数。
  - 零 fence 注册竞态采用当前持有者转发且零 FENCE-REJECT。
  - 真 stale 非零旧凭证仍 503 + FENCE-REJECT（真错误可见性保留）。
  - 空载 + 旧 snapshot 仍快速 503，不误记 FENCE-REJECT。

## 抑制口径

| 事件 | 口径 |
| --- | --- |
| 空载 forward 连接 | 快速 503；不记 FENCE-REJECT；不记/不计数 RELAY-STREAM-DROP；`BACKEND <name> 空载` 按 backend 5 分钟窗口：首次立即记，之后带“此前 N 次未记录” |
| 真 stale forward（有当前持有者 + 非零旧凭证不匹配） | 仍 503 + `FENCE-REJECT op=forward`，按 (op,name) 5 分钟窗口首条+汇总 |
| close/unregister 旧凭证拒绝 | 语义不变；`FENCE-REJECT op=close/unregister` 按 (op,name) 5 分钟窗口首条+汇总，不被 forward 噪音吃掉 |
| `RELAY-STREAM-DROP err=<nil>` | 按 backend 5 分钟窗口首条+汇总计数 |
| `RELAY-STREAM-DROP err!=<nil>` | 逐条记录，绝不抑制 |
| 有执行端的正常转发 | 语义不变；fence 匹配/零 fence 竞态均正常 Open 流 |

## 测试结果

环境：Go 1.27.5；所有临时/缓存写 `/tmp/lane-relay-fence-noise-0946/`。

- 新增用例 + 既有 fence/stream-drop 用例：全部 PASS。
- 相关包 `go test ./internal/relay ./internal/dash ./internal/tunnel ./internal/router -count=1`：全部 ok。
- `go vet ./internal/relay` 无输出；`gofmt -l internal/relay` 无输出。
- 全仓 `go test ./... -count=1`（含 skip 环境用例）与本分支/基线对比：
  - 本分支与基线 `2f7a154` 均有 3 个环境相关失败
    （`internal/archive` 2 个、`internal/client` 1 个）：测试用 unix socket
    路径在 `/tmp/lane-relay-fence-noise-0946/<测试名>/001/agent.sock` 长度
    超过 Linux 108 字节限制，`bind: invalid argument`，基线同样复现，
    与本次改动无关。
  - 使用相同 `-skip` 排除这 3 个路径长度用例后，本分支与基线
    `go test ./... -count=1` 均全绿（EXIT=0）。

## 预期日志量级变化

- FENCE-REJECT（空载来源）：~5 条/分钟 → 0；仅真 stale 事件出现，且每
  backend 每 5 分钟最多 1 条（带聚合计数）。
- RELAY-STREAM-DROP（`err=<nil>`）：~9 条/分钟 → 稳态 ≤ 9 条/5 分钟
  （约 1.8 条/分钟）；真异常行数不变。
- BACKEND 空载：5 个空载 backend 从 ~10 条/分钟（30s 窗口）→ ~1 条/分钟
  （5 分钟窗口，含“此前 N 次未记录”汇总）。
- 合计持续噪音约 14 条/分钟 → 约 3 条/分钟量级（下降约 80%），且首条与
  周期汇总仍保留真故障可见性。
