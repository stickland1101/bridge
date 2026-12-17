package versiondrift

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
	return p
}

func hashFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestParseVersionOutput(t *testing.T) {
	cases := []struct {
		name, out, version, sha string
	}{
		{"json", `{"version":"4c29f40","sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`, "4c29f40", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"},
		{"fixed", "bridge 4c29f40 sha256=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n", "4c29f40", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"},
		{"legacy", "bridge newver\n", "newver", ""},
		{"dev", "bridge dev\n", "dev", ""},
		{"no-version", "", "", ""},
		{"label-only", "bridge\n", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, sha := ParseVersionOutput(tc.out)
			if v != tc.version || sha != tc.sha {
				t.Fatalf("ParseVersionOutput(%q) = (%q,%q), want (%q,%q)", tc.out, v, sha, tc.version, tc.sha)
			}
		})
	}
}

func TestFourBinaryDriftFixture(t *testing.T) {
	dir := t.TempDir()
	good := writeScript(t, dir, "good", `echo 'bridge 4c29f40'`)
	goodSHA := hashFile(t, good)
	old := writeScript(t, dir, "old", `echo 'bridge 2026-12-09'`)
	unversioned := writeScript(t, dir, "unversioned", `echo 'bridge dev'`)
	noOutput := writeScript(t, dir, "silent", `exit 0`)

	ref := Expectation{Version: "4c29f40", SHA256: goodSHA}
	components := map[string]Component{
		ComponentBridgeImage: Check(Spec{Name: ComponentBridgeImage, Path: good, Expected: ref}),
		ComponentACPRemote:   Check(Spec{Name: ComponentACPRemote, Path: good, Expected: Expectation{Version: "4c29f40"}}),
		ComponentLeaseBin:    Check(Spec{Name: ComponentLeaseBin, Path: unversioned, Expected: ref}),
		ComponentLocalBin:    Check(Spec{Name: ComponentLocalBin, Path: old, Label: "~/.local/bin/bridge", Expected: ref}),
	}
	if components[ComponentBridgeImage].Status != StatusOK {
		t.Fatalf("bridge_image = %+v, want ok", components[ComponentBridgeImage])
	}
	if components[ComponentACPRemote].Status != StatusOK {
		t.Fatalf("acp_remote = %+v, want ok", components[ComponentACPRemote])
	}
	if components[ComponentLeaseBin].Status != StatusUnknown {
		t.Fatalf("unversioned lease_bin = %+v, want unknown", components[ComponentLeaseBin])
	}
	local := components[ComponentLocalBin]
	if local.Status != StatusOld {
		t.Fatalf("old local_bin = %+v, want old", local)
	}
	if local.Behind == "" || !strings.Contains(local.Behind, "2026-12-09") {
		t.Fatalf("old local_bin must say how old: %+v", local)
	}
	if !strings.Contains(local.Impact, "~/.local/bin/bridge") || !strings.Contains(local.Impact, "第四份") {
		t.Fatalf("old local_bin must name fourth copy and impact: %+v", local)
	}

	// No-version output is UNKNOWN too.
	silent := Check(Spec{Name: ComponentLeaseBin, Path: noOutput, Expected: ref})
	if silent.Status != StatusUnknown {
		t.Fatalf("silent binary = %+v, want unknown", silent)
	}

	// UNKNOWN must never become PASS just because the file hash matches.
	selfRef := Check(Spec{Name: ComponentLocalBin, Path: noOutput, Expected: Expectation{Version: "4c29f40", SHA256: hashFile(t, noOutput)}})
	if selfRef.Status != StatusUnknown {
		t.Fatalf("unversioned binary with matching hash must stay UNKNOWN: %+v", selfRef)
	}

	report := NewReport(time.Time{}, "rel", &ReferenceInfo{Version: "4c29f40"}, components)
	if report.OK {
		t.Fatal("report with old/unknown components must not be OK")
	}
	if report.Version != 1 || report.CreatedAt == "" || report.ReleaseID != "rel" {
		t.Fatalf("report schema fields wrong: %+v", report)
	}
	if len(report.Problems) < 2 {
		t.Fatalf("report must list each problem: %+v", report.Problems)
	}
	text := RenderText(report)
	for _, want := range []string{"bridge_image", "acp_remote", "lease_bin", "local_bin", "UNKNOWN", "~/.local/bin/bridge", "2026-12-09"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text report missing %q:\n%s", want, text)
		}
	}
}

func TestSameVersionDifferentSHAIsDrift(t *testing.T) {
	dir := t.TempDir()
	a := writeScript(t, dir, "a", `echo 'bridge 4c29f40'`)
	b := writeScript(t, dir, "b", `echo 'bridge 4c29f40' # different bytes`)
	c := Check(Spec{Name: ComponentBridgeImage, Path: b, Expected: Expectation{Version: "4c29f40", SHA256: hashFile(t, a)}})
	if c.Status != StatusSHAMismatch {
		t.Fatalf("status = %q, want sha_mismatch: %+v", c.Status, c)
	}
	if !strings.Contains(c.Impact, "sha256") {
		t.Fatalf("impact should explain sha mismatch: %+v", c)
	}
}

func TestSemverBehindDescription(t *testing.T) {
	c := Check(Spec{
		Name:     ComponentBridgeImage,
		Reported: "1.2.0",
		Expected: Expectation{Version: "1.3.2"},
	})
	if c.Status != StatusOld {
		t.Fatalf("status = %q, want old: %+v", c.Status, c)
	}
	if !strings.Contains(c.Behind, "次版本") || !strings.Contains(c.Behind, "补丁") {
		t.Fatalf("semver behind should humanize deltas: %q", c.Behind)
	}
}

func TestManifestExpectationsAlignSharedSchema(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "manifest.json")
	raw := `{"version":1,"created_at":"2026-12-17T00:00:00Z","release_id":"4c29f40",
"components":{"bridge_image":{"tag":"4c29f40","sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
"acp_remote":{"version":"4c29f40","sha256":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
"lease_bin":{"version":"4c29f40","sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
"local_bin":{"version":"2026-12-09","sha256":""},
"colab_harness":{"tag":"aefb18c","sha256":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"}},
"config":{"keys":[{"name":"EXAMPLE_TOKEN","source":"env","hash":"sha256:deadbeef"}]}}`
	if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	rel, expects, err := ManifestExpectations(p)
	if err != nil {
		t.Fatal(err)
	}
	if rel != "4c29f40" {
		t.Fatalf("release_id = %q", rel)
	}
	if e := expects[ComponentACPRemote]; e.Version != "4c29f40" || !strings.HasPrefix(e.SHA256, "bbbb") {
		t.Fatalf("acp_remote expectation = %+v", e)
	}
	if e := expects[ComponentColabHarness]; e.Version != "aefb18c" {
		t.Fatalf("colab_harness tag expectation = %+v", e)
	}
	if _, ok := expects["config"]; ok {
		t.Fatal("manifest reader must only expose component expectations")
	}
}

func TestHealthReportedUnknownIsNotPass(t *testing.T) {
	c := Check(Spec{Name: ComponentBridgeImage, Reported: "", ReportedSHA: "abc"})
	if c.Status != StatusUnknown {
		t.Fatalf("empty reported health version must be UNKNOWN: %+v", c)
	}
	ok := Check(Spec{Name: ComponentBridgeImage, Reported: "4c29f40", ReportedSHA: "00", Expected: Expectation{Version: "4c29f40"}})
	if ok.Status != StatusOK {
		t.Fatalf("reported matching version should be ok: %+v", ok)
	}
}
