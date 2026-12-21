package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/stickland1101/bridge/internal/procutil"
	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/sysprobe"
)

// SysInfo 是执行端的主机画像（定义在 proto，与 client 共用）。
type SysInfo = proto.SysInfo

// 包级 probe 只服务于 CLI 的 local 后端（没有 serve 进程可复用状态）。
// 它保留上一次采样，所以连续两次调用能算出 cpu%/网速。
var (
	localProbe   = sysprobe.New()
	localProbeMu sync.Mutex
)

// CollectSysInfo 采集本机画像。diskPath 用于磁盘占用（通常是 /work 所在分区）。
func CollectSysInfo(name, diskPath string) SysInfo {
	localProbeMu.Lock()
	defer localProbeMu.Unlock()
	si := localProbe.Sys(diskPath)
	si.Name = name
	applyMemoryFrame(&si, "")
	applyDiskTruth(&si, "")
	return si
}

// sessionHome 是会话/任务进程的 HOME，与 exec.go buildEnvHome 保持一致。
//
// 不再固定 /tmp：执行端可以用 -child-home 把会话 HOME 指到持久盘（claude 的
// --resume/auth 需要），pi 的认证/会话文件、pip/npm 缓存也随之落在这里。
// 写满会让 pi 以 ENOSPC 退出，控制面表现为「空回复」，因此必须按实际
// child-home 上报，而不是继续盯着 /tmp。
func (s *Server) sessionHome() string {
	if s.cfg.ChildHome != "" {
		return s.cfg.ChildHome
	}
	return defaultChildHome()
}

// sysinfo 用服务端自己的 probe，避免与 CLI 的包级实例互抢采样。
func (s *Server) sysinfo() SysInfo {
	path := defaultProbePath()
	if len(s.cfg.AllowedRoots) > 0 {
		path = s.cfg.AllowedRoots[0]
	}
	si := s.probe.Sys(path)
	si.Name = s.cfg.Name
	rt := runtimeLeaseFromEnv()
	// 内存帧：cgroup 优先，meminfo 退化时带来源标注（见 sysprobe/memframe.go）。
	applyMemoryFrame(&si, rt.Kind)
	// cgroup 水位：MemoryHigh 节流是调度准入的关键信号，/proc/meminfo 看不到。
	cg := sysprobe.ReadCgroup("")
	si.CgroupPath = cg.Path
	si.MemWorkingM = cg.WorkingMB
	si.MemHighM = cg.HighMB
	si.MemMaxM = cg.MaxMB
	si.MemHighEvents = cg.HighEvents
	si.MemMaxEvents = cg.MaxEvents
	si.MemOOMKills = cg.OOMKills
	si.PressureSome10 = cg.PressureSome10
	si.PressureFull10 = cg.PressureFull10
	si.RuntimeKind = rt.Kind
	si.RuntimeID = rt.ID
	si.LeaseStatus = rt.Status
	si.LeaseExpiresAt = rt.ExpiresAt
	si.Accelerator = rt.Accelerator
	if total, used, ok := sysprobe.DiskUsage(s.sessionHome()); ok {
		si.HomePath = s.sessionHome()
		si.HomeTotal = total / (1 << 20)
		si.HomeUsed = used / (1 << 20)
		si.HomeFree = (total - used) / (1 << 20)
		if total > 0 {
			si.HomeUsedP = float64(used) * 100 / float64(total)
			si.HomeUsedP = float64(int(si.HomeUsedP*10+0.5)) / 10
		}
	}
	applyDiskTruth(&si, rt.Kind)
	return si
}

// applyMemoryFrame 用统一内存帧覆盖画像里的内存字段。Source 未知时不动
// 原值（保持 UNKNOWN），绝不把缺失写成 0。
func applyMemoryFrame(si *SysInfo, runtimeKind string) {
	f := sysprobe.ReadMemoryFrame(sysprobe.MemoryFrameInputs{RuntimeKind: runtimeKind})
	si.MemSource = f.Source
	si.BootID = f.BootID
	si.LoadPerCPU = f.LoadPerCPU
	if f.PressureCPUOK {
		si.PressureCPUSome10 = f.PressureCPUSome10
		si.PressureCPUFull10 = f.PressureCPUFull10
	}
	switch f.Source {
	case sysprobe.MemSourceCgroup, sysprobe.MemSourceMeminfo, sysprobe.MemSourceWindows:
		si.MemTotalM = f.TotalMB
		si.MemAvailM = f.AvailMB
		si.MemUsedM = f.UsedMB
		if f.TotalMB > 0 {
			si.MemUsedP = float64(f.UsedMB) * 100 / float64(f.TotalMB)
		}
	}
}

