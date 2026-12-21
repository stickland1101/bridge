package deploymanifest_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/deploymanifest"
)

const fakeToken = "ghp_FAKE_SECRET_DO_NOT_LEAK_9f3c2b1a"

type fixture struct {
	root string
	obs  string
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	obs := filepath.Join(root, "observe")
	f := &fixture{root: root, obs: obs}
	for name, tc := range map[string]struct{ content, version string }{
		"bridge_image":  {"bridge-image-bytes", "sha-4c29f40"},
		"acp_remote":    {"acp-remote-bytes", "4c29f40"},
		"lease_bin":     {"lease-bridge-bytes", "4c29f40"},
		"local_bin":     {"local-bridge-old", "2026-12-09"},
		"colab_harness": {"colab-bytes", "aefb18c"},
	} {
		writeFile(t, filepath.Join(obs, name), tc.content)
		writeFile(t, filepath.Join(obs, name+".version"), tc.version+"\n")
	}
	writeFile(t, filepath.Join(obs, "conf", "mode"), "prod")
	keys := []map[string]string{
		{"name": "BRIDGE_TOKEN", "source": "env:DEPLOY_MANIFEST_TEST_TOKEN"},
		{"name": "BRIDGE_MODE", "source": "file:conf/mode"},
	}
	raw, _ := json.Marshal(keys)
	writeFile(t, filepath.Join(obs, "config-keys.json"), string(raw))
	return f
}

func (f *fixture) env() func(string) (string, bool) {
	return func(k string) (string, bool) {
		if k == "DEPLOY_MANIFEST_TEST_TOKEN" {
			return fakeToken, true
		}
		return "", false
	}
}

