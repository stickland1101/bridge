package dash

// Unified DB readers for dash data sources (components, leases, sessions,
// events, lane_queue). Reads are explicit (BridgeDBPath + BRIDGE_DB_READ),
// passive-SQLite safe, and treat missing/never-observed data as no_data rather
// than a synthetic zero.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/lanequeue"
	"github.com/stickland1101/bridge/internal/sched"
	sessionlog "github.com/stickland1101/bridge/internal/session"
)

type unifiedDomainObs struct {
	enabled   bool
	observed  bool
	updatedAt int64
	rowCount  int
	revision  int64
	detail    string
	err       error
}

func (o *unifiedDomainObs) fail(err error) {
	if err == nil {
		return
	}
	o.err = err
	o.observed = false
}

type unifiedDashSources struct {
	active bool
	path   string

	components unifiedDomainObs
	backends   []Backend
	compMeta   []DashComponentMeta

	leases      unifiedDomainObs
	schedLeases []sched.Lease
	colabLeases []sched.ColabLease

	sessions     unifiedDomainObs
	events       unifiedDomainObs
	sessionRows  []sessionlog.Session
	sessionEvs   []sessionlog.Event
	sessionReady bool

	laneQueue         unifiedDomainObs
	laneQueueView     *lanequeue.View
	laneQueueFromDual bool
}

// DashComponentMeta is kept for diagnostics without exposing DB metadata.
type DashComponentMeta struct {
	BackendID string
	State     string
}

func (c *Collector) unifiedEnabled(domain string) bool {
	if strings.TrimSpace(c.cfg.BridgeDBPath) == "" {
		return false
	}
	cutover := c.dashDBReadCutoverEnabled()
	if strings.TrimSpace(c.cfg.BridgeDBSocket) != "" && !c.cfg.LegacySQLiteReads && !cutover {
		return false
	}
	list := strings.TrimSpace(os.Getenv(bridgedb.ReadEnv))
	if list != "" {
		return bridgedb.ReadEnabledFor(list, domain)
	}
	// The four dash collection domains require either the existing explicit
	// BRIDGE_DB_READ allowlist or the new approved cutover switch. Never let a
	// bare -bridge-db path silently flip the read side; lane_queue keeps its
	// historical path-only behavior.
	if isDashDBReadDomain(domain) {
		return cutover
	}
	return bridgedb.ReadEnabledFor(list, domain)
}

