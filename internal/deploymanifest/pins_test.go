package deploymanifest_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/deploymanifest"
)

var fivePieceFixture = map[string]struct{ content, version string }{
	"bridge_image":  {"bridge-image-bytes", "sha-4c29f40"},
	"acp_remote":    {"acp-remote-bytes", "4c29f40"},
	"lease_bin":     {"lease-bridge-bytes", "4c29f40"},
	"local_bin":     {"local-bridge-old", "2026-12-09"},
	"colab_harness": {"colab-bytes", "aefb18c"},
}

func pinEntry(name, source string) map[string]any {
	item := fivePieceFixture[name]
	entry := map[string]any{
		"probe":  "file",
		"source": source,
		"sha256": sha(item.content),
	}
	if name == "bridge_image" || name == "colab_harness" {
		entry["tag"] = item.version
	} else {
		entry["version"] = item.version
	}
	return entry
}

func writePinJSON(t *testing.T, path string, components map[string]any) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"version": 1, "components": components})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, string(raw)+"\n")
}

func TestPinFileBuildPrecheckPassAndEvidence(t *testing.T) {
	f := newFixture(t)
	empty := filepath.Join(f.root, "empty-observe")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	components := map[string]any{}
	for name := range fivePieceFixture {
		components[name] = pinEntry(name, filepath.Join(f.obs, name))
	}
	pinPath := filepath.Join(f.root, "pins-full.json")
	writePinJSON(t, pinPath, components)

	m, err := deploymanifest.Build(deploymanifest.BuildOptions{
		ObserveDir: empty,
		PinFile:    pinPath,
		ReleaseID:  "rel-pinned-01",
		CreatedAt:  "2026-12-19T00:00:00Z",
		Rollback:   map[string]any{},
	})
	if err != nil {
		t.Fatalf("Build with pins: %v", err)
	}
	if m.Pins == nil || m.Pins.BridgeImage == nil || m.Pins.ColabHarness == nil {
		t.Fatalf("manifest missing embedded pins: %+v", m.Pins)
	}
	if m.Components.AcpRemote.Version != "4c29f40" || m.Components.LocalBin.SHA256 != sha("local-bridge-old") {
		t.Fatalf("pinned expected values not recorded: %+v", m.Components)
	}
	out := filepath.Join(f.root, "pinned-manifest.json")
	if err := deploymanifest.WriteFile(out, m); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	r, err := deploymanifest.Precheck(out, empty, f.env())
	if err != nil {
		t.Fatalf("Precheck pinned: %v", err)
	}
	if r.Status != deploymanifest.PASS {
		t.Fatalf("pinned precheck want PASS, got %s: %+v", r.Status, r.Checks)
	}
	for _, name := range deploymanifest.ComponentNames() {
		c, ok := hasCheck(r, name, deploymanifest.PASS)
		if !ok {
			t.Fatalf("pinned component %s not PASS: %+v", name, c)
		}
		if !strings.HasPrefix(c.Probe, "file:") || c.Actual == "" {
			t.Fatalf("pinned component %s missing probe evidence: %+v", name, c)
		}
	}
	before := snapshotTree(t, f.root)
	if r2, err := deploymanifest.Precheck(out, empty, f.env()); err != nil || r2.Status != deploymanifest.PASS {
		t.Fatalf("repeat pinned precheck failed: r=%+v err=%v", r2, err)
	}
	if after := snapshotTree(t, f.root); !reflect.DeepEqual(before, after) {
		t.Fatalf("pinned precheck modified files:\nbefore=%v\nafter=%v", before, after)
	}
}

