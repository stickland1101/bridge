package sshwindow

import (
	"strings"
	"testing"
)

func goodManifest() Manifest {
	return Manifest{
		WindowID: "w1", Host: "8.221.108.244", SingleWriter: true,
		Writes: []Write{{Path: "/opt/bridge/compose.yml", SHA256: strings.Repeat("a", 64), Mode: "0644", Size: 100}},
		Pulls:  []Pull{{Image: "ghcr.io/stickland1101/bridge-control@sha256:" + strings.Repeat("b", 64), Size: 200}},
		Budget: Budget{TrafficCapBytes: 1000, TrafficUsedBytes: 100, DiskFreeBytes: 5000, DiskReserveBytes: 1000},
	}
}

func TestPlanReadySingleWindow(t *testing.T) {
	p := Plan(goodManifest(), Observed{})
	if p.Verdict != "READY" || p.SSHConnections != 1 || p.Actions != 2 || len(p.Reasons) != 0 {
		t.Fatalf("plan=%+v", p)
	}
	if p.TotalBytes != 300 {
		t.Fatalf("total=%d", p.TotalBytes)
	}
}

func TestPlanNoopWhenObservedMatches(t *testing.T) {
	m := goodManifest()
	obs := Observed{
		Files:  map[string]string{m.Writes[0].Path: m.Writes[0].SHA256},
		Images: []string{m.Pulls[0].Image},
	}
	p := Plan(m, obs)
	if p.Verdict != "NOOP" || p.Actions != 0 || p.SSHConnections != 0 {
		t.Fatalf("plan=%+v", p)
	}
}

func TestPlanPartialObservedCountsOnlyDrift(t *testing.T) {
	m := goodManifest()
	obs := Observed{Files: map[string]string{m.Writes[0].Path: strings.Repeat("c", 64)}, Images: []string{m.Pulls[0].Image}}
	p := Plan(m, obs)
	if p.Verdict != "READY" || p.Actions != 1 || p.SSHConnections != 1 {
		t.Fatalf("plan=%+v", p)
	}
}

func TestPlanBlockedCases(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Manifest)
		reason string
	}{
		{"no host", func(m *Manifest) { m.Host = "" }, "host_required"},
		{"no window", func(m *Manifest) { m.WindowID = "" }, "window_id_required"},
		{"not single writer", func(m *Manifest) { m.SingleWriter = false }, "single_writer_required"},
		{"empty", func(m *Manifest) { m.Writes, m.Pulls = nil, nil }, "empty_manifest"},
		{"relative path", func(m *Manifest) { m.Writes[0].Path = "etc/x" }, "path_not_absolute"},
		{"dotdot", func(m *Manifest) { m.Writes[0].Path = "/opt/../etc/x" }, "path_traversal"},
		{"secret path", func(m *Manifest) { m.Writes[0].Path = "/opt/bridge/.env" }, "secret_path_denied"},
		{"key path", func(m *Manifest) { m.Writes[0].Path = "/root/.ssh/id_rsa" }, "secret_path_denied"},
		{"bad sha", func(m *Manifest) { m.Writes[0].SHA256 = "abc" }, "sha256_invalid"},
		{"upper sha", func(m *Manifest) { m.Writes[0].SHA256 = strings.Repeat("A", 64) }, "sha256_invalid"},
		{"world writable", func(m *Manifest) { m.Writes[0].Mode = "0666" }, "mode_world_writable"},
		{"bad mode", func(m *Manifest) { m.Writes[0].Mode = "999" }, "mode_invalid"},
		{"negative size", func(m *Manifest) { m.Writes[0].Size = -1 }, "size_negative"},
		{"latest pull", func(m *Manifest) { m.Pulls[0].Image = "ghcr.io/x/y:latest" }, "pull_not_digest_pinned"},
		{"tag pull", func(m *Manifest) { m.Pulls[0].Image = "ghcr.io/x/y:abc1234" }, "pull_not_digest_pinned"},
		{"dup conflict", func(m *Manifest) {
			m.Writes = append(m.Writes, Write{Path: m.Writes[0].Path, SHA256: strings.Repeat("d", 64), Mode: "0644", Size: 1})
		}, "duplicate_path_conflict"},
		{"traffic over", func(m *Manifest) { m.Budget.TrafficUsedBytes = 701 }, "traffic_budget_exceeded"},
		{"disk over", func(m *Manifest) { m.Budget.DiskFreeBytes = 1299 }, "disk_budget_exceeded"},
		{"no traffic cap", func(m *Manifest) { m.Budget.TrafficCapBytes = 0 }, "traffic_cap_required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := goodManifest()
			tc.mutate(&m)
			p := Plan(m, Observed{})
			if p.Verdict != "BLOCKED" || p.SSHConnections != 0 {
				t.Fatalf("plan=%+v", p)
			}
			found := false
			for _, r := range p.Reasons {
				if r == tc.reason {
					found = true
				}
			}
			if !found {
				t.Fatalf("reasons=%v want %s", p.Reasons, tc.reason)
			}
		})
	}
}

