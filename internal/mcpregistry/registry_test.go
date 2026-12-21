package mcpregistry

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
)

func rawSchema(t *testing.T, s string) json.RawMessage {
	t.Helper()
	if !json.Valid([]byte(s)) {
		t.Fatalf("test schema is invalid JSON: %s", s)
	}
	return json.RawMessage(s)
}

func mustNew(t *testing.T, store Store) *Registry {
	t.Helper()
	r, err := New(store)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return r
}

func TestSyncAddAndGet(t *testing.T) {
	r := mustNew(t, NewMemoryStore())
	schema := rawSchema(t, `{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)
	report, err := r.Sync(Batch{
		ServerID: "fs",
		Backend:  "claude",
		Runtime:  "colab",
		Tools:    []Tool{{Name: "read_file", InputSchema: schema, Version: "1"}},
	})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if len(report.Added) != 1 || len(report.Replaced) != 0 || len(report.Conflicts) != 0 {
		t.Fatalf("unexpected report: %+v", report)
	}
	rec, ok := r.Get("fs", "read_file")
	if !ok {
		t.Fatal("read_file not found")
	}
	if rec.Version != "1" || !bytes.Equal(rec.InputSchema, schema) {
		t.Fatalf("unexpected record: %+v", rec)
	}
	if !containsString(rec.BackendAllowList, "claude") || !containsString(rec.RuntimeAllowList, "colab") {
		t.Fatalf("allow lists not recorded: %+v", rec)
	}
	if r.Len() != 1 {
		t.Fatalf("Len = %d, want 1", r.Len())
	}
}

func TestHigherVersionReplacesAndRecordsOld(t *testing.T) {
	r := mustNew(t, NewMemoryStore())
	v1 := rawSchema(t, `{"type":"object","properties":{"a":{"type":"string"}}}`)
	v2 := rawSchema(t, `{"type":"object","properties":{"b":{"type":"number"}}}`)

	if _, err := r.Sync(Batch{ServerID: "fs", Backend: "claude", Runtime: "colab", Tools: []Tool{{Name: "scan", InputSchema: v1, Version: "1"}}}); err != nil {
		t.Fatalf("sync v1: %v", err)
	}
	report, err := r.Sync(Batch{ServerID: "fs", Backend: "claude", Runtime: "colab", Tools: []Tool{{Name: "scan", InputSchema: v2, Version: "2"}}})
	if err != nil {
		t.Fatalf("sync v2: %v", err)
	}
	if len(report.Replaced) != 1 {
		t.Fatalf("Replaced = %d, want 1", len(report.Replaced))
	}
	rep := report.Replaced[0]
	if rep.Old.Version != "1" || !bytes.Equal(rep.Old.InputSchema, v1) {
		t.Fatalf("old version not recorded: %+v", rep.Old)
	}
	if rep.New.Version != "2" {
		t.Fatalf("new version = %q, want 2", rep.New.Version)
	}
	rec, _ := r.Get("fs", "scan")
	if rec.Version != "2" || !bytes.Equal(rec.InputSchema, v2) {
		t.Fatalf("registry not replaced: %+v", rec)
	}
}

func TestLowerVersionIsStale(t *testing.T) {
	r := mustNew(t, NewMemoryStore())
	v2 := rawSchema(t, `{"type":"object","x":2}`)
	v1 := rawSchema(t, `{"type":"object","x":1}`)
	if _, err := r.Sync(Batch{ServerID: "fs", Backend: "claude", Runtime: "colab", Tools: []Tool{{Name: "scan", InputSchema: v2, Version: "2"}}}); err != nil {
		t.Fatalf("sync v2: %v", err)
	}
	report, err := r.Sync(Batch{ServerID: "fs", Backend: "claude", Runtime: "colab", Tools: []Tool{{Name: "scan", InputSchema: v1, Version: "1"}}})
	if err != nil {
		t.Fatalf("sync v1: %v", err)
	}
	if len(report.Stale) != 1 {
		t.Fatalf("Stale = %d, want 1", len(report.Stale))
	}
	rec, _ := r.Get("fs", "scan")
	if rec.Version != "2" || !bytes.Equal(rec.InputSchema, v2) {
		t.Fatalf("stale sync overwrote newer record: %+v", rec)
	}
}

func TestSameVersionDifferentSchemaConflicts(t *testing.T) {
	r := mustNew(t, NewMemoryStore())
	oldSchema := rawSchema(t, `{"type":"object","properties":{"a":{"type":"string"}}}`)
	newSchema := rawSchema(t, `{"type":"object","properties":{"a":{"type":"number"}}}`)
	if _, err := r.Sync(Batch{ServerID: "fs", Backend: "claude", Runtime: "colab", Tools: []Tool{{Name: "scan", InputSchema: oldSchema, Version: "1"}}}); err != nil {
		t.Fatalf("sync old: %v", err)
	}

	report, err := r.Sync(Batch{ServerID: "fs", Backend: "claude", Runtime: "colab", Tools: []Tool{{Name: "scan", InputSchema: newSchema, Version: "1"}}})
	if err == nil {
		t.Fatal("expected conflict error, got nil")
	}
	var ce Conflict
	if !errors.As(err, &ce) {
		t.Fatalf("error is not *Conflict: %T %v", err, err)
	}
	if ce.ToolName != "scan" || ce.ServerID != "fs" || ce.Version != "1" {
		t.Fatalf("unexpected conflict fields: %+v", ce)
	}
	if len(report.Conflicts) != 1 {
		t.Fatalf("Conflicts = %d, want 1", len(report.Conflicts))
	}
	rec, _ := r.Get("fs", "scan")
	if !bytes.Equal(rec.InputSchema, oldSchema) {
		t.Fatalf("conflict overwrote existing schema: %s", rec.InputSchema)
	}
}

func TestSameVersionSameSchemaKeepsAndMergesAllowLists(t *testing.T) {
	r := mustNew(t, NewMemoryStore())
	schema := rawSchema(t, `{"type":"object"}`)
	if _, err := r.Sync(Batch{ServerID: "fs", Backend: "claude", Runtime: "colab", Tools: []Tool{{Name: "scan", InputSchema: schema, Version: "1"}}}); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	// 仅空白不同，视为同一 schema；同版本不算冲突，只扩展 allow-list。
	whitespace := rawSchema(t, "{ \"type\" :\t\"object\" }")
	report, err := r.Sync(Batch{ServerID: "fs", Backend: "codex", Runtime: "local", Tools: []Tool{{Name: "scan", InputSchema: whitespace, Version: "1"}}})
	if err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if len(report.Kept) != 1 || len(report.Conflicts) != 0 {
		t.Fatalf("unexpected report: %+v", report)
	}
	rec, _ := r.Get("fs", "scan")
	if len(rec.BackendAllowList) != 2 || !containsString(rec.BackendAllowList, "claude") || !containsString(rec.BackendAllowList, "codex") {
		t.Fatalf("backend allow list not merged: %v", rec.BackendAllowList)
	}
	if len(rec.RuntimeAllowList) != 2 || !containsString(rec.RuntimeAllowList, "local") {
		t.Fatalf("runtime allow list not merged: %v", rec.RuntimeAllowList)
	}
}

func TestSameToolNameDifferentServersCoexist(t *testing.T) {
	r := mustNew(t, NewMemoryStore())
	s1 := rawSchema(t, `{"type":"object","from":"server-a"}`)
	s2 := rawSchema(t, `{"type":"object","from":"server-b"}`)
	if _, err := r.Sync(Batch{ServerID: "server-a", Backend: "claude", Runtime: "colab", Tools: []Tool{{Name: "search", InputSchema: s1, Version: "1"}}}); err != nil {
		t.Fatalf("sync a: %v", err)
	}
	if _, err := r.Sync(Batch{ServerID: "server-b", Backend: "claude", Runtime: "colab", Tools: []Tool{{Name: "search", InputSchema: s2, Version: "1"}}}); err != nil {
		t.Fatalf("sync b: %v", err)
	}
	if r.Len() != 2 {
		t.Fatalf("Len = %d, want 2", r.Len())
	}
	a, okA := r.Get("server-a", "search")
	b, okB := r.Get("server-b", "search")
	if !okA || !okB {
		t.Fatalf("both servers should have search: a=%v b=%v", okA, okB)
	}
	if !bytes.Equal(a.InputSchema, s1) || !bytes.Equal(b.InputSchema, s2) {
		t.Fatal("server records got crossed")
	}
}

func TestQueriesByServerAndFilter(t *testing.T) {
	r := mustNew(t, NewMemoryStore())
	schema := rawSchema(t, `{"type":"object"}`)
	_, err := r.Sync(
		Batch{ServerID: "fs", Backend: "claude", Runtime: "colab", Tools: []Tool{
			{Name: "read_file", InputSchema: schema, Version: "1"},
			{Name: "write_file", InputSchema: schema, Version: "1"},
		}},
		Batch{ServerID: "git", Backend: "gptload", Runtime: "local", Tools: []Tool{
			{Name: "git_status", InputSchema: schema, Version: "1"},
		}},
	)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}

	fsTools := r.ListServer("fs")
	if len(fsTools) != 2 || fsTools[0].ToolName != "read_file" || fsTools[1].ToolName != "write_file" {
		t.Fatalf("ListServer(fs) = %+v", fsTools)
	}
	colab := r.Filter("claude", "colab")
	if len(colab) != 2 {
		t.Fatalf("Filter(claude,colab) = %d, want 2", len(colab))
	}
	localGit := r.Filter("gptload", "")
	if len(localGit) != 1 || localGit[0].ToolName != "git_status" {
		t.Fatalf("Filter(gptload,\"\") = %+v", localGit)
	}
	none := r.Filter("gptload", "colab")
	if len(none) != 0 {
		t.Fatalf("Filter(gptload,colab) = %+v, want none", none)
	}
	all := r.List()
	if len(all) != 3 || all[0].ServerID != "fs" || all[2].ServerID != "git" {
		t.Fatalf("List not sorted by (serverId,toolName): %+v", all)
	}
}

func TestSyncRejectsInvalidSchema(t *testing.T) {
	r := mustNew(t, NewMemoryStore())
	_, err := r.Sync(Batch{ServerID: "fs", Backend: "claude", Runtime: "colab", Tools: []Tool{{Name: "broken", InputSchema: json.RawMessage(`{"type":`), Version: "1"}}})
	if err == nil {
		t.Fatal("expected error for invalid schema")
	}
	if r.Len() != 0 {
		t.Fatalf("invalid schema was stored: len=%d", r.Len())
	}
}

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1", "2", -1},
		{"2", "1", 1},
		{"1", "1", 0},
		{"1.10", "1.9", 1},
		{"1.9", "1.10", -1},
		{"1.0", "1", 1},
		{"1", "1.0", -1},
		{"1.0.1", "1.0", 1},
		{"v1", "v2", -1},
		{"", "0", -1},
		{" 1.2 ", "1.2", 0},
	}
	for _, c := range cases {
		if got := CompareVersions(c.a, c.b); got != c.want {
			t.Errorf("CompareVersions(%q,%q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}
