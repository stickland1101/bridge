// Package resprofile implements Phase A resource profiling: local process-tree
// sampling, wait4/rusage aggregation, and deterministic profile materialization.
// It is observation-only and is not wired into admission or dispatch.
package resprofile

import (
	"os"
	"syscall"
)

// Rusage is the aggregated process resource usage shape. UserMs/SysMs and
// fault/context-switch counters sum across processes; MaxRSSMB is a high-water
// mark and therefore takes the maximum, never the sum.
type Rusage struct {
	UserMs   int64 `json:"user_ms"`
	SysMs    int64 `json:"sys_ms"`
	MaxRSSMB int64 `json:"max_rss_mb"`
	Minflt   int64 `json:"minflt"`
	Majflt   int64 `json:"majflt"`
	Nvcsw    int64 `json:"nvcsw"`
	Nivcsw   int64 `json:"nivcsw"`
}

// FromSyscallRusage converts Linux wait4/rusage accounting. Maxrss is in KiB
// on Linux; CPU seconds are converted to milliseconds.
func FromSyscallRusage(r *syscall.Rusage) Rusage {
	if r == nil {
		return Rusage{}
	}
	return Rusage{
		UserMs:   timevalMs(r.Utime),
		SysMs:    timevalMs(r.Stime),
		MaxRSSMB: kibToMB(r.Maxrss),
		Minflt:   r.Minflt,
		Majflt:   r.Majflt,
		Nvcsw:    r.Nvcsw,
		Nivcsw:   r.Nivcsw,
	}
}

func timevalMs(tv syscall.Timeval) int64 {
	return tv.Sec*1000 + tv.Usec/1000
}

func kibToMB(kib int64) int64 {
	if kib <= 0 {
		return 0
	}
	return (kib + 1023) / 1024
}

// FromProcessState extracts rusage from a reaped child. It returns false when
// the process state or platform usage is unavailable.
func FromProcessState(ps *os.ProcessState) (Rusage, bool) {
	if ps == nil {
		return Rusage{}, false
	}
	r, ok := ps.SysUsage().(*syscall.Rusage)
	if !ok || r == nil {
		return Rusage{}, false
	}
	return FromSyscallRusage(r), true
}

// AggregateRusages merges multiple rusage observations. CPU time and
// faults/context switches are cumulative sums; MaxRSS is the maximum.
func AggregateRusages(list ...Rusage) Rusage {
	var out Rusage
	for _, r := range list {
		out.UserMs += r.UserMs
		out.SysMs += r.SysMs
		out.Minflt += r.Minflt
		out.Majflt += r.Majflt
		out.Nvcsw += r.Nvcsw
		out.Nivcsw += r.Nivcsw
		if r.MaxRSSMB > out.MaxRSSMB {
			out.MaxRSSMB = r.MaxRSSMB
		}
	}
	return out
}
