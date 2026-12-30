package sshwindow

import (
	"strings"
	"testing"
)

func TestMutationEdges(t *testing.T) {
	// mode lengths and values
	for _, tc := range []struct{ mode, reason string }{
		{"644", ""}, {"0644", ""}, {"0600", ""}, {"0755", ""},
		{"64", "mode_invalid"}, {"00644", "mode_invalid"}, {"0888", "mode_invalid"},
		{"0646", "mode_world_writable"}, {"0664", ""}, {"0002", "mode_world_writable"},
	} {
		m := goodManifest()
		m.Writes[0].Mode = tc.mode
		p := Plan(m, Observed{})
		if tc.reason == "" && p.Verdict != "READY" {
			t.Errorf("mode %s plan=%+v", tc.mode, p)
		}
		if tc.reason != "" && !contains(p.Reasons, tc.reason) {
			t.Errorf("mode %s reasons=%v want %s", tc.mode, p.Reasons, tc.reason)
		}
	}
	// paths
	for _, tc := range []struct{ path, reason string }{
		{"/opt/x", ""}, {"/opt/.env.bak", ""}, {"/opt/credentials.json", "secret_path_denied"},
		{"/home/u/.ssh/config", "secret_path_denied"}, {"/opt/id_ed25519.pub", "secret_path_denied"},
		{"/opt/..", "path_traversal"}, {"/a/../b", "path_traversal"}, {"", "path_not_absolute"},
	} {
		m := goodManifest()
		m.Writes[0].Path = tc.path
		p := Plan(m, Observed{})
		if tc.reason == "" && contains(p.Reasons, "secret_path_denied") {
			t.Errorf("path %s reasons=%v", tc.path, p.Reasons)
		}
		if tc.reason != "" && !contains(p.Reasons, tc.reason) {
			t.Errorf("path %s reasons=%v want %s", tc.path, p.Reasons, tc.reason)
		}
	}
	// sha variants
	for _, sha := range []string{strings.Repeat("a", 63), strings.Repeat("a", 65), strings.Repeat("g", 64), strings.Repeat("0", 64), strings.Repeat("f", 64)} {
		m := goodManifest()
		m.Writes[0].SHA256 = sha
		p := Plan(m, Observed{})
		valid := len(sha) == 64 && (sha[0] == '0' || sha[0] == 'f')
		if valid && p.Verdict != "READY" {
			t.Errorf("sha %s plan=%+v", sha, p)
		}
		if !valid && !contains(p.Reasons, "sha256_invalid") {
			t.Errorf("sha %s reasons=%v", sha, p.Reasons)
		}
	}
	// pulls
	for _, tc := range []struct{ img, reason string }{
		{"ghcr.io/x@sha256:" + strings.Repeat("b", 64), ""},
		{"@sha256:" + strings.Repeat("b", 64), "pull_not_digest_pinned"},
		{"ghcr.io/x@sha256:" + strings.Repeat("b", 63), "pull_not_digest_pinned"},
		{"ghcr.io/x@sha256:" + strings.Repeat("B", 64), "pull_not_digest_pinned"},
		{"ghcr.io/x", "pull_not_digest_pinned"},
	} {
		m := goodManifest()
		m.Pulls[0].Image = tc.img
		p := Plan(m, Observed{})
		if tc.reason == "" && p.Verdict != "READY" {
			t.Errorf("img %s plan=%+v", tc.img, p)
		}
		if tc.reason != "" && !contains(p.Reasons, tc.reason) {
			t.Errorf("img %s reasons=%v", tc.img, p.Reasons)
		}
	}
	// negative pull size, zero sizes, budget edges
	m := goodManifest()
	m.Pulls[0].Size = -5
	if p := Plan(m, Observed{}); !contains(p.Reasons, "size_negative") || p.TotalBytes != 100 {
		t.Errorf("neg pull %+v", p)
	}
	m = goodManifest()
	m.Writes[0].Size, m.Pulls[0].Size = 0, 0
	m.Budget.TrafficUsedBytes, m.Budget.DiskFreeBytes = 1000, 1000
	if p := Plan(m, Observed{}); p.Verdict != "READY" || p.TotalBytes != 0 {
		t.Errorf("zero sizes %+v", p)
	}
	m.Budget.TrafficCapBytes = -1
	if p := Plan(m, Observed{}); !contains(p.Reasons, "traffic_cap_required") {
		t.Errorf("neg cap %+v", p)
	}
	// only writes / only pulls
	m = goodManifest()
	m.Pulls = nil
	if p := Plan(m, Observed{}); p.Verdict != "READY" || p.Actions != 1 || p.TotalBytes != 100 {
		t.Errorf("writes only %+v", p)
	}
	m = goodManifest()
	m.Writes = nil
	if p := Plan(m, Observed{}); p.Verdict != "READY" || p.Actions != 1 || p.TotalBytes != 200 {
		t.Errorf("pulls only %+v", p)
	}
	// hash: pull order, host/window/budget/single-writer sensitivity
	a := goodManifest()
	a.Pulls = append(a.Pulls, Pull{Image: "ghcr.io/a@sha256:" + strings.Repeat("c", 64), Size: 1})
	b := goodManifest()
	b.Pulls = []Pull{a.Pulls[1], a.Pulls[0]}
	if ManifestHash(a) != ManifestHash(b) {
		t.Error("pull order hash")
	}
	for _, mutate := range []func(*Manifest){
		func(m *Manifest) { m.Host = "other" },
		func(m *Manifest) { m.WindowID = "w2" },
		func(m *Manifest) { m.SingleWriter = false },
		func(m *Manifest) { m.Budget.TrafficCapBytes++ },
		func(m *Manifest) { m.Writes[0].Mode = "0600" },
		func(m *Manifest) { m.Writes[0].Path = "/opt/y" },
		func(m *Manifest) { m.Pulls[0].Size++ },
	} {
		c := goodManifest()
		mutate(&c)
		if ManifestHash(c) == ManifestHash(goodManifest()) {
			t.Error("hash insensitive to mutation")
		}
	}
	// duplicate pull observed / actions counting with two writes one converged
	m = goodManifest()
	m.Writes = append(m.Writes, Write{Path: "/opt/b", SHA256: strings.Repeat("d", 64), Mode: "0644", Size: 1})
	obs := Observed{Files: map[string]string{"/opt/b": strings.Repeat("d", 64)}}
	if p := Plan(m, obs); p.Actions != 2 {
		t.Errorf("actions %+v", p)
	}
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
