package dash

import (
	"encoding/json"
	"testing"
)

// TestLeaseRowGenerationJSON 覆盖租约行的 generation 字段：
// leaseRow 内嵌 sched.ColabLease（携带 generation）与 leaseExtra（扩展只读字段），
// 两者若都声明 json:"generation" 会触发 go vet structtag 重复标签，且按 encoding/json
// 的同深度同名冲突规则让 generation 在 marshal/unmarshal 时双双被忽略。
// 修复后 generation 只由 sched.ColabLease 携带，dash 侧可见。
func TestLeaseRowGenerationJSON(t *testing.T) {
	const raw = `{"id":"lease-a","backend":"colab-a","status":"active","role":"active","generation":7}`
	var row leaseRow
	if err := json.Unmarshal([]byte(raw), &row); err != nil {
		t.Fatalf("unmarshal lease row: %v", err)
	}
	if got := row.ColabLease.Generation; got != 7 {
		t.Fatalf("leaseRow generation = %d, want 7 (json tag conflict silently drops the field)", got)
	}
}

// TestLeaseRowGenerationMissingIsZero 覆盖旧文件兼容：没有 generation 字段的
// 租约行解出来必须是 0（由 sched.EffectiveGeneration 回退到 updated）。
func TestLeaseRowGenerationMissingIsZero(t *testing.T) {
	const raw = `{"id":"lease-b","backend":"colab-b","status":"active","updated":1700000000}`
	var row leaseRow
	if err := json.Unmarshal([]byte(raw), &row); err != nil {
		t.Fatalf("unmarshal legacy lease row: %v", err)
	}
	if got := row.ColabLease.Generation; got != 0 {
		t.Fatalf("legacy leaseRow generation = %d, want 0", got)
	}
	if got := row.Updated; got != 1700000000 {
		t.Fatalf("legacy leaseRow updated = %d, want 1700000000", got)
	}
}

// TestLeaseFileGenerationJSON 走 dash 实际读取租约文件的形状（updated + leases[]），
// 确认 generation 在整文件解析路径上同样保留。
func TestLeaseFileGenerationJSON(t *testing.T) {
	const raw = `{"version":1,"updated":1700000001,"leases":[{"id":"lease-c","backend":"colab-c","status":"active","generation":11},{"id":"lease-d","backend":"colab-d","status":"active"}]}`
	var f struct {
		Updated int64      `json:"updated"`
		Leases  []leaseRow `json:"leases"`
	}
	if err := json.Unmarshal([]byte(raw), &f); err != nil {
		t.Fatalf("unmarshal lease file: %v", err)
	}
	if len(f.Leases) != 2 {
		t.Fatalf("leases = %d, want 2", len(f.Leases))
	}
	if got := f.Leases[0].ColabLease.Generation; got != 11 {
		t.Fatalf("leases[0] generation = %d, want 11", got)
	}
	if got := f.Leases[1].ColabLease.Generation; got != 0 {
		t.Fatalf("leases[1] generation = %d, want 0", got)
	}
}
