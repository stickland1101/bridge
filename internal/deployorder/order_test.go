package deployorder

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type mockBackend struct {
	current     Runtime
	ops         []string
	verdicts    map[string]Verdict
	applyErr    error
	replaceSeen []string
	rollbackArg []Runtime
}

func newMock() *mockBackend {
	return &mockBackend{
		current: Runtime{
			Image:       "bridge:old",
			AcpRemote:   "acp-remote:old",
			LeaseVolume: "lease-vol:old",
			ConfigHash:  "cfg-old",
			Relay: RelaySpec{
				User:                  "1000:1000",
				EnvFile:               "/home/collin/.config/bridge/relay.env",
				McpRelayOverrideMount: "../codeg-mcp-workspace.py:/usr/local/bin/codeg-mcp-workspace-override:ro",
			},
		},
		verdicts: map[string]Verdict{"pre": PASS, "post": PASS},
	}
}

func (m *mockBackend) Snapshot() Runtime { return m.current }

func (m *mockBackend) StageLeaseVolume(man *Manifest) error {
	m.ops = append(m.ops, "stage_lease_volume")
	m.current.LeaseVolume = man.ReleaseID + ":lease-staged"
	return nil
}

func (m *mockBackend) AcceptLease(phase string) Verdict {
	m.ops = append(m.ops, "accept:"+phase)
	return m.verdicts[phase]
}

func (m *mockBackend) ReplaceContainerAndAcpRemote(man *Manifest) error {
	m.ops = append(m.ops, "replace_container_and_acp_remote")
	m.replaceSeen = append(m.replaceSeen, man.ReleaseID)
	if m.applyErr != nil {
		err := m.applyErr
		m.applyErr = nil
		return err
	}
	m.current.Image = man.Components.BridgeImage.Tag + "@" + man.Components.BridgeImage.SHA256
	m.current.AcpRemote = man.Components.AcpRemote.Version + "@" + man.Components.AcpRemote.SHA256
	return nil
}

func (m *mockBackend) RollbackAll(previous Runtime, man *Manifest) error {
	m.ops = append(m.ops, "rollback_all")
	m.rollbackArg = append(m.rollbackArg, previous)
	// Deliberately restore only image when previous is incomplete, mirroring a
	// partial rollback bug if the state machine fails to pass the full set.
	if previous.Image != "" {
		m.current.Image = previous.Image
	}
	if previous.AcpRemote != "" {
		m.current.AcpRemote = previous.AcpRemote
	}
	if previous.LeaseVolume != "" {
		m.current.LeaseVolume = previous.LeaseVolume
	}
	if previous.ConfigHash != "" {
		m.current.ConfigHash = previous.ConfigHash
	}
	if previous.Relay.User != "" {
		m.current.Relay = previous.Relay
	}
	return nil
}

func sampleManifest(t *testing.T) *Manifest {
	t.Helper()
	hex64 := func(ch byte) string { return strings.Repeat(string(ch), 64) }
	kg := "rel-prev"
	return &Manifest{
		Version:   1,
		CreatedAt: "2026-12-17T15:00:00Z",
		ReleaseID: "rel-new",
		Components: Components{
			BridgeImage:  Component{Tag: "bridge:new", SHA256: hex64('a')},
			AcpRemote:    Component{Version: "acp-new", SHA256: hex64('b')},
			LeaseBin:     Component{Version: "lease-new", SHA256: hex64('c')},
			LocalBin:     Component{Version: "local-new", SHA256: hex64('d')},
			ColabHarness: Component{Tag: "colab-new", SHA256: hex64('e')},
		},
		Config: Config{Keys: []ConfigKey{
			{Name: "RELAY_TOKEN", Source: "env:RELAY_TOKEN", Hash: hex64('f')},
		}},
		KnownGood: &kg,
		Rollback:  map[string]any{"release": "rel-prev"},
	}
}

