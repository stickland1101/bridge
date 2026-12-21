package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/deployorder"
)

func writeSampleManifest(t *testing.T) string {
	t.Helper()
	hex64 := func(ch byte) string { return strings.Repeat(string(ch), 64) }
	kg := "rel-prev"
	m := deployorder.Manifest{
		Version:   1,
		CreatedAt: "2026-12-17T15:00:00Z",
		ReleaseID: "rel-new",
		Components: deployorder.Components{
			BridgeImage:  deployorder.Component{Tag: "bridge:new", SHA256: hex64('a')},
			AcpRemote:    deployorder.Component{Version: "acp-new", SHA256: hex64('b')},
			LeaseBin:     deployorder.Component{Version: "lease-new", SHA256: hex64('c')},
			LocalBin:     deployorder.Component{Version: "local-new", SHA256: hex64('d')},
			ColabHarness: deployorder.Component{Tag: "colab-new", SHA256: hex64('e')},
		},
		Config:    deployorder.Config{Keys: []deployorder.ConfigKey{{Name: "RELAY_TOKEN", Source: "env:RELAY_TOKEN", Hash: hex64('f')}}},
		KnownGood: &kg,
		Rollback:  map[string]any{},
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCLIDryRunOutput(t *testing.T) {
	manifest := writeSampleManifest(t)
	state := filepath.Join(t.TempDir(), "state.json")
	var out, errb bytes.Buffer
	rc := runCLI([]string{"--manifest", manifest, "--state", state, "--dry-run"}, &out, &errb)
	if rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errb.String())
	}
	text := out.String()
	for _, want := range []string{
		"DEPLOY_ORDER_DRY_RUN",
		"stage_lease_volume",
		"accept_pre",
		"replace_container_and_acp_remote",
		"accept_post",
		"rollback_all",
		"--user 1000:1000",
		"/home/collin/.config/bridge/relay.env",
		"codeg-mcp-workspace-override",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("dry-run output missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "BACKEND_OP") {
		t.Fatalf("dry-run must not touch backend:\n%s", text)
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote state: %v", err)
	}
}

func TestCLIFailsBeforeReplaceAndRollsBack(t *testing.T) {
	manifest := writeSampleManifest(t)
	state := filepath.Join(t.TempDir(), "state.json")
	var out, errb bytes.Buffer
	rc := runCLI([]string{"--manifest", manifest, "--state", state, "--mock-pre", "FAIL"}, &out, &errb)
	if rc != 1 {
		t.Fatalf("rc=%d want 1 stdout=%s stderr=%s", rc, out.String(), errb.String())
	}
	text := out.String()
	if strings.Contains(text, "replace_container_and_acp_remote") {
		t.Fatalf("FAIL still replaced container:\n%s", text)
	}
	if !strings.Contains(text, "rollback_all") {
		t.Fatalf("FAIL did not roll back:\n%s", text)
	}
}

func TestCLIEscapeHatchRequiresReason(t *testing.T) {
	manifest := writeSampleManifest(t)
	state := filepath.Join(t.TempDir(), "state.json")
	var out, errb bytes.Buffer
	rc := runCLI([]string{"--manifest", manifest, "--state", state, "--escape-hatch"}, &out, &errb)
	if rc == 0 {
		t.Fatalf("escape hatch without reason unexpectedly succeeded: %s", out.String())
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatalf("failed escape attempt wrote state: %v", err)
	}
}