func (f *fixture) build(t *testing.T) (string, *deploymanifest.Manifest) {
	t.Helper()
	kg := "rel-20261216-01"
	m, err := deploymanifest.Build(deploymanifest.BuildOptions{
		ObserveDir: f.obs,
		ReleaseID:  "rel-20261217-01",
		CreatedAt:  "2026-12-17T23:10:00Z",
		KnownGood:  &kg,
		Rollback:   map[string]any{"previous_release_id": kg},
		Getenv:     f.env(),
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	path := filepath.Join(f.root, "manifest.json")
	if err := deploymanifest.WriteFile(path, m); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return path, m
}

func hasCheck(r *deploymanifest.Report, name string, want deploymanifest.State) (deploymanifest.Check, bool) {
	for _, c := range r.Checks {
		if c.Name == name {
			return c, c.State == want
		}
	}
	return deploymanifest.Check{}, false
}

func TestBuildRoundTripAndSchema(t *testing.T) {
	f := newFixture(t)
	path, m := f.build(t)
	if m.Version != 1 || m.ReleaseID != "rel-20261217-01" {
		t.Fatalf("unexpected manifest header: %+v", m)
	}
	if m.KnownGood == nil || *m.KnownGood != "rel-20261216-01" {
		t.Fatalf("known_good not persisted: %+v", m.KnownGood)
	}
	if len(m.Config.Keys) != 2 {
		t.Fatalf("want 2 config keys, got %+v", m.Config.Keys)
	}
	for _, k := range m.Config.Keys {
		if k.Hash == "" || k.Name == "" || k.Source == "" {
			t.Fatalf("incomplete config key: %+v", k)
		}
	}
	got, err := deploymanifest.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if got.Components.AcpRemote.SHA256 != sha("acp-remote-bytes") || got.Components.AcpRemote.Version != "4c29f40" {
		t.Fatalf("acp_remote mismatch: %+v", got.Components.AcpRemote)
	}
	if got.Components.BridgeImage.Tag != "sha-4c29f40" || got.Components.ColabHarness.Tag != "aefb18c" {
		t.Fatalf("tag components mismatch: %+v %+v", got.Components.BridgeImage, got.Components.ColabHarness)
	}
}

func TestCredentialValueNeverPersistedOrPrinted(t *testing.T) {
	f := newFixture(t)
	t.Setenv("DEPLOY_MANIFEST_TEST_TOKEN", fakeToken)
	out := filepath.Join(f.root, "manifest-cli.json")
	var stdout, stderr bytes.Buffer
	code := deploymanifest.Run([]string{
		"build", "--out", out, "--observe-dir", f.obs,
		"--release-id", "rel-cli-01", "--created-at", "2026-12-17T23:10:00Z",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("build exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	for label, text := range map[string]string{
		"manifest": string(raw),
		"stdout":   stdout.String(),
		"stderr":   stderr.String(),
	} {
		if strings.Contains(text, fakeToken) {
			t.Fatalf("%s leaked credential value", label)
		}
	}
	if !strings.Contains(string(raw), sha(fakeToken)) {
		t.Fatalf("manifest should record hash of credential value, got %s", raw)
	}
	stdout.Reset()
	stderr.Reset()
	code = deploymanifest.Run([]string{"precheck", "--manifest", out, "--observe-dir", f.obs}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("precheck exit=%d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String()+stderr.String(), fakeToken) {
		t.Fatal("precheck output leaked credential value")
	}
}

func TestSchemaRejectsOldAndBadJSON(t *testing.T) {
	f := newFixture(t)
	path, m := f.build(t)
	// Sanity: valid manifest.
	if err := deploymanifest.Validate(m); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
	validRaw, _ := os.ReadFile(path)
	var valid map[string]any
	if err := json.Unmarshal(validRaw, &valid); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		raw  string
	}{
		{"old version 0", mutateJSON(t, valid, func(m map[string]any) { m["version"] = 0 })},
		{"future version 2", mutateJSON(t, valid, func(m map[string]any) { m["version"] = 2 })},
		{"missing version", mutateJSON(t, valid, func(m map[string]any) { delete(m, "version") })},
		{"unknown field credential value", mutateJSON(t, valid, func(m map[string]any) {
			cfg := m["config"].(map[string]any)
			keys := cfg["keys"].([]any)
			keys[0].(map[string]any)["value"] = fakeToken
		})},
		{"missing component", mutateJSON(t, valid, func(m map[string]any) {
			delete(m["components"].(map[string]any), "local_bin")
		})},
		{"bad sha256", mutateJSON(t, valid, func(m map[string]any) {
			m["components"].(map[string]any)["lease_bin"].(map[string]any)["sha256"] = "abc"
		})},
		{"empty sha256", mutateJSON(t, valid, func(m map[string]any) {
			m["components"].(map[string]any)["lease_bin"].(map[string]any)["sha256"] = ""
		})},
		{"bad config hash", mutateJSON(t, valid, func(m map[string]any) {
			cfg := m["config"].(map[string]any)
			keys := cfg["keys"].([]any)
			keys[0].(map[string]any)["hash"] = "abc"
		})},
		{"old shape no rollback", mutateJSON(t, valid, func(m map[string]any) { delete(m, "rollback") })},
		{"missing known_good field", mutateJSON(t, valid, func(m map[string]any) { delete(m, "known_good") })},
		{"truncated json", string(validRaw[:len(validRaw)/2])},
		{"trailing garbage", string(validRaw) + "{}"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "bad.json")
			if err := os.WriteFile(p, []byte(tc.raw), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := deploymanifest.ReadFile(p); err == nil {
				t.Fatalf("bad manifest accepted: %s", tc.name)
			}
		})
	}
}

func mutateJSON(t *testing.T, base map[string]any, fn func(map[string]any)) string {
	t.Helper()
	raw, _ := json.Marshal(base)
	var cp map[string]any
	if err := json.Unmarshal(raw, &cp); err != nil {
		t.Fatal(err)
	}
	fn(cp)
	out, err := json.Marshal(cp)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestPrecheckPass(t *testing.T) {
	f := newFixture(t)
	path, _ := f.build(t)
	r, err := deploymanifest.Precheck(path, f.obs, f.env())
	if err != nil {
		t.Fatalf("Precheck: %v", err)
	}
	if r.Status != deploymanifest.PASS {
		t.Fatalf("want PASS, got %s: %+v", r.Status, r.Checks)
	}
	for _, name := range []string{"bridge_image", "acp_remote", "lease_bin", "local_bin", "colab_harness", "config:BRIDGE_TOKEN", "config:BRIDGE_MODE"} {
		if c, ok := hasCheck(r, name, deploymanifest.PASS); !ok {
			t.Fatalf("missing/incorrect check %s: %+v", name, c)
		}
	}
}

func TestPrecheckDriftMissingConfigChange(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(t *testing.T, f *fixture)
		wantStatus deploymanifest.State
		wantDetail string
	}{
		{
			name: "component sha drift",
			mutate: func(t *testing.T, f *fixture) {
				writeFile(t, filepath.Join(f.obs, "acp_remote"), "acp-remote-DRIFTED")
			},
			wantStatus: deploymanifest.FAIL,
			wantDetail: "acp_remote",
		},
		{
			name: "component missing",
			mutate: func(t *testing.T, f *fixture) {
				if err := os.Remove(filepath.Join(f.obs, "lease_bin")); err != nil {
					t.Fatal(err)
				}
			},
			wantStatus: deploymanifest.UNKNOWN,
			wantDetail: "lease_bin",
		},
		{
			name: "component version file missing",
			mutate: func(t *testing.T, f *fixture) {
				if err := os.Remove(filepath.Join(f.obs, "lease_bin.version")); err != nil {
					t.Fatal(err)
				}
			},
			wantStatus: deploymanifest.UNKNOWN,
			wantDetail: "lease_bin",
		},
		{
			name: "config key removed from index",
			mutate: func(t *testing.T, f *fixture) {
				keys := []map[string]string{
					{"name": "BRIDGE_TOKEN", "source": "env:DEPLOY_MANIFEST_TEST_TOKEN"},
				}
				raw, _ := json.Marshal(keys)
				writeFile(t, filepath.Join(f.obs, "config-keys.json"), string(raw))
			},
			wantStatus: deploymanifest.UNKNOWN,
			wantDetail: "config:BRIDGE_MODE",
		},
		{
			name: "config key value changed",
			mutate: func(t *testing.T, f *fixture) {
				writeFile(t, filepath.Join(f.obs, "conf", "mode"), "staging")
			},
			wantStatus: deploymanifest.FAIL,
			wantDetail: "config:BRIDGE_MODE",
		},
		{
			name: "config key added",
			mutate: func(t *testing.T, f *fixture) {
				keys := []map[string]string{
					{"name": "BRIDGE_TOKEN", "source": "env:DEPLOY_MANIFEST_TEST_TOKEN"},
					{"name": "BRIDGE_MODE", "source": "file:conf/mode"},
					{"name": "NEW_SECRET", "source": "env:DEPLOY_MANIFEST_NEW_SECRET"},
				}
				raw, _ := json.Marshal(keys)
				writeFile(t, filepath.Join(f.obs, "config-keys.json"), string(raw))
			},
			wantStatus: deploymanifest.FAIL,
			wantDetail: "config:NEW_SECRET",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			path, _ := f.build(t)
			tc.mutate(t, f)
			r, err := deploymanifest.Precheck(path, f.obs, f.env())
			if err != nil {
				t.Fatalf("Precheck: %v", err)
			}
			if r.Status != tc.wantStatus {
				t.Fatalf("want %s, got %s: %+v", tc.wantStatus, r.Status, r.Checks)
			}
			found := false
			for _, c := range r.Checks {
				if c.Name == tc.wantDetail {
					found = true
					if c.State != tc.wantStatus {
						t.Fatalf("%s state=%s want=%s (%s)", c.Name, c.State, tc.wantStatus, c.Reason)
					}
					if c.Reason == "" {
						t.Fatalf("%s must explain drift/missing", c.Name)
					}
				}
			}
			if !found {
				t.Fatalf("check for %q not reported: %+v", tc.wantDetail, r.Checks)
			}
		})
	}
}

func TestPrecheckReadOnlyZeroWrite(t *testing.T) {
	f := newFixture(t)
	path, _ := f.build(t)
	before := snapshotTree(t, f.root)
	r, err := deploymanifest.Precheck(path, f.obs, f.env())
	if err != nil {
		t.Fatalf("Precheck: %v", err)
	}
	if r.Status != deploymanifest.PASS {
		t.Fatalf("want PASS, got %s", r.Status)
	}
	after := snapshotTree(t, f.root)
	if len(before) != len(after) {
		t.Fatalf("tree entries changed: before=%d after=%d", len(before), len(after))
	}
	for p, b := range before {
		a, ok := after[p]
		if !ok {
			t.Fatalf("file disappeared during precheck: %s", p)
		}
		if a != b {
			t.Fatalf("file modified during precheck: %s\nbefore=%+v\nafter=%+v", p, b, a)
		}
	}
}

type fileState struct {
	mode  os.FileMode
	size  int64
	mtime int64
	sum   string
}

func snapshotTree(t *testing.T, root string) map[string]fileState {
	t.Helper()
	out := map[string]fileState{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		st := fileState{mode: info.Mode(), size: info.Size(), mtime: info.ModTime().UnixNano()}
		if !d.IsDir() {
			raw, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			st.sum = sha(string(raw))
		}
		out[p] = st
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPrecheckCLIExitCodes(t *testing.T) {
	t.Setenv("DEPLOY_MANIFEST_TEST_TOKEN", fakeToken)
	f := newFixture(t)
	path, _ := f.build(t)
	var stdout, stderr bytes.Buffer
	if code := deploymanifest.Run([]string{"precheck", "--manifest", path, "--observe-dir", f.obs}, &stdout, &stderr); code != 0 {
		t.Fatalf("PASS exit=%d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	writeFile(t, filepath.Join(f.obs, "local_bin"), "drifted")
	stdout.Reset()
	stderr.Reset()
	if code := deploymanifest.Run([]string{"precheck", "--manifest", path, "--observe-dir", f.obs}, &stdout, &stderr); code != 1 {
		t.Fatalf("FAIL exit=%d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String()+stderr.String(), "local_bin") {
		t.Fatalf("FAIL output should name local_bin: %s %s", stdout.String(), stderr.String())
	}
	writeFile(t, filepath.Join(f.obs, "local_bin"), "local-bridge-old")
	if err := os.Remove(filepath.Join(f.obs, "colab_harness")); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := deploymanifest.Run([]string{"precheck", "--manifest", path, "--observe-dir", f.obs}, &stdout, &stderr); code != 2 {
		t.Fatalf("UNKNOWN exit=%d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String()+stderr.String(), "colab_harness") {
		t.Fatalf("UNKNOWN output should name colab_harness: %s %s", stdout.String(), stderr.String())
	}
}

func TestBuildUsesCurrentTimestampWhenOmitted(t *testing.T) {
	f := newFixture(t)
	before := time.Now().UTC().Add(-2 * time.Second)
	m, err := deploymanifest.Build(deploymanifest.BuildOptions{
		ObserveDir: f.obs, ReleaseID: "rel-ts", Getenv: f.env(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts, err := time.Parse(time.RFC3339, m.CreatedAt)
	if err != nil {
		t.Fatalf("created_at not RFC3339: %q", m.CreatedAt)
	}
	if ts.Before(before) || ts.After(time.Now().UTC().Add(2*time.Second)) {
		t.Fatalf("created_at out of range: %s", m.CreatedAt)
	}
}

func TestSchemaAcceptsUnknownAndPrecheckParks(t *testing.T) {
	f := newFixture(t)
	path, m := f.build(t)
	unknown := deploymanifest.UnknownValue
	m.Components.BridgeImage = deploymanifest.Component{Tag: unknown, SHA256: unknown}
	m.Components.AcpRemote = deploymanifest.Component{Version: unknown, SHA256: unknown}
	m.Components.LeaseBin = deploymanifest.Component{Version: unknown, SHA256: unknown}
	m.Components.LocalBin = deploymanifest.Component{Version: unknown, SHA256: unknown}
	m.Components.ColabHarness = deploymanifest.Component{Tag: unknown, SHA256: unknown}
	for i := range m.Config.Keys {
		m.Config.Keys[i].Source = unknown
		m.Config.Keys[i].Hash = unknown
	}
	if err := deploymanifest.Validate(m); err != nil {
		t.Fatalf("schema must accept UNKNOWN: %v", err)
	}
	if err := deploymanifest.WriteFile(path, m); err != nil {
		t.Fatalf("WriteFile with UNKNOWN: %v", err)
	}
	if _, err := deploymanifest.ReadFile(path); err != nil {
		t.Fatalf("ReadFile with UNKNOWN: %v", err)
	}

	r, err := deploymanifest.Precheck(path, f.obs, f.env())
	if err != nil {
		t.Fatalf("Precheck: %v", err)
	}
	if r.Status != deploymanifest.UNKNOWN {
		t.Fatalf("UNKNOWN expected values must park at UNKNOWN, got %s: %+v", r.Status, r.Checks)
	}
	for _, name := range []string{
		"bridge_image", "acp_remote", "lease_bin", "local_bin", "colab_harness",
		"config:BRIDGE_TOKEN", "config:BRIDGE_MODE",
	} {
		if c, ok := hasCheck(r, name, deploymanifest.UNKNOWN); !ok {
			t.Fatalf("%s must be UNKNOWN (parked, not FAIL/PASS): %+v", name, c)
		}
	}

	var stdout, stderr bytes.Buffer
	if code := deploymanifest.Run([]string{"validate", "--manifest", path}, &stdout, &stderr); code != 0 {
		t.Fatalf("validate UNKNOWN exit=%d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := deploymanifest.Run([]string{"precheck", "--manifest", path, "--observe-dir", f.obs}, &stdout, &stderr); code != 2 {
		t.Fatalf("precheck UNKNOWN exit=%d out=%s err=%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "PRECHECK UNKNOWN") {
		t.Fatalf("precheck output must show tri-state UNKNOWN: %s", stdout.String())
	}
}
