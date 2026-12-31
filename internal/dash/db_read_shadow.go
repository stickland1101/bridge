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
// itself is observe-only; Applied only becomes true after the explicit cutover
// switch, continuous ledger evidence, and persisted marker are all satisfied.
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
	// this cannot be counted as fresh for shadow exit. Derive it from the same
	// provider-status window the online overlay uses so there is one freshness
	// truth instead of two independently drifting 300s literals.
	DBReadShadowFreshnessMaxAgeS int64 = int64(providerStatusStaleAfter / time.Second)

	DBReadShadowLegacySource = "legacy_json_probe"
	DBReadShadowDBSource     = "bridge.db"
)

// DBReadShadowMetric is one same-input legacy-vs-DB comparison. NIL values
// mean the source did not observe the metric; they must never be coerced to 0.
type DBReadShadowMetric struct {
	Legacy *int64 `json:"legacy"`
	DB     *int64 `json:"db"`
	Delta  *int64 `json:"delta"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// DBReadShadowSourceFreshness is the per-source freshness envelope derived from
// source_observations. Missing/unobserved is UNKNOWN, observed-empty is ok.
type DBReadShadowSourceFreshness struct {
	Source       string `json:"source"`
	Status       string `json:"status"`
	ObservedAtMS *int64 `json:"observed_at_ms"`
	AgeS         *int64 `json:"age_s"`
	RowCount     *int64 `json:"row_count"`
	Revision     *int64 `json:"revision"`
	Reason       string `json:"reason"`
}

type DBReadShadowFreshness struct {
	Status  string                        `json:"status"`
	MaxAgeS *int64                        `json:"max_age_s"`
	Sources []DBReadShadowSourceFreshness `json:"sources"`
	Reason  string                        `json:"reason"`
}

type DBReadShadowPool struct {
	Pool      string                        `json:"pool"`
	Label     string                        `json:"label"`
	Status    string                        `json:"status"`
	Metrics   map[string]DBReadShadowMetric `json:"metrics"`
	Freshness DBReadShadowFreshness         `json:"freshness"`
}

type DBReadShadowReport struct {
	Applied            bool                   `json:"applied"`
	ReadOnly           bool                   `json:"read_only"`
	Status             string                 `json:"status"`
	GeneratedAtMS      int64                  `json:"generated_at_ms"`
	LegacySource       string                 `json:"legacy_source"`
	CompareMode        string                 `json:"compare_mode"`
	EvidenceReason     string                 `json:"evidence_reason"`
	DBSource           string                 `json:"db_source"`
	DBPath             string                 `json:"db_path"`
	ObservationStart   string                 `json:"observation_start"`
	MinObservationDays int                    `json:"min_observation_days"`
	ReviewDate         string                 `json:"review_date"`
	LegacyRetireDate   string                 `json:"legacy_retire_date"`
	ExitCriteria       []string               `json:"exit_criteria"`
	Pools              []DBReadShadowPool     `json:"pools"`
	Freshness          DBReadShadowFreshness  `json:"freshness"`
	Residuals          []DBReadShadowResidual `json:"residuals"`
	Error              string                 `json:"error"`
}

func dbReadShadowExitCriteria() []string {
	return []string{
		"连续证据窗：shadow ledger 最近 >=30 帧且覆盖 >=30min、帧间隙 <=5min，期间 applied 恒为 false，仅日志不切流",
		"常驻(local) 池同输入对照连续全量 match；kaggle 已移除不计，colab ensure 关时 UNKNOWN 只显不阻断（diff 仍阻断）；components/sessions/leases/events 新鲜度均 ok（<=300s）",
		"不得存在因缺失数据导致的 UNKNOWN 被当作 0 或 PASS；local UNKNOWN 与任一 diff 必须归因清零，colab ensure 关的 UNKNOWN 显式保留",
		"满足后另起变更显式审批并接线读开关才允许切流；无硬日期门，证据窗不齐永不切流",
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
	out := DBReadShadowSourceFreshness{Source: source, Status: DBReadShadowStatusUnknown, Reason: "source unobserved"}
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
	out.Status, out.Reason = freshnessVerdict(len(sources), hasUnknown, hasStale)
	return out
}

// freshnessVerdict is the single status+reason derivation for the freshness
// aggregate: a null max_age_s always carries its judging reason.
func freshnessVerdict(n int, hasUnknown, hasStale bool) (string, string) {
	switch {
	case n == 0:
		return DBReadShadowStatusUnknown, "no freshness sources observed"
	case hasUnknown:
		return DBReadShadowStatusUnknown, "one or more sources unobserved"
	case hasStale:
		return DBReadShadowStatusStale, "one or more sources stale"
	default:
		return "ok", ""
	}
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
		if m.Detail == "" {
			m.Detail = detail
		}
		if m.Detail == "" {
			m.Detail = fmt.Sprintf("legacy=%d db=%d delta=%d", *legacy, *db, d)
		}
	}
	return m
}

// unknownShadowMetric keeps both values visible for diagnosis while marking
// the comparison itself UNKNOWN (scope/health not comparable). Values are
// never coerced: a fabricated online count must not read as a real diff.
func unknownShadowMetric(legacy, db *int64, detail string) DBReadShadowMetric {
	if strings.TrimSpace(detail) == "" {
		detail = "metric not comparable: source unobserved"
	}
	return DBReadShadowMetric{
		Legacy: copyInt64Ptr(legacy), DB: copyInt64Ptr(db),
		Status: DBReadShadowStatusUnknown, Detail: detail,
	}
}

func aggregateShadowPoolStatus(metrics map[string]DBReadShadowMetric) string {
	if len(metrics) == 0 {
		return DBReadShadowStatusUnknown
	}
	hasUnknown := false
	for name, m := range metrics {
		// sessions 与 live_sessions 是同一 DB live 口径的两个 legacy
		// 参照，只计 live_sessions 一次，避免同一差异双计。
		if name == "sessions" {
			if _, ok := metrics["live_sessions"]; ok {
				continue
			}
		}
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
		CompareMode:        DBReadCompareLegacyVsDB,
		EvidenceReason:     "not_applied",
		Pools:              []DBReadShadowPool{},
		Freshness:          shadowFreshness(nil),
		Residuals:          []DBReadShadowResidual{},
		ExitCriteria:       dbReadShadowExitCriteria(),
	}
}

func unknownPoolsReport(dbPath string, legacy *OverviewSummary, nowMS int64, errText string) DBReadShadowReport {
	rep := dbReadShadowBaseReport(dbPath, nowMS)
	rep.Error = errText
	sources := []string{bridgedb.SourceDashComponents, bridgedb.SourceDashLeases, bridgedb.SourceDashSessions, bridgedb.SourceDashEvents}
	freshSources := make([]DBReadShadowSourceFreshness, 0, len(sources))
	for _, source := range sources {
		freshSources = append(freshSources, DBReadShadowSourceFreshness{Source: source, Status: DBReadShadowStatusUnknown, Reason: "source unobserved"})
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
	rep.Residuals = dbReadShadowResiduals(&rep)
	return rep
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

// buildDBReadShadowReport performs one read-only shadow comparison. It opens
// the unified DB through bridgedb's read-only handle (no migrations, no
// registration, no writes), then compares the legacy overview with the DB
// collection tables. Missing DB/schema/watermarks are UNKNOWN, never zero.
func buildDBReadShadowReport(ctx context.Context, dbPath string, legacy *OverviewSummary, nowMS int64, providers []ProviderStatus, legacyCards []Backend) DBReadShadowReport {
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
	// Online is a health fact stored in DB metadata by the collector
	// (health_state/health_observed_at). The DB side must stand alone: no
	// provider-status overlay here, or a stale/dead collector would be
	// masked by the live files and shadow could never prove convergence.
	// Rows without a current health fact are unknown and make the pool's
	// online metric UNKNOWN instead of a fabricated diff.
	unknownHealth := map[string]int{}
	dbNames := map[string]bool{}
	for _, r := range components {
		b := backendFromComponentAt(r, nowMS/1000)
		dbBackends = append(dbBackends, b)
		dbNames[strings.ToLower(strings.TrimSpace(r.Name))] = true
		if componentHealth(r, metadataMap(r.MetadataJSON), nowMS/1000) == "unknown" {
			unknownHealth[overviewPoolOf(&b)]++
		}
	}
	// Total scope: DB components = config cards + provider-discovered
	// dynamic cards (collector). Legacy total additionally includes
	// lease/relay/executor dynamic cards the collector does not emit;
	// count those per pool so total is UNKNOWN-with-attribution instead of
	// a structural diff. Nil legacyCards (tests) keeps the plain compare.
	uncollectedDynamic := map[string]int{}
	// Opposite direction (§2.1 2026-12-25 colab legacy9/db10): DB rows with
	// no legacy card (provider dynamic rows legacy dedups away, or stale
	// native-writer rows not pruned). Attribute by name in the total diff
	// detail so RESIDUAL_ALLOW can name it with evidence, not a bare delta.
	dbOnlyNames := map[string][]string{}
	{
		legacyNames := map[string]bool{}
		for i := range legacyCards {
			legacyNames[strings.ToLower(strings.TrimSpace(legacyCards[i].Name))] = true
		}
		for i := range dbBackends {
			b := &dbBackends[i]
			name := strings.ToLower(strings.TrimSpace(b.Name))
			if name == "" || legacyNames[name] {
				continue
			}
			pool := overviewPoolOf(b)
			dbOnlyNames[pool] = append(dbOnlyNames[pool], b.Name)
		}
		for pool := range dbOnlyNames {
			sort.Strings(dbOnlyNames[pool])
		}
	}
	{
		seen := map[string]bool{}
		for i := range legacyCards {
			c := &legacyCards[i]
			if c.Hidden || (c.DeviceOp != nil && c.DeviceOp.State == "deleted") {
				continue
			}
			if c.Kind == "" && c.Provider == "" {
				continue // config card: in DB scope
			}
			name := strings.ToLower(strings.TrimSpace(c.Name))
			if name == "" || dbNames[name] || seen[name] {
				continue
			}
			seen[name] = true
			uncollectedDynamic[overviewPoolOf(c)]++
		}
	}
	dbPools := backendPoolsOf(dbBackends)
	dbTotal := map[string]int64{}
	dbOnline := map[string]int64{}
	dbOverview := aggregateOverviewWith(dbBackends, overviewSources{Providers: providers, Now: nowMS / 1000})
	for _, p := range dbOverview.Pools {
		if !isShadowPool(p.Pool) {
			continue
		}
		dbTotal[p.Pool] = int64(p.Total)
		dbOnline[p.Pool] = int64(p.Online)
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
			"live_sessions":     makeShadowMetric(legacyLive, dbLivePtr, liveDetail),
		}
		if n := unknownHealth[pool]; n > 0 && compObserved {
			metrics["components_online"] = unknownShadowMetric(legacyOnline, dbOnlinePtr,
				fmt.Sprintf("db online UNKNOWN: health unknown=%d (no current provider-status health fact in DB; config is not health)", n))
		}
		if m := metrics["components_total"]; m.Status == DBReadShadowStatusDiff && compObserved && len(dbOnlyNames[pool]) > 0 {
			m.Detail = fmt.Sprintf("db-only component row(s) not in legacy cards: %s (provider dynamic or stale unpruned row; legacy=%d db=%d)",
				strings.Join(dbOnlyNames[pool], ","), *legacyTotal, *dbTotalPtr)
			metrics["components_total"] = m
		}
		if n := uncollectedDynamic[pool]; n > 0 && compObserved {
			metrics["components_total"] = unknownShadowMetric(legacyTotal, dbTotalPtr,
				fmt.Sprintf("legacy total includes %d dynamic card(s) outside DB components scope (config+provider only; lease/relay dynamic not collected)", n))
		}
		// sessions: DB sessions table is live-registry口径. It is only
		// comparable to legacy Sessions when that number is itself the
		// live-registry number; otherwise (card/provider-reported or
		// transcript-补高) mark UNKNOWN and let live_sessions carry the
		// one real comparison (pool status excludes sessions, no双计).
		switch {
		case legacySessions != nil && legacyLive != nil && *legacySessions == *legacyLive:
			metrics["sessions"] = makeShadowMetric(legacySessions, dbLivePtr, legacySessionsDetail)
		case legacySessions == nil:
			metrics["sessions"] = makeShadowMetric(nil, dbLivePtr, legacySessionsDetail)
		default:
			metrics["sessions"] = unknownShadowMetric(legacySessions, dbLivePtr,
				"legacy sessions is not live-registry口径 (card/provider/transcript); db sessions is live口径, see live_sessions")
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
	rep.Residuals = dbReadShadowResiduals(&rep)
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
	fmt.Fprintf(&b, "applied=%t status=%s", rep.Applied, rep.Status)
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
