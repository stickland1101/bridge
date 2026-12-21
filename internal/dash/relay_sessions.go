package dash

// relay 会话事实：dash 对 relay 后端端口零探活后，在线态只能来自 relay
// 自己上报的会话表（relay-status.json groups[]）。
//
// 现有字段能证明什么、不能证明什么必须分清：
//   - 能证明：某个 group 当前注册了几个 agent（agents），允许哪些后端名
//     （members/backends），后端端口是否在监听（backend_states[].listen/addr），
//     以及状态文件/group 的最后更新时间（updated）。
//   - 不能证明：哪个 agent 对应哪个后端名、每个 agent 的代次（generation）、
//     最后一次 pong/last_seen。relay 的 AgentView 有 since/uptime/rtt，但
//     relay-status.json 没有逐 agent 字段；generation 目前是注册 fencing 的
//     进程内值，未进入状态文件。
//
// 因此这里不臆造逐台在线：只有在 agents == 允许后端数（每个后端名最多一个
// agent）时才可推出“全部已注册”；agents == 0 时推出“全部未注册”；其余
// 情况明确标 UNKNOWN。状态过期时同样标 UNKNOWN/陈旧，绝不回 0 或假在线。

import (
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// relayBackendPortMin/Max 是当前 relay 后端端口段（colab_proxy 19000、
// plain 19001、colab 19002-19005、kaggle/onboard 19021 起等）。端口段只是
// 状态文件缺失时的兜底识别；relay-status 里 reported 的 addr 永远是第一优先。
const (
	relayBackendPortMin = 19000
	relayBackendPortMax = 19024
)

// relayTargetSet 是“这是 relay 后端端口”的判定集合。
type relayTargetSet struct {
	addrs map[string]bool
	ports map[int]bool
}

func newRelayTargetSet(relay *RelayState) relayTargetSet {
	s := relayTargetSet{addrs: map[string]bool{}, ports: map[int]bool{}}
	if relay == nil {
		return s
	}
	for _, g := range relay.Groups {
		for _, bs := range g.BackendStates {
			host, port, ok := splitHostPort(bs.Addr)
			if !ok {
				continue
			}
			s.addrs[net.JoinHostPort(host, strconv.Itoa(port))] = true
			if isLoopbackHost(host) || host == "" {
				s.ports[port] = true
			}
		}
	}
	return s
}

// matches 报告 rawURL 是否指向 relay 后端端口。
func (s relayTargetSet) matches(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	port, _ := strconv.Atoi(u.Port())
	if port > 0 {
		if s.addrs[net.JoinHostPort(host, strconv.Itoa(port))] {
			return true
		}
		if isLoopbackHost(host) {
			if s.ports[port] {
				return true
			}
			if port >= relayBackendPortMin && port <= relayBackendPortMax {
				return true
			}
		}
	}
	return false
}

func splitHostPort(addr string) (string, int, bool) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return "", 0, false
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		// 允许只写端口：relay 的状态里实际地址一般是 host:port，但
		// 配置/夹具可能只给端口，按 loopback 处理。
		if p, e := strconv.Atoi(strings.TrimPrefix(addr, ":")); e == nil {
			return "127.0.0.1", p, true
		}
		return "", 0, false
	}
	p, err := strconv.Atoi(portStr)
	if err != nil || p <= 0 {
		return "", 0, false
	}
	return strings.ToLower(strings.Trim(host, "[]")), p, true
}

func isLoopbackHost(h string) bool {
	h = strings.ToLower(strings.TrimSpace(h))
	if h == "" || h == "localhost" {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.IsLoopback() || ip.IsUnspecified()
	}
	return false
}

// relaySessionFact 是某个后端名从 relay-status 能读到的事实。
// GroupBackends 是该 group 允许的后端名数量（agents 的上界）。
type relaySessionFact struct {
	Name          string
	GroupID       string
	GroupBackends int
	Agents        int
	InRelay       bool
	HasState      bool // backend_states 里确实有这一条（Listen=false 才有意义）
	Listen        bool
	Addr          string
	Error         string
	Updated       int64
	Fresh         bool
	Reject        string
	RejectAt      int64
}

