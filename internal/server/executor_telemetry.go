package server

import (
	"encoding/json"
	"math/rand"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"sync/atomic"
	"time"

	"github.com/stickland1101/bridge/internal/credtools"
	"github.com/stickland1101/bridge/internal/execmodel"
	"github.com/stickland1101/bridge/internal/platform"
	"github.com/stickland1101/bridge/internal/sysprobe"
)

// handleExecutorTelemetry 是执行端主动推送遥测的 websocket 端点。
//
// 与 /v1/health 的区别：health 是控制面拉、每来一次就算一次探活；这里是
// 执行端保持一条长连、按控制面下发的间隔主动推帧。这样一台执行端只占
// 一条流，探活与资源画像共用同一份数据，不会再长出多个探活者。
//
// 首帧立即发送（控制面不等一个 interval 就能看到画像），之后按
// Config.Normalized() 的 interval ± jitter 发送；控制面随时可以再发一帧
// 配置 JSON 调整间隔。连接写失败即退出，由控制面按隧道关闭处理。
func (s *Server) handleExecutorTelemetry(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return // Upgrade 已写好响应
	}
	defer conn.Close()
	conn.SetReadLimit(64 << 10)

	// 控制面必须先下发一帧配置（可以全是零值 = 用默认）。超时还没发就是
	// 一条不会说话的连接，直接关掉，不在执行端堆积。
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	_, first, err := conn.ReadMessage()
	if err != nil {
		return
	}
	cfg := execmodel.Config{}
	if err := json.Unmarshal(first, &cfg); err != nil {
		return
	}
	cfg = cfg.Normalized()
	_ = conn.SetReadDeadline(time.Time{})

	cfgUpdates := make(chan execmodel.Config, 4)
	readErr := make(chan struct{}, 1)
	go func() {
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				select {
				case readErr <- struct{}{}:
				default:
				}
				return
			}
			var c execmodel.Config
			if json.Unmarshal(data, &c) != nil {
				continue
			}
			select {
			case cfgUpdates <- c.Normalized():
			default:
			}
		}
	}()

	rng := rand.New(rand.NewSource(time.Now().UnixNano() ^ int64(os.Getpid())))
	var seq uint64
	send := func() error {
		seq++
		now := time.Now()
		return conn.WriteJSON(execmodel.Frame{
			V:        execmodel.FrameVersion,
			Seq:      seq,
			SentAtMS: now.UnixMilli(),
			Executor: s.executorDescriptor(now),
		})
	}
	if err := send(); err != nil {
		return
	}
	timer := time.NewTimer(cfg.NextDelay(rng))
	defer timer.Stop()
	for {
		select {
		case <-timer.C:
			if err := send(); err != nil {
				return
			}
			timer.Reset(cfg.NextDelay(rng))
		case c := <-cfgUpdates:
			cfg = c // 下一拍生效；已排队的 timer 不打断
		case <-readErr:
			return
		}
	}
}

// executorDescriptor 汇总执行端当前画像。每个值都来自已有组件：
// sysprobe（内存/负载）、server 会话计数、runtime 租约环境变量、
// credtools 能力表。缺失值保持 nil，绝不写 0。
func (s *Server) executorDescriptor(now time.Time) execmodel.Descriptor {
	tel := sysprobe.ReadExecutorTelemetry()
	rt := runtimeLeaseFromEnv()
	d := execmodel.Descriptor{
		Name:         s.cfg.Name,
		Host:         hostname(),
		OS:           string(platform.Current().Info().OS),
		Version:      s.cfg.BridgeVersion,
		Source:       execmodel.SourceResident,
		Sessions:     i64ptr(atomic.LoadInt64(&s.sessions)),
		CPUCores:     intPtr(runtime.NumCPU()),
		Capabilities: s.executorCapabilities(),
	}
	uptime := int64(now.Sub(s.started) / time.Second)
	if uptime >= 0 {
		d.UptimeS = &uptime
	}
	if tel.MemTotalOK {
		v := tel.MemTotalMB
		d.MemTotalMB = &v
	}
	if tel.MemAvailOK {
		v := tel.MemAvailMB
		d.MemAvailMB = &v
	}
	if tel.Load1OK {
		v := tel.Load1
		d.Load1 = &v
	}
	if rt.Kind != "" || rt.ID != "" || rt.ExpiresAt > 0 || rt.Status != "" {
		d.Source = execmodel.SourceFromRuntime("", rt.Kind)
		d.Lease = execmodel.Lease{
			Kind:        rt.Kind,
			ID:          rt.ID,
			Status:      rt.Status,
			Accelerator: rt.Accelerator,
		}
		if rt.ExpiresAt > 0 {
			d.Lease.ExpiresAtMS = rt.ExpiresAt * 1000 // 环境变量是 unix 秒
		}
	}
	return d.Normalize()
}

// executorCapabilities 列出这条执行端已经具备的能力。cred_plane 是
// credtools 的现有能力表；session/read_only 来自 server 配置；工具链只在
// PATH 里真的找到时才上报（找不到不等于没有，只是本进程看不见）。
func (s *Server) executorCapabilities() []string {
	caps := append([]string{}, credtools.Features()...)
	caps = append(caps, "exec", "fs")
	if cap := pathStyleCapability(); cap != "" {
		caps = append(caps, cap)
	}
	if s.cfg.AllowSession {
		caps = append(caps, "session")
	}
	if s.cfg.ReadOnly {
		caps = append(caps, "read_only")
	}
	for _, tool := range []string{"git", "go", "node", "python3", "codeg"} {
		if _, err := exec.LookPath(tool); err == nil {
			caps = append(caps, "tool:"+tool)
		}
	}
	sort.Strings(caps)
	return caps
}

func intPtr(v int) *int { return &v }

func i64ptr(v int64) *int64 { return &v }

// pathStyleCapability 返回本端 path_style 能力声明（relay-multi-3：
// 控制面按声明渲染逻辑路径，未知平台不声明、不猜）。
func pathStyleCapability() string {
	if ps := platform.CurrentManifest().PathStyle; ps != "" {
		return "path_style:" + string(ps)
	}
	return ""
}
