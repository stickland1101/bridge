package agents

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAppendAndReadOps(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "agent-ops.jsonl")

	op1, err := AppendOp(p, Op{Kind: OpCreate, RegistryID: "TEST-codebuddy", Actor: "alice",
		Args: map[string]any{"resident": false}})
	if err != nil {
		t.Fatal(err)
	}
	if op1.ID == "" || op1.Status != OpPending || op1.TS == 0 {
		t.Errorf("入队记录未补全: %+v", op1)
	}
	op2, err := AppendOp(p, Op{Kind: OpUnload, RegistryID: "TEST-codebuddy", Actor: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	if op1.ID == op2.ID {
		t.Errorf("id 应唯一: %q == %q", op1.ID, op2.ID)
	}

	ops, err := ReadOps(p, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) != 2 {
		t.Fatalf("读到 %d 条，期望 2", len(ops))
	}
	// 新的在前。
	if ops[0].ID != op2.ID || ops[1].ID != op1.ID {
		t.Errorf("顺序不对（应新在前）: %q, %q", ops[0].ID, ops[1].ID)
	}
	if ops[1].Actor != "alice" {
		t.Errorf("actor 丢了: %q", ops[1].Actor)
	}
}

func TestAppendOpValidation(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "q.jsonl")
	if _, err := AppendOp(p, Op{Kind: "bogus", RegistryID: "x"}); err == nil {
		t.Error("非法 kind 应报错")
	}
	if _, err := AppendOp(p, Op{Kind: OpLoad, RegistryID: ""}); err == nil {
		t.Error("缺 registryId 应报错")
	}
}

func TestReadOpsLimitsAndTolerant(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "q.jsonl")
	for i := 0; i < 5; i++ {
		if _, err := AppendOp(p, Op{Kind: OpLoad, RegistryID: "TEST-a"}); err != nil {
			t.Fatal(err)
		}
	}
	// 混入一行损坏数据，读取应跳过而不报错。
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString("{not json}\n")
	f.Close()

	ops, err := ReadOps(p, 3)
	if err != nil {
		t.Fatalf("损坏行不该让读取失败: %v", err)
	}
	if len(ops) != 3 {
		t.Errorf("n=3 应只返回 3 条，得到 %d", len(ops))
	}
}

func TestReadOpsMissingFile(t *testing.T) {
	ops, err := ReadOps(filepath.Join(t.TempDir(), "nope.jsonl"), 0)
	if err != nil {
		t.Fatalf("缺失文件应返回空而非错误: %v", err)
	}
	if len(ops) != 0 {
		t.Errorf("期望空，得到 %d", len(ops))
	}
}

func TestValidOpKind(t *testing.T) {
	for _, k := range []OpKind{OpCreate, OpLoad, OpUnload, OpPurge, OpResident} {
		if !ValidOpKind(k) {
			t.Errorf("%q 应合法", k)
		}
	}
	if ValidOpKind("nope") {
		t.Error("nope 应非法")
	}
}