func (c *Collector) loadUnifiedDashSources(ctx context.Context) *unifiedDashSources {
	out := &unifiedDashSources{path: c.cfg.BridgeDBPath}
	out.components.enabled = c.unifiedEnabled("components")
	out.leases.enabled = c.unifiedEnabled("leases")
	out.sessions.enabled = c.unifiedEnabled("sessions")
	out.events.enabled = c.unifiedEnabled("events")
	out.laneQueue.enabled = c.unifiedEnabled("lane_queue")
	if !out.components.enabled && !out.leases.enabled && !out.sessions.enabled && !out.events.enabled && !out.laneQueue.enabled {
		return out
	}
	out.active = true
	now := time.Now().Unix()
	_ = now

	if fi, err := os.Stat(out.path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// Never observed: no_data, not zero and not an error.
			return out
		}
		for _, d := range []*unifiedDomainObs{&out.components, &out.leases, &out.sessions, &out.events, &out.laneQueue} {
			if d.enabled {
				d.fail(err)
			}
		}
		return out
	} else if fi.Size() == 0 {
		// An empty placeholder is an uninitialized DB, not an observed
		// empty set: keep no_data instead of surfacing a schema error.
		return out
	}
	var store *bridgedb.Store
	var err error
	if c.cfg.LegacySQLiteReads {
		store, err = bridgedb.Open(ctx, bridgedb.Options{
			Path: out.path, Role: "dash", ReadOnly: true, NoRegister: true,
		})
	} else if c.dashDBReadCutoverEnabled() {
		// The approved cutover is a real read path, not shadow-only: it must
		// open without the legacy live-WAL opt-in. The passive immutable
		// handle never creates or touches -wal/-shm in the state tree; a
		// missing/unobserved watermark stays no_data instead of zero.
		store, err = bridgedb.OpenPassiveReadOnly(ctx, out.path)
	} else {
		for _, d := range []*unifiedDomainObs{&out.components, &out.leases, &out.sessions, &out.events, &out.laneQueue} {
			if d.enabled {
				d.fail(errLiveSQLite)
			}
		}
		return out
	}
	if err != nil {
		for _, d := range []*unifiedDomainObs{&out.components, &out.leases, &out.sessions, &out.events, &out.laneQueue} {
			if d.enabled {
				d.fail(err)
			}
		}
		return out
	}
	defer store.Close()

	if out.components.enabled {
		rows, obs, err := store.ListDashComponents(ctx)
		if err != nil {
			out.components.fail(err)
		} else {
			setDomainWatermark(&out.components, obs, len(rows))
			out.backends = make([]Backend, 0, len(rows))
			for _, r := range rows {
				out.backends = append(out.backends, backendFromComponent(r))
				out.compMeta = append(out.compMeta, DashComponentMeta{BackendID: r.BackendID, State: r.State})
			}
		}
	}

	if out.leases.enabled {
		rows, obs, err := store.ListDashLeases(ctx)
		if err != nil {
			out.leases.fail(err)
		} else {
			setDomainWatermark(&out.leases, obs, len(rows))
			out.schedLeases = make([]sched.Lease, 0, len(rows))
			out.colabLeases = make([]sched.ColabLease, 0)
			for _, r := range rows {
				l, cl := leaseFromDashLease(r)
				out.schedLeases = append(out.schedLeases, l)
				if cl != nil {
					out.colabLeases = append(out.colabLeases, *cl)
				}
			}
		}
	}

	if out.sessions.enabled {
		rows, obs, err := store.ListDashSessions(ctx)
		if err != nil {
			out.sessions.fail(err)
		} else {
			setDomainWatermark(&out.sessions, obs, len(rows))
			out.sessionRows = make([]sessionlog.Session, 0, len(rows))
			for _, r := range rows {
				out.sessionRows = append(out.sessionRows, sessionFromDashSession(r))
			}
		}
	}

	if out.events.enabled {
		lim := 5000
		rows, err := store.QueryDashEvents(ctx, "", lim)
		if err != nil {
			out.events.fail(err)
		} else {
			obs, oerr := store.ReadSourceObservation(ctx, bridgedb.SourceDashEvents)
			if oerr != nil && !errors.Is(oerr, bridgedb.ErrNotFound) {
				out.events.fail(oerr)
			} else {
				if oerr == nil {
					setDomainWatermark(&out.events, obs, obs.RowCount)
				}
				if len(rows) > 0 && !out.events.observed {
					out.events.observed = true
				}
				out.sessionEvs = make([]sessionlog.Event, 0)
				seen := map[string]bool{}
				for _, ev := range rows {
					se, ok := sessionEventFromRow(ev)
					if !ok {
						continue
					}
					key := se.ID + "|" + se.Kind + "|" + formatI64(se.TS) + "|" + formatI64(int64(se.MS))
					if seen[key] {
						continue
					}
					seen[key] = true
					out.sessionEvs = append(out.sessionEvs, se)
				}
				sort.SliceStable(out.sessionEvs, func(i, j int) bool {
					if out.sessionEvs[i].TS != out.sessionEvs[j].TS {
						return out.sessionEvs[i].TS < out.sessionEvs[j].TS
					}
					return out.sessionEvs[i].ID < out.sessionEvs[j].ID
				})
				if out.events.detail == "" {
					if out.events.observed {
						out.events.detail = "events=" + formatI64(int64(len(out.sessionEvs)))
					} else {
						out.events.detail = "未观测"
					}
				}
			}
		}
	}
	out.sessionReady = (out.sessions.enabled || out.events.enabled) &&
		out.sessions.err == nil && out.events.err == nil

	if out.laneQueue.enabled {
		obs, oerr := store.ReadSourceObservation(ctx, "lane_queue")
		if oerr != nil && !errors.Is(oerr, bridgedb.ErrNotFound) {
			out.laneQueue.fail(oerr)
		} else {
			if oerr == nil {
				setDomainWatermark(&out.laneQueue, obs, obs.RowCount)
			}
			view, err := lanequeue.UnifiedViewFromStore(ctx, store, 100, 0, false)
			if err != nil {
				out.laneQueue.fail(err)
			} else {
				if view.Stats.Total > 0 {
					out.laneQueue.observed = true
				}
				if out.laneQueue.observed {
					out.laneQueueView = view
					out.laneQueueFromDual = true
					if out.laneQueue.detail == "" {
						out.laneQueue.detail = "tickets=" + formatI64(int64(view.Stats.Total))
					}
				}
			}
		}
	}
	return out
}

