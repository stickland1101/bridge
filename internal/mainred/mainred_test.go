package mainred

import (
	"reflect"
	"strings"
	"testing"
)

func base() Evidence {
	return Evidence{Status: "red", CulpritSHA: "abc123", CulpritAgeMin: 30, RevertClean: true, EvidenceComplete: true}
}

func TestEvaluate(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*Evidence)
		frozen  bool
		action  string
		reasons []string
	}{
		{"S1 green opens queue", func(e *Evidence) { e.Status = "green" }, false, "none", []string{"main_green"}},
		{"S1 green case space", func(e *Evidence) { e.Status = " Green " }, false, "none", []string{"main_green"}},
		{"S1 red revert", func(e *Evidence) {}, true, "revert", []string{"main_red", "revert_conditions_met"}},
		{"S2 age zero", func(e *Evidence) { e.CulpritAgeMin = 0 }, true, "revert", []string{"main_red", "revert_conditions_met"}},
		{"S2 age boundary 120", func(e *Evidence) { e.CulpritAgeMin = 120 }, true, "revert", []string{"main_red", "revert_conditions_met"}},
		{"S2 age 121 stale", func(e *Evidence) { e.CulpritAgeMin = 121 }, true, "escalate", []string{"main_red", "culprit_stale"}},
		{"S2 age negative", func(e *Evidence) { e.CulpritAgeMin = -1 }, true, "escalate", []string{"main_red", "age_invalid"}},
		{"S2 empty culprit", func(e *Evidence) { e.CulpritSHA = "" }, true, "escalate", []string{"main_red", "no_culprit"}},
		{"S2 space culprit", func(e *Evidence) { e.CulpritSHA = "   " }, true, "escalate", []string{"main_red", "no_culprit"}},
		{"S3 unknown", func(e *Evidence) { e.Status = "unknown" }, true, "escalate", []string{"main_unknown"}},
		{"S3 invalid status", func(e *Evidence) { e.Status = "yellow" }, true, "escalate", []string{"invalid_status"}},
		{"S3 empty status", func(e *Evidence) { e.Status = "" }, true, "escalate", []string{"invalid_status"}},
		{"S3 evidence incomplete red", func(e *Evidence) { e.EvidenceComplete = false }, true, "escalate", []string{"evidence_incomplete"}},
		{"S3 evidence incomplete green", func(e *Evidence) { e.Status = "green"; e.EvidenceComplete = false }, true, "escalate", []string{"evidence_incomplete"}},
		{"S3 revert conflict", func(e *Evidence) { e.RevertClean = false }, true, "escalate", []string{"main_red", "revert_conflict"}},
		{"S3 already reverted", func(e *Evidence) { e.AlreadyReverted = true }, true, "escalate", []string{"main_red", "already_reverted"}},
		{"S3 multiple failures ordered", func(e *Evidence) {
			e.CulpritSHA = ""; e.CulpritAgeMin = 999; e.RevertClean = false; e.AlreadyReverted = true
		}, true, "escalate", []string{"main_red", "no_culprit", "culprit_stale", "revert_conflict", "already_reverted"}},
		{"S5 flake rerun passed", func(e *Evidence) { e.FlakeOnly = true; e.RerunPassed = true }, false, "none", []string{"flake_rerun_passed"}},
		{"S5 flake no rerun", func(e *Evidence) { e.FlakeOnly = true }, true, "revert", []string{"main_red", "revert_conditions_met"}},
		{"S5 rerun passed not flake", func(e *Evidence) { e.RerunPassed = true }, true, "revert", []string{"main_red", "revert_conditions_met"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ev := base()
			c.mutate(&ev)
			d := Evaluate(ev)
			if d.QueueFrozen != c.frozen || d.Action != c.action || !reflect.DeepEqual(d.Reasons, c.reasons) {
				t.Fatalf("got %+v want frozen=%v action=%s reasons=%v", d, c.frozen, c.action, c.reasons)
			}
			wantRow := "mainred queue_frozen=" + map[bool]string{true: "true", false: "false"}[c.frozen] + " action=" + c.action
			if d.TrueRow != wantRow {
				t.Fatalf("TrueRow=%q want %q", d.TrueRow, wantRow)
			}
		})
	}
}

func TestEvaluateJSONWiring(t *testing.T) {
	d, err := EvaluateJSON([]byte(`{"status":"red","culprit_sha":"abc","culprit_age_min":10,"revert_clean":true,"evidence_complete":true}`))
	if err != nil || d.Action != "revert" || !d.QueueFrozen {
		t.Fatalf("got %+v err=%v", d, err)
	}
	if _, err := EvaluateJSON([]byte(`{bad`)); err == nil {
		t.Fatal("malformed JSON must error")
	}
	if _, err := EvaluateJSON(nil); err == nil {
		t.Fatal("empty input must error")
	}
	// property: revert only when all four conditions hold
	for age := -2; age <= 130; age++ {
		for _, clean := range []bool{true, false} {
			for _, already := range []bool{true, false} {
				ev := base()
				ev.CulpritAgeMin, ev.RevertClean, ev.AlreadyReverted = age, clean, already
				d := Evaluate(ev)
				wantRevert := age >= 0 && age <= 120 && clean && !already
				if (d.Action == "revert") != wantRevert {
					t.Fatalf("age=%d clean=%v already=%v action=%s", age, clean, already, d.Action)
				}
				if !strings.HasPrefix(d.TrueRow, "mainred queue_frozen=true ") {
					t.Fatalf("red must freeze: %q", d.TrueRow)
				}
			}
		}
	}
}