// readOpsRaw 返回文件原始内容，用来断言“其他行原样保留”。
func readOpsRaw(t *testing.T, p string) string {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func testOpByID(t *testing.T, p, id string) Op {
	t.Helper()
	ops, err := ReadOps(p, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range ops {
		if op.ID == id {
			return op
		}
	}
	t.Fatalf("队列里找不到 op %s", id)
	return Op{}
}

func TestUpdateOpStatusTransitions(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agent-ops.jsonl")
	op, err := AppendOp(p, Op{Kind: OpLoad, RegistryID: "TEST-a"})
	if err != nil {
		t.Fatal(err)
	}

	found, err := UpdateOpStatus(p, op.ID, OpRunning, "", "")
	if err != nil || !found {
		t.Fatalf("标 running: found=%v err=%v", found, err)
	}
	got := testOpByID(t, p, op.ID)
	if got.Status != OpRunning || got.UpdatedAt == 0 {
		t.Fatalf("running 写回不对: %+v", got)
	}

	if _, err := UpdateOpStatus(p, op.ID, OpDone, "ok-detail", ""); err != nil {
		t.Fatal(err)
	}
	got = testOpByID(t, p, op.ID)
	if got.Status != OpDone || got.Result != "ok-detail" || got.Error != "" {
		t.Fatalf("done 写回不对: %+v", got)
	}

	if _, err := UpdateOpStatus(p, op.ID, OpFailed, "", "boom"); err != nil {
		t.Fatal(err)
	}
	got = testOpByID(t, p, op.ID)
	if got.Status != OpFailed || got.Error != "boom" {
		t.Fatalf("failed 写回不对: %+v", got)
	}
}

func TestUpdateOpStatusPreservesOtherAndBadLines(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agent-ops.jsonl")
	keep, err := AppendOp(p, Op{Kind: OpUnload, RegistryID: "TEST-keep"})
	if err != nil {
		t.Fatal(err)
	}
	target, err := AppendOp(p, Op{Kind: OpLoad, RegistryID: "TEST-target"})
	if err != nil {
		t.Fatal(err)
	}
	keepLine, err := json.Marshal(keep)
	if err != nil {
		t.Fatal(err)
	}
	// 混入坏行、空行和没有行尾空白的自定义行。
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{not json}\n\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()

	before := readOpsRaw(t, p)
	if _, err := UpdateOpStatus(p, target.ID, OpDone, "done", ""); err != nil {
		t.Fatal(err)
	}
	after := readOpsRaw(t, p)

	if !strings.Contains(after, string(keepLine)) {
		t.Fatalf("其他 op 行被改动了:\nbefore=%q\nafter=%q", before, after)
	}
	if !strings.Contains(after, "{not json}\n\n") {
		t.Fatalf("坏行/空行应原样保留: %q", after)
	}
	// 行数不变（Split 后元素数一致）。
	if strings.Count(after, "\n") != strings.Count(before, "\n") {
		t.Fatalf("行数变了: before=%d after=%d", strings.Count(before, "\n"), strings.Count(after, "\n"))
	}
	if got := testOpByID(t, p, target.ID); got.Status != OpDone {
		t.Fatalf("目标 op 未更新: %+v", got)
	}
}

func TestUpdateOpStatusToleratesNoTrailingNewline(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agent-ops.jsonl")
	op, err := AppendOp(p, Op{Kind: OpLoad, RegistryID: "TEST-nl"})
	if err != nil {
		t.Fatal(err)
	}
	raw := strings.TrimSuffix(readOpsRaw(t, p), "\n")
	if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateOpStatus(p, op.ID, OpRunning, "", ""); err != nil {
		t.Fatal(err)
	}
	if got := readOpsRaw(t, p); strings.HasSuffix(got, "\n") {
		t.Fatalf("原本没有行尾换行，更新后不应多出来: %q", got)
	}
}

func TestUpdateOpStatusMissingFileAndID(t *testing.T) {
	dir := t.TempDir()
	found, err := UpdateOpStatus(filepath.Join(dir, "nope.jsonl"), "x", OpRunning, "", "")
	if err != nil || found {
		t.Fatalf("缺失文件应无操作: found=%v err=%v", found, err)
	}

	p := filepath.Join(dir, "q.jsonl")
	if _, err := AppendOp(p, Op{Kind: OpLoad, RegistryID: "TEST-x"}); err != nil {
		t.Fatal(err)
	}
	found, err = UpdateOpStatus(p, "missing-id", OpRunning, "", "")
	if err != nil || found {
		t.Fatalf("不存在的 id 应返回 found=false: found=%v err=%v", found, err)
	}
	if _, err := UpdateOpStatus(filepath.Join(dir, "q.jsonl"), "id", "", "", ""); err == nil {
		t.Fatal("空状态应报错")
	}
}