func setDomainWatermark(d *unifiedDomainObs, obs bridgedb.SourceObservation, rows int) {
	if obs.Source == "" && obs.Revision == 0 && obs.ObservedAtMS == 0 {
		// ReadSourceObservation found no watermark: this domain was never
		// observed. That is no_data, never an observed empty set (row=0).
		d.observed = false
		d.updatedAt = 0
		d.rowCount = 0
		d.revision = 0
		d.detail = "未观测"
		return
	}
	d.observed = true
	d.updatedAt = obs.ObservedAtMS / 1000
	d.rowCount = obs.RowCount
	d.revision = obs.Revision
	if obs.Revision == 0 {
		d.rowCount = rows
		d.updatedAt = 0
	}
	// 水位 row_count 是采集快照时的行数；共享表（backends/leases/events）
	// 还有原生写入方，读侧实际行数可能已经不同。对账口径必须两个都给出，
	// 不能只显示水位数字让接口看起来与实际表一致。
	d.detail = "rows=" + formatI64(int64(rows))
	if d.rowCount != rows {
		d.detail += " obs_rows=" + formatI64(int64(d.rowCount))
	}
}

func formatI64(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [24]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func metadataMap(raw string) map[string]any {
	m := map[string]any{}
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &m)
	}
	return m
}

