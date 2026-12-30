package deploymanifest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Gate-7 R5 wiring scenarios (then_hash anchored in envelope):
// Given a manifest carrying a declarative spec, When validate/precheck runs,
// Then ValidateDeclarativeSpec/RollbackPlan/Gate7Evidence are exercised:
// good spec validates and prints the rollback image, bad spec is rejected,
// precheck grades gate7 PASS only on observed image match, and manifests
// without a declarative spec keep working (no gate7 check).

func wireSHA(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func wireManifest(t *testing.T, declarative map[string]any) (string, string) {
	t.Helper()
	root := t.TempDir()
	obs := filepath.Join(root, "observe")
	components := map[string]any{}
	for name, cv := range map[string][2]string{
		"bridge_image":  {"bridge-bytes", g7Img},
		"acp_remote":    {"acp-bytes", "v1"},
		"lease_bin":     {"lease-bytes", "v1"},
		"local_bin":     {"local-bytes", "v1"},
		"colab_harness": {"colab-bytes", "v1"},
	} {
		if err := os.MkdirAll(obs, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(obs, name), []byte(cv[0]), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(obs, name+".version"), []byte(cv[1]+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		comp := map[string]any{"sha256": wireSHA(cv[0])}
		if name == "bridge_image" || name == "colab_harness" {
			comp["tag"] = cv[1]
		} else {
			comp["version"] = cv[1]
		}
		components[name] = comp
	}
	if err := os.WriteFile(filepath.Join(obs, "config-keys.json"), []byte("[]"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := map[string]any{
		"version": 1, "created_at": "2026-12-29T12:00:00Z", "release_id": "rel-gate7-wire",
		"components": components, "config": map[string]any{"keys": []any{}},
		"known_good": nil, "rollback": map[string]any{},
	}
	if declarative != nil {
		m["declarative"] = declarative
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "manifest.json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path, obs
}

func goodDeclarative() map[string]any {
	return map[string]any{
		"deploy_method": "compose", "compose_file": "deploy/docker/compose.control.yml",
		"image": g7Img, "previous_image": g7Prev,
	}
}

func TestGate7WireValidateGoodSpecPrintsRollback(t *testing.T) {
	path, _ := wireManifest(t, goodDeclarative())
	var stdout, stderr bytes.Buffer
	code := Run([]string{"validate", "--manifest", path}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("validate good declarative spec exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "rollback_image="+g7Prev) {
		t.Fatalf("validate must surface RollbackPlan image, got %q", stdout.String())
	}
}

func TestGate7WireValidateRejectsBadSpec(t *testing.T) {
	bad := goodDeclarative()
	bad["previous_image"] = "ghcr.io/stickland1101/other@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	path, _ := wireManifest(t, bad)
	var stdout, stderr bytes.Buffer
	code := Run([]string{"validate", "--manifest", path}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("validate cross-repository previous_image must fail, stdout=%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), "same repository") {
		t.Fatalf("validate error must name declarative rule, stderr=%q", stderr.String())
	}

	badMethod := goodDeclarative()
	badMethod["deploy_method"] = "inspect-clone-docker-run"
	path, _ = wireManifest(t, badMethod)
	stdout.Reset()
	stderr.Reset()
	if code := Run([]string{"validate", "--manifest", path}, &stdout, &stderr); code == 0 {
		t.Fatalf("validate non-compose deploy_method must fail, stdout=%s", stdout.String())
	}
}

func TestGate7WirePrecheckGradesObservedMatch(t *testing.T) {
	path, obs := wireManifest(t, goodDeclarative())
	var stdout, stderr bytes.Buffer
	code := Run([]string{"precheck", "--manifest", path, "--observe-dir", obs}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("precheck observed match exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "PASS gate7_declarative") {
		t.Fatalf("precheck must grade gate7 PASS on observed match, got %q", stdout.String())
	}

	// Observed image is the previous digest: no fake gate7 PASS.
	if err := os.WriteFile(filepath.Join(obs, "bridge_image.version"), []byte(g7Prev+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = Run([]string{"precheck", "--manifest", path, "--observe-dir", obs}, &stdout, &stderr)
	if code == 0 || strings.Contains(stdout.String(), "PASS gate7_declarative") {
		t.Fatalf("precheck observed mismatch must not PASS gate7, exit=%d stdout=%q", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), "gate7_declarative") {
		t.Fatalf("precheck mismatch must still report gate7 check, got %q", stdout.String())
	}
}

func TestGate7WireNoDeclarativeStillValid(t *testing.T) {
	path, obs := wireManifest(t, nil)
	var stdout, stderr bytes.Buffer
	if code := Run([]string{"validate", "--manifest", path}, &stdout, &stderr); code != 0 {
		t.Fatalf("validate without declarative exit=%d stderr=%s", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "rollback_image=") {
		t.Fatalf("no declarative spec must not print rollback_image, got %q", stdout.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := Run([]string{"precheck", "--manifest", path, "--observe-dir", obs}, &stdout, &stderr); code != 0 {
		t.Fatalf("precheck without declarative exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String(), "gate7_declarative") {
		t.Fatalf("no declarative spec must not add gate7 check, got %q", stdout.String())
	}
}
