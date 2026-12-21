package mcpregistry

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func sampleRecords(t *testing.T) []Record {
	t.Helper()
	return []Record{
		{
			ToolName:         "read_file",
			InputSchema:      rawSchema(t, `{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`),
			ServerID:         "fs",
			BackendAllowList: []string{"claude", "codex"},
			RuntimeAllowList: []string{"colab"},
			Version:          "1.2",
		},
		{
			ToolName:    "git_status",
			InputSchema: rawSchema(t, `{"type":"object","additionalProperties":false}`),
			ServerID:    "git",
			Version:     "3",
		},
	}
}

func TestMemoryStoreSaveLoad(t *testing.T) {
	store := NewMemoryStore()
	records := sampleRecords(t)

	if err := store.Save(records); err != nil {
		t.Fatalf("Save: %v", err)
	}
	// 修改调用方切片不应影响已存副本。
	records[0].ToolName = "mutated"
	records[0].InputSchema[0] = 'X'

	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(loaded) != 2 || loaded[0].ToolName != "read_file" {
		t.Fatalf("unexpected loaded records: %+v", loaded)
	}
	if !json.Valid(loaded[0].InputSchema) {
		t.Fatalf("stored schema was aliased and mutated: %s", loaded[0].InputSchema)
	}
	if !reflect.DeepEqual(loaded[1], sampleRecords(t)[1]) {
		t.Fatalf("roundtrip mismatch: %+v", loaded[1])
	}
}

func TestFileStoreMissingFileIsEmpty(t *testing.T) {
	store := NewFileStore(filepath.Join(t.TempDir(), "nope", "registry.json"))
	records, err := store.Load()
	if err != nil {
		t.Fatalf("Load missing file: %v", err)
	}
	if len(records) != 0 {
		t.Fatalf("expected empty, got %+v", records)
	}
}

func TestFileStorePersistsAndReloads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "registry.json")

	r := mustNew(t, NewFileStore(path))
	_, err := r.Sync(
		Batch{ServerID: "fs", Backend: "claude", Runtime: "colab", Tools: []Tool{{
			Name:        "read_file",
			InputSchema: rawSchema(t, `{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`),
			Version:     "1.2",
		}}},
		Batch{ServerID: "git", Backend: "codex", Runtime: "local", Tools: []Tool{{
			Name:        "git_status",
			InputSchema: rawSchema(t, `{"type":"object","additionalProperties":false}`),
			Version:     "3",
		}}},
	)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("registry file not written: %v", err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*.tmp")); len(leftovers) != 0 {
		t.Fatalf("temp files left behind: %v", leftovers)
	}

	reloaded := mustNew(t, NewFileStore(path))
	if !reflect.DeepEqual(r.List(), reloaded.List()) {
		t.Fatalf("reloaded registry differs:\nfirst:  %+v\nsecond: %+v", r.List(), reloaded.List())
	}

	// 文件内容是 JSON，schema 字节应原样保留（不重排/不缩进）。
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read file: %v", err)
	}
	var decoded []Record
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("file is not valid JSON: %v", err)
	}
	if len(decoded) != 2 {
		t.Fatalf("file has %d records, want 2", len(decoded))
	}
	rec, ok := reloaded.Get("fs", "read_file")
	if !ok || rec.Version != "1.2" || !json.Valid(rec.InputSchema) {
		t.Fatalf("reloaded record wrong: %+v", rec)
	}
	want := `{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`
	if string(rec.InputSchema) != want {
		t.Fatalf("schema bytes changed on disk:\n got: %s\nwant: %s", rec.InputSchema, want)
	}
}

func TestFileStoreCorruptFileErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.json")
	if err := os.WriteFile(path, []byte("not json"), 0o644); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	if _, err := New(NewFileStore(path)); err == nil {
		t.Fatal("expected load error for corrupt file")
	}
}

func TestNewRejectsDuplicateStoredRecords(t *testing.T) {
	store := NewMemoryStore()
	rec := sampleRecords(t)[0]
	if err := store.Save([]Record{rec, rec}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if _, err := New(store); err == nil {
		t.Fatal("expected duplicate-record error")
	}
}

type failingStore struct{}

func (failingStore) Load() ([]Record, error) { return nil, nil }
func (failingStore) Save([]Record) error     { return errors.New("disk full") }

func TestPersistFailureSurfaces(t *testing.T) {
	r := mustNew(t, failingStore{})
	_, err := r.Sync(Batch{ServerID: "fs", Backend: "claude", Runtime: "colab", Tools: []Tool{{
		Name:        "read_file",
		InputSchema: rawSchema(t, `{"type":"object"}`),
		Version:     "1",
	}}})
	if err == nil {
		t.Fatal("expected persist error")
	}
	// 内存态仍然生效，便于下一次成功落盘时补齐。
	if _, ok := r.Get("fs", "read_file"); !ok {
		t.Fatal("in-memory record should survive persist failure")
	}
}
