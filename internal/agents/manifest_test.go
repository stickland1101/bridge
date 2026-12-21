package agents

import (
	"os"
	"path/filepath"
	"testing"
)

func TestManifestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "remote-agents.yaml")
	m := &Manifest{Agents: []ManifestAgent{
		{RegistryID: "pi-remote", Resident: true, Adapter: "/work/pi-acp-pkg.cjs"},
		{RegistryID: "codebuddy-remote", Resident: false, Adapter: "/work/codebuddy", Pin: "2.187.0", AutoUnloadAfterDays: 14},
	}}
	if err := SaveManifest(p, m); err != nil {
		t.Fatal(err)
	}
	got, err := LoadManifest(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Agents) != 2 {
		t.Fatalf("读到 %d 条，期望 2", len(got.Agents))
	}
	a, ok := got.Get("pi-remote")
	if !ok || !a.Resident {
		t.Errorf("pi-remote resident 不对: %+v", a)
	}
	cb, ok := got.Get("codebuddy-remote")
	if !ok {
		t.Fatal("缺 codebuddy-remote")
	}
	if cb.Resident {
		t.Error("codebuddy 应默认按需")
	}
	if cb.Pin != "2.187.0" || cb.AutoUnloadAfterDays != 14 {
		t.Errorf("字段丢失: %+v", cb)
	}
}

func TestManifestMissingFile(t *testing.T) {
	m, err := LoadManifest(filepath.Join(t.TempDir(), "nope.yaml"))
	if err != nil {
		t.Fatalf("缺失文件应返回空清单: %v", err)
	}
	if len(m.Agents) != 0 {
		t.Errorf("期望空，得到 %d", len(m.Agents))
	}
}

func TestManifestRejectsMissingID(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "m.yaml")
	if err := os.WriteFile(p, []byte("agents:\n  - resident: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadManifest(p); err == nil {
		t.Error("缺 registryId 应报错")
	}
}

func TestManifestUpsert(t *testing.T) {
	m := &Manifest{Agents: []ManifestAgent{{RegistryID: "a", Resident: false}}}
	m.Upsert(ManifestAgent{RegistryID: "a", Resident: true})
	if len(m.Agents) != 1 {
		t.Fatalf("upsert 应替换而非新增，得到 %d 条", len(m.Agents))
	}
	if !m.Agents[0].Resident {
		t.Error("upsert 未替换 resident")
	}
	m.Upsert(ManifestAgent{RegistryID: "b"})
	if len(m.Agents) != 2 {
		t.Errorf("新 id 应追加，得到 %d", len(m.Agents))
	}
}

func TestSaveManifestPermissions(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "m.yaml")
	if err := SaveManifest(p, &Manifest{Agents: []ManifestAgent{{RegistryID: "x"}}}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("权限 = %o, 期望 600", st.Mode().Perm())
	}
}