// relaySessionFacts 按后端名汇总 relay-status。多个 group 出现同名时优先
// 选“名字在 backends 里”的 group，再按 agents 多、updated 新排序；结果稳定。
func relaySessionFacts(relay *RelayState, now time.Time) map[string]relaySessionFact {
	out := map[string]relaySessionFact{}
	if relay == nil {
		return out
	}
	groups := append([]RelayGroup(nil), relay.Groups...)
	sort.SliceStable(groups, func(i, j int) bool { return groups[i].ID < groups[j].ID })
	for _, g := range groups {
		names := g.Backends
		if len(names) == 0 {
			names = g.Members // 旧状态文件只有 members；读现有字段，不造新字段。
		}
		allowed := map[string]bool{}
		for _, n := range names {
			if n = strings.TrimSpace(n); n != "" {
				allowed[n] = true
			}
		}
		for _, n := range names {
			n = strings.TrimSpace(n)
			if n == "" {
				continue
			}
			f := relaySessionFact{
				Name:          n,
				GroupID:       g.ID,
				GroupBackends: len(allowed),
				Agents:        g.Agents,
				InRelay:       true,
				Updated:       g.Updated,
			}
			if f.Updated == 0 {
				f.Updated = relay.Updated
			}
			age := now.Sub(time.Unix(f.Updated, 0))
			f.Fresh = relay.Observed && !relay.Stale && !g.Stale && f.Updated > 0 &&
				age <= relayStaleAfter && age >= -relayStaleAfter
			for _, bs := range g.BackendStates {
				if bs.Name != n {
					continue
				}
				f.HasState = true
				f.Listen = bs.Listen
				f.Addr = bs.Addr
				f.Error = bs.Error
				if bs.Reject != "" && bs.RejectAt >= f.RejectAt {
					f.Reject, f.RejectAt = bs.Reject, bs.RejectAt
				}
			}
			if g.RejectName == n && g.Reject != "" && g.RejectAt >= f.RejectAt {
				f.Reject, f.RejectAt = g.Reject, g.RejectAt
			}
			// 同名多 group：保留更强的证据（更多 agents > 更新），
			// 监听/拒绝等展示字段不因择一而丢失。
			if prev, ok := out[n]; ok {
				keep := prev
				if f.Agents > keep.Agents || (f.Agents == keep.Agents && f.Updated > keep.Updated) {
					keep = f
				}
				keep.Listen = keep.Listen || f.Listen || prev.Listen
				if keep.Addr == "" {
					keep.Addr = f.Addr
				}
				if keep.Reject == "" && f.Reject != "" {
					keep.Reject, keep.RejectAt = f.Reject, f.RejectAt
				}
				out[n] = keep
				continue
			}
			out[n] = f
		}
	}
	return out
}

// applyRelaySessionFact 把 relay 事实画到卡片上，不发起任何网络请求。
// 它只覆盖“在线/新鲜度”字段；策略、租约、roots 等元数据由调用方保留。
func applyRelaySessionFact(card *Backend, f relaySessionFact, now time.Time) {
	if card == nil {
		return
	}
	card.OK = false
	card.Online = false
	card.OnlineSource = "relay_view"
	card.ProbeOK = false
	card.HealthPending = false
	card.LatencyMS = 0
	card.ProbeTS = 0
	card.Fresh = false
	if f.Listen && f.Addr != "" && card.URL == "" {
		card.URL = "http://" + f.Addr
	}
	if f.Reject != "" {
		card.RelayReject = f.Reject
		card.RelayRejectAt = f.RejectAt
	}
	if f.Updated > 0 {
		card.LastSeenAt = f.Updated
		if age := now.Unix() - f.Updated; age > 0 {
			card.OfflineForS = age
		}
	}
	card.Stale = !f.Fresh
	switch {
	case f.HasState && !f.Listen:
		// relay 自己报了这个后端端口没在监听：这是比 agents 更强的失败事实。
		card.State = "bind_failed"
		card.StateText = "relay 后端端口未监听"
		if f.Error != "" {
			card.StateText += "：" + f.Error
		}
	case !f.Fresh:
		card.State = "unknown"
		card.StateText = "relay-status 陈旧/未上报：在线态 UNKNOWN（last_seen 不可信，不报 0）"
		card.HealthPending = true
	case !f.InRelay:
		card.State = "unregistered"
		card.StateText = "relay 未登记该后端（未注册）"
	case f.Agents <= 0:
		card.State = "unregistered"
		card.StateText = "relay 无已注册执行端（agents=0），端口监听不等于在线"
	case f.GroupBackends > 0 && f.Agents >= f.GroupBackends:
		// 每个后端名最多一个 agent；agents 达到允许名数 => 每个都已注册。
		card.State = "online"
		card.StateText = ""
		card.OK = true
		card.Online = true
		card.ProbeOK = false
	default:
		card.State = "unknown"
		card.StateText = fmt.Sprintf(
			"relay agents=%d/%d：缺逐 agent 归属/代次/last_seen，在线态 UNKNOWN（不按端口 200 猜在线）",
			f.Agents, f.GroupBackends)
		card.HealthPending = true
	}
}
