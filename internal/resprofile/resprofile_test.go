package resprofile

import (
	"context"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/sched"
)

func TestParseProcStatAndAggregateRusage(t *testing.T) {
	// fields after ")": state ppid pgrp session tty tpgid flags minflt cminflt
	// majflt cmajflt utime stime cutime cstime priority nice num_threads
	// itrealvalue starttime vsize rss
	raw := `1234 (agent (x) worker) S 100 0 0 0 -1 4194304 0 0 0 0 25 15 0 0 20 0 1 0 999 1000 256`
	node, ok := ParseProcStat(raw, 4096, time.Now().UnixMilli())
	if !ok {
		t.Fatal("ParseProcStat failed")
	}
	if node.PID != 1234 || node.PPID != 100 || node.CPUMs != 400 || node.RSSMB != 1 {
		t.Fatalf("node=%+v want pid=1234 ppid=100 cpu=400ms rss=1MB", node)
	}

	ru := syscall.Rusage{
		Utime:  syscall.Timeval{Sec: 1, Usec: 500000},
		Stime:  syscall.Timeval{Sec: 2, Usec: 250000},
		Maxrss: 4096,
		Minflt: 7, Majflt: 3, Nvcsw: 5, Nivcsw: 9,
	}
	got := FromSyscallRusage(&ru)
	if got.UserMs != 1500 || got.SysMs != 2250 || got.MaxRSSMB != 4 ||
		got.Minflt != 7 || got.Majflt != 3 || got.Nvcsw != 5 || got.Nivcsw != 9 {
		t.Fatalf("rusage=%+v", got)
	}
	agg := AggregateRusages(got, Rusage{UserMs: 500, MaxRSSMB: 9, Minflt: 1})
	if agg.UserMs != 2000 || agg.SysMs != 2250 || agg.MaxRSSMB != 9 || agg.Minflt != 8 {
		t.Fatalf("aggregate=%+v", agg)
	}
	if n := ParseMemoryEventsOOM([]byte("low 0\nhigh 0\noom 0\noom_kill 3\noom_group_kill 1\n")); n != 3 {
		t.Fatalf("oom kills=%d want 3", n)
	}
	if n := ParseMemoryEventsOOM([]byte("oom_group_kill 4\n")); n != 4 {
		t.Fatalf("oom group kills=%d want 4", n)
	}
}

func TestSnapshotLocalAndRunCommand(t *testing.T) {
	snap, err := SnapshotLocal(os.Getpid(), time.Now())
	if err != nil {
		t.Fatalf("snapshot self: %v", err)
	}
	if snap.Procs < 1 || snap.RSSMB <= 0 {
		t.Fatalf("self snapshot=%+v", snap)
	}
	if _, err := SnapshotLocal(1<<30, time.Now()); err == nil {
		t.Fatal("missing root should fail")
	}

	samples, err := RunCommand(context.Background(),
		[]string{"/bin/sh", "-c", "sleep 0.05; exit 0"},
		CollectOptions{SessionID: "s1", Agent: "pi", Lane: "build-go", Interval: 10 * time.Millisecond})
	if err != nil {
		t.Fatalf("RunCommand: %v", err)
	}
	if len(samples) < 2 {
		t.Fatalf("samples=%d want >=2", len(samples))
	}
	final := samples[len(samples)-1]
	if final.SampleSource != "proc_tree+rusage" || final.RusageMaxRSSMB <= 0 || final.RSSMB <= 0 {
		t.Fatalf("final sample=%+v", final)
	}
	if final.OK != true {
		t.Fatalf("final sample not ok: %+v", final)
	}
}

func TestMaterializeSamplesRecomputableAndOOMPrecedence(t *testing.T) {
	policy := sched.DefaultPolicy()
	policy.Remote.EstMB = map[string]int64{"pi": 200}
	base := int64(1_700_000_000_000)
	var samples []bridgedb.ResourceSampleRecord
	for i, rss := range []int64{260, 300, 350, 280} {
		samples = append(samples, bridgedb.ResourceSampleRecord{
			SessionID: "s1", Agent: "pi", Lane: "build-go", RootPID: 10,
			SampledAtMS: base + int64(i)*1000, Phase: "steady", RSSMB: rss,
			CPUMs: int64(100 + i*20), RusageMaxRSSMB: rss + 5, ProcCount: 2,
			SampleSource: "proc_tree+rusage", OK: true,
		})
	}
	got := MaterializeSamples(samples, policy, 3)
	if len(got) != 1 {
		t.Fatalf("profiles=%+v", got)
	}
	p := got[0]
	if p.ProfileKey != "pi/build-go" || p.Censored || p.EstimateMB != 350 ||
		!strings.Contains(p.EstimateRef, "rsscal:p90") || p.SampleSource != "proc_tree+rusage" ||
		p.SampleN != 4 || p.AcceptedN != 4 || p.CPUMs != 160 || p.RusageMaxRSSMB != 355 || p.PeakProcs != 2 {
		t.Fatalf("profile=%+v", p)
	}
	again := MaterializeSamples(samples, policy, 3)
	if len(again) != 1 || again[0].ContentHash != p.ContentHash {
		t.Fatalf("non-recomputable hash: %q vs %q", p.ContentHash, again[0].ContentHash)
	}

	// An OOM-censored observation must mark the profile censored and must not
	// be counted as an accepted sample.
	samples = append(samples, bridgedb.ResourceSampleRecord{
		SessionID: "s1", Agent: "pi", Lane: "build-go", RootPID: 10,
		SampledAtMS: base + 5000, Phase: "steady", RSSMB: 900, ProcCount: 1,
		SampleSource: "proc_tree+rusage", OK: true, Censored: true, CensorReason: "oom_kill_detected",
	})
	oom := MaterializeSamples(samples, policy, 3)[0]
	if !oom.Censored || !strings.Contains(oom.CensorReason, "oom_kill_detected") ||
		oom.SampleN != 5 || oom.AcceptedN != 4 || oom.P90MB != 350 {
		t.Fatalf("oom profile=%+v", oom)
	}

	// Only failed/censored samples still produce a seed-backed censored row.
	only := MaterializeSamples([]bridgedb.ResourceSampleRecord{{
		Agent: "codex", Lane: "audit", SampledAtMS: base, RSSMB: 0, OK: false,
		SampleSource: "proc_tree", Err: "gone",
	}}, policy, 3)
	if len(only) != 1 || !only[0].Censored || only[0].AcceptedN != 0 ||
		only[0].EstimateMB != 300 || !strings.Contains(only[0].CensorReason, "no_valid_samples") {
		t.Fatalf("only failed profile=%+v", only)
	}
}