func metaString(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func metaInt64(m map[string]any, key string) int64 {
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}

func metaBool(m map[string]any, key string) bool {
	if v, ok := m[key].(bool); ok {
		return v
	}
	return false
}

func metaHasNumber(m map[string]any, key string) bool {
	_, ok := m[key].(float64)
	return ok
}

// componentHealth reads the collector-stamped health fact from component
// metadata. Rows written before health collection (state=active, no
// health_state) are unknown, not online: configuration is not health. An
// online fact older than the provider freshness window is stale-unknown at
// read time too, so a dead collector cannot keep cards online forever.
func componentHealth(r bridgedb.DashComponent, m map[string]any, nowS int64) string {
	switch metaString(m, "health_state") {
	case "online":
		observed := metaInt64(m, "health_observed_at")
		if observed <= 0 || nowS-observed > int64(providerStatusStaleAfter/time.Second) {
			return "unknown"
		}
		return "online"
	case "offline":
		return "offline"
	default:
		return "unknown"
	}
}

func backendFromComponent(r bridgedb.DashComponent) Backend {
	return backendFromComponentAt(r, time.Now().Unix())
}

func backendFromComponentAt(r bridgedb.DashComponent, nowS int64) Backend {
	m := metadataMap(r.MetadataJSON)
	health := componentHealth(r, m, nowS)
	b := Backend{
		Name:        r.Name,
		URL:         r.URL,
		Local:       r.Kind == "local" || metaBool(m, "local"),
		RuntimeKind: metaString(m, "runtime_kind"),
		Provider:    metaString(m, "provider"),
		OK:          health == "online",
		Online:      health == "online",
		State:       health,
		Priority:    r.Priority,
		MaxSessions: r.MaxSessions,
		Sessions:    metaInt64(m, "sessions"),
		// components 快照只有 metadata 里显式带 sessions/free_sessions
		// 才代表观测值；缺字段时不能把默认 0 当真实会话数。
		SessionsObserved: metaHasNumber(m, "sessions") ||
			(metaHasNumber(m, "free_sessions") && r.MaxSessions > 0),
		MaxJobs:   int(metaInt64(m, "max_jobs")),
		LatencyMS: metaInt64(m, "latency_ms"),
		Active:    metaInt64(m, "active"),
		Note:      metaString(m, "note"),
		// DB rows are not a fresh probe; only a current health fact is.
		Fresh:         health != "unknown",
		HealthPending: health == "unknown",
		OnlineSource:  metaString(m, "health_source"),
	}
	if b.RuntimeKind == "" {
		switch r.Kind {
		case "resident", "leased":
			b.RuntimeKind = r.Kind
		}
	}
	if health != "online" {
		b.OnlineSource = ""
	}
	if health == "unknown" {
		b.StateText = "健康未知（DB 无 provider-status 健康事实）"
	}
	return b
}

func leaseFromDashLease(r bridgedb.DashLease) (sched.Lease, *sched.ColabLease) {
	m := metadataMap(r.MetadataJSON)
	l := sched.Lease{
		Key:         r.LeaseID,
		Agent:       metaString(m, "agent"),
		Backend:     r.Backend,
		Mode:        metaString(m, "mode"),
		PID:         int(metaInt64(m, "pid")),
		StartTicks:  uint64(metaInt64(m, "start_ticks")),
		AdapterPID:  int(metaInt64(m, "adapter_pid")),
		CreatedAt:   r.RequestedAt,
		HeartbeatAt: r.HeartbeatAt,
		EstLocalMB:  metaInt64(m, "est_local_mb"),
		EstRemoteMB: metaInt64(m, "est_remote_mb"),
	}
	if raw, ok := m["lease"]; ok {
		if b, err := json.Marshal(raw); err == nil {
			var embedded sched.Lease
			if json.Unmarshal(b, &embedded) == nil {
				// Never expose resume/session credentials read back from the DB.
				embedded.SessionID = ""
				embedded.ResumeToken = ""
				if embedded.Key == "" {
					embedded.Key = r.LeaseID
				}
				if embedded.Backend == "" {
					embedded.Backend = r.Backend
				}
				if embedded.CreatedAt == 0 {
					embedded.CreatedAt = r.RequestedAt
				}
				if embedded.HeartbeatAt == 0 {
					embedded.HeartbeatAt = r.HeartbeatAt
				}
				l = embedded
			}
		}
	} else {
		if l.Mode == "" {
			if r.Kind == "resident" || r.Kind == "leased" {
				l.Mode = "local"
			} else {
				l.Mode = "remote"
			}
		}
		if l.CreatedAt == 0 {
			l.CreatedAt = r.ActiveAt
		}
		if l.CreatedAt == 0 {
			l.CreatedAt = r.UpdatedAt
		}
	}
	if l.HeartbeatAt == 0 {
		l.HeartbeatAt = r.UpdatedAt
	}
	if r.Kind != "colab" && r.Kind != "kaggle" && r.Kind != "modelscope" && r.Kind != "leased" {
		return l, nil
	}
	cl := &sched.ColabLease{
		Backend:    r.Backend,
		Account:    r.Account,
		Kind:       r.Kind,
		ID:         r.LeaseID,
		Status:     r.State,
		Role:       r.Role,
		Relay:      r.RelayGroup,
		Endpoint:   r.Endpoint,
		ExpiresAt:  r.ExpiresAt,
		Started:    r.ActiveAt,
		Updated:    r.UpdatedAt,
		Generation: r.Generation,
	}
	if raw, ok := m["colab"]; ok {
		if b, err := json.Marshal(raw); err == nil {
			var embedded sched.ColabLease
			if json.Unmarshal(b, &embedded) == nil {
				if embedded.ID == "" {
					embedded.ID = cl.ID
				}
				if embedded.Backend == "" {
					embedded.Backend = cl.Backend
				}
				if embedded.Kind == "" {
					embedded.Kind = cl.Kind
				}
				if embedded.Status == "" {
					embedded.Status = cl.Status
				}
				cl = &embedded
			}
		}
	}
	return l, cl
}

func sessionFromDashSession(r bridgedb.DashSession) sessionlog.Session {
	meta := metadataMap(r.MetadataJSON)
	if raw, ok := meta["session"]; ok {
		if b, err := json.Marshal(raw); err == nil {
			var embedded sessionlog.Session
			if json.Unmarshal(b, &embedded) == nil {
				if embedded.ID == "" {
					embedded.ID = r.SessionID
				}
				return embedded
			}
		}
	}
	s := sessionlog.Session{
		ID:         r.SessionID,
		Start:      r.StartedAt,
		End:        r.EndedAt,
		LastActive: r.HeartbeatAt,
		Backend:    r.Backend,
		Code:       r.ExitCode,
		State:      r.State,
		SID:        r.SessionID,
		Reason:     r.Reason,
		Events:     []sessionlog.Event{},
	}
	switch r.State {
	case "ended":
		if r.ExitCode == 0 {
			s.State = "success"
		} else {
			s.State = "failed"
			s.Fail = true
		}
	case "active", "starting", "draining":
		s.State = "running"
	case "lost":
		s.State = "lost"
		s.Fail = true
	}
	if s.LastActive == 0 {
		s.LastActive = s.Start
	}
	if s.End > s.Start {
		s.DurationS = s.End - s.Start
	}
	return s
}

func knownSessionKind(k string) bool {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "start", "route", "connect", "retry", "resume", "disconnect",
		"fallback", "heartbeat", "place", "migrate", "end":
		return true
	}
	return false
}

