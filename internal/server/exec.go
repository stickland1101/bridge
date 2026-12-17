package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/agentenv"
	"github.com/stickland1101/bridge/internal/credgate"
	"github.com/stickland1101/bridge/internal/procutil"
)

// execReq 是一次性任务请求。
type execReq struct {
	Argv     []string          `json:"argv"`
	Cwd      string            `json:"cwd"`
	Env      map[string]string `json:"env"`
	TimeoutS int               `json:"timeout_s"`
	Stdin    string            `json:"stdin"` // 明文，仅用于短输入
	Trace    string            `json:"trace,omitempty"`
}

// cleanTrace 允许调用方带一个短 trace id；只保留安全字符并限长，
// 因为它会被原样写进日志。
func cleanTrace(v string) string {
	v = strings.TrimSpace(v)
	if len(v) > 64 {
		v = v[:64]
	}
	var b strings.Builder
	for _, r := range v {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// execEvent 是流式返回的事件（NDJSON，一行一个）。
type execEvent struct {
	T         string `json:"t"` // meta | out | err | exit
	PID       int    `json:"pid,omitempty"`
	Cwd       string `json:"cwd,omitempty"`
	D         string `json:"d,omitempty"` // base64 数据
	Code      int    `json:"code,omitempty"`
	DurMS     int64  `json:"dur_ms,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Err       string `json:"error,omitempty"`
	Trace     string `json:"trace,omitempty"`
}

// emitter 串行化 NDJSON 写入，并统一做输出总量截断。
//
// 之所以把锁放在这里而不是各自 writer 里：stdout/stderr 两个 goroutine
// 会并发写同一个 http.ResponseWriter，JSON 编码必须原子，
// 否则会出现两行粘连的坏帧。
type emitter struct {
	mu        sync.Mutex
	enc       *json.Encoder
	flusher   http.Flusher
	n         int64
	max       int64
	truncated atomic.Bool
}

func (e *emitter) emit(ev execEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	_ = e.enc.Encode(ev)
	if e.flusher != nil {
		e.flusher.Flush()
	}
}

// emitData 转发一段输出；累计超过 max 后丢弃并置截断标记。
// 计数与写出在同一把锁里，stdout/stderr 并发时上限也是精确的。
func (e *emitter) emitData(kind string, p []byte) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if remaining := e.max - e.n; int64(len(p)) > remaining {
		e.truncated.Store(true)
		if remaining <= 0 {
			return
		}
		p = p[:remaining]
	}
	e.n += int64(len(p))
	_ = e.enc.Encode(execEvent{T: kind, D: base64.StdEncoding.EncodeToString(p)})
	if e.flusher != nil {
		e.flusher.Flush()
	}
}

func (s *Server) handleExec(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.cfg.ReadOnly {
		http.Error(w, "read-only backend", http.StatusForbidden)
		return
	}
	var req execReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if len(req.Argv) == 0 {
		http.Error(w, "argv required", http.StatusBadRequest)
		return
	}
	trace := cleanTrace(r.Header.Get("X-Bridge-Trace"))
	if trace == "" {
		trace = cleanTrace(req.Trace)
	}
	cwd, err := s.resolvePath(req.Cwd)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	// 轮转后的全新运行时 /work 可能为空：目录不存在时就地创建，而不是 400。
	// resolvePath 已把路径限定在 AllowedRoots 内；只读/会话禁用检查在前。
	// 与 handleFSPut 的 MkdirAll 同款语义；建失败才 400；已存在文件仍 400。
	if st, err := os.Stat(cwd); err != nil {
		if os.IsNotExist(err) {
			if mkerr := os.MkdirAll(cwd, 0o755); mkerr != nil {
				http.Error(w, mkerr.Error(), http.StatusBadRequest)
				return
			}
			logf("exec cwd created: %s", cwd)
		} else {
			http.Error(w, "cwd not a directory", http.StatusBadRequest)
			return
		}
	} else if !st.IsDir() {
		http.Error(w, "cwd not a directory", http.StatusBadRequest)
		return
	}

	timeout := s.cfg.JobTimeout
	if req.TimeoutS > 0 {
		timeout = time.Duration(req.TimeoutS) * time.Second
	}

	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	if err := s.acquire(ctx); err != nil {
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	}
	defer s.release()

	// Real credential spawn gate: refresh/verify the lease credential plane
	// and inject a fresh per-lane set of the seven BRIDGE_CRED_* variables
	// before writing response headers or starting the child. Failure rejects
	// the spawn (fail-closed, no static-PAT/staged fallback).
	credEnv, cerr := s.prepareCredSpawn(ctx, credgate.SpawnRequest{
		Kind: "exec", Lane: trace, ExtraEnv: req.Env, Argv: req.Argv,
	})
	if cerr != nil {
		http.Error(w, cerr.Error(), http.StatusServiceUnavailable)
		return
	}
	spawnEnv := credgate.MergeEnv(req.Env, credEnv)

	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	em := &emitter{enc: json.NewEncoder(w), flusher: flusher, max: s.cfg.MaxOutput}

	start := time.Now()
	p, err := startProc(req.Argv, cwd, buildEnvHome(s.cfg.ChildHome, spawnEnv, s.cfg.EnvPassthrough...))
	if err != nil {
		em.emit(execEvent{T: "exit", Code: -1, Err: err.Error(), Trace: trace})
		return
	}
	em.emit(execEvent{T: "meta", PID: p.pid, Cwd: cwd, Trace: trace})
	logf("exec start trace=%s pid=%d cwd=%s argv0=%s", trace, p.pid, cwd, req.Argv[0])

	// 先起读协程再喂 stdin，且 stdin 单独一个协程：子进程在读完输入之前就
	// 开始大量输出时，同步写 stdin 会和满了的输出管道互相等死。
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); pumpPipe(p.stdout, func(b []byte) { em.emitData("out", b) }) }()
	go func() { defer wg.Done(); pumpPipe(p.stderr, func(b []byte) { em.emitData("err", b) }) }()
	go func() {
		if req.Stdin != "" {
			_, _ = io.WriteString(p.stdin, req.Stdin)
		}
		p.stdin.Close()
	}()

	// 超时/客户端断开守卫：到点连同进程组一起 SIGKILL。
	exited := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = procutil.SignalGroup(p.pid, syscall.SIGKILL)
		case <-exited:
		}
	}()

	waitErr := p.cmd.Wait()
	close(exited)
	// 输出读到 EOF 才算完——进程退出不代表管道里的数据已经读走。
	// 孙进程仍握着管道时由 expireAfterExit 设的期限兜底，请求不会悬挂。
	p.expireAfterExit()
	wg.Wait()
	_ = p.stdin.Close() // 子进程不读 stdin 就退出时，叫醒还卡在写上的协程

	code := exitCode(waitErr)
	if ctx.Err() == context.DeadlineExceeded {
		code = 124 // 与 GNU timeout 对齐，便于上层统一判断
	}
	em.emit(execEvent{
		T:         "exit",
		Code:      code,
		DurMS:     time.Since(start).Milliseconds(),
		Truncated: em.truncated.Load(),
		Trace:     trace,
	})
	logf("exec exit trace=%s pid=%d code=%d dur_ms=%d", trace, p.pid, code,
		time.Since(start).Milliseconds())

	// 部分链路（容器前置代理 / 免费层出口）会在最后一块数据紧贴关闭时丢掉它：
	// 客户端看到的输出少了尾巴，退出码却正常。收尾时多握一会儿连接，
	// 让最后一帧有时间穿过代理。默认 0 保持原行为。
	if s.cfg.ExecLinger > 0 {
		if flusher != nil {
			flusher.Flush()
		}
		time.Sleep(s.cfg.ExecLinger)
	}
}

// piAgentDirFor 返回指定子进程 HOME 下 pi 的配置目录。
//
// 必须与 shim 的同步目标保持一致：控制面会通过 /v1/health 拿到
// child_home/pi_agent_dir，再把 auth.json/models.json/settings.json 推到这里。
// BRIDGE_REMOTE_AGENT_DIR 可覆盖（执行端与 shim 用同名变量，便于自定义
// 部署）；两端必须一起改，否则会退回「配置推到 A、pi 读 B」的事故。
func piAgentDirFor(home string) string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_REMOTE_AGENT_DIR")); v != "" {
		return filepath.Clean(v)
	}
	if home == "" {
		home = defaultChildHome()
	}
	return filepath.Join(home, ".pi", "agent")
}

// piSessionDirFor 返回 pi 的 sessions 根；BRIDGE_REMOTE_SESSION_DIR 可覆盖。
func piSessionDirFor(agentDir string) string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_REMOTE_SESSION_DIR")); v != "" {
		return filepath.Clean(v)
	}
	return filepath.Join(agentDir, "sessions")
}

// buildEnv 合并基础环境与请求环境；extra 中的键覆盖同名基础变量。
// 覆盖能力用于后端声明自定义 PATH（如容器内 node/pi 位于非标准路径）。
// HOME 取平台 child-home（Linux /tmp，Windows C:\work\.home）；pi 的认证
// 与会话文件都放那里，必须落在 AllowedRoots 内。
func buildEnv(extra map[string]string) []string { return buildEnvHome(defaultChildHome(), extra) }

// buildEnvHome 是 buildEnv 的指定 HOME 版本：执行端可以用 -child-home 把
// 子进程的 HOME 指到别处（测试隔离、或工作区在持久盘上的部署）。
// pi 的配置/会话目录跟随 HOME（<home>/.pi/agent），同时通过 health 上报给
// 控制面 shim，保证「pi 实际读的目录」与「shim 推送的目录」始终一致。
func buildEnvHome(home string, extra map[string]string, passthrough ...string) []string {
	if home == "" {
		home = defaultChildHome()
	}
	piDir := piAgentDirFor(home)
	// extra 显式给了 PI_CODING_AGENT_DIR 时，sessions 目录也要跟着它，
	// 否则会出现「配置在 /custom、会话在默认目录」的割裂状态。
	if v, ok := extra["PI_CODING_AGENT_DIR"]; ok && strings.TrimSpace(v) != "" {
		piDir = filepath.Clean(v)
	}
	// 平台基础环境：Unix 固定系统 PATH；Windows 继承 PATH/PATHEXT/SystemRoot。
	base := platformBaseEnv(home, piDir)
	out := make([]string, 0, len(base)+len(extra))
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if _, overridden := extra[k]; overridden {
			continue
		}
		out = append(out, kv)
	}
	for k, v := range extra {
		if k != "" {
			out = append(out, k+"="+v)
		}
	}
	// 透传：extra 显式给的值优先；否则从 serve 自身环境取。
	for _, name := range passthrough {
		if name == "" {
			continue
		}
		if _, overridden := extra[name]; overridden {
			continue
		}
		v, ok := os.LookupEnv(name)
		if !ok || v == "" {
			continue
		}
		for i, kv := range out {
			if strings.HasPrefix(kv, name+"=") {
				out = append(out[:i], out[i+1:]...)
				break
			}
		}
		out = append(out, name+"="+v)
	}
	// Node 系 agent（pi 等）自带旧 CA bundle，可能不认发行版新根证书。
	// 显式给子进程系统 CA；已有显式配置不覆盖。
	return agentenv.WithCABundleEnv(out, agentenv.LocalCABundle())
}
