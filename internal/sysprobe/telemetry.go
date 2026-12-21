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
	// 帧来源与压力读数：Source 为空表示旧口径（未采集）。
	MemSource       string
	CgroupPath      string
	MemPressureSome float64
	MemPressureFull float64
	MemPressureOK   bool
	CPUPressureSome float64
	CPUPressureFull float64
	CPUPressureOK   bool
	LoadPerCPU      float64
	BootID          string
}

// ReadExecutorTelemetry reads one memory frame (cgroup first, meminfo fallback
// with an explicit source) plus /proc/loadavg. The ok flags preserve
// readability: a missing/unreadable value is ok=false, while a real zero
// (for example available memory 0) keeps ok=true.
func ReadExecutorTelemetry() ExecutorTelemetry {
	var t ExecutorTelemetry
	f := ReadMemoryFrame(MemoryFrameInputs{})
	t.MemSource = f.Source
	t.CgroupPath = f.CgroupPath
	t.MemPressureSome = f.PressureMemSome10
	t.MemPressureFull = f.PressureMemFull10
	t.MemPressureOK = f.PressureMemOK
	t.CPUPressureSome = f.PressureCPUSome10
	t.CPUPressureFull = f.PressureCPUFull10
	t.CPUPressureOK = f.PressureCPUOK
	t.LoadPerCPU = f.LoadPerCPU
	t.BootID = f.BootID
	switch f.Source {
	case MemSourceCgroup, MemSourceMeminfo, MemSourceWindows:
		t.MemTotalMB, t.MemTotalOK = f.TotalMB, true
		t.MemAvailMB, t.MemAvailOK = f.AvailMB, true
	}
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
