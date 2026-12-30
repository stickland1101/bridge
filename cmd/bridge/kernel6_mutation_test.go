package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/verify"
)

// Mutation hardening for kernel6 caller (frozen kernel6_test.go unchanged).
func TestKernel6ReadInputsFiles(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.json")
	b := filepath.Join(dir, "b.json")
	if err := os.WriteFile(a, []byte(kernel6ValidEnvelope), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte(kernel6ValidEnvelope), 0o644); err != nil {
		t.Fatal(err)
	}
	inputs, err := kernel6ReadInputs([]string{a, b})
	if err != nil || len(inputs) != 2 || string(inputs[0]) != kernel6ValidEnvelope || string(inputs[1]) != kernel6ValidEnvelope {
		t.Fatalf("readInputs files: %v %d", err, len(inputs))
	}
	if _, err := kernel6ReadInputs([]string{filepath.Join(dir, "missing.json")}); err == nil {
		t.Fatal("readInputs missing file must error")
	}
	out := captureStdout(t, func() {
		cmdKernel6([]string{"judge-envelope", a, b})
	})
	if !strings.Contains(out, `"duplicate":true`) || !strings.Contains(out, `"duplicate":false`) {
		t.Fatalf("cmd multi-file dedup missing:\n%s", out)
	}
}

func TestKernel6JudgeOneDirect(t *testing.T) {
	reg := verify.NewRegistry()
	r, err := kernel6JudgeOne(reg, []byte(kernel6ValidEnvelope))
	if err != nil || r.State != "deliverable" || r.Duplicate || !r.Shadow {
		t.Fatalf("judgeOne first: %+v %v", r, err)
	}
	r2, err := kernel6JudgeOne(reg, []byte(kernel6ValidEnvelope))
	if err != nil || !r2.Duplicate || r2.Hash != r.Hash {
		t.Fatalf("judgeOne dup: %+v %v", r2, err)
	}
	if _, err := kernel6JudgeOne(reg, []byte(`{"surprise":1}`)); err == nil {
		t.Fatal("judgeOne strict parse must error")
	}
	blocked := strings.Replace(kernel6ValidEnvelope, `"verdict":"deliverable"`, `"verdict":"blocked","reasons":["no cred"]`, 1)
	r3, err := kernel6JudgeOne(verify.NewRegistry(), []byte(blocked))
	if err != nil || r3.State != "blocked" || len(r3.Reasons) != 1 || r3.Reasons[0] != "no cred" {
		t.Fatalf("judgeOne blocked: %+v %v", r3, err)
	}
}

func TestKernel6StdinInputs(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = old }()
	if _, err := w.WriteString(kernel6ValidEnvelope); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	inputs, err := kernel6ReadInputs(nil)
	if err != nil || len(inputs) != 1 || string(inputs[0]) != kernel6ValidEnvelope {
		t.Fatalf("readInputs stdin: %v %q", err, inputs)
	}
	r2, w2, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdin = r2
	if _, err := w2.WriteString(kernel6ValidEnvelope); err != nil {
		t.Fatal(err)
	}
	if err := w2.Close(); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		cmdKernel6([]string{"judge-envelope"})
	})
	if !strings.Contains(out, `"state":"deliverable"`) {
		t.Fatalf("cmd stdin judge missing deliverable:\n%s", out)
	}
}

func TestKernel6ArgsOK(t *testing.T) {
	for _, c := range []struct {
		args []string
		want bool
	}{
		{nil, false},
		{[]string{}, false},
		{[]string{"bogus"}, false},
		{[]string{"judge-envelope"}, true},
		{[]string{"judge-envelope", "f.json"}, true},
		{[]string{"", "judge-envelope"}, false},
	} {
		if got := kernel6ArgsOK(c.args); got != c.want {
			t.Errorf("kernel6ArgsOK(%q)=%v want %v", c.args, got, c.want)
		}
	}
}