// applyDiskTruth 标记磁盘口径。Kaggle 的磁盘是宿主机幻象（8TB），必须
// 标 UNKNOWN 并把数字清零：下游（shim 硬门）只认来源码，不会拿幻象做
// 硬过滤。其它运行时保持 statfs 实测。
func applyDiskTruth(si *SysInfo, runtimeKind string) {
	if diskSourceForRuntime(runtimeKind) != sysprobe.DiskSourceUnknown {
		if si.DiskTotal > 0 || si.HomeTotal > 0 {
			si.DiskSource = sysprobe.DiskSourceStatfs
		}
		return
	}
	si.DiskSource = sysprobe.DiskSourceUnknown
	si.DiskTotal, si.DiskUsed, si.DiskUsedP = 0, 0, 0
	si.HomeTotal, si.HomeUsed, si.HomeFree, si.HomeUsedP = 0, 0, 0, 0
}

func diskSourceForRuntime(kind string) string {
	if strings.EqualFold(strings.TrimSpace(kind), "kaggle") {
		return sysprobe.DiskSourceUnknown
	}
	return sysprobe.DiskSourceStatfs
}

// handleSysInfo 返回执行端主机画像（与 exec/fs 同一套 HMAC 保护）。
func (s *Server) handleSysInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, s.sysinfo())
}

// handleProcs 返回进程快照（面板的进程表）。
//
// 用独立端点而不是让面板跑 `ps`：exec 会占任务槽、会写日志、还要解析 NDJSON，
// 5s 一次的轮询会把并发槽变成监控的代价。
func (s *Server) handleProcs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	limit := 25
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	root := 0
	if v := r.URL.Query().Get("pid"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 1 {
			root = n
		}
	}
	pr := s.probe.ProcsFor(root, limit)
	pr.Name = s.cfg.Name
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, pr)
}

// killReq 是 POST /v1/kill 的请求体。
type killReq struct {
	PID    int    `json:"pid"`
	Signal string `json:"signal"`
}

var killSignals = map[string]syscall.Signal{
	"TERM": syscall.SIGTERM,
	"KILL": syscall.SIGKILL,
	"INT":  syscall.SIGINT,
	"HUP":  syscall.SIGHUP,
	"STOP": sigStop,
	"CONT": sigCont,
}

// handleKill 终止执行端上的一个进程（面板上的"一键 kill"）。
//
// 权限模型与 /v1/exec 一致：能签出请求就等于已经能跑任意命令，所以不加新限制，
// 但把"能不能杀"的边界钉死在服务器侧，避免面板将来加别的入口时各写一套判断：
//   - pid 必须 > 1（不许碰 init）
//   - 不许杀服务自己
//   - 目标进程必须属于执行端用户的 uid（杀别人的进程内核也不允许）
//   - 信号白名单，杜绝 SEGV/ABRT 这种"看起来像崩溃"的用法
func (s *Server) handleKill(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// 只读执行端也必须拒绝 kill：否则 -read-only 只挡住了写文件/执行，
	// 却允许面板停掉机器上的任意同 uid 进程。
	if s.cfg.ReadOnly {
		http.Error(w, "read-only backend", http.StatusForbidden)
		return
	}
	var req killReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.Signal == "" {
		req.Signal = "TERM"
	}
	sig, ok := killSignals[req.Signal]
	if !ok || sig < 0 {
		http.Error(w, "unsupported signal", http.StatusBadRequest)
		return
	}
	if err := s.verifyKillable(req.PID); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := procutil.SignalPID(req.PID, sig); err != nil {
		http.Error(w, "kill failed: "+err.Error(), http.StatusBadRequest)
		return
	}
	logf("kill pid=%d signal=%s remote=%s", req.PID, req.Signal, r.RemoteAddr)
	writeJSON(w, map[string]any{"ok": true, "pid": req.PID, "signal": req.Signal})
}

var (
	errBadPID   = errors.New("pid 非法")
	errSelfKill = errors.New("拒绝终止服务自身")
	errNotOwner = errors.New("目标进程不属于执行端用户")
)

// verifyKillable 把上面列的三条边界做成可单独测试的函数。
func (s *Server) verifyKillable(pid int) error {
	if pid <= 1 {
		return errBadPID
	}
	if pid == os.Getpid() {
		return errSelfKill
	}
	return verifyProcessOwner(pid)
}
