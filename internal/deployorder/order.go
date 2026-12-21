// Package deployorder implements the deploy sequencing state machine for the
// version=1 deploy manifest (five components + config key hashes + known_good).
//
// Order: stage lease volume -> single-lease synthetic acceptance (mock port) ->
// only PASS replaces container + acp-remote -> second acceptance ->
// PASS done / FAIL rollback whole set (image+acp-remote+lease volume+config) /
// UNKNOWN stop. State is journaled on disk after every transition so a restart
// resumes safely; --dry-run plans without touching backend or state; an explicit
// escape hatch (with mandatory reason) bypasses acceptance and is audited.
package deployorder

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Verdict string

const (
	PASS    Verdict = "PASS"
	FAIL    Verdict = "FAIL"
	UNKNOWN Verdict = "UNKNOWN"
	DRY_RUN Verdict = "DRY_RUN"
	ESCAPED Verdict = "ESCAPED"
)

type Phase string

const (
	PhaseNew              Phase = "new"
	PhaseLeaseStaged      Phase = "lease_staged"
	PhasePreAccepted      Phase = "pre_accepted"
	PhaseApplied          Phase = "applied"
	PhaseDone             Phase = "done"
	PhaseRollbackRequired Phase = "rollback_required"
	PhaseRolledBack       Phase = "rolled_back"
	PhaseStoppedUnknown   Phase = "stopped_unknown"
	PhaseEscaped          Phase = "escaped"
)

const (
	RequiredRelayUser             = "1000:1000"
	RequiredRelayEnvFile          = "/home/collin/.config/bridge/relay.env"
	RequiredMcpRelayOverrideMount = "../codeg-mcp-workspace.py:/usr/local/bin/codeg-mcp-workspace-override:ro"
)

type Component struct {
	Tag     string `json:"tag,omitempty"`
	Version string `json:"version,omitempty"`
	SHA256  string `json:"sha256"`
}

type Components struct {
	BridgeImage  Component `json:"bridge_image"`
	AcpRemote    Component `json:"acp_remote"`
	LeaseBin     Component `json:"lease_bin"`
	LocalBin     Component `json:"local_bin"`
	ColabHarness Component `json:"colab_harness"`
}

type ConfigKey struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	Hash   string `json:"hash"`
}

type Config struct {
	Keys []ConfigKey `json:"keys"`
}

type Manifest struct {
	Version    int            `json:"version"`
	CreatedAt  string         `json:"created_at"`
	ReleaseID  string         `json:"release_id"`
	Components Components     `json:"components"`
	Config     Config         `json:"config"`
	KnownGood  *string        `json:"known_good"`
	Rollback   map[string]any `json:"rollback"`
}

type RelaySpec struct {
	User                  string `json:"user"`
	EnvFile               string `json:"env_file"`
	McpRelayOverrideMount string `json:"mcp_relay_override_mount"`
}

type Runtime struct {
	Image       string    `json:"image"`
	AcpRemote   string    `json:"acp_remote"`
	LeaseVolume string    `json:"lease_volume"`
	ConfigHash  string    `json:"config_hash"`
	Relay       RelaySpec `json:"relay"`
}

// Backend is the side-effect port. Acceptance is the single-lease synthetic
// interface; production can bind it to the real probe while tests use a mock.
type Backend interface {
	Snapshot() Runtime
	StageLeaseVolume(m *Manifest) error
	AcceptLease(phase string) Verdict
	ReplaceContainerAndAcpRemote(m *Manifest) error
	RollbackAll(previous Runtime, m *Manifest) error
}

type Options struct {
	StatePath    string
	DryRun       bool
	EscapeHatch  bool
	EscapeReason string
	Now          func() time.Time
}

type StateRecord struct {
	Version   int     `json:"version"`
	ReleaseID string  `json:"release_id"`
	Phase     Phase   `json:"phase"`
	Previous  Runtime `json:"previous"`
	Verdict   Verdict `json:"verdict,omitempty"`
	Escaped   bool    `json:"escaped,omitempty"`
	Reason    string  `json:"reason,omitempty"`
	UpdatedAt string  `json:"updated_at"`
}

type Result struct {
	Status    Verdict  `json:"status"`
	Phase     Phase    `json:"phase"`
	ReleaseID string   `json:"release_id"`
	Steps     []string `json:"steps"`
	DryRun    bool     `json:"dry_run,omitempty"`
	Escaped   bool     `json:"escaped,omitempty"`
	Error     string   `json:"error,omitempty"`
}

