package resprofile

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/procsample"
)

// ErrProcessNotFound is returned when the requested root PID is absent from
// the local /proc snapshot.
var ErrProcessNotFound = errors.New("resprofile: process not found")

// clockTicksPerSec is Linux USER_HZ as exposed by /proc/<pid>/stat (the kernel
// ABI fixes this at 100 for procfs on all mainstream architectures).
const clockTicksPerSec = 100

// LocalSnapshot is one process-tree observation from local /proc.
type LocalSnapshot struct {
	RootPID int
	AtMS    int64
	Phase   string
	RSSMB   int64
	CPUMs   int64
	Procs   int
}

// ParseProcStat parses the numeric fields needed from /proc/<pid>/stat. The
// comm field can contain spaces and parentheses, so parsing starts after the
// last ')'. Returns false for malformed input.
func ParseProcStat(raw string, pageSize int64, atMS int64) (procsample.Node, bool) {
	idx := strings.LastIndexByte(raw, ')')
	if idx < 0 || idx+2 >= len(raw) {
		return procsample.Node{}, false
	}
	f := strings.Fields(raw[idx+2:])
	if len(f) < 22 {
		return procsample.Node{}, false
	}
	parse := func(i int) (int64, bool) {
		v, err := strconv.ParseInt(f[i], 10, 64)
		return v, err == nil
	}
	ppid, ok1 := parse(1)
	utime, ok2 := parse(11)
	stime, ok3 := parse(12)
	rssPages, ok4 := parse(21)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return procsample.Node{}, false
	}
	if pageSize <= 0 {
		pageSize = 4096
	}
	bytes := rssPages * pageSize
	var rssMB int64
	if bytes > 0 {
		rssMB = (bytes + (1 << 20) - 1) >> 20
	}
	cpuMS := (utime + stime) * 1000 / clockTicksPerSec
	_ = atMS
	return procsample.Node{PID: mustPID(raw), PPID: int(ppid), RSSMB: rssMB, CPUMs: cpuMS}, true
}

func mustPID(raw string) int {
	start := strings.IndexByte(raw, ' ')
	if start < 0 {
		return 0
	}
	pid, _ := strconv.Atoi(raw[:start])
	return pid
}

// readProcNodes scans /proc and projects each readable numeric process into a
// procsample.Node. Unreadable/disappearing processes are skipped.
func readProcNodes(procRoot string, pageSize int64, atMS int64) []procsample.Node {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	nodes := make([]procsample.Node, 0, len(names))
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(procRoot, name, "stat"))
		if err != nil {
			continue
		}
		node, ok := ParseProcStat(string(raw), pageSize, atMS)
		if !ok {
			continue
		}
		if node.PID == 0 {
			node.PID, _ = strconv.Atoi(name)
		}
		nodes = append(nodes, node)
	}
	return nodes
}

// SnapshotLocal samples the process tree rooted at root from /proc.
func SnapshotLocal(root int, at time.Time) (LocalSnapshot, error) {
	nodes := readProcNodes("/proc", int64(os.Getpagesize()), at.UnixMilli())
	st := procsample.TreeAggregate(nodes, root)
	if st.Procs == 0 {
		return LocalSnapshot{}, fmt.Errorf("%w: pid %d", ErrProcessNotFound, root)
	}
	return LocalSnapshot{
		RootPID: root, AtMS: at.UnixMilli(), Phase: "steady",
		RSSMB: st.RSSMB, CPUMs: st.CPUMs, Procs: st.Procs,
	}, nil
}

// ParseMemoryEventsOOM sums oom_kill counters from a cgroup v2 memory.events
// payload. oom_group_kill is used only when oom_kill is absent.
func ParseMemoryEventsOOM(raw []byte) int64 {
	var oomKill, oomGroup int64
	hasOOM := false
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		v, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "oom_kill":
			oomKill = v
			hasOOM = true
		case "oom_group_kill":
			oomGroup += v
		}
	}
	if hasOOM {
		return oomKill
	}
	return oomGroup
}

