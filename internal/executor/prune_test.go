package executor

// DASH-IDENTITY-A 验收：executors.json 的对账清理。
//
// 事故形状（2026-12-14）：prized 策略已删、执行端已下架，摘要条目却一直
// 留着，dash 按其中的 19021 探活，而 19021 已被 kaggle-balsercamps-3 复用，
// 于是面板上出现「prized 在线且显示别人的规格」的幽灵卡。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeStateFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readStateNames(t *testing.T, path string) map[string]stateEntry {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var st stateFile
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	return st.Executors
}

func TestPruneStateRemovesResidualEntries(t *testing.T) {
	now := time.Now()
	dir := t.TempDir()
	polDir := filepath.Join(dir, "executors")
	if err := os.MkdirAll(polDir, 0o700); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(polDir, "live.json")
	writeStateFile(t, live, `{"name":"live","kind":"resident"}`)

	path := filepath.Join(dir, "executors.json")
	writeStateFile(t, path, `{"version":1,"updated":1,"executors":{
		"live":{"backend_url":"http://127.0.0.1:19001","policy_path":`+jsonString(live)+`,"applied_at":1},
		"prized":{"backend_url":"http://127.0.0.1:19021","policy_path":`+jsonString(filepath.Join(polDir, "prized.json"))+`,"applied_at":1},
		"ghost":{"backend_url":"http://127.0.0.1:19099","applied_at":1}
	}}`)

	keep := func(name string) bool { return name == "live" }
	pruned, err := PruneState(path, keep, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(pruned) != 2 {
		t.Fatalf("应删除 2 条残留，得到 %+v", pruned)
	}
	// 按名字升序：ghost（保留集外）、prized（policy_path 已不存在）。
	if pruned[0].Name != "ghost" || pruned[1].Name != "prized" {
		t.Fatalf("删除顺序/名单不对：%+v", pruned)
	}
	if !strings.Contains(pruned[1].Reason, "policy_path 不存在") {
		t.Fatalf("prized 应因策略文件消失被删：%+v", pruned[1])
	}
	names := readStateNames(t, path)
	if len(names) != 1 {
		t.Fatalf("只应保留 live，实际 %+v", names)
	}
	if _, ok := names["live"]; !ok {
		t.Fatal("有效条目被误删")
	}
}

func TestPruneStateNoResidueDoesNotRewrite(t *testing.T) {
	now := time.Now()
	dir := t.TempDir()
	polDir := filepath.Join(dir, "executors")
	if err := os.MkdirAll(polDir, 0o700); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(polDir, "live.json")
	writeStateFile(t, live, `{"name":"live"}`)
	path := filepath.Join(dir, "executors.json")
	writeStateFile(t, path, `{"version":1,"updated":1,"executors":{`+
		`"live":{"backend_url":"http://127.0.0.1:19001","policy_path":`+jsonString(live)+`}}}`)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	pruned, err := PruneState(path, func(name string) bool { return name == "live" }, now)
	if err != nil || len(pruned) != 0 {
		t.Fatalf("无残留时不应删除：%+v %v", pruned, err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) || after.Size() != before.Size() {
		t.Fatalf("无残留时不应改写文件（幂等），mtime %v → %v", before.ModTime(), after.ModTime())
	}
}

// 损坏的摘要文件绝不能被「清理」成空文件：那会把排障线索一起删掉。
func TestPruneStateCorruptFileLeavesItAlone(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "executors.json")
	writeStateFile(t, path, `{"executors": not-json`)
	pruned, err := PruneState(path, func(string) bool { return false }, time.Now())
	if err == nil {
		t.Fatal("损坏文件应返回错误")
	}
	if len(pruned) != 0 {
		t.Fatalf("损坏文件不应产生删除记录：%+v", pruned)
	}
	raw, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(raw) != `{"executors": not-json` {
		t.Fatalf("损坏文件被改写了：%s", raw)
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