func ValidateRelaySpec(r RelaySpec) error {
	if r.User != RequiredRelayUser {
		return fmt.Errorf("relay user=%q want %q", r.User, RequiredRelayUser)
	}
	if r.EnvFile != RequiredRelayEnvFile {
		return fmt.Errorf("relay env_file=%q want %q", r.EnvFile, RequiredRelayEnvFile)
	}
	if r.McpRelayOverrideMount != RequiredMcpRelayOverrideMount {
		return fmt.Errorf("mcp-relay override mount=%q want %q", r.McpRelayOverrideMount, RequiredMcpRelayOverrideMount)
	}
	return nil
}

func nowStamp(opts Options) string {
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}
	return now().UTC().Format(time.RFC3339Nano)
}

func loadState(path string) (*StateRecord, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var st StateRecord
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("parse state %s: %w", path, err)
	}
	if st.Version != 1 {
		return nil, fmt.Errorf("state version %d unsupported", st.Version)
	}
	if strings.TrimSpace(st.ReleaseID) == "" || st.Phase == "" {
		return nil, errors.New("state missing release_id/phase")
	}
	return &st, nil
}

func writeState(path string, st *StateRecord) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("state path is required")
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".deploy-order-state-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func planSteps(m *Manifest, st *StateRecord, escape bool) []string {
	var steps []string
	relay := fmt.Sprintf("relay constraints: --user %s --env-file %s mcp-relay-override=%s",
		RequiredRelayUser, RequiredRelayEnvFile, RequiredMcpRelayOverrideMount)
	appendAcceptPost := func() {
		steps = append(steps,
			"accept_post (single-lease synthetic mock)",
			"if UNKNOWN: stop (no rollback)",
			"if FAIL: rollback_all image+acp_remote+lease_volume+config",
			"if PASS: done",
		)
	}
	appendReplace := func() {
		steps = append(steps,
			"replace_container_and_acp_remote image="+m.Components.BridgeImage.Tag+" acp_remote="+m.Components.AcpRemote.Version,
			relay,
		)
	}
	switch st.Phase {
	case PhaseNew:
		steps = append(steps, "stage_lease_volume release="+m.ReleaseID)
		fallthrough
	case PhaseLeaseStaged:
		if escape {
			steps = append(steps, "escape_hatch: skip accept_pre/accept_post reason="+st.Reason)
			appendReplace()
			return append(steps, "mark escaped")
		}
		steps = append(steps,
			"accept_pre (single-lease synthetic mock)",
			"if UNKNOWN: stop (no replace, no rollback)",
			"if FAIL: rollback_all image+acp_remote+lease_volume+config",
		)
		appendReplace()
		appendAcceptPost()
	case PhasePreAccepted:
		appendReplace()
		appendAcceptPost()
	case PhaseApplied:
		appendAcceptPost()
	case PhaseRollbackRequired:
		steps = append(steps, "rollback_all image+acp_remote+lease_volume+config release="+m.ReleaseID)
	case PhaseDone, PhaseRolledBack, PhaseStoppedUnknown, PhaseEscaped:
		steps = append(steps, "no-op: already "+string(st.Phase))
	}
	return steps
}

func resultFromState(st *StateRecord, steps []string) *Result {
	res := &Result{
		Phase:     st.Phase,
		ReleaseID: st.ReleaseID,
		Steps:     steps,
		Escaped:   st.Escaped,
	}
	switch st.Phase {
	case PhaseDone:
		res.Status = PASS
	case PhaseRolledBack, PhaseRollbackRequired:
		res.Status = FAIL
	case PhaseStoppedUnknown:
		res.Status = UNKNOWN
	case PhaseEscaped:
		res.Status = ESCAPED
	default:
		res.Status = st.Verdict
	}
	return res
}