// ReadCgroupOOMKills reads the memory.events oom_kill counter for pid's cgroup
// when cgroup v2 data is available. A missing file is normal and returns
// (0,false), never an error: OOM censoring is best-effort evidence.
func ReadCgroupOOMKills(pid int) (int64, bool) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return 0, false
	}
	candidates := []string{"/sys/fs/cgroup/memory.events"}
	for _, line := range strings.Split(string(raw), "\n") {
		parts := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(parts) == 3 && parts[0] == "0" && parts[1] == "" {
			rel := strings.TrimPrefix(parts[2], "/")
			candidates = append([]string{filepath.Join("/sys/fs/cgroup", rel, "memory.events")}, candidates...)
			break
		}
	}
	seen := map[string]bool{}
	for _, path := range candidates {
		if seen[path] {
			continue
		}
		seen[path] = true
		content, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		return ParseMemoryEventsOOM(content), true
	}
	return 0, false
}

// CollectOptions configures a live process-tree sampling run.
type CollectOptions struct {
	RootPID    int
	SessionID  string
	TraceID    string
	Agent      string
	Lane       string
	Source     string
	Interval   time.Duration
	Duration   time.Duration
	Now        func() time.Time
	ReadOOM    func(pid int) (int64, bool)
	Rusage     *Rusage
	RusageOnly bool // include a final rusage sample even if tree exited
}

func (o *CollectOptions) normalize() {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.ReadOOM == nil {
		o.ReadOOM = ReadCgroupOOMKills
	}
	if strings.TrimSpace(o.Agent) == "" {
		o.Agent = "default"
	}
	if strings.TrimSpace(o.Source) == "" {
		o.Source = "proc_tree+rusage"
	}
	if o.Interval <= 0 {
		o.Interval = time.Second
	}
}

func snapshotRecord(root int, at time.Time, opts *CollectOptions, oomBase int64, last *LocalSnapshot) bridgedb.ResourceSampleRecord {
	nowMS := at.UnixMilli()
	rec := bridgedb.ResourceSampleRecord{
		SessionID: opts.SessionID, TraceID: opts.TraceID, Agent: opts.Agent, Lane: opts.Lane,
		RootPID: root, SampledAtMS: nowMS, Phase: "steady", SampleSource: opts.Source,
		OK: true, CreatedAtMS: nowMS,
	}
	snap, err := SnapshotLocal(root, at)
	if err != nil {
		rec.OK = false
		rec.Err = err.Error()
		return rec
	}
	*last = snap
	rec.RSSMB = snap.RSSMB
	rec.CPUMs = snap.CPUMs
	rec.ProcCount = snap.Procs
	rec.Phase = snap.Phase
	if cur, ok := opts.ReadOOM(root); ok && cur > oomBase {
		rec.Censored = true
		rec.CensorReason = "oom_kill_detected"
	}
	return rec
}

// Collect samples root immediately and then every Interval until Duration
// elapses (Duration<=0 performs exactly one sample). If ctx is cancelled the
// samples collected so far are returned with ctx.Err().
func Collect(ctx context.Context, opts CollectOptions) ([]bridgedb.ResourceSampleRecord, error) {
	opts.normalize()
	oomBase, _ := opts.ReadOOM(opts.RootPID)
	t0 := opts.Now()
	var last LocalSnapshot
	var out []bridgedb.ResourceSampleRecord
	rec := snapshotRecord(opts.RootPID, t0, &opts, oomBase, &last)
	if opts.Rusage != nil {
		rec.RusageUserMs = opts.Rusage.UserMs
		rec.RusageSysMs = opts.Rusage.SysMs
		rec.RusageMaxRSSMB = opts.Rusage.MaxRSSMB
		rec.RusageMinflt = opts.Rusage.Minflt
		rec.RusageMajflt = opts.Rusage.Majflt
		rec.RusageNvcsw = opts.Rusage.Nvcsw
		rec.RusageNivcsw = opts.Rusage.Nivcsw
		if rec.RSSMB < opts.Rusage.MaxRSSMB {
			rec.RSSMB = opts.Rusage.MaxRSSMB
		}
		rec.CPUMs += opts.Rusage.UserMs + opts.Rusage.SysMs
	}
	out = append(out, rec)
	if opts.Duration <= 0 {
		return out, nil
	}
	ticker := time.NewTicker(opts.Interval)
	defer ticker.Stop()
	deadline := t0.Add(opts.Duration)
	for {
		select {
		case <-ctx.Done():
			if opts.RusageOnly && opts.Rusage != nil {
				final := rusageOnlyRecord(opts, oomBase)
				out = append(out, final)
			}
			return out, ctx.Err()
		case now := <-ticker.C:
			if now.After(deadline) {
				return out, nil
			}
			if opts.RootPID > 0 {
				rec := snapshotRecord(opts.RootPID, opts.Now(), &opts, oomBase, &last)
				out = append(out, rec)
			}
			if !now.Before(deadline) {
				return out, nil
			}
		}
	}
}

