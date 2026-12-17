package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestBranchCleanupCLIUsageErrors(t *testing.T) {
	cases := [][]string{
		{},
		{"cleanup"},
		{"cleanup", "-source", ""},
		{"cleanup", "-source", "fix/x", "extra"},
		{"unknown"},
	}
	for _, args := range cases {
		var out, errb bytes.Buffer
		if code := branchMain(args, &out, &errb); code != 2 {
			t.Fatalf("args=%v code=%d want 2 stderr=%q", args, code, errb.String())
		}
	}
}

func TestBranchCleanupCLIProtectedBranchJSON(t *testing.T) {
	for _, src := range []string{"beta", "main", "backup/20261216", "live/prod"} {
		var out, errb bytes.Buffer
		code := branchMain([]string{"cleanup", "-dir", "/nonexistent", "-source", src, "-merged-into", "beta", "-json"}, &out, &errb)
		if code != 2 {
			t.Fatalf("source=%s code=%d want 2 stderr=%q", src, code, errb.String())
		}
		var res struct {
			Status    string `json:"status"`
			Protected bool   `json:"protected"`
			Marker    string `json:"report_marker"`
		}
		if err := json.Unmarshal(out.Bytes(), &res); err != nil {
			t.Fatalf("source=%s output not JSON: %v\n%s", src, err, out.String())
		}
		if res.Status != "skipped-protected" || !res.Protected || !strings.Contains(res.Marker, "BRANCH-DELETE-PROTECTED") {
			t.Fatalf("source=%s unexpected result: %+v", src, res)
		}
	}
}

func TestBranchCleanupCLIHumanProtectedOutput(t *testing.T) {
	var out, errb bytes.Buffer
	code := branchMain([]string{"cleanup", "-source", "live/prod"}, &out, &errb)
	if code != 2 {
		t.Fatalf("code=%d want 2 stderr=%q", code, errb.String())
	}
	text := out.String()
	for _, want := range []string{"status: skipped-protected", "source_ref: refs/heads/live/prod", "report_marker: BRANCH-DELETE-PROTECTED"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
}

func TestBranchCleanupCLIInvalidSourceIsErrorWithJSON(t *testing.T) {
	var out, errb bytes.Buffer
	code := branchMain([]string{"cleanup", "-source", "../bad", "-json"}, &out, &errb)
	if code != 1 {
		t.Fatalf("code=%d want 1 stdout=%q stderr=%q", code, out.String(), errb.String())
	}
	var body map[string]any
	if err := json.Unmarshal(out.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out.String())
	}
	if body["status"] != "error" || body["ok"] != false {
		t.Fatalf("unexpected body: %+v", body)
	}
}

func TestBranchCleanupCLIErrorJSONKeepsExplicitMarker(t *testing.T) {
	var out, errb bytes.Buffer
	code := branchMain([]string{"cleanup", "-dir", "/nonexistent", "-remote", "origin", "-source", "fix/topic", "-merged-into", "beta", "-json"}, &out, &errb)
	if code != 1 {
		t.Fatalf("code=%d want 1 stdout=%q stderr=%q", code, out.String(), errb.String())
	}
	var body struct {
		Status       string `json:"status"`
		OK           bool   `json:"ok"`
		Error        string `json:"error"`
		ReportMarker string `json:"report_marker"`
	}
	if err := json.Unmarshal(out.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out.String())
	}
	if body.Status != "error" || body.OK || body.Error == "" {
		t.Fatalf("unexpected body: %+v", body)
	}
	if !strings.Contains(body.ReportMarker, "BRANCH-DELETE-FAILED") {
		t.Fatalf("json error must expose report_marker, got %+v", body)
	}
}
