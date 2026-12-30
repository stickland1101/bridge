package execcap

import (
	"reflect"
	"testing"
)

func fullManifest() Manifest {
	return Manifest{
		NodeID: "n1", Kind: "executor", Generation: 2,
		Capability: Capability{OS: "linux", Arch: "amd64", Shell: "bash",
			PathStyle: "posix", ProcessModel: "posix-process-group",
			Signals: []string{"term", "kill"}, ServiceManager: "systemd", EnvType: "resident"},
		Toolchain:  map[string]string{"go": "1.27", "git": "2.43"},
		Workspaces: map[string]string{"bridge": "real"},
		CredRepos:  []string{"bridge"},
	}
}

func TestMatchManifestAllReasonCodes(t *testing.T) {
	m := fullManifest()
	req := ManifestRequirement{Kind: "executor",
		Capability: Capability{OS: "linux", Shell: "posix", Signals: []string{"term"}},
		Toolchain:  []string{"go"}, Repo: "bridge", CredRepo: "bridge"}
	if d := MatchManifest(m, req); !d.Accepted || len(d.Reasons) != 0 || d.NodeID != "n1" {
		t.Fatalf("full match rejected: %+v", d)
	}
	cases := []struct {
		mutate func(*Manifest)
		req    ManifestRequirement
		want   string
	}{
		{func(m *Manifest) {}, ManifestRequirement{Kind: "build"}, "kind_mismatch"},
		{func(m *Manifest) { m.Capability.OS = "" }, ManifestRequirement{Capability: Capability{OS: "linux"}}, "os_unknown"},
		{func(m *Manifest) {}, ManifestRequirement{Capability: Capability{OS: "windows"}}, "os_mismatch"},
		{func(m *Manifest) { m.Capability.Arch = "" }, ManifestRequirement{Capability: Capability{Arch: "arm64"}}, "arch_unknown"},
		{func(m *Manifest) {}, ManifestRequirement{Capability: Capability{PathStyle: "windows"}}, "path_style_mismatch"},
		{func(m *Manifest) { m.Capability.ProcessModel = "" }, ManifestRequirement{Capability: Capability{ProcessModel: "job-object"}}, "process_model_unknown"},
		{func(m *Manifest) {}, ManifestRequirement{Capability: Capability{ServiceManager: "scm"}}, "service_manager_mismatch"},
		{func(m *Manifest) { m.Capability.EnvType = "" }, ManifestRequirement{Capability: Capability{EnvType: "leased"}}, "env_type_unknown"},
		{func(m *Manifest) { m.Capability.Shell = "" }, ManifestRequirement{Capability: Capability{Shell: "bash"}}, "shell_unknown"},
		{func(m *Manifest) {}, ManifestRequirement{Capability: Capability{Shell: "powershell"}}, "shell_mismatch"},
		{func(m *Manifest) { m.Capability.Signals = nil }, ManifestRequirement{Capability: Capability{Signals: []string{"term"}}}, "signals_unknown"},
		{func(m *Manifest) {}, ManifestRequirement{Capability: Capability{Signals: []string{"usr1"}}}, "signals_missing"},
		{func(m *Manifest) {}, ManifestRequirement{Toolchain: []string{"node", "go"}}, "toolchain_unknown:node"},
		{func(m *Manifest) { m.Workspaces["bridge"] = "seed" }, ManifestRequirement{Repo: "bridge"}, "workspace_seed"},
		{func(m *Manifest) {}, ManifestRequirement{Repo: "other"}, "workspace_absent"},
		{func(m *Manifest) {}, ManifestRequirement{CredRepo: "other"}, "cred_repo_missing"},
		{func(m *Manifest) { m.Kind = "build"; m.MaxJobMinute = 360 }, ManifestRequirement{JobMinutes: 361}, "job_too_long"},
		{func(m *Manifest) { m.Kind = "build" }, ManifestRequirement{JobMinutes: 10}, "job_limit_unknown"},
	}
	for _, c := range cases {
		mm := fullManifest()
		c.mutate(&mm)
		d := MatchManifest(mm, c.req)
		if d.Accepted || len(d.Reasons) == 0 || d.Reasons[len(d.Reasons)-1] != c.want {
			t.Errorf("want %s got %+v", c.want, d)
		}
	}
	// build 时长恰等于上限通过；executor 无上限声明不因时长出局
	mm := fullManifest()
	mm.Kind, mm.MaxJobMinute = "build", 360
	if d := MatchManifest(mm, ManifestRequirement{JobMinutes: 360}); !d.Accepted {
		t.Errorf("job==limit rejected: %+v", d)
	}
	if d := MatchManifest(fullManifest(), ManifestRequirement{JobMinutes: 100000}); !d.Accepted {
		t.Errorf("executor duration filtered: %+v", d)
	}
	// 多理由一次收集（决策回放）
	d := MatchManifest(Manifest{NodeID: "x", Kind: "build"},
		ManifestRequirement{Kind: "executor", Capability: Capability{OS: "linux"}, Repo: "bridge"})
	if len(d.Reasons) < 3 {
		t.Errorf("reasons not collected: %+v", d)
	}
}

func TestSelectAuthorizeFencingValidate(t *testing.T) {
	a, b := fullManifest(), fullManifest()
	b.NodeID, b.Capability.OS = "n2", "windows"
	acc, dec := SelectManifests([]Manifest{a, b}, ManifestRequirement{Capability: Capability{OS: "linux"}})
	if len(acc) != 1 || acc[0].NodeID != "n1" || len(dec) != 2 || dec[0].NodeID != "n1" || dec[1].Accepted {
		t.Errorf("select: acc=%v dec=%+v", acc, dec)
	}
	// 声明不扩权
	if AuthorizeRepo(a, nil, "bridge") {
		t.Error("self-declared cred authorized")
	}
	if !AuthorizeRepo(a, []string{"bridge"}, "bridge") || AuthorizeRepo(a, []string{"bridge"}, "other") {
		t.Error("granted check wrong")
	}
	if !ShouldDeleteOnClose(3, 3) || ShouldDeleteOnClose(3, 2) || ShouldDeleteOnClose(2, 3) {
		t.Error("generation fencing wrong")
	}
	if err := a.Validate(); err != nil {
		t.Errorf("valid manifest: %v", err)
	}
	for _, bad := range []Manifest{
		{Kind: "nope"}, {Kind: "executor", Generation: -1},
		{Kind: "executor", MaxJobMinute: -1},
		{Kind: "executor", Workspaces: map[string]string{"x": "weird"}},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("Validate(%+v) accepted", bad)
		}
	}
	for _, kind := range []string{"executor", "account", "build", "model"} {
		if err := (Manifest{Kind: kind}).Validate(); err != nil {
			t.Errorf("kind %s: %v", kind, err)
		}
	}
	_ = reflect.DeepEqual
}