func rusageOnlyRecord(opts CollectOptions, oomBase int64) bridgedb.ResourceSampleRecord {
	now := opts.Now()
	rec := bridgedb.ResourceSampleRecord{
		SessionID: opts.SessionID, TraceID: opts.TraceID, Agent: opts.Agent, Lane: opts.Lane,
		RootPID: opts.RootPID, SampledAtMS: now.UnixMilli(), Phase: "steady",
		SampleSource: opts.Source, OK: true, CreatedAtMS: now.UnixMilli(),
	}
	if opts.Rusage != nil {
		rec.RSSMB = opts.Rusage.MaxRSSMB
		rec.CPUMs = opts.Rusage.UserMs + opts.Rusage.SysMs
		rec.RusageUserMs = opts.Rusage.UserMs
		rec.RusageSysMs = opts.Rusage.SysMs
		rec.RusageMaxRSSMB = opts.Rusage.MaxRSSMB
		rec.RusageMinflt = opts.Rusage.Minflt
		rec.RusageMajflt = opts.Rusage.Majflt
		rec.RusageNvcsw = opts.Rusage.Nvcsw
		rec.RusageNivcsw = opts.Rusage.Nivcsw
		rec.ProcCount = 1
	}
	if cur, ok := opts.ReadOOM(os.Getpid()); ok && cur > oomBase {
		rec.Censored = true
		rec.CensorReason = "oom_kill_detected"
	}
	return rec
}

// RunCommand spawns argv while sampling its local process tree, waits for it
// to exit, and attaches the reaped wait4/rusage aggregate to the final sample.
// The child's stdout/stderr/stdin are inherited. Exit errors (non-zero status)
// still return collected samples plus the command error.
func RunCommand(ctx context.Context, argv []string, opts CollectOptions) ([]bridgedb.ResourceSampleRecord, error) {
	if len(argv) == 0 {
		return nil, fmt.Errorf("%w: command required", bridgedb.ErrInvalid)
	}
	opts.normalize()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	oomBase, _ := opts.ReadOOM(os.Getpid())
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("resprofile: start %s: %w", argv[0], err)
	}
	opts.RootPID = cmd.Process.Pid
	t0 := opts.Now()
	var samples []bridgedb.ResourceSampleRecord
	var last LocalSnapshot
	rec := snapshotRecord(opts.RootPID, t0, &opts, oomBase, &last)
	samples = append(samples, rec)
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	interval := opts.Interval
	if interval <= 0 {
		interval = 100 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var waitErr error
	exited := false
	for !exited {
		select {
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			waitErr = <-waitCh
			exited = true
		case <-ticker.C:
			samples = append(samples, snapshotRecord(opts.RootPID, opts.Now(), &opts, oomBase, &last))
		case waitErr = <-waitCh:
			exited = true
		}
	}
	ru, ok := FromProcessState(cmd.ProcessState)
	if !ok {
		ru = AggregateRusages()
	}
	// Fold any explicit caller rusage in as well.
	if opts.Rusage != nil {
		ru = AggregateRusages(ru, *opts.Rusage)
	}
	final := rusageOnlyRecord(opts, oomBase)
	final.RSSMB = maxInt64(ru.MaxRSSMB, last.RSSMB)
	final.CPUMs = ru.UserMs + ru.SysMs
	if final.CPUMs < last.CPUMs {
		final.CPUMs = last.CPUMs
	}
	final.ProcCount = last.Procs
	if final.ProcCount == 0 {
		final.ProcCount = 1
	}
	final.RusageUserMs = ru.UserMs
	final.RusageSysMs = ru.SysMs
	final.RusageMaxRSSMB = ru.MaxRSSMB
	final.RusageMinflt = ru.Minflt
	final.RusageMajflt = ru.Majflt
	final.RusageNvcsw = ru.Nvcsw
	final.RusageNivcsw = ru.Nivcsw
	final.SampleSource = "proc_tree+rusage"
	if cur, ok := opts.ReadOOM(os.Getpid()); ok && cur > oomBase {
		final.Censored = true
		final.CensorReason = "oom_kill_detected"
	}
	samples = append(samples, final)
	if waitErr != nil {
		return samples, waitErr
	}
	return samples, nil
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