func sessionEventFromRow(ev bridgedb.Event) (sessionlog.Event, bool) {
	var se sessionlog.Event
	payloadSessionlog := false
	if strings.TrimSpace(ev.PayloadJSON) != "" {
		if err := json.Unmarshal([]byte(ev.PayloadJSON), &se); err == nil {
			payloadSessionlog = strings.TrimSpace(se.Kind) != ""
		}
	}
	kind := strings.ToLower(strings.TrimSpace(se.Kind))
	if kind == "" {
		k := strings.ToLower(strings.TrimSpace(ev.Kind))
		for _, p := range []string{"sessionlog.", "session.", "session_"} {
			if strings.HasPrefix(k, p) {
				kind = strings.TrimPrefix(k, p)
				break
			}
		}
		if knownSessionKind(k) {
			kind = k
		}
	}
	if !knownSessionKind(kind) {
		return sessionlog.Event{}, false
	}
	// sessionlog 的状态机按大写常量（START/END/...）比较；这里只做
	// 大小写归一，不能把已结束事件降成 unknown 而让会话一直算 running。
	se.Kind = strings.ToUpper(kind)
	if se.TS == 0 {
		se.TS = ev.OccurredAt / 1000
	}
	if se.ID == "" {
		se.ID = ev.SessionID
	}
	if se.ID == "" {
		se.ID = ev.Trace
	}
	if se.ID == "" {
		se.ID = ev.EventID
	}
	if se.Backend == "" {
		se.Backend = ev.Backend
	}
	// sessionlog payload 的 SID 是逻辑会话 id（shim START 等事件可能为空，
	// 读侧要按 trace 与 ACP CONNECT 归并）；行 SessionID 存的是事件 ID，
	// 回填成 SID 会把同一条逻辑会话拆成两条。只有异构事件（无 sessionlog
	// payload）才用行级 SID 兜底。
	if se.SID == "" && !payloadSessionlog {
		se.SID = ev.SessionID
	}
	if se.Trace == "" {
		se.Trace = ev.Trace
	}
	return se, true
}