func Run(m *Manifest, backend Backend, opts Options) (*Result, error) {
	if m == nil || backend == nil {
		return nil, errors.New("deployorder: manifest and backend required")
	}
	if err := ValidateManifest(m); err != nil {
		return nil, err
	}
	if !opts.DryRun && strings.TrimSpace(opts.StatePath) == "" {
		return nil, errors.New("state path is required unless dry-run")
	}
	if opts.EscapeHatch && strings.TrimSpace(opts.EscapeReason) == "" {
		return nil, errors.New("escape hatch requires a non-empty reason")
	}

	var st *StateRecord
	if strings.TrimSpace(opts.StatePath) != "" {
		loaded, err := loadState(opts.StatePath)
		if err != nil {
			return nil, err
		}
		st = loaded
	}
	if st != nil {
		if st.ReleaseID != m.ReleaseID {
			return nil, fmt.Errorf("state belongs to release %q, not %q", st.ReleaseID, m.ReleaseID)
		}
		if opts.EscapeHatch && !st.Escaped && st.Phase != PhaseNew {
			return nil, errors.New("escape hatch cannot switch an in-progress normal run")
		}
	} else {
		st = &StateRecord{
			Version:   1,
			ReleaseID: m.ReleaseID,
			Phase:     PhaseNew,
			Previous:  backend.Snapshot(),
		}
	}
	if err := ValidateRelaySpec(st.Previous.Relay); err != nil {
		return nil, fmt.Errorf("relay constraints not satisfied: %w", err)
	}

	if opts.DryRun {
		escape := opts.EscapeHatch || st.Escaped
		if opts.EscapeHatch {
			st.Escaped = true
			st.Reason = opts.EscapeReason
		}
		res := &Result{
			Status:    DRY_RUN,
			Phase:     st.Phase,
			ReleaseID: st.ReleaseID,
			Steps:     planSteps(m, st, escape),
			DryRun:    true,
			Escaped:   escape,
		}
		return res, nil
	}

	if opts.EscapeHatch {
		st.Escaped = true
		st.Reason = opts.EscapeReason
	}

	var steps []string
	persist := func() error {
		st.UpdatedAt = nowStamp(opts)
		return writeState(opts.StatePath, st)
	}

	for {
		escape := opts.EscapeHatch || st.Escaped
		switch st.Phase {
		case PhaseNew:
			if err := backend.StageLeaseVolume(m); err != nil {
				return nil, fmt.Errorf("stage lease volume: %w", err)
			}
			steps = append(steps, "stage_lease_volume")
			st.Phase = PhaseLeaseStaged
			if err := persist(); err != nil {
				return nil, err
			}
		case PhaseLeaseStaged:
			if escape {
				if err := backend.ReplaceContainerAndAcpRemote(m); err != nil {
					return nil, fmt.Errorf("escape hatch replace: %w", err)
				}
				steps = append(steps, "escape_replace_container_and_acp_remote")
				st.Phase = PhaseEscaped
				if err := persist(); err != nil {
					return nil, err
				}
				res := resultFromState(st, steps)
				return res, nil
			}
			v := backend.AcceptLease("pre")
			steps = append(steps, "accept_pre="+string(v))
			st.Verdict = v
			switch v {
			case PASS:
				st.Phase = PhasePreAccepted
			case FAIL:
				st.Phase = PhaseRollbackRequired
			case UNKNOWN:
				st.Phase = PhaseStoppedUnknown
				if err := persist(); err != nil {
					return nil, err
				}
				res := resultFromState(st, steps)
				res.Status = UNKNOWN
				return res, nil
			default:
				return nil, fmt.Errorf("pre acceptance returned invalid verdict %q", v)
			}
			if err := persist(); err != nil {
				return nil, err
			}
		case PhasePreAccepted:
			if err := backend.ReplaceContainerAndAcpRemote(m); err != nil {
				return nil, fmt.Errorf("replace container/acp-remote: %w", err)
			}
			steps = append(steps, "replace_container_and_acp_remote")
			st.Phase = PhaseApplied
			if err := persist(); err != nil {
				return nil, err
			}
		case PhaseApplied:
			if escape {
				st.Phase = PhaseEscaped
				if err := persist(); err != nil {
					return nil, err
				}
				res := resultFromState(st, steps)
				return res, nil
			}
			v := backend.AcceptLease("post")
			steps = append(steps, "accept_post="+string(v))
			st.Verdict = v
			switch v {
			case PASS:
				st.Phase = PhaseDone
			case FAIL:
				st.Phase = PhaseRollbackRequired
			case UNKNOWN:
				st.Phase = PhaseStoppedUnknown
				if err := persist(); err != nil {
					return nil, err
				}
				res := resultFromState(st, steps)
				res.Status = UNKNOWN
				return res, nil
			default:
				return nil, fmt.Errorf("post acceptance returned invalid verdict %q", v)
			}
			if err := persist(); err != nil {
				return nil, err
			}
		case PhaseRollbackRequired:
			if err := backend.RollbackAll(st.Previous, m); err != nil {
				return nil, fmt.Errorf("rollback all: %w", err)
			}
			steps = append(steps, "rollback_all")
			st.Phase = PhaseRolledBack
			if err := persist(); err != nil {
				return nil, err
			}
			res := resultFromState(st, steps)
			res.Status = FAIL
			return res, nil
		case PhaseDone, PhaseRolledBack, PhaseStoppedUnknown, PhaseEscaped:
			return resultFromState(st, steps), nil
		default:
			return nil, fmt.Errorf("unknown state phase %q", st.Phase)
		}
	}
}

func RunFile(manifestPath string, backend Backend, opts Options) (*Result, error) {
	m, err := ReadManifest(manifestPath)
	if err != nil {
		return nil, err
	}
	return Run(m, backend, opts)
}
