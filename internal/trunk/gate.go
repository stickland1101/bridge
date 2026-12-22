package trunk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// GateRequest is one whole-tree gate invocation.
type GateRequest struct {
	Repo      string    `json:"repo"`
	TrainID   string    `json:"train_id"`
	Runner    string    `json:"runner"`
	Candidate Candidate `json:"candidate"`
}

// GateRunResult is the raw outcome of one runner invocation.
type GateRunResult struct {
	Runner     string `json:"runner"`
	RC         int    `json:"rc"`
	Output     string `json:"output"`
	Command    string `json:"command"`
	DurationMS int64  `json:"duration_ms"`
}

// GateRunner is one independently selectable gate implementation. Evaluate
// only swaps to the next runner on UNKNOWN, never on RED.
type GateRunner interface {
	Name() string
	Run(ctx context.Context, req GateRequest) (GateRunResult, error)
}

// GateRecord is immutable per-run evidence. It is deliberately independent of
// the SQL layer; the bridge command maps it onto bridgedb rows.
type GateRecord struct {
	RunID              string  `json:"run_id"`
	Repo               string  `json:"repo"`
	TrainID            string  `json:"train_id"`
	CandidateParentSHA string  `json:"candidate_parent_sha"`
	CandidateHeadSHA   string  `json:"candidate_head_sha"`
	TreeHash           string  `json:"tree_hash"`
	Runner             string  `json:"runner"`
	Verdict            Verdict `json:"verdict"`
	AffectedJSON       string  `json:"affected_json"`
	Command            string  `json:"command"`
	DurationMS         int64   `json:"duration_ms"`
	OutputExcerpt      string  `json:"output_excerpt"`
	CreatedAtMS        int64   `json:"created_at_ms"`
	UpdatedAtMS        int64   `json:"updated_at_ms"`
	MetadataJSON       string  `json:"metadata_json"`
}

// GateStore is the persistence surface Evaluate needs. LookupTree only returns
// a cached GREEN run; UNKNOWN/RED are evidence, never a pass.
type GateStore interface {
	LookupTree(ctx context.Context, repo, treeHash string) (GateRecord, bool, error)
	RecordRun(ctx context.Context, in GateRecord) (GateRecord, error)
}

// EvaluateRequest combines one candidate with an ordered runner preference.
type EvaluateRequest struct {
	Repo         string    `json:"repo"`
	TrainID      string    `json:"train_id"`
	Candidate    Candidate `json:"candidate"`
	Runners      []GateRunner
	AffectedJSON string `json:"affected_json"`
}

// Decision is the gate verdict for one candidate tree.
type Decision struct {
	Verdict       Verdict `json:"verdict"`
	Runner        string  `json:"runner"`
	RunID         string  `json:"run_id"`
	TreeHash      string  `json:"tree_hash"`
	Cached        bool    `json:"cached"`
	OutputExcerpt string  `json:"output_excerpt"`
}

// ClassifyGate maps a process rc plus output to a verdict. ESCAPED is never
// PASS, and contradictory output fails closed to UNKNOWN.
func ClassifyGate(rc int, output string) Verdict {
	has := func(marker string) bool { return strings.Contains(output, marker) }
	switch {
	case has("MERGE_GATE=ESCAPED"):
		return VerdictUnknown
	case has("MERGE_GATE=PASS"):
		if rc == 0 {
			return VerdictGreen
		}
		return VerdictUnknown
	case has("MERGE_GATE=RED"):
		return VerdictRed
	case has("MERGE_GATE=UNKNOWN"):
		return VerdictUnknown
	}
	switch rc {
	case 0:
		return VerdictGreen
	case 1:
		return VerdictRed
	default:
		return VerdictUnknown
	}
}

func excerpt(s string, max int) string {
	s = strings.TrimSpace(s)
	if max > 0 && len(s) > max {
		return s[:max]
	}
	return s
}

func gateRunID(repo, tree, runner string, atMS int64) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%d", repo, tree, runner, atMS)))
	return "gate-" + hex.EncodeToString(sum[:])[:24]
}

