package actionschain

import "testing"

func bp(b bool) *bool { return &b }
func runs(ok *bool) []Run {
	return []Run{
		{Stage: "session", RunID: 1, HeadSHA: "abc", OK: ok},
		{Stage: "green-gate", RunID: 2, HeadSHA: "abc", OK: ok},
		{Stage: "build-deploy", RunID: 3, HeadSHA: "abc", OK: ok},
	}
}
func TestJudge(t *testing.T) {
	if got := Judge(runs(bp(true)), Canary{Pass: bp(true)}); got != "PASS" {
		t.Fatalf("pass: %s", got)
	}
	if got := Judge(runs(bp(false)), Canary{Pass: bp(true)}); got != "FAIL" {
		t.Fatalf("fail: %s", got)
	}
	if got := Judge(runs(nil), Canary{Pass: bp(true)}); got != "UNKNOWN" {
		t.Fatalf("unknown ok: %s", got)
	}
	if got := Judge(runs(bp(true))[:2], Canary{Pass: bp(true)}); got != "UNKNOWN" {
		t.Fatalf("missing stage: %s", got)
	}
	r := runs(bp(true))
	r[2].HeadSHA = "xyz"
	if got := Judge(r, Canary{Pass: bp(true)}); got != "FAIL" {
		t.Fatalf("head mismatch: %s", got)
	}
	if got := Judge(runs(bp(true)), Canary{}); got != "UNKNOWN" {
		t.Fatalf("canary unknown: %s", got)
	}
	if got := Judge(runs(bp(true)), Canary{Pass: bp(false)}); got != "FAIL" {
		t.Fatalf("canary fail: %s", got)
	}
}

func TestJudgeExhaustive(t *testing.T) {
	for i := range Stages {
		r := runs(bp(true))
		r[i].OK = bp(false)
		if got := Judge(r, Canary{Pass: bp(true)}); got != "FAIL" {
			t.Fatalf("stage %d false: %s", i, got)
		}
		r = runs(bp(true))
		r[i].RunID = 0
		if got := Judge(r, Canary{Pass: bp(true)}); got != "UNKNOWN" {
			t.Fatalf("stage %d runid0: %s", i, got)
		}
		r = runs(bp(true))
		r[i].HeadSHA = ""
		if got := Judge(r, Canary{Pass: bp(true)}); got != "UNKNOWN" {
			t.Fatalf("stage %d head empty: %s", i, got)
		}
		r = runs(bp(true))
		r[i].OK = nil
		if got := Judge(r, Canary{Pass: bp(true)}); got != "UNKNOWN" {
			t.Fatalf("stage %d ok nil: %s", i, got)
		}
		r = append(runs(bp(true))[:i], runs(bp(true))[i+1:]...)
		if got := Judge(r, Canary{Pass: bp(true)}); got != "UNKNOWN" {
			t.Fatalf("stage %d missing: %s", i, got)
		}
		if i > 0 {
			r = runs(bp(true))
			r[i].HeadSHA = "other"
			if got := Judge(r, Canary{Pass: bp(true)}); got != "FAIL" {
				t.Fatalf("stage %d head mismatch: %s", i, got)
			}
		}
	}
	if got := Judge(nil, Canary{Pass: bp(true)}); got != "UNKNOWN" {
		t.Fatalf("nil runs: %s", got)
	}
	r := append(runs(bp(true)), Run{Stage: "extra", RunID: 9, HeadSHA: "zzz", OK: bp(false)})
	if got := Judge(r, Canary{Pass: bp(true)}); got != "PASS" {
		t.Fatalf("extra stage ignored: %s", got)
	}
	if len(Stages) != 3 || Stages[0] != "session" || Stages[1] != "green-gate" || Stages[2] != "build-deploy" {
		t.Fatalf("stages order: %v", Stages)
	}
}
