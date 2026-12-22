package dash

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// DB read shadow compares the current legacy overview calculation against a
// read-only view of the unified bridge.db dash collection tables. The compare
// itself is observe-only; Applied reports whether the separately gated read
// switch is active and must be backed by a persistent marker (see
// db_read_applied.go). A missing/unattributed observation is UNKNOWN, never a
// synthetic zero or a PASS.
const (
	DBReadShadowStatusMatch   = "match"
	DBReadShadowStatusDiff    = "diff"
	DBReadShadowStatusStale   = "stale"
	DBReadShadowStatusUnknown = "UNKNOWN"

	DBReadShadowObservationStart   = "2026-12-21"
	DBReadShadowMinObservationDays = 7
	DBReadShadowReviewDate         = "2026-12-28"
	DBReadShadowLegacyRetireDate   = "2027-01-04"

	// Align freshness with supplyread.DefaultRelayMaxAgeMS: data older than
	// this cannot be counted as fresh for shadow exit.
	DBReadShadowFreshnessMaxAgeS int64 = 300

	DBReadShadowLegacySource = "legacy_json_probe"
	DBReadShadowDBSource     = "bridge.db"
)

// DBReadShadowMetric is one same-input legacy-vs-DB comparison. NIL values
// mean the source did not observe the metric; they must never be coerced to 0.
type DBReadShadowMetric struct {
	Legacy *int64 `json:"legacy"`
	DB     *int64 `json:"db"`
	Delta  *int64 `json:"delta,omitempty"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// DBReadShadowSourceFreshness is the per-source freshness envelope derived from
// source_observations. Missing/unobserved is UNKNOWN, observed-empty is ok.
type DBReadShadowSourceFreshness struct {
	Source       string `json:"source"`
	Status       string `json:"status"`
	ObservedAtMS *int64 `json:"observed_at_ms,omitempty"`
	AgeS         *int64 `json:"age_s,omitempty"`
	RowCount     *int64 `json:"row_count,omitempty"`
	Revision     *int64 `json:"revision,omitempty"`
}

type DBReadShadowFreshness struct {
	Status  string                        `json:"status"`
	MaxAgeS *int64                        `json:"max_age_s,omitempty"`
	Sources []DBReadShadowSourceFreshness `json:"sources"`
}

type DBReadShadowPool struct {
	Pool      string                        `json:"pool"`
	Label     string                        `json:"label"`
	Status    string                        `json:"status"`
	Metrics   map[string]DBReadShadowMetric `json:"metrics"`
	Freshness DBReadShadowFreshness         `json:"freshness"`
}

type DBReadShadowReport struct {
	Applied            bool                  `json:"applied"`
	AppliedReason      string                `json:"applied_reason,omitempty"`
	ReadOnly           bool                  `json:"read_only"`
	Status             string                `json:"status"`
	GeneratedAtMS      int64                 `json:"generated_at_ms"`
	LegacySource       string                `json:"legacy_source"`
	DBSource           string                `json:"db_source"`
	DBPath             string                `json:"db_path,omitempty"`
	ObservationStart   string                `json:"observation_start"`
	MinObservationDays int                   `json:"min_observation_days"`
	ReviewDate         string                `json:"review_date"`
	LegacyRetireDate   string                `json:"legacy_retire_date"`
	ExitCriteria       []string              `json:"exit_criteria"`
	Pools              []DBReadShadowPool    `json:"pools"`
	Freshness          DBReadShadowFreshness `json:"freshness"`
	Error              string                `json:"error,omitempty"`
}

func dbReadShadowExitCriteria() []string {
	return []string{
		"观察期至少 7 天（2026-12-21 至 2026-12-28）；观察期内 applied=false，显式切流后 applied=true 且必须有持久 marker",
		"colab/kaggle/常驻(local) 三池同输入对照连续全量 match，且 components/sessions/leases/events 新鲜度均 ok（<=300s）",
		"不得存在因缺失数据导致的 UNKNOWN 被当作 0 或 PASS；任一 UNKNOWN/diff 必须归因清零",
		"满足后另起变更显式审批并接线读开关才允许切流；2026-12-28 未达标则删除 shadow 读路径",
		"切流后观察无回归，legacy JSON+探活概览读取路径拆旧日期不晚于 2027-01-04",
	}
}

func isShadowPool(pool string) bool {
	switch pool {
	case OverviewPoolColab, OverviewPoolKaggle, OverviewPoolLocal:
		return true
	}
	return false
}

func shadowPoolLabel(pool string) string {
	if label := overviewPoolLabels[pool]; label != "" {
		return label
	}
	return pool
}

func copyInt64Ptr(v *int64) *int64 {
	if v == nil {
		return nil
	}
	n := *v
	return &n
}

func observedWatermark(obs bridgedb.SourceObservation) bool {
	return obs.Revision > 0 && obs.ObservedAtMS > 0
}

func shadowSourceFreshness(source string, obs bridgedb.SourceObservation, observed bool, nowMS int64) DBReadShadowSourceFreshness {
	out := DBReadShadowSourceFreshness{Source: source, Status: DBReadShadowStatusUnknown}
	if !observed {
		return out
	}
	at := obs.ObservedAtMS
	age := (nowMS - at) / 1000
	if age < 0 {
		age = 0
	}
	rows := int64(obs.RowCount)
	rev := obs.Revision
	out.ObservedAtMS = &at
	out.AgeS = &age
	out.RowCount = &rows
	out.Revision = &rev
	out.Status = "ok"
	if age > DBReadShadowFreshnessMaxAgeS {
		out.Status = DBReadShadowStatusStale
	}
	return out
}

func shadowFreshness(sources []DBReadShadowSourceFreshness) DBReadShadowFreshness {
	out := DBReadShadowFreshness{Sources: append([]DBReadShadowSourceFreshness{}, sources...), Status: DBReadShadowStatusUnknown}
	if len(sources) > 0 {
		out.Status = "ok"
	}
	hasUnknown, hasStale := false, false
	for _, s := range sources {
		if s.Status == DBReadShadowStatusUnknown {
			hasUnknown = true
		}
		if s.Status == DBReadShadowStatusStale {
			hasStale = true
		}
		if s.AgeS != nil && (out.MaxAgeS == nil || *s.AgeS > *out.MaxAgeS) {
			age := *s.AgeS
			out.MaxAgeS = &age
		}
	}
	switch {
	case hasUnknown:
		out.Status = DBReadShadowStatusUnknown
	case hasStale:
		out.Status = DBReadShadowStatusStale
	}
	return out
}

func makeShadowMetric(legacy, db *int64, detail string) DBReadShadowMetric {
	m := DBReadShadowMetric{Legacy: copyInt64Ptr(legacy), DB: copyInt64Ptr(db)}
	switch {
	case legacy == nil || db == nil:
		m.Status = DBReadShadowStatusUnknown
		if m.Detail == "" {
			m.Detail = detail
		}
		if m.Detail == "" {
			if legacy == nil {
				m.Detail = "legacy metric unavailable"
			} else {
				m.Detail = "db metric unobserved"
			}
		}
	case *legacy == *db:
		m.Status = DBReadShadowStatusMatch
	default:
		d := *legacy - *db
		m.Delta = &d
		m.Status = DBReadShadowStatusDiff
	}
	return m
}

func aggregateShadowPoolStatus(metrics map[string]DBReadShadowMetric) string {
	if len(metrics) == 0 {
		return DBReadShadowStatusUnknown
	}
	hasUnknown := false
	for _, m := range metrics {
		if m.Status == DBReadShadowStatusDiff {
			return DBReadShadowStatusDiff
		}
		if m.Status == DBReadShadowStatusUnknown {
			hasUnknown = true
		}
	}
	if hasUnknown {
		return DBReadShadowStatusUnknown
	}
	return DBReadShadowStatusMatch
}

func dbReadShadowBaseReport(dbPath string, nowMS int64) DBReadShadowReport {
	return DBReadShadowReport{
		Applied:            false,
		ReadOnly:           true,
		Status:             DBReadShadowStatusUnknown,
		GeneratedAtMS:      nowMS,
		LegacySource:       DBReadShadowLegacySource,
		DBSource:           DBReadShadowDBSource,
		DBPath:             dbPath,
		ObservationStart:   DBReadShadowObservationStart,
		MinObservationDays: DBReadShadowMinObservationDays,
		ReviewDate:         DBReadShadowReviewDate,
		LegacyRetireDate:   DBReadShadowLegacyRetireDate,
		ExitCriteria:       dbReadShadowExitCriteria(),
	}
}

func unknownPoolsReport(dbPath string, legacy *OverviewSummary, nowMS int64, errText string) DBReadShadowReport {
	rep := dbReadShadowBaseReport(dbPath, nowMS)
	rep.Error = errText
	sources := []string{bridgedb.SourceDashComponents, bridgedb.SourceDashLeases, bridgedb.SourceDashSessions, bridgedb.SourceDashEvents}
	freshSources := make([]DBReadShadowSourceFreshness, 0, len(sources))
	for _, source := range sources {
		freshSources = append(freshSources, DBReadShadowSourceFreshness{Source: source, Status: DBReadShadowStatusUnknown})
	}
	fresh := shadowFreshness(freshSources)
	rep.Freshness = fresh
	legacyByPool := map[string]OverviewPool{}
	if legacy != nil {
		for _, p := range legacy.Pools {
			legacyByPool[p.Pool] = p
		}
	}
	for _, pool := range []string{OverviewPoolColab, OverviewPoolKaggle, OverviewPoolLocal} {
		lp, ok := legacyByPool[pool]
		var legacyTotal, legacyOnline, legacySessions *int64
		if ok {
			t, o, s := int64(lp.Total), int64(lp.Online), lp.Sessions
			legacyTotal, legacyOnline, legacySessions = &t, &o, &s
			if lp.SessionsStatus == DataSourceStatusNoData || lp.SessionsStatus == DataSourceStatusError {
				legacySessions = nil
			}
		}
		metrics := map[string]DBReadShadowMetric{
			"components_total":  makeShadowMetric(legacyTotal, nil, "db missing/unobserved"),
			"components_online": makeShadowMetric(legacyOnline, nil, "db missing/unobserved"),
			"sessions":          makeShadowMetric(legacySessions, nil, "db missing/unobserved"),
			"live_sessions":     makeShadowMetric(lp.LiveSessions, nil, "db missing/unobserved"),
		}
		if lp.LiveSessions == nil && !ok {
			metrics["live_sessions"] = makeShadowMetric(nil, nil, "legacy live session data unavailable")
		}
		rep.Pools = append(rep.Pools, DBReadShadowPool{
			Pool: pool, Label: shadowPoolLabel(pool), Status: DBReadShadowStatusUnknown,
			Metrics: metrics, Freshness: fresh,
		})
	}
	return rep
}

type dbReadShadowOptions struct {
	applied       bool
	appliedReason string
}

// shadowSessionPool attributes a DB session backend without the device-pool
// fallback used by overviewPoolOf. A backend that is neither configured nor
// recognizable by name is unattributed, not silently treated as device.
func shadowSessionPool(backend string, pools map[string]string) (string, bool) {
	if key := backendPoolKey(backend); key != "" {
		if pool := pools[key]; pool != "" {
			return pool, true
		}
	}
	name := strings.ToLower(strings.TrimSpace(backend))
	switch {
	case strings.HasPrefix(name, OverviewPoolColab):
		return OverviewPoolColab, true
	case strings.HasPrefix(name, OverviewPoolKaggle):
		return OverviewPoolKaggle, true
	case name == OverviewPoolLocal || strings.HasPrefix(name, OverviewPoolLocal):
		return OverviewPoolLocal, true
	}
	return "", false
}

// buildDBReadShadowReport keeps the historical observe-only entry point: the
// caller did not resolve the cutover switch, so applied stays false.
func buildDBReadShadowReport(ctx context.Context, dbPath string, legacy *OverviewSummary, nowMS int64) DBReadShadowReport {
	return buildDBReadShadowReportWithOptions(ctx, dbPath, legacy, nowMS, dbReadShadowOptions{})
}

func buildDBReadShadowReportWithOptions(ctx context.Context, dbPath string, legacy *OverviewSummary, nowMS int64, opts dbReadShadowOptions) DBReadShadowReport {
	rep := buildDBReadShadowReportBase(ctx, dbPath, legacy, nowMS)
	rep.Applied = opts.applied
	rep.AppliedReason = opts.appliedReason
	return rep
}

// buildDBReadShadowReportBase performs one read-only shadow comparison. It
// opens the unified DB through bridgedb's read-only handle (no migrations, no
// registration, no writes), then compares the legacy overview with the DB
// collection tables. Missing DB/schema/watermarks are UNKNOWN, never zero.
func buildDBReadShadowReportBase(ctx context.Context, dbPath string, legacy *OverviewSummary, nowMS int64) DBReadShadowReport {
	dbPath = strings.TrimSpace(dbPath)
	if dbPath == "" {
		return unknownPoolsReport(dbPath, legacy, nowMS, "db path empty")
	}
	// Use the passive immutable read-only handle: mode=ro alone can still
	// touch -shm in a live state tree; shadow must leave DB bytes untouched.
	store, err := bridgedb.OpenPassiveReadOnly(ctx, dbPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, bridgedb.ErrNotFound) {
			return unknownPoolsReport(dbPath, legacy, nowMS, "db missing/empty")
		}
		return unknownPoolsReport(dbPath, legacy, nowMS, "db passive read-only open: "+err.Error())
	}
	defer store.Close()

	components, compObs, compErr := store.ListDashComponents(ctx)
	leases, leaseObs, leaseErr := store.ListDashLeases(ctx)
	sessions, sessObs, sessErr := store.ListDashSessions(ctx)
	eventsObs, eventsErr := store.ReadSourceObservation(ctx, bridgedb.SourceDashEvents)
	if errors.Is(eventsErr, bridgedb.ErrNotFound) {
		eventsErr = nil
	}
	readErr := errors.Join(compErr, leaseErr, sessErr, eventsErr)
	if readErr != nil {
		return unknownPoolsReport(dbPath, legacy, nowMS, "db read: "+readErr.Error())
	}

	compObserved := observedWatermark(compObs)
	leaseObserved := observedWatermark(leaseObs)
	sessObserved := observedWatermark(sessObs)
	eventsObserved := observedWatermark(eventsObs)
	freshSources := []DBReadShadowSourceFreshness{
		shadowSourceFreshness(bridgedb.SourceDashComponents, compObs, compObserved, nowMS),
		shadowSourceFreshness(bridgedb.SourceDashLeases, leaseObs, leaseObserved, nowMS),
		shadowSourceFreshness(bridgedb.SourceDashSessions, sessObs, sessObserved, nowMS),
		shadowSourceFreshness(bridgedb.SourceDashEvents, eventsObs, eventsObserved, nowMS),
	}
	fresh := shadowFreshness(freshSources)

	dbBackends := make([]Backend, 0, len(components))
	for _, r := range components {
		dbBackends = append(dbBackends, backendFromComponent(r))
	}
	dbPools := backendPoolsOf(dbBackends)
	dbTotal := map[string]int64{}
	dbOnline := map[string]int64{}
	for i := range dbBackends {
		b := &dbBackends[i]
		pool := overviewPoolOf(b)
		if !isShadowPool(pool) {
			continue
		}
		dbTotal[pool]++
		if b.OK {
			dbOnline[pool]++
		}
	}
	dbLive := map[string]int64{}
	unattributedSessions := 0
	for _, r := range sessions {
		switch r.State {
		case "starting", "active", "draining":
		default:
			continue
		}
		pool, known := shadowSessionPool(r.Backend, dbPools)
		if !known {
			// A live DB session we cannot attribute to a pool makes every
			// per-pool session count potentially incomplete. Report UNKNOWN
			// instead of silently dropping the row and looking green.
			unattributedSessions++
			continue
		}
		if isShadowPool(pool) {
			dbLive[pool]++
		}
	}
	// leases is read for freshness/watermark and to ensure the DB read path
	// covers all dash domains; its per-pool lease counts are not part of the
	// legacy overview tile compare today.
	_ = leases

	legacyByPool := map[string]OverviewPool{}
	if legacy != nil {
		for _, p := range legacy.Pools {
			legacyByPool[p.Pool] = p
		}
	}
	rep := dbReadShadowBaseReport(dbPath, nowMS)
	rep.Freshness = fresh
	anyDiff, anyUnknown, anyStale := false, false, false
	if fresh.Status == DBReadShadowStatusUnknown {
		anyUnknown = true
	} else if fresh.Status == DBReadShadowStatusStale {
		anyStale = true
	}
	for _, pool := range []string{OverviewPoolColab, OverviewPoolKaggle, OverviewPoolLocal} {
		lp, hasLegacy := legacyByPool[pool]
		var legacyTotal, legacyOnline, legacySessions *int64
		if hasLegacy {
			t, o, s := int64(lp.Total), int64(lp.Online), lp.Sessions
			legacyTotal, legacyOnline, legacySessions = &t, &o, &s
			if lp.SessionsStatus == DataSourceStatusNoData || lp.SessionsStatus == DataSourceStatusError {
				legacySessions = nil
			}
		}
		var dbTotalPtr, dbOnlinePtr, dbLivePtr *int64
		if compObserved {
			t, o := dbTotal[pool], dbOnline[pool]
			dbTotalPtr, dbOnlinePtr = &t, &o
		}
		if sessObserved {
			l := dbLive[pool]
			dbLivePtr = &l
		}
		var legacyLive *int64
		if hasLegacy {
			legacyLive = copyInt64Ptr(lp.LiveSessions)
		}
		var legacySessionsDetail, liveDetail string
		if hasLegacy && legacySessions == nil {
			legacySessionsDetail = "legacy sessions source no_data/error"
		}
		if !hasLegacy {
			legacySessionsDetail = "legacy pool missing"
			liveDetail = "legacy pool missing"
		} else if legacyLive == nil {
			liveDetail = "legacy live session registry unavailable"
		}
		metrics := map[string]DBReadShadowMetric{
			"components_total":  makeShadowMetric(legacyTotal, dbTotalPtr, ""),
			"components_online": makeShadowMetric(legacyOnline, dbOnlinePtr, ""),
			"sessions":          makeShadowMetric(legacySessions, dbLivePtr, legacySessionsDetail),
			"live_sessions":     makeShadowMetric(legacyLive, dbLivePtr, liveDetail),
		}
		if unattributedSessions > 0 {
			for _, name := range []string{"sessions", "live_sessions"} {
				m := metrics[name]
				m.Status = DBReadShadowStatusUnknown
				m.Detail = fmt.Sprintf("db live sessions unattributed=%d", unattributedSessions)
				metrics[name] = m
			}
		}
		if !compObserved {
			for _, name := range []string{"components_total", "components_online"} {
				m := metrics[name]
				m.Detail = "db components unobserved"
				metrics[name] = m
			}
		}
		if !sessObserved {
			for _, name := range []string{"sessions", "live_sessions"} {
				m := metrics[name]
				m.Detail = "db sessions unobserved"
				metrics[name] = m
			}
		}
		poolStatus := aggregateShadowPoolStatus(metrics)
		switch poolStatus {
		case DBReadShadowStatusDiff:
			anyDiff = true
		case DBReadShadowStatusUnknown:
			anyUnknown = true
		}
		rep.Pools = append(rep.Pools, DBReadShadowPool{
			Pool: pool, Label: shadowPoolLabel(pool), Status: poolStatus,
			Metrics: metrics, Freshness: fresh,
		})
	}
	switch {
	case anyDiff:
		rep.Status = DBReadShadowStatusDiff
	case anyUnknown:
		rep.Status = DBReadShadowStatusUnknown
	case anyStale:
		rep.Status = DBReadShadowStatusStale
	default:
		rep.Status = DBReadShadowStatusMatch
	}
	return rep
}

func shadowMetricValue(v *int64) string {
	if v == nil {
		return "UNKNOWN"
	}
	return strconv.FormatInt(*v, 10)
}

func summarizeDBReadShadow(rep *DBReadShadowReport) string {
	if rep == nil {
		return "applied=false status=UNKNOWN"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "applied=false status=%s", rep.Status)
	for _, p := range rep.Pools {
		fmt.Fprintf(&b, " %s=%s", p.Pool, p.Status)
		keys := make([]string, 0, len(p.Metrics))
		for k := range p.Metrics {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			m := p.Metrics[k]
			switch m.Status {
			case DBReadShadowStatusDiff:
				fmt.Fprintf(&b, " %s:diff(legacy=%s,db=%s)", k, shadowMetricValue(m.Legacy), shadowMetricValue(m.DB))
			case DBReadShadowStatusUnknown:
				fmt.Fprintf(&b, " %s:UNKNOWN", k)
			}
		}
		fmt.Fprintf(&b, " fresh=%s", p.Freshness.Status)
	}
	if rep.Error != "" {
		fmt.Fprintf(&b, " error=%q", rep.Error)
	}
	return b.String()
}

func (c *Collector) logDBReadShadow(rep *DBReadShadowReport) {
	line := summarizeDBReadShadow(rep)
	c.shadowMu.Lock()
	now := time.Now()
	if line == c.shadowLogLine && now.Sub(c.shadowLogAt) < time.Minute {
		c.shadowMu.Unlock()
		return
	}
	c.shadowLogLine = line
	c.shadowLogAt = now
	c.shadowMu.Unlock()
	fmt.Fprintf(os.Stderr, "dash: db-read-shadow %s\n", line)
}