// Evaluate applies the whole-tree gate to a candidate. A GREEN tree hash is
// reused from the store; otherwise runners are tried in order. UNKNOWN swaps
// to the next runner, RED stops immediately, and ESCAPED is never GREEN.
func Evaluate(ctx context.Context, req EvaluateRequest, store GateStore, now func() time.Time) (Decision, error) {
	if strings.TrimSpace(req.Repo) == "" {
		return Decision{}, fmt.Errorf("%w: repo required", ErrInvalidInput)
	}
	if err := validateCandidate(req.Candidate); err != nil {
		return Decision{}, err
	}
	if store != nil {
		cached, ok, err := store.LookupTree(ctx, req.Repo, req.Candidate.TreeHash)
		if err != nil {
			return Decision{}, err
		}
		if ok && cached.Verdict == VerdictGreen {
			return Decision{
				Verdict: VerdictGreen, Runner: "cache", RunID: cached.RunID,
				TreeHash: req.Candidate.TreeHash, Cached: true,
				OutputExcerpt: cached.OutputExcerpt,
			}, nil
		}
	}
	var last Decision
	for _, runner := range req.Runners {
		if runner == nil {
			continue
		}
		atMS := unixMilli(now)
		res, err := runner.Run(ctx, GateRequest{Repo: req.Repo, TrainID: req.TrainID, Runner: runner.Name(), Candidate: req.Candidate})
		if err != nil {
			res = GateRunResult{Runner: runner.Name(), RC: -1, Output: err.Error(), Command: runner.Name()}
		}
		verdict := ClassifyGate(res.RC, res.Output)
		rec := GateRecord{
			RunID: gateRunID(req.Repo, req.Candidate.TreeHash, runner.Name(), atMS),
			Repo:  req.Repo, TrainID: req.TrainID,
			CandidateParentSHA: req.Candidate.ParentSHA,
			CandidateHeadSHA:   req.Candidate.HeadSHA,
			TreeHash:           req.Candidate.TreeHash,
			Runner:             runner.Name(), Verdict: verdict,
			AffectedJSON: firstNonEmpty(req.AffectedJSON, "[]"),
			Command:      res.Command, DurationMS: res.DurationMS,
			OutputExcerpt: excerpt(res.Output, 8192),
			CreatedAtMS:   atMS, UpdatedAtMS: atMS, MetadataJSON: "{}",
		}
		if store != nil {
			saved, err := store.RecordRun(ctx, rec)
			if err != nil {
				return Decision{}, err
			}
			rec.RunID = saved.RunID
		}
		last = Decision{
			Verdict: verdict, Runner: runner.Name(), RunID: rec.RunID,
			TreeHash: req.Candidate.TreeHash, OutputExcerpt: rec.OutputExcerpt,
		}
		if verdict == VerdictGreen || verdict == VerdictRed {
			return last, nil
		}
	}
	if last.Verdict == "" {
		last = Decision{Verdict: VerdictUnknown, TreeHash: req.Candidate.TreeHash}
	}
	return last, nil
}

// BisectRed isolates one offending change in an ordered RED train. It only
// tests prefixes and never kicks a branch on its own; the caller decides.
// ApplyBisectResult applies the queue state transition for a RED train: only
// the kicked change becomes GATE_RED, and every other healthy change returns to
// QUEUED. It returns a new slice and never mutates the caller's input.
func ApplyBisectResult(changes []Change, kicked []Change) []Change {
	kickedIDs := make(map[string]bool, len(kicked))
	for _, k := range kicked {
		kickedIDs[k.ChangeID] = true
	}
	out := make([]Change, len(changes))
	copy(out, changes)
	for i := range out {
		if kickedIDs[out[i].ChangeID] {
			out[i].State = ChangeGateRed
		} else if out[i].State == ChangeInTrain || out[i].State == ChangeGateRed {
			out[i].State = ChangeQueued
		}
	}
	return out
}

func BisectRed(ctx context.Context, changes []Change, test func(context.Context, []Change) (Verdict, error)) ([]Change, error) {
	if len(changes) == 0 {
		return nil, nil
	}
	v, err := test(ctx, changes)
	if err != nil {
		return nil, err
	}
	if v != VerdictRed {
		return nil, nil
	}
	lo, hi := 0, len(changes)-1
	for lo < hi {
		mid := (lo + hi) / 2
		v, err := test(ctx, changes[lo:mid+1])
		if err != nil {
			return nil, err
		}
		if v == VerdictRed {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return []Change{changes[lo]}, nil
}
