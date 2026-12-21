# dash vet structtag 重复标签修复（generation）— 20261207

- 分支：`fix/dash-vet-generation-tag-20261207`（基线 `origin/main` = c063c11）
- 范围：分支-only，不合 main、不部署、不改 workflow、不碰 executor-link 分支
- 结论：`go vet ./...` 由 1 条 structtag 失败 → 0；`go test ./internal/dash/...`、`go build ./...` 全过

## 1. 根因

`internal/dash/three_pool.go:421` 的 `leaseRow` 同时内嵌两个结构：

```go
type leaseRow struct {
    sched.ColabLease // internal/sched/colab.go:66  Generation int64 `json:"generation,omitempty"`
    leaseExtra       // internal/dash/sentinel.go:227 Generation int   `json:"generation,omitempty"`
}
```

两个内嵌字段同深度、同名 `Generation`、同 JSON 标签 `generation`：

1. `go vet` 的 structtag 检查报重复标签（run 47676570846 的失败点）：
   `internal/dash/three_pool.go:423:2: struct field Generation repeats json tag "generation" also at ../sched/colab.go:66`
2. 更实质的问题：按 `encoding/json` 的支配规则，同深度同名冲突使**两个** `Generation` 在
   marshal/unmarshal 时都被忽略。dash 读租约文件（`three_pool.go:291` 的 `[]leaseRow`）时
   `generation` 静默丢失，PIN-1 代次校验在 dash 侧的可见性受损。

该缺陷在 main（c063c11）上同样存在，非 executor-link 分支引入；executor-link lane 只是把
分支 gate 收窄绕过，本 lane 修复后其合入应恢复完整 vet+test gate。

## 2. 修复面

- `internal/dash/sentinel.go`：从 `leaseExtra` **删除** `Generation int` 字段，并就地注释说明
  generation 由内嵌 `sched.ColabLease.Generation` 唯一携带（防止再次被加回）。
- `internal/sched/colab.go`：**未改动**（字段、类型 int64、标签均保持原样）。
- JSON 线上格式未变：读取的键仍是 `generation`，缺省仍为 0（由 `sched.EffectiveGeneration`
  回退到 `updated`）；dash 不发布租约文件，也不 marshal `leaseRow`，无写出路径受影响。

### 引用点清单（删除后需要改写的引用）

- **无**。全仓检索 `leaseExtra` 的 `Generation` 使用点为 0；`internal/dash` 内对
  `.Generation` 的唯一引用是 `executors.go:185` 的 `p.Generation`（`poolParams` 类型，
  与 leaseRow 无关）。因此删除后无编译引用断裂，未新增任何 `ColabLease.Generation` 改写点。
  `leaseExtra` 其余使用点（`three_pool.go:435`、`sentinel.go:241` 的 `registerTripleFrom`、
  `three_pool_test.go:373/377`）只涉及 `ProbeFailures`/`LastError`，不受影响。

## 3. 回归测试与修复前后证据

新增 `internal/dash/lease_generation_test.go`：

- `TestLeaseRowGenerationJSON`：含 `"generation":7` 的租约行 JSON → `leaseRow` →
  断言 `row.ColabLease.Generation == 7`。
- `TestLeaseRowGenerationMissingIsZero`：无 `generation` 的旧文件行 → 0，且 `updated` 保留。
- `TestLeaseFileGenerationJSON`：走 dash 实际文件形状（`updated` + `leases[]`），
  断言首行 11、次行（缺失）0。

修复前（仅加测试、未改 sentinel.go）：

```
=== RUN   TestLeaseRowGenerationJSON
    lease_generation_test.go:20: leaseRow generation = 0, want 7 (json tag conflict silently drops the field)
--- FAIL: TestLeaseRowGenerationJSON (0.00s)
=== RUN   TestLeaseRowGenerationMissingIsZero
--- PASS: TestLeaseRowGenerationMissingIsZero (0.00s)
=== RUN   TestLeaseFileGenerationJSON
    lease_generation_test.go:55: leases[0] generation = 0, want 11
--- FAIL: TestLeaseFileGenerationJSON (0.00s)
FAIL	github.com/stickland1101/bridge/internal/dash	0.009s
```

修复后：

```
=== RUN   TestLeaseRowGenerationJSON
--- PASS: TestLeaseRowGenerationJSON (0.00s)
=== RUN   TestLeaseRowGenerationMissingIsZero
--- PASS: TestLeaseRowGenerationMissingIsZero (0.00s)
=== RUN   TestLeaseFileGenerationJSON
--- PASS: TestLeaseFileGenerationJSON (0.00s)
PASS
ok  	github.com/stickland1101/bridge/internal/dash	0.008s
```

失败证据同时证明了「修复前 generation 静默为 0」这一缺陷本体，而不仅是 vet 噪声。

## 4. 双侧对账（origin/main vs 本分支，同一命令）

| 命令 | origin/main (c063c11) | 本分支 | 说明 |
| --- | --- | --- | --- |
| `go vet ./...` | rc=1，1 条：`internal/dash/three_pool.go:423:2: struct field Generation repeats json tag "generation" also at ../sched/colab.go:66` | rc=0，零输出 | main 侧只剩本缺陷一条；分支侧为零 |
| `go test ./internal/dash/...` | ok（rc=0） | ok（rc=0） | 无回归 |
| `go build ./...` | rc=0 | rc=0 | 无回归 |

失败集对称差：main 侧集合 = {上述 structtag 一条}，分支侧集合 = {}；
`diff` 输出仅 `1d0`（该行只存在于 main），**除此之外无任何新增/消失条目**——即差异恰为本缺陷本身，
无其他 vet/test/build 行为变化。

环境说明：本容器原无 Go，安装 go1.27.0（go.mod 要求 go 1.27）后执行；依赖经 proxy.golang.org 拉取。

## 5. 对 executor-link gate 恢复的建议

executor-link lane 合入本修复后应把分支 gate 恢复为完整 `go vet ./...` + `go test ./...`（不再收窄绕过），因为该 vet 失败源自 main 基线缺陷、已由本分支消除。