func writeManifest(t *testing.T, dir string, m *Manifest) string {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func readState(t *testing.T, path string) StateRecord {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var st StateRecord
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestInitialAcceptanceFAILDoesNotReplaceAndRollsBackFullSet(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	mb := newMock()
	mb.verdicts["pre"] = FAIL
	_, err := Run(sampleManifest(t), mb, Options{StatePath: statePath})
	if err != nil {
		t.Fatal(err)
	}
	if len(mb.replaceSeen) != 0 {
		t.Fatalf("pre-acceptance FAIL must not replace container/acp-remote; ops=%v", mb.ops)
	}
	if mb.current.Image != "bridge:old" || mb.current.AcpRemote != "acp-remote:old" ||
		mb.current.LeaseVolume != "lease-vol:old" || mb.current.ConfigHash != "cfg-old" {
		t.Fatalf("FAIL must roll back full set (image+acp+lease+config), got %+v; ops=%v", mb.current, mb.ops)
	}
	st := readState(t, statePath)
	if st.Phase != PhaseRolledBack {
		t.Fatalf("state phase=%s want %s", st.Phase, PhaseRolledBack)
	}
	if len(mb.rollbackArg) != 1 || mb.rollbackArg[0].LeaseVolume != "lease-vol:old" ||
		mb.rollbackArg[0].ConfigHash != "cfg-old" || mb.rollbackArg[0].Image != "bridge:old" ||
		mb.rollbackArg[0].AcpRemote != "acp-remote:old" {
		t.Fatalf("rollback did not receive full previous set: %+v", mb.rollbackArg)
	}
}

func TestPostAcceptanceFAILRollsBackFullSet(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	mb := newMock()
	mb.verdicts["pre"] = PASS
	mb.verdicts["post"] = FAIL
	res, err := Run(sampleManifest(t), mb, Options{StatePath: statePath})
	if err != nil {
		t.Fatal(err)
	}
	if len(mb.replaceSeen) != 1 {
		t.Fatalf("pre PASS should replace once, got %v", mb.ops)
	}
	if mb.current.Image != "bridge:old" || mb.current.AcpRemote != "acp-remote:old" ||
		mb.current.LeaseVolume != "lease-vol:old" || mb.current.ConfigHash != "cfg-old" {
		t.Fatalf("post FAIL must roll back full set, got %+v", mb.current)
	}
	if res.Phase != PhaseRolledBack {
		t.Fatalf("result phase=%s want %s", res.Phase, PhaseRolledBack)
	}
	st := readState(t, statePath)
	if st.Phase != PhaseRolledBack {
		t.Fatalf("state phase=%s want %s", st.Phase, PhaseRolledBack)
	}
}

func TestUNKNOWNStopsWithoutReplaceOrRollback(t *testing.T) {
	for _, phase := range []string{"pre", "post"} {
		t.Run(phase, func(t *testing.T) {
			dir := t.TempDir()
			statePath := filepath.Join(dir, "state.json")
			mb := newMock()
			if phase == "pre" {
				mb.verdicts["pre"] = UNKNOWN
			} else {
				mb.verdicts["post"] = UNKNOWN
			}
			res, err := Run(sampleManifest(t), mb, Options{StatePath: statePath})
			if err != nil {
				t.Fatal(err)
			}
			if phase == "pre" && len(mb.replaceSeen) != 0 {
				t.Fatalf("pre UNKNOWN must not replace: %v", mb.ops)
			}
			if phase == "post" && len(mb.replaceSeen) != 1 {
				t.Fatalf("post UNKNOWN reached after one replace: %v", mb.ops)
			}
			for _, op := range mb.ops {
				if op == "rollback_all" {
					t.Fatalf("UNKNOWN must stop, not roll back: %v", mb.ops)
				}
			}
			st := readState(t, statePath)
			if st.Phase != PhaseStoppedUnknown {
				t.Fatalf("state phase=%s want %s", st.Phase, PhaseStoppedUnknown)
			}
			// Re-entry after UNKNOWN must remain stopped and perform no mutation.
			before := len(mb.ops)
			_, err = Run(sampleManifest(t), mb, Options{StatePath: statePath})
			if err != nil {
				t.Fatal(err)
			}
			if len(mb.ops) != before {
				t.Fatalf("re-entry after UNKNOWN must be no-op, new ops=%v", mb.ops[before:])
			}
			if res.Status != UNKNOWN && st.Verdict != UNKNOWN {
				t.Fatalf("UNKNOWN not recorded: result=%+v state=%+v", res, st)
			}
		})
	}
}

func TestPASSPreservesRelayConstraintsAndIsReentrant(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	mb := newMock()
	res, err := Run(sampleManifest(t), mb, Options{StatePath: statePath})
	if err != nil {
		t.Fatal(err)
	}
	if res.Phase != PhaseDone || res.Status != PASS {
		t.Fatalf("result=%+v want phase=done status=PASS", res)
	}
	if mb.current.Relay.User != "1000:1000" ||
		mb.current.Relay.EnvFile != "/home/collin/.config/bridge/relay.env" ||
		mb.current.Relay.McpRelayOverrideMount != "../codeg-mcp-workspace.py:/usr/local/bin/codeg-mcp-workspace-override:ro" {
		t.Fatalf("relay constraints lost: %+v", mb.current.Relay)
	}
	if mb.ops[0] != "stage_lease_volume" || mb.ops[1] != "accept:pre" ||
		mb.ops[2] != "replace_container_and_acp_remote" || mb.ops[3] != "accept:post" {
		t.Fatalf("unexpected order: %v", mb.ops)
	}
	before := len(mb.ops)
	res2, err := Run(sampleManifest(t), mb, Options{StatePath: statePath})
	if err != nil {
		t.Fatal(err)
	}
	if res2.Phase != PhaseDone || len(mb.ops) != before {
		t.Fatalf("completed state must be reentrant no-op: res=%+v newOps=%v", res2, mb.ops[before:])
	}
}

func TestReentrantResumeAfterApplyError(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	mb := newMock()
	mb.applyErr = errors.New("transient apply error")
	if _, err := Run(sampleManifest(t), mb, Options{StatePath: statePath}); err == nil {
		t.Fatal("expected transient apply error")
	}
	st := readState(t, statePath)
	if st.Phase != PhasePreAccepted {
		t.Fatalf("phase after apply error=%s want %s", st.Phase, PhasePreAccepted)
	}
	res, err := Run(sampleManifest(t), mb, Options{StatePath: statePath})
	if err != nil {
		t.Fatal(err)
	}
	if res.Phase != PhaseDone {
		t.Fatalf("resume result=%+v want done", res)
	}
	// Must not re-stage lease or re-run pre acceptance on resume.
	preCount := 0
	stageCount := 0
	for _, op := range mb.ops {
		if op == "accept:pre" {
			preCount++
		}
		if op == "stage_lease_volume" {
			stageCount++
		}
	}
	if preCount != 1 || stageCount != 1 {
		t.Fatalf("resume repeated earlier phases: pre=%d stage=%d ops=%v", preCount, stageCount, mb.ops)
	}
}

func TestDryRunPlansWithoutMutationOrStateWrite(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	mb := newMock()
	res, err := Run(sampleManifest(t), mb, Options{StatePath: statePath, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if !res.DryRun || res.Phase != PhaseNew {
		t.Fatalf("dry-run result=%+v", res)
	}
	if len(mb.ops) != 0 {
		t.Fatalf("dry-run mutated backend: %v", mb.ops)
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote state file: %v", err)
	}
	joined := strings.Join(res.Steps, "\n")
	for _, want := range []string{"stage_lease_volume", "accept_pre", "replace_container_and_acp_remote", "accept_post", "rollback_all", "1000:1000", "/home/collin/.config/bridge/relay.env"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("dry-run plan missing %q: %v", want, res.Steps)
		}
	}
}

func TestEscapeHatchSkipsAcceptanceAndIsAudited(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	mb := newMock()
	mb.verdicts["pre"] = FAIL
	mb.verdicts["post"] = FAIL
	res, err := Run(sampleManifest(t), mb, Options{
		StatePath:    statePath,
		EscapeHatch:  true,
		EscapeReason: "INC-123 emergency deploy",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Escaped || res.Phase != PhaseEscaped {
		t.Fatalf("escape result=%+v", res)
	}
	for _, op := range mb.ops {
		if strings.HasPrefix(op, "accept:") {
			t.Fatalf("escape hatch must skip acceptance: %v", mb.ops)
		}
	}
	if len(mb.replaceSeen) != 1 {
		t.Fatalf("escape hatch should reach apply: %v", mb.ops)
	}
	st := readState(t, statePath)
	if !st.Escaped || st.Reason != "INC-123 emergency deploy" {
		t.Fatalf("escape audit missing in state: %+v", st)
	}
}

func TestManifestReadAndValidationFromSchemaShape(t *testing.T) {
	dir := t.TempDir()
	m := sampleManifest(t)
	path := writeManifest(t, dir, m)
	got, err := ReadManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.ReleaseID != "rel-new" || got.KnownGood == nil || *got.KnownGood != "rel-prev" {
		t.Fatalf("manifest mismatch: %+v", got)
	}
}

func TestRelayConstraintViolationStopsBeforeAnyMutation(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	mb := newMock()
	mb.current.Relay.User = "0:0"
	_, err := Run(sampleManifest(t), mb, Options{StatePath: statePath})
	if err == nil {
		t.Fatal("expected relay constraint rejection")
	}
	if len(mb.ops) != 0 {
		t.Fatalf("relay constraint violation must not mutate backend: %v", mb.ops)
	}
	if _, statErr := os.Stat(statePath); !os.IsNotExist(statErr) {
		t.Fatalf("relay constraint violation wrote state: %v", statErr)
	}
}

func TestManifestRejectsWrongVersionAndUnknownFields(t *testing.T) {
	dir := t.TempDir()
	raw, err := json.Marshal(sampleManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	obj["version"] = 2
	badVersion, _ := json.Marshal(obj)
	path := filepath.Join(dir, "v2.json")
	if err := os.WriteFile(path, badVersion, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadManifest(path); err == nil {
		t.Fatal("version=2 manifest accepted")
	}
	obj["version"] = 1
	obj["extra_field"] = true
	extra, _ := json.Marshal(obj)
	extraPath := filepath.Join(dir, "extra.json")
	if err := os.WriteFile(extraPath, extra, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadManifest(extraPath); err == nil {
		t.Fatal("unknown field manifest accepted")
	}
}
