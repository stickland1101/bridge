// Package relaygate is the G0-G6 acceptance judge for the Windows
// (unicom) relay executor, per docs/unicom-g1g6-acceptance-checklist-20261224.md:
// G0 user enable order, G1 capability health, G2 wrapper, G3 true session,
// G4 git push, G5 mcp_tunnel delta, G6 rollback ready. The Windows exe
// artifact (windows-build product) is a pre-gate, not a G gate.
//
// It only judges evidence; it never installs, registers, starts, or
// enables anything. Unicom stays disabled and out of supply until every
// gate passes, the user orders enable (G0), and a backends readback shows
// it enabled. UNKNOWN evidence is never treated as pass or as zero.
package relaygate

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// Gate statuses.
const (
	StatusPass    = "pass"
	StatusFail    = "fail"
	StatusUnknown = "unknown"
)

// Verdict states.
const (
	StateNoGo        = "NO_GO_DISABLED"
	StateReadyForG0  = "READY_FOR_G0"
	StateCanary      = "CANARY"
	StateFullPass    = "FULL_PASS"
)

// Evidence is the machine-readable proof for one Windows artifact plus
// the G1-G6 gate outcomes. Every field defaults to the failing/unknown
// value, so missing evidence fails closed.
type Evidence struct {
	ArtifactName         string `json:"artifact_name"`
	ArtifactSizeBytes    int64  `json:"artifact_size_bytes"`
	ExpectedSHA256       string `json:"expected_sha256"`
	ActualSHA256         string `json:"actual_sha256"`
	ExpectedVersion      string `json:"expected_version"`
	ReportedVersion      string `json:"reported_version"`
	InstallDryRunOK      bool   `json:"install_dry_run_ok"`
	InstallDryRunNoWrite bool   `json:"install_dry_run_no_write"`

	G1CapabilityStatus  string `json:"g1_capability_status"`
	G2WrapperStatus     string `json:"g2_wrapper_status"`
	G3TrueSessionStatus string `json:"g3_true_session_status"`
	G4GitPushStatus     string `json:"g4_git_push_status"`
	G5McpTunnelStatus   string `json:"g5_mcp_tunnel_status"`
	G6RollbackStatus    string `json:"g6_rollback_status"`

	// UserAuthorizedEnable is G0, the explicit user order to enable.
	// It is never inferred from gate results.
	UserAuthorizedEnable bool `json:"user_authorized_enable"`
	// BackendsEnabled is a readback of backends.json exec/session state.
	// It is evidence, not an action this package takes.
	BackendsEnabled bool `json:"backends_enabled"`
}

// Gate is one G0-G6 verdict.
type Gate struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Pass   bool   `json:"pass"`
	Detail string `json:"detail"`
}

// Report is the full verdict. Enabled is always false: this package
// judges, the enable action belongs to a separately authorized step.
type Report struct {
	State          string `json:"state"`
	ArtifactPass   bool   `json:"artifact_pass"`
	Gates          []Gate `json:"gates"`
	AllPass        bool   `json:"all_pass"` // artifact + G1-G6 pass (excl. G0)
	EnableAllowed  bool   `json:"enable_allowed"`
	Enabled        bool   `json:"enabled"`
	CountsAsSupply bool   `json:"counts_as_supply"`
	Violation      string `json:"violation,omitempty"`
}

func isSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

func normStatus(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case StatusPass:
		return StatusPass
	case StatusFail:
		return StatusFail
	default:
		return StatusUnknown
	}
}

func artifactPass(ev Evidence) bool {
	return ev.ArtifactSizeBytes > 0 &&
		strings.HasSuffix(strings.ToLower(strings.TrimSpace(ev.ArtifactName)), ".exe") &&
		isSHA256(ev.ExpectedSHA256) && isSHA256(ev.ActualSHA256) &&
		strings.EqualFold(ev.ExpectedSHA256, ev.ActualSHA256) &&
		strings.TrimSpace(ev.ExpectedVersion) != "" &&
		strings.TrimSpace(ev.ExpectedVersion) == strings.TrimSpace(ev.ReportedVersion) &&
		ev.InstallDryRunOK && ev.InstallDryRunNoWrite
}

// gateSpec is one row of the G1-G6 table; G0 is handled separately because
// its pass bit is the user order itself, not an evidence status.
type gateSpec struct{ id, name, status, detail string }

func gateTable(ev Evidence) []gateSpec {
	return []gateSpec{
		{"G1", "capability-health", ev.G1CapabilityStatus, "health seven fields + decision landing"},
		{"G2", "wrapper", ev.G2WrapperStatus, "wrapper fixed/bypass true row, self-check rc0"},
		{"G3", "true-session", ev.G3TrueSessionStatus, "dual-snapshot growth + first turn_end + NOEXT>=180s"},
		{"G4", "git-push", ev.G4GitPushStatus, "ls-remote/clone/push/delete-branch, no residue"},
		{"G5", "mcp-tunnel", ev.G5McpTunnelStatus, "mcp_tunnel_failed delta 0 in canary window"},
		{"G6", "rollback", ev.G6RollbackStatus, "disable/rollback ready, dry-run readback"},
	}
}

// Evaluate judges the artifact pre-gate and G0-G6, in stage order:
// pre-enable (artifact+G1+G2+G6) -> READY_FOR_G0 -> G0 -> CANARY
// (G3+G4+G5) -> FULL_PASS. Any FAIL, or an UNKNOWN pre gate, is
// NO_GO_DISABLED regardless of G0.
func Evaluate(ev Evidence) Report {
	g0Status := StatusUnknown
	if ev.UserAuthorizedEnable {
		g0Status = StatusPass
	}
	gates := []Gate{{ID: "G0", Name: "user-order", Status: g0Status,
		Pass: ev.UserAuthorizedEnable,
		Detail: "explicit user enable order; absent = awaiting order"}}
	pass := map[string]bool{}
	anyFail := false
	for _, s := range gateTable(ev) {
		st := normStatus(s.status)
		gates = append(gates, Gate{ID: s.id, Name: s.name, Status: st,
			Pass: st == StatusPass, Detail: s.detail})
		pass[s.id] = st == StatusPass
		anyFail = anyFail || st == StatusFail
	}
	art := artifactPass(ev)
	prePass := art && pass["G1"] && pass["G2"] && pass["G6"]
	allPass := art
	for _, id := range []string{"G1", "G2", "G3", "G4", "G5", "G6"} {
		allPass = allPass && pass[id]
	}
	enableAllowed := allPass && ev.UserAuthorizedEnable

	state := StateNoGo
	switch {
	case anyFail || !prePass:
		state = StateNoGo
	case !ev.UserAuthorizedEnable:
		state = StateReadyForG0
	case allPass:
		state = StateFullPass
	default:
		state = StateCanary
	}

	violation := ""
	if ev.BackendsEnabled && !enableAllowed {
		violation = "backends enabled without G0+all gates pass; keep disabled, not supply"
		state = StateNoGo
	}
	return Report{
		State:          state,
		ArtifactPass:   art,
		Gates:          gates,
		AllPass:        allPass,
		EnableAllowed:  enableAllowed,
		Enabled:        false,
		CountsAsSupply: enableAllowed && ev.BackendsEnabled && violation == "",
		Violation:      violation,
	}
}

// DecodeEvidence strictly decodes one evidence JSON document.
func DecodeEvidence(r io.Reader) (Evidence, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var ev Evidence
	if err := dec.Decode(&ev); err != nil {
		return Evidence{}, err
	}
	if dec.More() {
		return Evidence{}, fmt.Errorf("trailing data after evidence JSON")
	}
	return ev, nil
}
