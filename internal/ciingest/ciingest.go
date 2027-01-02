// Package ciingest eventizes ci_probe/auto_merge verdicts into
// keeper_gate_events (ci-merge-ingest-bridge). Judging lives bridge/keeper
// side, never in the broker (broker transports/authenticates only).
// Shadow period D1/D2: ingest runs parallel to keeper's current judging;
// exit = zero diff vs keeper, rollback = keeper ci_probe stays authoritative.
package ciingest

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/stickland1101/bridge/internal/gateevents"
)

const Judge = "bridge-ci-ingest"

type CIResult struct {
	RowID, RunID, HeadSHA, Workflow, Conclusion, Verdict string
	CIOK                                                 *bool // nil = unknown, never green
}

type MergeResult struct {
	RowID, HeadSHA, MergeSHA string
	PR                       int
	Merged                   bool
}

func hash(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:])
}

// IngestCI: pass only when ci.ok=true; workflow conclusion success alone
// (CI-silent) or unknown ci.ok blocks with R2.
func IngestCI(s *gateevents.Store, r CIResult) (gateevents.Event, bool, error) {
	if r.RowID == "" || r.RunID == "" || r.HeadSHA == "" {
		return gateevents.Event{}, false, errors.New("ciingest: row/run/head required")
	}
	ok := "unknown"
	verdict, codes := "block", []string{"R2"}
	if r.CIOK != nil {
		ok = fmt.Sprint(*r.CIOK)
		if *r.CIOK {
			verdict, codes = "pass", []string{}
		}
	}
	return s.JudgeOnce(gateevents.Event{
		RowID: r.RowID, Transition: "ci_probe",
		InputHash: hash(r.RowID, r.RunID, r.HeadSHA, ok, r.Verdict),
		Verdict:   verdict, Codes: codes,
		InputRefs: []string{"run:" + r.RunID, "head:" + r.HeadSHA, "workflow:" + r.Workflow},
		Judge:     Judge,
	})
}

func IngestMerge(s *gateevents.Store, r MergeResult) (gateevents.Event, bool, error) {
	if r.RowID == "" || r.PR == 0 || r.HeadSHA == "" {
		return gateevents.Event{}, false, errors.New("ciingest: row/pr/head required")
	}
	verdict, codes := "block", []string{"R1"}
	if r.Merged {
		verdict, codes = "pass", []string{}
	}
	return s.JudgeOnce(gateevents.Event{
		RowID: r.RowID, Transition: "auto_merge",
		InputHash: hash(r.RowID, fmt.Sprint(r.PR), r.HeadSHA, fmt.Sprint(r.Merged), r.MergeSHA),
		Verdict:   verdict, Codes: codes,
		InputRefs: []string{fmt.Sprintf("pr:%d", r.PR), "head:" + r.HeadSHA, "merge:" + r.MergeSHA},
		Judge:     Judge,
	})
}

type Pair struct{ RowID, Keeper, Ingest string }

type Diff struct {
	Matched, Mismatched int
	MismatchRows        []string
}

func ShadowCompare(pairs []Pair) Diff {
	var d Diff
	for _, p := range pairs {
		if p.Keeper == p.Ingest {
			d.Matched++
		} else {
			d.Mismatched++
			d.MismatchRows = append(d.MismatchRows, p.RowID)
		}
	}
	return d
}

func (d Diff) ZeroDiff() bool { return d.Mismatched == 0 }

func (d Diff) Line() string {
	return fmt.Sprintf("ci_ingest_shadow:一致%d 差%d 差行%s", d.Matched, d.Mismatched, strings.Join(d.MismatchRows, ","))
}
