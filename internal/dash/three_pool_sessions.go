package dash

import (
	"bufio"
	"encoding/json"
	"math"
	"os"
	"sort"
	"strings"
	"time"

	sessionlog "github.com/stickland1101/bridge/internal/session"
)

const metricWindow = 24 * time.Hour

type sessionMetric struct {
	Samples   int
	Minutes   float64
	Completed int
	Ended     int
	Starts    []float64
	LossMin   float64
}

type sessionEvents struct {
	id     string
	events []sessionlog.Event
}

// loadSessionMetrics computes the 24h values from the raw lifecycle log. A
// session is counted when it overlaps the window, including sessions started
// before the cutoff and still running inside it.
//
// 口径（EffectiveMinutes）：按 session ID 分组、每会话至多一个开区间
// （connected 指针串行化 CONNECT/RESUME→DISCONNECT/END），区间求和后跨
// 会话相加——含迁移间隙与空闲连接时间，是「会话连接分钟」而非墙钟并集。
// MIGRATE 事件本身不关区间、不重置 connected，其后的 CONNECT/RESUME 在
// connected!=nil 时被忽略（见 measureSession），故无 DISCONNECT 的迁移
// 不会双计、也不会多算一个 Starts 样本；有 DISCONNECT 的迁移则把迁移
// 间隙计入 LossMin 而非 Minutes。开区间计到 now，区间起点以 cutoff 截断。
func loadSessionMetrics(path string, now time.Time) map[string]sessionMetric {
	return loadSessionMetricsKnown(path, now, nil)
}

// loadSessionMetricsKnown 同 loadSessionMetrics，但额外接受 discovery 的
// provider 键：backend 名先按已知键做最长前缀匹配（带分隔边界），命中
// 不了才回落到 legacy 前缀表。known 为空时行为与旧版完全一致。
func loadSessionMetricsKnown(path string, now time.Time, known []string) map[string]sessionMetric {
	groups := map[string][]sessionlog.Event{}
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 2<<20)
	for sc.Scan() {
		var e sessionlog.Event
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.ID != "" {
			groups[e.ID] = append(groups[e.ID], e)
		}
	}
	cutoff := float64(now.Add(-metricWindow).Unix())
	out := map[string]sessionMetric{}
	for _, events := range groups {
		if m, source, ok := measureSessionKnown(events, cutoff, float64(now.Unix()), known); ok {
			cur := out[source]
			cur.Samples += m.Samples
			cur.Minutes += m.Minutes
			cur.Completed += m.Completed
			cur.Ended += m.Ended
			cur.Starts = append(cur.Starts, m.Starts...)
			cur.LossMin += m.LossMin
			out[source] = cur
		}
	}
	return out
}

func measureSession(events []sessionlog.Event, cutoff, now float64) (sessionMetric, string, bool) {
	return measureSessionKnown(events, cutoff, now, nil)
}

func measureSessionKnown(events []sessionlog.Event, cutoff, now float64, known []string) (sessionMetric, string, bool) {
	if len(events) == 0 {
		return sessionMetric{}, "", false
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].TS < events[j].TS })
	start := events[0].TS
	backend := ""
	for _, e := range events {
		if e.Kind == sessionlog.KindStart && e.TS < start {
			start = e.TS
		}
		if e.Backend != "" {
			backend = e.Backend
		}
	}
	end := now
	for _, e := range events {
		if e.Kind == sessionlog.KindEnd && float64(e.TS) > 0 {
			end = float64(e.TS)
		}
	}
	if end < cutoff {
		return sessionMetric{}, "", false
	}
	source := sourceForBackendKnown(backend, known)
	if source == "" {
		return sessionMetric{}, "", false
	}
	m := sessionMetric{Samples: 1}
	var connected, interrupted *float64
	var startTS float64 = float64(start)
	for _, e := range events {
		t := eventSeconds(e, startTS)
		switch e.Kind {
		case sessionlog.KindStart:
			if startTS == 0 {
				startTS = t
			}
		case sessionlog.KindConnect, sessionlog.KindResume:
			if connected == nil {
				v := math.Max(t, cutoff)
				connected = &v
				if interrupted != nil {
					m.LossMin += math.Max(0, t-*interrupted) / 60
					interrupted = nil
				}
				if t >= cutoff && t-startTS >= 0 {
					m.Starts = append(m.Starts, t-startTS)
				}
			}
		case sessionlog.KindDisconnect:
			if connected != nil {
				m.Minutes += math.Max(0, t-*connected) / 60
				connected = nil
			}
			if t >= cutoff {
				v := t
				interrupted = &v
			}
		case sessionlog.KindEnd:
			if connected != nil {
				m.Minutes += math.Max(0, t-*connected) / 60
				connected = nil
			}
			if interrupted != nil {
				m.LossMin += math.Max(0, t-*interrupted) / 60
				interrupted = nil
			}
			m.Ended++
			if !e.Fail && e.Code == 0 {
				m.Completed++
			}
		}
	}
	if connected != nil {
		m.Minutes += math.Max(0, now-*connected) / 60
	}
	if interrupted != nil {
		m.LossMin += math.Max(0, now-*interrupted) / 60
	}
	return m, source, true
}

func eventSeconds(e sessionlog.Event, start float64) float64 {
	if e.MS > 0 {
		return start + float64(e.MS)/1000
	}
	return float64(e.TS)
}

// sourceForBackendKnown 先按 discovery 已知键匹配（最长前缀 + 分隔边界），
// 再回落 legacy 表。legacy 表只为存量会话指标保留，新 provider 走前者。
func sourceForBackendKnown(backend string, known []string) string {
	b := strings.ToLower(strings.TrimSpace(backend))
	best := ""
	for _, k := range known {
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "" {
			continue
		}
		if b == k || strings.HasPrefix(b, k+"-") || strings.HasPrefix(b, k+"_") || strings.HasPrefix(b, k+".") {
			if len(k) > len(best) {
				best = k
			}
		}
	}
	if best != "" {
		return best
	}
	return sourceForBackend(backend)
}

func sourceForBackend(backend string) string {
	b := strings.ToLower(strings.TrimSpace(backend))
	switch {
	case strings.HasPrefix(b, "colab"):
		return "colab"
	case strings.HasPrefix(b, "kaggle"):
		return "kaggle"
	case strings.Contains(b, "modelscope-cn"), strings.HasPrefix(b, "ms-cn"):
		return "modelscope-cn"
	case strings.Contains(b, "modelscope-ai"), strings.HasPrefix(b, "ms-ai"):
		return "modelscope-ai"
	case strings.HasPrefix(b, "modelscope"), strings.HasPrefix(b, "ms-"):
		return "modelscope-cn"
	default:
		return ""
	}
}
