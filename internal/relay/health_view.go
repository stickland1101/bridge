package relay

// Relay 视图健康源（P1 的 relay_view 源）。
//
// 一次 relay 层 503 只影响它点名的那一个后端：本文件把 503 映射成"该后端
// relay_view 源的一条失效观察"，不碰其他后端。dash 侧据此标待确认，
// 不会把一次空载 503 扩散成全部后端红。

import "time"

// BackendHealthView 是一条 relay_view 观察（发版/渲染层可读的纯值）。
type BackendHealthView struct {
	Backend    string
	Generation uint64
	Sequence   uint64
	OK         bool
	At         time.Time
	StatusCode int
	Failure    string
}

// HealthViewFromBackendStatus 从 relay 上报的后端端口状态生成一条观察。
func HealthViewFromBackendStatus(s BackendStatus, seq uint64, now time.Time) BackendHealthView {
	if now.IsZero() {
		now = time.Now()
	}
	if seq == 0 {
		if s.FailedAt > s.RejectAt {
			seq = uint64(s.FailedAt)
		} else {
			seq = uint64(s.RejectAt)
		}
	}
	return BackendHealthView{
		Backend:    s.Name,
		Generation: 0,
		Sequence:   seq,
		OK:         s.Listen,
		At:         now,
	}
}

// HealthViewFrom503 把一次 relay 503 映射成单个后端的失效观察。
// 只返回一条记录，没有"全部后端"分支——这是不全红的保证。
func HealthViewFrom503(backend string, seq uint64, now time.Time) BackendHealthView {
	if now.IsZero() {
		now = time.Now()
	}
	return BackendHealthView{
		Backend:    backend,
		Generation: 0,
		Sequence:   seq,
		OK:         false,
		At:         now,
		StatusCode: 503,
		Failure:    "http 503",
	}
}

// HealthViewStore 保存每后端最近一条 relay_view 观察。
type HealthViewStore struct {
	byBackend map[string]BackendHealthView
}

// Observe 写入一条观察；同一后端旧序号迟到丢弃。
func (s *HealthViewStore) Observe(v BackendHealthView) bool {
	if s == nil || v.Backend == "" {
		return false
	}
	if s.byBackend == nil {
		s.byBackend = make(map[string]BackendHealthView)
	}
	if old, ok := s.byBackend[v.Backend]; ok && v.Sequence <= old.Sequence {
		return false // 旧 relay 视图迟到：不回退
	}
	s.byBackend[v.Backend] = v
	return true
}

// Get 取某后端最近一条 relay_view 观察。
func (s *HealthViewStore) Get(backend string) (BackendHealthView, bool) {
	if s == nil {
		return BackendHealthView{}, false
	}
	v, ok := s.byBackend[backend]
	return v, ok
}

// Len 返回已记录后端数。
func (s *HealthViewStore) Len() int {
	if s == nil {
		return 0
	}
	return len(s.byBackend)
}
