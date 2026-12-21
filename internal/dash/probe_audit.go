package dash

// 探活对账账本：把“对谁发了多少次 TCP/HTTP 请求”和“本来要探但按 relay
// 事实抑制了多少次”分开记。relay 后端端口必须永远 requests=0；direct 只
// 剩显式直连（非 relay）的执行端。
//
// 这是对账口径，不参与调度或展示决策。

import "sync"

type probeTargetStat struct {
	Class      string `json:"class"` // relay_backend | direct
	Requests   int64  `json:"requests"`
	Suppressed int64  `json:"suppressed"`
}

type probeAudit struct {
	mu      sync.Mutex
	targets map[string]*probeTargetStat
}

func (a *probeAudit) note(name, class string, requests int64, suppressed bool) {
	if a == nil || name == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.targets == nil {
		a.targets = map[string]*probeTargetStat{}
	}
	st := a.targets[name]
	if st == nil {
		st = &probeTargetStat{Class: class}
		a.targets[name] = st
	}
	if requests > 0 {
		st.Requests += requests
	}
	if suppressed {
		st.Suppressed++
	}
}

func (a *probeAudit) snapshot() (map[string]probeTargetStat, int64, int64) {
	if a == nil {
		return nil, 0, 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make(map[string]probeTargetStat, len(a.targets))
	var relayReqs, directReqs int64
	for k, v := range a.targets {
		out[k] = *v
		if v.Class == probeClassRelayBackend {
			relayReqs += v.Requests
		} else {
			directReqs += v.Requests
		}
	}
	return out, relayReqs, directReqs
}

const (
	probeClassRelayBackend = "relay_backend"
	probeClassDirect       = "direct"
)
