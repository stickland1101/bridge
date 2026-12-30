package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Scenario table (frozen, change_kind=code, unit+regression):
// K1 Given a complete settlement envelope JSON, When judged via the
//    kernel6 caller, Then state=deliverable, hash set, shadow=true.
// K2 Given envelope missing the L3 handle, Then unverified with
//    reason l3_handle_missing (missing evidence never signs).
// K3 Given round out of bounds, Then blocked.
// K4 Given unknown/report fields, Then parse error (strict envelope).
// K5 Given the same envelope twice in one batch, Then the second is
//    duplicate=true via verify.Registry dedup, first duplicate=false.
// K6 Given no inputs, Then zero results and no error.
// K7 Given a file argument, When cmdKernel6 judge-envelope runs, Then
//    stdout JSON carries the judged state (real CLI caller wiring).
const kernel6ValidEnvelope = `{"task_id":"bridge-tdd-7-kernel6","owner":"session-a","deadline":"2027-01-10T12:00:00+08:00","round":1,"then_hash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","test_patch_sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","impl_patch_sha":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","f2p":["TestKernel6"],"p2p":["TestEnvelopeTable"],"verdict":"deliverable","handles":[{"layer":"L2","ref":"db:row1"},{"layer":"L3","ref":"log:win1"}]}`

func TestKernel6JudgeEnvelopeDeliverable(t *testing.T) {
	got, err := kernel6JudgeEnvelopes([][]byte{[]byte(kernel6ValidEnvelope)})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("want 1 result, got %d", len(got))
	}
	r := got[0]
	if r.TaskID != "bridge-tdd-7-kernel6" || r.State != "deliverable" || !r.Shadow || r.Duplicate {
		t.Fatalf("K1 mismatch: %+v", r)
	}
	if len(r.Hash) != 64 || len(r.Reasons) != 0 {
		t.Fatalf("K1 hash/reasons: %+v", r)
	}
}

func TestKernel6JudgeEnvelopeMissingL3Unverified(t *testing.T) {
	in := strings.Replace(kernel6ValidEnvelope, `,{"layer":"L3","ref":"log:win1"}`, ``, 1)
	got, err := kernel6JudgeEnvelopes([][]byte{[]byte(in)})
	if err != nil {
		t.Fatal(err)
	}
	if got[0].State != "unverified" || len(got[0].Reasons) != 1 || got[0].Reasons[0] != "l3_handle_missing" {
		t.Fatalf("K2 mismatch: %+v", got[0])
	}
}

func TestKernel6JudgeEnvelopeRoundBlocked(t *testing.T) {
	in := strings.Replace(kernel6ValidEnvelope, `"round":1`, `"round":4`, 1)
	got, err := kernel6JudgeEnvelopes([][]byte{[]byte(in)})
	if err != nil {
		t.Fatal(err)
	}
	if got[0].State != "blocked" {
		t.Fatalf("K3 mismatch: %+v", got[0])
	}
}

func TestKernel6JudgeEnvelopeStrictParse(t *testing.T) {
	for _, in := range []string{
		`{"task_id":"x","report":"all good"}`,
		`{"task_id":"x","surprise":1}`,
		`not json`,
	} {
		if _, err := kernel6JudgeEnvelopes([][]byte{[]byte(in)}); err == nil {
			t.Errorf("K4 accepted %s", in)
		}
	}
	_, err := kernel6JudgeEnvelopes([][]byte{[]byte(kernel6ValidEnvelope), []byte(`{"surprise":1}`)})
	if err == nil || !strings.Contains(err.Error(), "envelope 1") {
		t.Fatalf("K4 batch index missing in error: %v", err)
	}
}

func TestKernel6JudgeEnvelopeDuplicateDedup(t *testing.T) {
	got, err := kernel6JudgeEnvelopes([][]byte{[]byte(kernel6ValidEnvelope), []byte(kernel6ValidEnvelope)})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Duplicate || !got[1].Duplicate {
		t.Fatalf("K5 mismatch: %+v", got)
	}
	if got[0].Hash != got[1].Hash || got[0].State != got[1].State {
		t.Fatalf("K5 hash/state drift: %+v", got)
	}
}

func TestKernel6JudgeEnvelopeEmpty(t *testing.T) {
	got, err := kernel6JudgeEnvelopes(nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("K6 mismatch: %v %v", got, err)
	}
}

func TestCmdKernel6JudgeEnvelopeFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "envelope.json")
	if err := os.WriteFile(p, []byte(kernel6ValidEnvelope), 0o644); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		cmdKernel6([]string{"judge-envelope", p})
	})
	for _, want := range []string{`"task_id":"bridge-tdd-7-kernel6"`, `"state":"deliverable"`, `"shadow":true`, `"duplicate":false`} {
		if !strings.Contains(out, want) {
			t.Fatalf("K7 stdout missing %q:\n%s", want, out)
		}
	}
}