func TestPlanBudgetBoundaryExactPasses(t *testing.T) {
	m := goodManifest()
	m.Budget.TrafficUsedBytes = 700 // 700+300 == cap 1000
	m.Budget.DiskFreeBytes = 1300   // 1300-300 == reserve 1000
	p := Plan(m, Observed{})
	if p.Verdict != "READY" {
		t.Fatalf("plan=%+v", p)
	}
}

func TestPlanDuplicateSameWriteDeduped(t *testing.T) {
	m := goodManifest()
	m.Writes = append(m.Writes, m.Writes[0])
	p := Plan(m, Observed{})
	if p.Verdict != "READY" || p.Actions != 2 || p.TotalBytes != 300 {
		t.Fatalf("plan=%+v", p)
	}
}

func TestManifestHashOrderIndependent(t *testing.T) {
	a := goodManifest()
	a.Writes = append(a.Writes, Write{Path: "/opt/bridge/a.yml", SHA256: strings.Repeat("e", 64), Mode: "0600", Size: 5})
	b := goodManifest()
	b.Writes = []Write{a.Writes[1], a.Writes[0]}
	if ManifestHash(a) != ManifestHash(b) || len(ManifestHash(a)) != 64 {
		t.Fatalf("hash a=%s b=%s", ManifestHash(a), ManifestHash(b))
	}
	b.Writes[0].Size = 6
	if ManifestHash(a) == ManifestHash(b) {
		t.Fatal("hash must change with size")
	}
}

func TestParseRejectsUnknownFieldAndBadJSON(t *testing.T) {
	if _, err := Parse([]byte(`{"window_id":"w","bogus":1}`)); err == nil {
		t.Fatal("unknown field must error")
	}
	if _, err := Parse([]byte(`{`)); err == nil {
		t.Fatal("bad json must error")
	}
	m, err := Parse([]byte(`{"window_id":"w1","host":"h","single_writer":true,"writes":[],"pulls":[],"budget":{"traffic_cap_bytes":1,"traffic_used_bytes":0,"disk_free_bytes":2,"disk_reserve_bytes":0}}`))
	if err != nil || m.WindowID != "w1" || m.Budget.TrafficCapBytes != 1 {
		t.Fatalf("m=%+v err=%v", m, err)
	}
}

func TestPlanReasonsSortedDeterministic(t *testing.T) {
	m := Manifest{}
	p1, p2 := Plan(m, Observed{}), Plan(m, Observed{})
	if strings.Join(p1.Reasons, ",") != strings.Join(p2.Reasons, ",") {
		t.Fatal("nondeterministic")
	}
	for i := 1; i < len(p1.Reasons); i++ {
		if p1.Reasons[i-1] > p1.Reasons[i] {
			t.Fatalf("unsorted %v", p1.Reasons)
		}
	}
	if p1.Verdict != "BLOCKED" {
		t.Fatalf("plan=%+v", p1)
	}
}