func TestPartialPinParksMissingComponentUnknown(t *testing.T) {
	f := newFixture(t)
	empty := filepath.Join(f.root, "empty-observe")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	components := map[string]any{}
	for name := range fivePieceFixture {
		if name == "lease_bin" {
			continue
		}
		components[name] = pinEntry(name, filepath.Join(f.obs, name))
	}
	pinPath := filepath.Join(f.root, "pins-partial.json")
	writePinJSON(t, pinPath, components)
	m, err := deploymanifest.Build(deploymanifest.BuildOptions{
		ObserveDir: empty, PinFile: pinPath, ReleaseID: "rel-partial-01",
		CreatedAt: "2026-12-19T00:00:00Z", Rollback: map[string]any{},
	})
	if err != nil {
		t.Fatalf("Build partial pins: %v", err)
	}
	if m.Components.LeaseBin.Version != deploymanifest.UnknownValue ||
		m.Components.LeaseBin.SHA256 != deploymanifest.UnknownValue {
		t.Fatalf("unpinned lease_bin must be UNKNOWN: %+v", m.Components.LeaseBin)
	}
	out := filepath.Join(f.root, "partial.json")
	if err := deploymanifest.WriteFile(out, m); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	r, err := deploymanifest.Precheck(out, empty, f.env())
	if err != nil {
		t.Fatalf("Precheck partial: %v", err)
	}
	if r.Status != deploymanifest.UNKNOWN {
		t.Fatalf("partial pins must park UNKNOWN, got %s: %+v", r.Status, r.Checks)
	}
	for name := range fivePieceFixture {
		want := deploymanifest.PASS
		if name == "lease_bin" {
			want = deploymanifest.UNKNOWN
		}
		c, ok := hasCheck(r, name, want)
		if !ok {
			t.Fatalf("%s want %s: %+v", name, want, c)
		}
		if name == "lease_bin" && c.Reason == "" {
			t.Fatalf("unpinned UNKNOWN lacks reason: %+v", c)
		}
	}
	var stdout, stderr bytes.Buffer
	if code := deploymanifest.Run([]string{"validate", "--manifest", out}, &stdout, &stderr); code != 0 {
		t.Fatalf("validate partial UNKNOWN manifest must be rc0, got %d %s %s", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := deploymanifest.Run([]string{"precheck", "--manifest", out, "--observe-dir", empty}, &stdout, &stderr); code != 2 {
		t.Fatalf("precheck partial UNKNOWN rc=%d want 2 out=%s err=%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "UNKNOWN lease_bin") {
		t.Fatalf("precheck output missing UNKNOWN lease_bin: %s", stdout.String())
	}
}

func TestPinnedDriftFailAndMissingProbeUnknownEvidence(t *testing.T) {
	f := newFixture(t)
	empty := filepath.Join(f.root, "empty-observe")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	components := map[string]any{}
	for name := range fivePieceFixture {
		components[name] = pinEntry(name, filepath.Join(f.obs, name))
	}
	pinPath := filepath.Join(f.root, "pins.json")
	writePinJSON(t, pinPath, components)
	m, err := deploymanifest.Build(deploymanifest.BuildOptions{
		ObserveDir: empty, PinFile: pinPath, ReleaseID: "rel-drift-01",
		CreatedAt: "2026-12-19T00:00:00Z", Rollback: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(f.root, "pinned.json")
	if err := deploymanifest.WriteFile(out, m); err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(f.obs, "local_bin"), "drifted-local-bin")
	r, err := deploymanifest.Precheck(out, empty, f.env())
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != deploymanifest.FAIL {
		t.Fatalf("drift want FAIL got %s: %+v", r.Status, r.Checks)
	}
	c, ok := hasCheck(r, "local_bin", deploymanifest.FAIL)
	if !ok || !strings.Contains(c.Reason, "mismatch") || c.Probe == "" {
		t.Fatalf("drift check lacks mismatch/probe: %+v", c)
	}

	writeFile(t, filepath.Join(f.obs, "local_bin"), "local-bridge-old")
	if err := os.Remove(filepath.Join(f.obs, "colab_harness")); err != nil {
		t.Fatal(err)
	}
	r2, err := deploymanifest.Precheck(out, empty, f.env())
	if err != nil {
		t.Fatal(err)
	}
	if r2.Status != deploymanifest.UNKNOWN {
		t.Fatalf("missing pinned probe want UNKNOWN got %s: %+v", r2.Status, r2.Checks)
	}
	c2, ok := hasCheck(r2, "colab_harness", deploymanifest.UNKNOWN)
	if !ok {
		t.Fatalf("colab_harness not UNKNOWN: %+v", c2)
	}
	if !strings.Contains(c2.Reason, "pin probe unavailable") || !strings.Contains(c2.Reason, "artifact missing") ||
		!strings.HasPrefix(c2.Probe, "file:") {
		t.Fatalf("missing probe evidence incomplete: %+v", c2)
	}
	var stdout, stderr bytes.Buffer
	if code := deploymanifest.Run([]string{"precheck", "--manifest", out, "--observe-dir", empty}, &stdout, &stderr); code != 2 {
		t.Fatalf("missing probe rc=%d want 2 out=%s err=%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "probe=file:") || !strings.Contains(stdout.String(), "pin probe unavailable") {
		t.Fatalf("CLI output missing probe evidence: %s", stdout.String())
	}
}

func TestPinFileSchemaRejectsMalformed(t *testing.T) {
	f := newFixture(t)
	base := map[string]any{}
	for name := range fivePieceFixture {
		base[name] = pinEntry(name, filepath.Join(f.obs, name))
	}
	cases := []struct {
		name string
		make func() map[string]any
	}{
		{"unknown top field", func() map[string]any {
			return map[string]any{"version": 1, "components": base, "value": fakeToken}
		}},
		{"wrong version", func() map[string]any {
			return map[string]any{"version": 2, "components": base}
		}},
		{"unknown component", func() map[string]any {
			return map[string]any{"version": 1, "components": map[string]any{"other": pinEntry("local_bin", "/x")}}
		}},
		{"unknown entry field", func() map[string]any {
			e := pinEntry("local_bin", "/x")
			e["value"] = fakeToken
			return map[string]any{"version": 1, "components": map[string]any{"local_bin": e}}
		}},
		{"bad probe", func() map[string]any {
			e := pinEntry("local_bin", "/x")
			e["probe"] = "exec"
			return map[string]any{"version": 1, "components": map[string]any{"local_bin": e}}
		}},
		{"docker probe non image", func() map[string]any {
			e := pinEntry("local_bin", "bridge:local")
			e["probe"] = "docker-image"
			return map[string]any{"version": 1, "components": map[string]any{"local_bin": e}}
		}},
		{"bad sha", func() map[string]any {
			e := pinEntry("local_bin", "/x")
			e["sha256"] = "abc"
			return map[string]any{"version": 1, "components": map[string]any{"local_bin": e}}
		}},
		{"wrong version field", func() map[string]any {
			e := pinEntry("bridge_image", "/x")
			delete(e, "tag")
			e["version"] = "v1"
			return map[string]any{"version": 1, "components": map[string]any{"bridge_image": e}}
		}},
		{"missing source", func() map[string]any {
			e := pinEntry("local_bin", "")
			return map[string]any{"version": 1, "components": map[string]any{"local_bin": e}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "bad-pins.json")
			raw, err := json.Marshal(tc.make())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			_, err = deploymanifest.Build(deploymanifest.BuildOptions{
				ObserveDir: f.obs, PinFile: p, ReleaseID: "rel-bad-pin",
				CreatedAt: "2026-12-19T00:00:00Z", Rollback: map[string]any{},
			})
			if err == nil {
				t.Fatalf("malformed pin file accepted: %s", tc.name)
			}
		})
	}
}

// The digest is the Python deploy-manifest.py::hash_path reference value for
// this exact tree (also asserted in deploy/test_deploy_manifest.py). It pins
// the traversal order: files in a directory before its subdirectories.
func TestDirectoryPinHashMatchesPythonReference(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(f.root, "harness-dir")
	for rel, content := range map[string]string{
		"a.txt":            "alpha\n",
		"z.txt":            "zulu\n",
		"sub/b.txt":        "bravo\n",
		"sub/nested/c.txt": "charlie\n",
		"another/d.txt":    "delta\n",
		"another/e/f.txt":  "foxtrot\n",
		"empty/.keep":      "",
	} {
		writeFile(t, filepath.Join(dir, filepath.FromSlash(rel)), content)
	}
	writeFile(t, dir+".version", "harness-v1\n")
	const want = "b1e2b9c731bbc23d3716063110358257c7fadc59df14633c14450b08126cc2c0"

	components := map[string]any{}
	for name := range fivePieceFixture {
		if name == "colab_harness" {
			continue
		}
		components[name] = pinEntry(name, filepath.Join(f.obs, name))
	}
	components["colab_harness"] = map[string]any{
		"probe": "file", "source": dir, "tag": "harness-v1", "sha256": want,
	}
	pinPath := filepath.Join(f.root, "pins-dir.json")
	writePinJSON(t, pinPath, components)
	empty := filepath.Join(f.root, "empty-observe-dir")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	m, err := deploymanifest.Build(deploymanifest.BuildOptions{
		ObserveDir: empty, PinFile: pinPath, ReleaseID: "rel-dir-pin-01",
		CreatedAt: "2026-12-19T00:00:00Z", Rollback: map[string]any{},
	})
	if err != nil {
		t.Fatalf("Build directory pin: %v", err)
	}
	out := filepath.Join(f.root, "dir-pin-manifest.json")
	if err := deploymanifest.WriteFile(out, m); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	r, err := deploymanifest.Precheck(out, empty, f.env())
	if err != nil {
		t.Fatalf("Precheck directory pin: %v", err)
	}
	if r.Status != deploymanifest.PASS {
		t.Fatalf("directory pin precheck want PASS, got %s: %+v", r.Status, r.Checks)
	}
	c, ok := hasCheck(r, "colab_harness", deploymanifest.PASS)
	if !ok || !strings.Contains(c.Actual, want) {
		t.Fatalf("directory pin probe mismatch: %+v", c)
	}
}
