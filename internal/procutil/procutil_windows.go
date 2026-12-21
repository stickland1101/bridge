//go:build windows

package procutil

import (
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func childSysProcAttr(interactive bool) *syscall.SysProcAttr {
	// 交互式子进程跟随调用方控制台；后台子进程自成一组，便于 Ctrl-Break
	// 和 taskkill /T 覆盖整棵树。
	if interactive {
		return &syscall.SysProcAttr{}
	}
	return &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

func applyChildSysProcAttr(cmd *exec.Cmd, interactive bool) {
	attr := childSysProcAttr(interactive)
	if cmd.SysProcAttr != nil && cmd.SysProcAttr.CmdLine != "" {
		// Preserve the raw command line built for cmd.exe .cmd/.bat shims;
		// Go would otherwise re-escape its quotes and break paths with spaces.
		attr.CmdLine = cmd.SysProcAttr.CmdLine
	}
	cmd.SysProcAttr = attr
}

// jobs 保存 leader pid -> Job Object 句柄。leader 退出后由等待协程关闭
// 句柄；KILL_ON_JOB_CLOSE 会把仍在 Job 里的后代一并带走。
var (
	jobMu sync.Mutex
	jobs  = map[int]windows.Handle{}
)

func attachJob(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
		return
	}
	ph, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		windows.CloseHandle(job)
		return
	}
	err = windows.AssignProcessToJobObject(job, ph)
	windows.CloseHandle(ph)
	if err != nil {
		windows.CloseHandle(job)
		return
	}

	jobMu.Lock()
	if old := jobs[pid]; old != 0 && old != job {
		windows.CloseHandle(old)
	}
	jobs[pid] = job
	jobMu.Unlock()

	go func() {
		if wp, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid)); err == nil {
			_, _ = windows.WaitForSingleObject(wp, windows.INFINITE)
			windows.CloseHandle(wp)
		}
		jobMu.Lock()
		if jobs[pid] == job {
			delete(jobs, pid)
			windows.CloseHandle(job)
		}
		jobMu.Unlock()
	}()
}

func terminateJob(pid int) bool {
	jobMu.Lock()
	job := jobs[pid]
	jobMu.Unlock()
	if job == 0 {
		return false
	}
	return windows.TerminateJobObject(job, 1) == nil
}

func taskkill(pid int, force bool) error {
	args := []string{"/PID", itoa(pid), "/T"}
	if force {
		args = append(args, "/F")
	}
	return exec.Command("taskkill", args...).Run()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func signalGroup(pid int, sig syscall.Signal) error {
	switch sig {
	case syscall.SIGKILL:
		if terminateJob(pid) {
			return nil
		}
		return taskkill(pid, true)
	case syscall.SIGTERM, syscall.SIGINT:
		// CREATE_NEW_PROCESS_GROUP 让 pid 同时是控制台进程组 id；
		// 能发 Ctrl-Break 就发，让进程有机会 flush，否则退化为 taskkill /T。
		if err := windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(pid)); err == nil {
			return nil
		}
		// 没有控制台（计划任务/SYSTEM）时 Ctrl-Break 发不出去；taskkill /T
		// 不带 /F 只发 WM_CLOSE，控制台程序可能忽略，超时回收会留下进程树。
		return taskkill(pid, true)
	default:
		if terminateJob(pid) {
			return nil
		}
		return taskkill(pid, true)
	}
}

func signalPID(pid int, sig syscall.Signal) error {
	if sig == syscall.Signal(0) {
		if alive(pid) {
			return nil
		}
		return syscall.ESRCH
	}
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return windows.TerminateProcess(h, 1)
}

func alive(pid int) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	ev, err := windows.WaitForSingleObject(h, 0)
	return err == nil && ev == uint32(windows.WAIT_TIMEOUT)
}

func processParents() map[uint32]uint32 {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)
	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	out := map[uint32]uint32{}
	for err = windows.Process32First(snap, &pe); err == nil; err = windows.Process32Next(snap, &pe) {
		out[pe.ProcessID] = pe.ParentProcessID
	}
	return out
}

// treePIDs 返回 pid 及其全部后代（按 parent 链，含已重定父的进程无法覆盖，
// 那部分交给 Job Object）。
func treePIDs(pid int) []uint32 {
	parents := processParents()
	if parents == nil {
		return []uint32{uint32(pid)}
	}
	children := map[uint32][]uint32{}
	for child, parent := range parents {
		children[parent] = append(children[parent], child)
	}
	out := make([]uint32, 0, 8)
	seen := map[uint32]bool{}
	var walk func(uint32)
	walk = func(p uint32) {
		if seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
		for _, c := range children[p] {
			walk(c)
		}
	}
	walk(uint32(pid))
	return out
}

var (
	ntdll             = windows.NewLazySystemDLL("ntdll.dll")
	procNtSuspendProc = ntdll.NewProc("NtSuspendProcess")
	procNtResumeProc  = ntdll.NewProc("NtResumeProcess")
)

// processMemoryCounters 对应 Win32 PROCESS_MEMORY_COUNTERS。SIZE_T 用
// uintptr，32/64 位布局都由字段顺序与对齐自然得到。
type processMemoryCounters struct {
	Cb                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

var procGetProcessMemoryInfo = windows.NewLazySystemDLL("psapi.dll").NewProc("GetProcessMemoryInfo")

// ProcessRSSMB 返回单个进程的常驻内存（MiB）；读不到返回 -1。
func ProcessRSSMB(pid int) int64 {
	if pid <= 0 {
		return -1
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return -1
	}
	defer windows.CloseHandle(h)
	var mc processMemoryCounters
	mc.Cb = uint32(unsafe.Sizeof(mc))
	r, _, _ := procGetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&mc)), uintptr(mc.Cb))
	if r == 0 {
		return -1
	}
	return int64(mc.WorkingSetSize / (1 << 20))
}

// TreeRSSMB 返回 pid 及其后代的常驻内存之和（MiB）；一个都读不到返回 -1。
// Windows 没有 /proc，容量采样只能按 parent 链走进程树；重定父的进程由
// Job Object 负责回收，不在这里重复计。
func TreeRSSMB(pid int) int64 {
	if pid <= 0 {
		return -1
	}
	var total int64
	seen := 0
	for _, p := range treePIDs(pid) {
		if mb := ProcessRSSMB(int(p)); mb >= 0 {
			total += mb
			seen++
		}
	}
	if seen == 0 {
		return -1
	}
	return total
}

func setSuspended(pid uint32, resume bool) error {
	h, err := windows.OpenProcess(windows.PROCESS_SUSPEND_RESUME, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	proc := procNtSuspendProc
	if resume {
		proc = procNtResumeProc
	}
	r, _, callErr := proc.Call(uintptr(h))
	if r != 0 {
		return callErr
	}
	return nil
}

func suspendGroup(pid int) error {
	pids := treePIDs(pid)
	// 先冻子进程、再冻父进程，避免冻结过程中父进程又拉起新子进程。
	for i := len(pids) - 1; i >= 0; i-- {
		if err := setSuspended(pids[i], false); err != nil && pids[i] == uint32(pid) {
			return err
		}
	}
	return nil
}

func resumeGroup(pid int) error {
	pids := treePIDs(pid)
	for i := len(pids) - 1; i >= 0; i-- {
		_ = setSuspended(pids[i], true)
	}
	return nil
}
