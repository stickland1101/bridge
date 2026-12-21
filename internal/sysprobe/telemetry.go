package sysprobe

import (
	"bufio"
	"os"
	"strconv"
	"strings"
)

// ExecutorTelemetry collects the raw kernel values needed by the health
// telemetry contract. Each ok flag preserves readability: a missing or
// unreadable value is reported with ok=false, while a successfully parsed
// value (including a real zero such as available memory 0) keeps ok=true.
type ExecutorTelemetry struct {
	MemTotalMB int64
	MemTotalOK bool
	MemAvailMB int64
	MemAvailOK bool
	Load1      float64
	Load1OK    bool
}

// ReadExecutorTelemetry reads /proc/meminfo and /proc/loadavg through the
// existing platform probes. Unix implementations may synthesize windows
// equivalents; the ok flags still reflect the chosen mem function.
func ReadExecutorTelemetry() ExecutorTelemetry {
	var t ExecutorTelemetry
	t.MemTotalMB, t.MemTotalOK = memTotalMBChecked()
	t.MemAvailMB, t.MemAvailOK = memAvailableMBChecked()
	if v, err := load1Checked("/proc/loadavg"); err == nil {
		t.Load1, t.Load1OK = v, true
	}
	return t
}

func memTotalMBChecked() (int64, bool) {
	if v, ok := memInfoMBChecked("/proc/meminfo", "MemTotal:"); ok {
		return v, true
	}
	if total, _, ok := platformMemMB(); ok {
		return total, true
	}
	return 0, false
}

func memAvailableMBChecked() (int64, bool) {
	if v, ok := memInfoMBChecked("/proc/meminfo", "MemAvailable:"); ok {
		return v, true
	}
	if _, avail, ok := platformMemMB(); ok {
		return avail, true
	}
	return 0, false
}

func memInfoMBChecked(path, key string) (int64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, key) {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0, false
		}
		kb, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || kb < 0 {
			return 0, false
		}
		return kb / 1024, true
	}
	if err := sc.Err(); err != nil {
		return 0, false
	}
	return 0, false
}

func load1Checked(path string) (float64, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0, strconv.ErrSyntax
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || v < 0 {
		return 0, strconv.ErrSyntax
	}
	return v, nil
}
