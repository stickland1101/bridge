package branchcleanup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrecheckExistingSourceIsDispatchable(t *testing.T) {
	r := &fakeRunner{t: t, steps: []fakeStep{
		ok(lsLine(oidA, "refs/heads/fix/exists")),
	}}
	res, err := Precheck(context.Background(), PrecheckOptions{
		Dir: "/work/repo", Remote: "origin", SourceBranches: []string{"fix/exists"}, Runner: r,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Dispatchable || res.ExitCode() != 0 || res.Status != StatusPrecheckDispatchable {
		t.Fatalf("existing source must dispatch: %+v", res)
	}
	if len(res.Sources) != 1 || !res.Sources[0].Exists || res.Sources[0].Head != oidA {
		t.Fatalf("source check: %+v", res.Sources)
	}
	want := []string{"ls-remote", "--heads", "origin", "refs/heads/fix/exists"}
	if strings.Join(r.calls[0].args, " ") != strings.Join(want, " ") {
		t.Fatalf("git args = %v, want %v", r.calls[0].args, want)
	}
	if recs := RecordsFor(res, "d1", "lane1"); recs != nil {
		t.Fatalf("dispatchable precheck must not record: %+v", recs)
	}
}

func TestPrecheckMissingSourceIsBlockedAndRecorded(t *testing.T) {
	r := &fakeRunner{t: t, steps: []fakeStep{ok(""), step(CmdResult{ExitCode: 1})}}
	res, err := Precheck(context.Background(), PrecheckOptions{
		Remote: "origin", SourceBranches: []string{"fix/missing"}, Runner: r,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Dispatchable || res.ExitCode() != ExitBlocked || res.Status != StatusPrecheckBlocked {
		t.Fatalf("missing source must block: %+v", res)
	}
	if len(res.Blocked) != 1 || res.Blocked[0] != "refs/heads/fix/missing" {
		t.Fatalf("blocked = %v", res.Blocked)
	}
	rec := filepath.Join(t.TempDir(), "dispatch", "blocked.jsonl")
	recs := RecordsFor(res, "merge-1", "lane-1")
	if err := RecordPrecheck(rec, recs); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(rec)
	if err != nil {
		t.Fatal(err)
	}
	line := string(b)
	for _, want := range []string{
		`"kind":"merge-source-blocked"`, `"dispatch_id":"merge-1"`, `"lane_id":"lane-1"`,
		`"source_ref":"refs/heads/fix/missing"`, `"status":"missing"`, `"exit_code":3`,
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("record missing %s: %s", want, line)
		}
	}
	// A second blocked attempt appends; it never truncates the ledger.
	if err := RecordPrecheck(rec, RecordsFor(res, "merge-2", "")); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(rec)
	if got := strings.Count(string(b), "\n"); got != 2 {
		t.Fatalf("record lines = %d, want 2: %s", got, b)
	}
}

func TestPrecheckLSRemoteFailureIsErrorNotMissing(t *testing.T) {
	r := &fakeRunner{t: t, steps: []fakeStep{
		step(CmdResult{Stderr: "fatal: could not read from remote repository", ExitCode: 128}),
	}}
	res, err := Precheck(context.Background(), PrecheckOptions{
		Remote: "origin", SourceBranches: []string{"fix/unknown"}, Runner: r,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Dispatchable || res.ExitCode() != ExitError || res.Status != StatusPrecheckError {
		t.Fatalf("ls-remote failure must be an error, not missing: %+v", res)
	}
	recs := RecordsFor(res, "", "")
	if len(recs) != 1 || recs[0].Kind != RecordKindMergeSourceError {
		t.Fatalf("records: %+v", recs)
	}
}

func TestPrecheckMixedBatchBlocksOnOneMissing(t *testing.T) {
	r := &fakeRunner{t: t, steps: []fakeStep{
		ok(lsLine(oidA, "refs/heads/fix/a")),
		ok(""),
		step(CmdResult{ExitCode: 1}),
	}}
	res, err := Precheck(context.Background(), PrecheckOptions{
		Remote: "origin", SourceBranches: []string{"fix/a", "fix/b"}, Runner: r,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Dispatchable || len(res.Blocked) != 1 || res.Blocked[0] != "refs/heads/fix/b" {
		t.Fatalf("mixed batch must block on fix/b: %+v", res)
	}
}

func TestPrecheckGitErrorOutranksMissing(t *testing.T) {
	r := &fakeRunner{t: t, steps: []fakeStep{
		step(CmdResult{Stderr: "fatal: auth failed", ExitCode: 128}),
		ok(""),
		step(CmdResult{ExitCode: 1}),
	}}
	res, err := Precheck(context.Background(), PrecheckOptions{
		Remote: "origin", SourceBranches: []string{"fix/error", "fix/missing"}, Runner: r,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Dispatchable || res.ExitCode() != ExitError || res.Status != StatusPrecheckError {
		t.Fatalf("git error must outrank a missing ref (exit 1, not 3): %+v", res)
	}
}

func TestPrecheckRequiresSource(t *testing.T) {
	if _, err := Precheck(context.Background(), PrecheckOptions{Remote: "origin"}); err == nil {
		t.Fatal("empty source list must fail")
	}
}

// A remote miss with a local branch is an unpushed branch, not an anonymous
// missing ref: the dispatcher must say so and still refuse to dispatch.
func TestPrecheckUnpushedLocalBranchIsBlockedWithDetermination(t *testing.T) {
	r := &fakeRunner{t: t, steps: []fakeStep{
		ok(""),
		ok(oidA + "\n"),
	}}
	res, err := Precheck(context.Background(), PrecheckOptions{
		Remote: "origin", SourceBranches: []string{"fix/local-only"}, Runner: r,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Dispatchable || res.ExitCode() != ExitBlocked || res.Status != StatusPrecheckBlocked {
		t.Fatalf("unpushed source must block: %+v", res)
	}
	if len(res.Sources) != 1 || !res.Sources[0].Unpushed || res.Sources[0].LocalHead != oidA || res.Sources[0].Status != StatusSourceUnpushed {
		t.Fatalf("unpushed determination: %+v", res.Sources)
	}
	if len(res.Unpushed) != 1 || res.Unpushed[0] != "refs/heads/fix/local-only" {
		t.Fatalf("unpushed = %v", res.Unpushed)
	}
	recs := RecordsFor(res, "merge-9", "lane-9")
	if len(recs) != 1 || recs[0].LocalHead != oidA || !strings.Contains(recs[0].Reason, "unpushed") {
		t.Fatalf("records: %+v", recs)
	}
}

func TestPrecheckMissingWithoutLocalRefIsNotUnpushed(t *testing.T) {
	r := &fakeRunner{t: t, steps: []fakeStep{
		ok(""),
		step(CmdResult{ExitCode: 1}),
	}}
	res, err := Precheck(context.Background(), PrecheckOptions{
		Remote: "origin", SourceBranches: []string{"fix/never"}, Runner: r,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Dispatchable || res.Sources[0].Unpushed || res.Sources[0].Status != StatusSourceMissing || len(res.Unpushed) != 0 {
		t.Fatalf("missing source must not be labelled unpushed: %+v", res)
	}
}
