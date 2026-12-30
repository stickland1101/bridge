package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestKernel6ShadowMutationEdges(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "shadow.jsonl")
	// Empty-hash results are skipped, never recorded.
	n, err := kernel6RecordShadowSamples(p, []kernel6JudgeResult{{TaskID: "x"}}, time.Unix(1700000000, 0))
	if err != nil || n != 0 {
		t.Fatalf("empty hash n=%d err=%v", n, err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("empty hash created ledger: %v", err)
	}
	// Blank lines tolerated; hashless line is an error.
	if err := os.WriteFile(p, []byte("\n{\"task_id\":\"a\",\"state\":\"deliverable\",\"claimed\":\"deliverable\",\"hash\":\""+strings.Repeat("a", 64)+"\",\"false_block\":false,\"at\":\"2026-12-29T00:00:00Z\"}\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum, err := kernel6ShadowSummary(p)
	if err != nil || sum.Samples != 1 || sum.FalseBlock != 0 || sum.Ready {
		t.Fatalf("blank-line summary %+v err=%v", sum, err)
	}
	if err := os.WriteFile(p, []byte("{\"task_id\":\"a\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := kernel6ShadowSummary(p); err == nil {
		t.Fatal("hashless ledger line accepted")
	}
	// Recording over a corrupt ledger errors instead of appending.
	if _, err := kernel6RecordShadowSamples(p, []kernel6JudgeResult{kernel6ShadowResult(3)}, time.Unix(1700000000, 0)); err == nil {
		t.Fatal("record over corrupt ledger accepted")
	}
	// Recording into a missing directory errors.
	bad := filepath.Join(dir, "no", "such", "shadow.jsonl")
	if _, err := kernel6RecordShadowSamples(bad, []kernel6JudgeResult{kernel6ShadowResult(4)}, time.Unix(1700000000, 0)); err == nil {
		t.Fatal("record into missing dir accepted")
	}
	// Claimed deliverable judged deliverable is not a false block;
	// claimed unverified judged unverified is not either.
	got, err := kernel6JudgeEnvelopes([][]byte{[]byte(kernel6ValidEnvelope)})
	if err != nil || got[0].FalseBlock || got[0].Claimed != "deliverable" {
		t.Fatalf("deliverable false_block mismatch %+v err=%v", got, err)
	}
	// shadow-summary via env ledger path (no file arg).
	ledger := filepath.Join(dir, "env.jsonl")
	var results []kernel6JudgeResult
	for i := 0; i < 20; i++ {
		results = append(results, kernel6ShadowResult(i))
	}
	if _, err := kernel6RecordShadowSamples(ledger, results, time.Unix(1700000000, 0)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BRIDGE_KERNEL6_SHADOW_LEDGER", ledger)
	out := captureStdout(t, func() { cmdKernel6([]string{"shadow-summary"}) })
	if !strings.Contains(out, `"ready":true`) {
		t.Fatalf("env shadow-summary missing ready: %s", out)
	}
	// judge-envelope with ledger env records samples as a side effect.
	ledger2 := filepath.Join(dir, "judge.jsonl")
	t.Setenv("BRIDGE_KERNEL6_SHADOW_LEDGER", ledger2)
	envFile := filepath.Join(dir, "envelope.json")
	if err := os.WriteFile(envFile, []byte(kernel6ValidEnvelope), 0o644); err != nil {
		t.Fatal(err)
	}
	out = captureStdout(t, func() { cmdKernel6([]string{"judge-envelope", envFile}) })
	if !strings.Contains(out, `"false_block":false`) {
		t.Fatalf("judge stdout missing false_block: %s", out)
	}
	sum, err = kernel6ShadowSummary(ledger2)
	if err != nil || sum.Samples != 1 || sum.FalseBlock != 0 {
		t.Fatalf("judge-recorded summary %+v err=%v", sum, err)
	}
	if !kernel6ArgsOK([]string{"shadow-summary"}) || kernel6ArgsOK([]string{"bogus"}) || kernel6ArgsOK(nil) {
		t.Fatal("kernel6ArgsOK mismatch")
	}
}
