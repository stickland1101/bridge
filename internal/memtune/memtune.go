// Package memtune applies low-risk Go runtime memory defaults to bridge
// services.
//
// Design contract (container-memory-impl-20261216, second deployment; not part
// of the first freeze):
//   - Environment variables GOMEMLIMIT / GOGC always win. If either is set
//     (even to an invalid value) we do not touch that runtime knob, so an
//     operator can override or disable a default without rebuilding.
//   - Defaults are applied once at process start via runtime/debug before the
//     service allocates its long-lived state.
//   - Each service calls Apply with its own Defaults, so a service can be
//     reverted independently by removing that call.
//
// Expected saving: Go services keep a lower heap ceiling / slightly more
// aggressive GC, typically 2-8 MiB RSS per service. Risk: a service with an
// unusual burst above its default memory limit may GC more often; override
// GOMEMLIMIT/GOGC in its env file to restore old behaviour.
package memtune

import (
	"os"
	"runtime/debug"
	"strconv"
	"strings"
)

// Indirections keep tests from mutating the test process's runtime knobs.
var (
	setMemoryLimit = debug.SetMemoryLimit
	setGCPercent   = debug.SetGCPercent
)

// Defaults is the per-service runtime memory profile. Empty MemoryLimit or
// non-positive GCPercent means "leave that knob unchanged".
type Defaults struct {
	// MemoryLimit is a Go runtime soft memory limit such as "96MiB".
	MemoryLimit string
	// GCPercent is the GOGC value (100 = Go default).
	GCPercent int
}

// Result records what Apply actually changed. MemoryLimit is -1 when the
// runtime soft limit was not set by Apply; GCPercent is 0 when not set.
type Result struct {
	MemoryLimit        int64
	GCPercent          int
	SkippedMemoryLimit bool
	SkippedGC          bool
	InvalidMemoryLimit bool
}

// Apply sets the Go runtime memory defaults unless the corresponding
// environment variable is present and non-empty.
func Apply(d Defaults) Result {
	return apply(os.LookupEnv, d)
}

func apply(lookup func(string) (string, bool), d Defaults) Result {
	r := Result{MemoryLimit: -1}
	// 只要环境变量存在（哪怕为空或非法）就完全让位：运维可用显式设置
	// 覆盖/关闭默认值，不需要改代码或重启参数。
	if _, ok := lookup("GOMEMLIMIT"); ok {
		r.SkippedMemoryLimit = true
	} else if strings.TrimSpace(d.MemoryLimit) != "" {
		if n, ok := ParseSize(d.MemoryLimit); ok {
			setMemoryLimit(n)
			r.MemoryLimit = n
		} else {
			r.InvalidMemoryLimit = true
		}
	}
	if _, ok := lookup("GOGC"); ok {
		r.SkippedGC = true
	} else if d.GCPercent > 0 {
		setGCPercent(d.GCPercent)
		r.GCPercent = d.GCPercent
	}
	return r
}

// ParseSize parses a byte size accepted by Go's GOMEMLIMIT syntax ("96MiB",
// "24576KiB", "2GiB", "1000000000", also plain KB/MB/GB). Returns false for
// empty, negative, zero or malformed input.
func ParseSize(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	lower := strings.ToLower(s)
	mult := int64(1)
	switch {
	case strings.HasSuffix(lower, "gib"):
		mult, s = 1<<30, s[:len(s)-3]
	case strings.HasSuffix(lower, "mib"):
		mult, s = 1<<20, s[:len(s)-3]
	case strings.HasSuffix(lower, "kib"):
		mult, s = 1<<10, s[:len(s)-3]
	case strings.HasSuffix(lower, "gb"):
		mult, s = 1000*1000*1000, s[:len(s)-2]
	case strings.HasSuffix(lower, "mb"):
		mult, s = 1000*1000, s[:len(s)-2]
	case strings.HasSuffix(lower, "kb"):
		mult, s = 1000, s[:len(s)-2]
	case strings.HasSuffix(lower, "b"):
		s = s[:len(s)-1]
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	if n > (1<<62)/mult {
		return 0, false
	}
	return n * mult, true
}
