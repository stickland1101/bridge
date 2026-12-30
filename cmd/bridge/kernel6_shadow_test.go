package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Scenario table (frozen, change_kind=code, unit+regression):
// S1 Given 20 unique judged envelopes recorded to the shadow ledger,
//    Then summary samples=20 false_block=0 ready=true (verify.Shadow gate).
// S2 Given the same envelope hash recorded twice, Then it counts once
//    (samples cannot be inflated by repeats).
// S3 Given an envelope claiming deliverable but judged unverified
//    (missing L3), Then false_block=true and summary ready=false.
// S4 Given a missing ledger file, Then summary is zero and not ready.
// S5 Given a corrupt ledger line, Then summary returns an error.
// S6 Given `bridge kernel6 shadow-summary FILE`, Then stdout JSON
//    carries samples/false_block/ready (real CLI caller wiring).
func kernel6ShadowResult(i int) kernel6JudgeResult {
	return kernel6JudgeResult{
		TaskID:  fmt.Sprintf("task-%d", i),
		State:   "deliverable",
		Claimed: "deliverable",
		Hash:    fmt.Sprintf("%064x", i+1),
		Shadow:  true,
	}
}

func TestKernel6ShadowLedgerReadyAt20(t *testing.T) {
	p := filepath.Join(t.TempDir(), "shadow.jsonl")
	var results []kernel6JudgeResult
	for i := 0; i < 20; i++ {
		results = append(results, kernel6ShadowResult(i))
	}
	n, err := kernel6RecordShadowSamples(p, results, time.Unix(1700000000, 0))
	if err != nil || n != 20 {
		t.Fatalf("S1 record n=%d err=%v", n, err)
	}
	sum, err := kernel6ShadowSummary(p)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Samples != 20 || sum.FalseBlock != 0 || !sum.Ready {
		t.Fatalf("S1 summary mismatch: %+v", sum)
	}
}

func TestKernel6ShadowLedgerDedupHash(t *testing.T) {
	p := filepath.Join(t.TempDir(), "shadow.jsonl")
	r := kernel6ShadowResult(1)
	for i := 0; i < 2; i++ {
		n, err := kernel6RecordShadowSamples(p, []kernel6JudgeResult{r, r}, time.Unix(1700000000, 0))
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 && n != 1 {
			t.Fatalf("S2 first append n=%d want 1", n)
		}
		if i == 1 && n != 0 {
			t.Fatalf("S2 repeat append n=%d want 0", n)
		}
	}
	sum, err := kernel6ShadowSummary(p)
	if err != nil || sum.Samples != 1 || sum.Ready {
		t.Fatalf("S2 summary mismatch: %+v err=%v", sum, err)
	}
}

func TestKernel6ShadowFalseBlock(t *testing.T) {
	in := strings.Replace(kernel6ValidEnvelope, `,{"layer":"L3","ref":"log:win1"}`, ``, 1)
	got, err := kernel6JudgeEnvelopes([][]byte{[]byte(in)})
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Claimed != "deliverable" || got[0].State != "unverified" || !got[0].FalseBlock {
		t.Fatalf("S3 mismatch: %+v", got[0])
	}
	p := filepath.Join(t.TempDir(), "shadow.jsonl")
	if _, err := kernel6RecordShadowSamples(p, got, time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}
	sum, err := kernel6ShadowSummary(p)
	if err != nil || sum.Samples != 1 || sum.FalseBlock != 1 || sum.Ready {
		t.Fatalf("S3 summary mismatch: %+v err=%v", sum, err)
	}
}

func TestKernel6ShadowSummaryMissingAndCorrupt(t *testing.T) {
	dir := t.TempDir()
	sum, err := kernel6ShadowSummary(filepath.Join(dir, "nope.jsonl"))
	if err != nil || sum.Samples != 0 || sum.FalseBlock != 0 || sum.Ready {
		t.Fatalf("S4 mismatch: %+v err=%v", sum, err)
	}
	p := filepath.Join(dir, "bad.jsonl")
	if err := os.WriteFile(p, []byte("not json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := kernel6ShadowSummary(p); err == nil {
		t.Fatal("S5 corrupt ledger accepted")
	}
}

func TestCmdKernel6ShadowSummary(t *testing.T) {
	p := filepath.Join(t.TempDir(), "shadow.jsonl")
	var results []kernel6JudgeResult
	for i := 0; i < 20; i++ {
		results = append(results, kernel6ShadowResult(i))
	}
	if _, err := kernel6RecordShadowSamples(p, results, time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		cmdKernel6([]string{"shadow-summary", p})
	})
	for _, want := range []string{`"samples":20`, `"false_block":0`, `"ready":true`} {
		if !strings.Contains(out, want) {
			t.Fatalf("S6 stdout missing %q:\n%s", want, out)
		}
	}
}
