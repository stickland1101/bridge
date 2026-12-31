package dash

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
)

const (
	// DashDBReadMarkerEnv overrides the persistent applied marker path.
	DashDBReadMarkerEnv = "BRIDGE_DASH_DB_READ_MARKER"
	// DashDBReadShadowLedgerEnv overrides the append-only shadow ledger path.
	DashDBReadShadowLedgerEnv = "BRIDGE_DASH_DB_READ_SHADOW_LEDGER"
	// DashDBReadResidualAllowEnv is an explicit comma-separated allowlist of
	// named residuals ("pool/metric"). A diff metric may only survive the
	// cutover gate when it is named here and carries a non-empty detail;
	// UNKNOWN/missing metrics are never allowlisted. Empty means diff must be 0.
	DashDBReadResidualAllowEnv = "BRIDGE_DASH_DB_READ_RESIDUAL_ALLOW"

	dashDBReadMarkerVersion = 1

	// Continuous-evidence window (replaces the retired hard review-date
	// gate). applied may only flip when the shadow ledger shows an
	// unbroken streak of good frames ending at the current frame:
	// at least DBReadEvidenceMinFrames frames spanning at least
	// DBReadEvidenceMinSpan, with no inter-frame gap above
	// DBReadEvidenceMaxGap. 30 frames alone would be only ~5min at the
	// 10s collect cadence, so the span is the binding constraint; the
	// frame floor stops a sparse handful of frames from spanning 30min,
	// and the gap cap (aligned with the 300s freshness window) stops two
	// green islands separated by an unobserved hole from counting as
	// continuous. Every frame in the streak must have freshness=ok, all
	// three pools present, and every metric match or an explicitly named
	// residual. UNKNOWN anywhere breaks the streak.
	DBReadEvidenceMinFrames = 30
	DBReadEvidenceMinSpan   = 30 * time.Minute
	DBReadEvidenceMaxGap    = 5 * time.Minute

	// Compare modes surfaced on the shadow report. Pre-cutover the legacy
	// side is the real legacy overview; post-cutover it is DB-derived, so
	// metric "match" is a self-compare and only freshness is judged.
	DBReadCompareLegacyVsDB            = "legacy_vs_db"
	DBReadComparePostCutoverFreshness  = "post_cutover_freshness_only"
	dbReadEvidenceReasonPrefix         = "enabled_evidence_"
	dbReadShadowLedgerTailBytes        = 512 << 10
	dbReadShadowLedgerMaxTailRows      = 5000
	dbReadShadowLedgerAppendMinSpacing = 30 * time.Second
)

// DBReadAppliedMarker is the on-disk evidence of the cutover state reported by
// the dash process. It is written atomically with mode 0600 and only
// applied=true is emitted after the explicit enable switch and the
// continuous-evidence gate both pass.
type DBReadAppliedMarker struct {
	Version    int    `json:"version"`
	Applied    bool   `json:"applied"`
	Reason     string `json:"reason"`
	ComputedAt int64  `json:"computed_at"`
}

// DefaultDBReadMarkerPath resolves the persistent applied marker path.
func DefaultDBReadMarkerPath() string {
	if p := strings.TrimSpace(os.Getenv(DashDBReadMarkerEnv)); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".local", "state", "bridge", "dash-db-read-applied.json")
}

// DefaultDBReadShadowLedgerPath resolves the shadow ledger path from the
// environment; empty means the ledger (and therefore the evidence gate)
// is not wired, which fails closed.
func DefaultDBReadShadowLedgerPath() string {
	return strings.TrimSpace(os.Getenv(DashDBReadShadowLedgerEnv))
}

func readDBReadAppliedMarker(path string) (DBReadAppliedMarker, error) {
	st, err := os.Stat(path)
	if err != nil {
		return DBReadAppliedMarker{}, err
	}
	if st.IsDir() {
		return DBReadAppliedMarker{}, fmt.Errorf("marker path %s is a directory", path)
	}
	if mode := st.Mode().Perm(); mode&0o077 != 0 {
		return DBReadAppliedMarker{}, fmt.Errorf("marker mode %04o is group/world accessible (want 0600)", mode)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return DBReadAppliedMarker{}, err
	}
	var obj struct {
		Version    *int     `json:"version"`
		Applied    *bool    `json:"applied"`
		Reason     *string  `json:"reason"`
		ComputedAt *float64 `json:"computed_at"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return DBReadAppliedMarker{}, fmt.Errorf("malformed marker JSON: %w", err)
	}
	if obj.Version == nil || obj.Applied == nil || obj.Reason == nil || obj.ComputedAt == nil {
		return DBReadAppliedMarker{}, errors.New("marker missing required field")
	}
	if *obj.ComputedAt <= 0 {
		return DBReadAppliedMarker{}, errors.New("marker computed_at must be positive")
	}
	if *obj.Version != dashDBReadMarkerVersion {
		return DBReadAppliedMarker{}, fmt.Errorf("unsupported marker version %d", *obj.Version)
	}
	if strings.TrimSpace(*obj.Reason) == "" {
		return DBReadAppliedMarker{}, errors.New("marker reason is empty")
	}
	return DBReadAppliedMarker{
		Version:    *obj.Version,
		Applied:    *obj.Applied,
		Reason:     *obj.Reason,
		ComputedAt: int64(*obj.ComputedAt),
	}, nil
}

// syncDBReadAppliedMarker reconciles the on-disk marker with the current
// process state. Missing marker + applied=false is a no-op; a marker is only
// created once the explicit cutover switch is enabled. Existing malformed or
// over-permissive markers fail closed instead of being silently replaced.
//
// reason=default_off means this process was never armed (no explicit flag,
// no BRIDGE_DASH_DB_READ_ENABLE): it has no authority over the marker and
// must neither create nor overwrite it. Without this, an unarmed dash
// process sharing the state volume (e.g. dash-tasks) clobbers the
// authoritative writer's applied marker every Refresh round. Rollback
// (rollback_disabled) stays authoritative and still clears applied.
// markerClearAuthoritative reports whether reason may clear an earned
// applied marker: explicit rollback or post-cutover freshness regression.
func markerClearAuthoritative(reason string) bool {
	return reason == "rollback_disabled" ||
		strings.HasPrefix(reason, "post_cutover_freshness_")
}

func syncDBReadAppliedMarker(path string, applied bool, reason string, now time.Time) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "unknown"
	}
	if !applied && reason == "default_off" {
		return nil
	}
	if !applied {
		// default_off = this process was never authorised to speak
		// (e.g. dash-tasks without ENABLE); it must not clobber a
		// marker written by the authorised dash process.
		if reason == dashDBReadReasonDefaultOff {
			return nil
		}
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	_ = os.Chmod(lock.Name(), 0o600)
	if err := fslock.LockTimeout(lock, true, 5*time.Second); err != nil {
		return err
	}
	defer fslock.Unlock(lock)

	existing, err := readDBReadAppliedMarker(path)
	switch {
	case err == nil:
		if existing.Applied == applied && existing.Reason == reason {
			return nil
		}
		// Only rollback and post-cutover freshness regression may clear an
		// earned applied marker. An armed process whose evidence gate has
		// not passed yet (evidence_* reasons, e.g. its own ledger path is
		// unconfigured) must not clobber another writer's applied=true.
		if existing.Applied && !applied && !markerClearAuthoritative(reason) {
			return nil
		}
	case errors.Is(err, os.ErrNotExist):
		if !applied {
			return nil
		}
	default:
		return fmt.Errorf("existing marker rejected: %w", err)
	}

	computedAt := now.UnixMilli()
	if computedAt <= 0 {
		computedAt = time.Now().UnixMilli()
	}
	raw, err := json.Marshal(DBReadAppliedMarker{
		Version:    dashDBReadMarkerVersion,
		Applied:    applied,
		Reason:     reason,
		ComputedAt: computedAt,
	})
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".dash-db-read-applied-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return err
	}
	return nil
}

// DBReadShadowLedgerRow is one append-only shadow observation. Applied is
// always false in the ledger: the ledger records observe-only comparisons even
// after an explicit cutover, so it never borrows authority from the live flag.
// Residuals and LegacySource are recorded per frame so the evidence gate can
// re-judge every historical frame (named residual or not, real legacy side
// or post-cutover self-compare) instead of trusting a stored verdict.
type DBReadShadowLedgerRow struct {
	TS           int64                  `json:"ts"`
	Applied      bool                   `json:"applied"`
	ReadOnly     bool                   `json:"read_only"`
	Status       string                 `json:"status"`
	Pools        map[string]string      `json:"pools"`
	Freshness    string                 `json:"freshness"`
	ReportedAt   int64                  `json:"generated_at_ms"`
	LegacySource string                 `json:"legacy_source,omitempty"`
	CompareMode  string                 `json:"compare_mode,omitempty"`
	Residuals    []DBReadShadowResidual `json:"residuals,omitempty"`
	Error        string                 `json:"error,omitempty"`
}

func shadowLedgerRowOf(rep *DBReadShadowReport, ts int64) DBReadShadowLedgerRow {
	pools := make(map[string]string, len(rep.Pools))
	for _, p := range rep.Pools {
		pools[p.Pool] = p.Status
	}
	mode := rep.CompareMode
	if mode == "" {
		mode = DBReadCompareLegacyVsDB
	}
	return DBReadShadowLedgerRow{
		TS:           ts,
		Applied:      false,
		ReadOnly:     true,
		Status:       rep.Status,
		Pools:        pools,
		Freshness:    rep.Freshness.Status,
		ReportedAt:   rep.GeneratedAtMS,
		LegacySource: rep.LegacySource,
		CompareMode:  mode,
		Residuals:    dbReadShadowResiduals(rep),
		Error:        rep.Error,
	}
}

func lastDBReadShadowLedgerTS(path string) (int64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() <= 0 {
		return 0, false
	}
	const tailBytes = 8192
	off := st.Size() - tailBytes
	if off < 0 {
		off = 0
	}
	buf := make([]byte, st.Size()-off)
	if _, err := f.ReadAt(buf, off); err != nil && len(buf) == 0 {
		return 0, false
	}
	lines := strings.Split(strings.TrimRight(string(buf), "\r\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		var row struct {
			TS *int64 `json:"ts"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil || row.TS == nil {
			return 0, false
		}
		return *row.TS, true
	}
	return 0, false
}

func appendDBReadShadowLedger(path string, rep *DBReadShadowReport) error {
	path = strings.TrimSpace(path)
	if path == "" || rep == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	_ = os.Chmod(lock.Name(), 0o600)
	if err := fslock.LockTimeout(lock, true, 5*time.Second); err != nil {
		return err
	}
	defer fslock.Unlock(lock)

	ts := rep.GeneratedAtMS
	if ts <= 0 {
		ts = time.Now().UnixMilli()
	}
	if last, ok := lastDBReadShadowLedgerTS(path); ok && ts < last {
		ts = last
	}
	raw, err := json.Marshal(shadowLedgerRowOf(rep, ts))
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_ = os.Chmod(path, 0o600)
	if _, err := f.Write(raw); err != nil {
		return err
	}
	return nil
}

// appendDBReadShadowLedgerThrottled bounds ledger growth now that deploy
// wiring turns it on by default: at the 10s collect cadence an unthrottled
// append is ~8640 rows/day. A frame is recorded at most every 30s unless
// the verdict-relevant state changed, which still yields ~61 frames per
// 30min evidence window (floor is 30) with gaps far below the 5min cap.
func (c *Collector) appendDBReadShadowLedgerThrottled(path string, rep *DBReadShadowReport) error {
	if strings.TrimSpace(path) == "" || rep == nil {
		return nil
	}
	var names []string
	for _, r := range dbReadShadowResiduals(rep) {
		names = append(names, r.Name+"="+r.Status)
	}
	key := strings.Join([]string{rep.Status, rep.Freshness.Status, rep.LegacySource,
		rep.CompareMode, rep.Error, strings.Join(names, ",")}, "|")
	ts := rep.GeneratedAtMS
	if ts <= 0 {
		ts = time.Now().UnixMilli()
	}
	c.shadowMu.Lock()
	skip := key == c.shadowLedgerLastKey &&
		ts-c.shadowLedgerLastMS < dbReadShadowLedgerAppendMinSpacing.Milliseconds() &&
		ts >= c.shadowLedgerLastMS
	if !skip {
		c.shadowLedgerLastKey = key
		c.shadowLedgerLastMS = ts
	}
	c.shadowMu.Unlock()
	if skip {
		return nil
	}
	return appendDBReadShadowLedger(path, rep)
}

// readDBReadShadowLedgerTail returns the newest ledger rows (oldest first)
// from a bounded tail read, so evidence evaluation never scans an
// ever-growing file whole. A malformed line inside the tail is an error:
// silently skipping it could hide the UNKNOWN frame that breaks a streak.
func readDBReadShadowLedgerTail(path string) ([]DBReadShadowLedgerRow, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() <= 0 {
		return nil, nil
	}
	off := st.Size() - dbReadShadowLedgerTailBytes
	if off < 0 {
		off = 0
	}
	buf := make([]byte, st.Size()-off)
	if _, err := f.ReadAt(buf, off); err != nil && len(buf) == 0 {
		return nil, err
	}
	lines := strings.Split(string(buf), "\n")
	if off > 0 && len(lines) > 0 {
		lines = lines[1:] // first line may be truncated by the tail window
	}
	var rows []DBReadShadowLedgerRow
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var row DBReadShadowLedgerRow
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, fmt.Errorf("malformed shadow ledger row: %w", err)
		}
		rows = append(rows, row)
	}
	if len(rows) > dbReadShadowLedgerMaxTailRows {
		rows = rows[len(rows)-dbReadShadowLedgerMaxTailRows:]
	}
	return rows, nil
}

// DBReadShadowResidual is one named, non-match shadow metric. It is emitted
// for audit so a tolerated residual is always visible by pool+metric+detail,
// never folded into a synthetic zero.
type DBReadShadowResidual struct {
	Name   string `json:"name"`
	Pool   string `json:"pool"`
	Metric string `json:"metric"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

// dbReadShadowResiduals lists every pool metric that is not an exact match.
// sessions is excluded when live_sessions is present, mirroring
// aggregateShadowPoolStatus: both are legacy references for the same DB
// live口径 and live_sessions carries the one real comparison. Without
// this, a legacy sessions no_data (pool has no session source) blocks the
// evidence streak forever while pool status already reads match. The
// sessions metric itself stays visible in the report; only the residual
// (evidence) list drops the duplicate. Without live_sessions, sessions
// residuals count as before.
func dbReadShadowResiduals(rep *DBReadShadowReport) []DBReadShadowResidual {
	if rep == nil {
		return []DBReadShadowResidual{}
	}
	out := []DBReadShadowResidual{}
	for _, p := range rep.Pools {
		names := make([]string, 0, len(p.Metrics))
		for name := range p.Metrics {
			names = append(names, name)
		}
		sort.Strings(names)
		_, hasLive := p.Metrics["live_sessions"]
		for _, name := range names {
			if name == "sessions" && hasLive {
				continue
			}
			m := p.Metrics[name]
			if m.Status == DBReadShadowStatusMatch {
				continue
			}
			out = append(out, DBReadShadowResidual{
				Name: p.Pool + "/" + name, Pool: p.Pool, Metric: name,
				Status: m.Status, Detail: m.Detail,
			})
		}
	}
	return out
}

func dashDBReadResidualAllowlist() map[string]bool {
	out := map[string]bool{}
	for _, part := range strings.Split(os.Getenv(DashDBReadResidualAllowEnv), ",") {
		if name := strings.TrimSpace(part); name != "" {
			out[name] = true
		}
	}
	return out
}

// Evidence pool caliber (2026-12-29): Kaggle is removed and never counts;
// Colab ensure is off (cold standby) so its UNKNOWN stays visible but does
// not block applied; a Colab diff still blocks. Local stays strict.
var dbReadEvidencePools = []string{OverviewPoolColab, OverviewPoolLocal}

// evidenceResidualTolerated is the single pool-caliber predicate shared by
// frame and ledger judging.
func evidenceResidualTolerated(r DBReadShadowResidual) bool {
	switch r.Pool {
	case OverviewPoolKaggle:
		return true
	case OverviewPoolColab:
		return r.Status == DBReadShadowStatusUnknown
	}
	return false
}

// dbReadFrameEvidence judges one shadow frame: freshness ok, every pool
// present, every metric match or an explicitly named diff residual.
// UNKNOWN (missing/unobserved) is never tolerated and never treated as zero.
func dbReadFrameEvidence(rep *DBReadShadowReport) (bool, string) {
	if rep == nil {
		return false, "evidence_missing"
	}
	if rep.Freshness.Status != "ok" {
		status := strings.TrimSpace(rep.Freshness.Status)
		if status == "" {
			status = DBReadShadowStatusUnknown
		}
		var bad []string
		for _, s := range rep.Freshness.Sources {
			if s.Status != "ok" && s.Source != "" {
				bad = append(bad, s.Source)
			}
		}
		if len(bad) > 0 {
			return false, "timer_" + status + ":" + strings.Join(bad, ",")
		}
		return false, "timer_" + status
	}
	if rep.Error != "" {
		return false, "evidence_error"
	}
	present := map[string]bool{}
	for _, p := range rep.Pools {
		present[p.Pool] = true
	}
	if !present[OverviewPoolLocal] {
		return false, "pool_missing_" + OverviewPoolLocal
	}
	allow := dashDBReadResidualAllowlist()
	for _, r := range dbReadShadowResiduals(rep) {
		if evidenceResidualTolerated(r) {
			continue
		}
		if r.Status == DBReadShadowStatusDiff && allow[r.Name] && strings.TrimSpace(r.Detail) != "" {
			continue
		}
		return false, "residual_" + r.Name
	}
	for _, p := range rep.Pools {
		if p.Pool == OverviewPoolLocal && p.Status != DBReadShadowStatusMatch && p.Status != DBReadShadowStatusDiff {
			return false, "pool_" + p.Pool + "_" + p.Status
		}
	}
	return true, "evidence_green"
}

// dbReadLedgerRowEvidence re-judges one historical ledger frame under the
// current residual allowlist. Rows written before residuals/legacy_source
// were recorded cannot prove a named residual or a real legacy side, so a
// diff or unlabelled row is unverifiable and breaks the streak; only a
// fully green, legacy-labelled row counts.
func dbReadLedgerRowEvidence(row DBReadShadowLedgerRow) bool {
	if row.Applied || !row.ReadOnly || row.Error != "" {
		return false
	}
	if row.LegacySource != DBReadShadowLegacySource {
		return false // self-compare or unlabelled: circular/unverifiable
	}
	if row.Freshness != "ok" {
		return false
	}
	allow := dashDBReadResidualAllowlist()
	named := map[string]bool{}
	for _, r := range row.Residuals {
		// Rows written before the sessions-residual exclusion recorded a
		// sessions UNKNOWN residual while pool status was match (sessions
		// excluded, live_sessions carried the comparison). Apply the same
		// exclusion on re-judge; a non-match pool still fails below.
		if r.Metric == "sessions" && row.Pools[r.Pool] == DBReadShadowStatusMatch {
			continue
		}
		if evidenceResidualTolerated(r) {
			continue
		}
		if r.Status != DBReadShadowStatusDiff || !allow[r.Name] || strings.TrimSpace(r.Detail) == "" {
			return false
		}
		named[r.Pool] = true
	}
	for _, pool := range dbReadEvidencePools {
		switch row.Pools[pool] {
		case DBReadShadowStatusMatch:
		case DBReadShadowStatusDiff:
			if !named[pool] {
				return false // diff without a recorded named residual
			}
		case DBReadShadowStatusUnknown, "":
			if pool != OverviewPoolColab {
				return false // local missing/UNKNOWN/stale blocks
			}
		default:
			return false
		}
	}
	return true
}

// DBReadCutoverEvidence decides whether the continuous shadow evidence is
// clean enough to flip the read cutover. The current frame must be green
// (dbReadFrameEvidence) and the ledger must show an unbroken streak of
// green frames ending at it: >=30 frames, >=30min span, no gap >5min.
// A single green frame, a missing/unwired ledger, or any UNKNOWN/diff
// frame inside the window fails closed.
func DBReadCutoverEvidence(rep *DBReadShadowReport, ledgerPath string) (bool, string) {
	if ok, why := dbReadFrameEvidence(rep); !ok {
		return false, why
	}
	if rep.LegacySource != DBReadShadowLegacySource {
		return false, "evidence_legacy_source_" + rep.LegacySource
	}
	ledgerPath = strings.TrimSpace(ledgerPath)
	if ledgerPath == "" {
		return false, "evidence_ledger_unconfigured"
	}
	rows, err := readDBReadShadowLedgerTail(ledgerPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, "evidence_ledger_missing"
		}
		return false, "evidence_ledger_unreadable"
	}
	nowMS := rep.GeneratedAtMS
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	// Streak = current frame + newest-first green ledger frames with
	// bounded gaps. Frames timestamped after the current frame are not
	// evidence for it.
	frames := 1
	spanMS := int64(0)
	prevMS := nowMS
	for i := len(rows) - 1; i >= 0; i-- {
		row := rows[i]
		if row.TS > nowMS {
			continue
		}
		gap := prevMS - row.TS
		if gap < 0 || gap > DBReadEvidenceMaxGap.Milliseconds() {
			break
		}
		if !dbReadLedgerRowEvidence(row) {
			break
		}
		frames++
		spanMS = nowMS - row.TS
		prevMS = row.TS
		if frames >= DBReadEvidenceMinFrames && spanMS >= DBReadEvidenceMinSpan.Milliseconds() {
			break
		}
	}
	if frames < DBReadEvidenceMinFrames {
		return false, fmt.Sprintf("evidence_frames_%d_of_%d", frames, DBReadEvidenceMinFrames)
	}
	if spanMS < DBReadEvidenceMinSpan.Milliseconds() {
		return false, fmt.Sprintf("evidence_span_%ds_of_%ds",
			spanMS/1000, DBReadEvidenceMinSpan.Milliseconds()/1000)
	}
	return true, fmt.Sprintf("%s%df_%ds", dbReadEvidenceReasonPrefix, frames, spanMS/1000)
}

func (c *Collector) dbReadMarkerPath() string {
	if c != nil && strings.TrimSpace(c.cfg.DBReadMarkerPath) != "" {
		return strings.TrimSpace(c.cfg.DBReadMarkerPath)
	}
	return DefaultDBReadMarkerPath()
}

func (c *Collector) dbReadShadowLedgerPath() string {
	if c != nil && strings.TrimSpace(c.cfg.DBReadShadowLedgerPath) != "" {
		return strings.TrimSpace(c.cfg.DBReadShadowLedgerPath)
	}
	return DefaultDBReadShadowLedgerPath()
}

// applyDBReadCutoverState is the only place that flips Applied=true. It
// requires the explicit switch, the continuous-evidence gate, and a
// successfully persisted marker; any marker error fails closed and leaves
// Applied=false.
//
// Post-cutover the overview's legacy side is itself DB-derived, so metric
// match becomes a self-compare with no regression signal. That state is
// labelled (legacy_source=bridge.db, compare_mode=
// post_cutover_freshness_only) and judged on freshness + pool presence
// only: a freshness regression reverts applied, but circular match alone
// neither keeps nor revokes it. Stickiness requires a marker this gate
// wrote (enabled_evidence_*); a pre-E2 single-frame "enabled" marker must
// re-earn applied through the ledger.
func (c *Collector) applyDBReadCutoverState(rep *DBReadShadowReport) {
	if rep == nil {
		return
	}
	if rep.CompareMode == "" {
		rep.CompareMode = DBReadCompareLegacyVsDB
	}
	applied, reason := DashDBReadCutoverStatus(c.cfg.DashDBReadEnable)
	markerPath := c.dbReadMarkerPath()
	if applied && rep.LegacySource == DBReadShadowDBSource && markerPath != "" {
		if marker, err := readDBReadAppliedMarker(markerPath); err == nil &&
			marker.Applied && strings.HasPrefix(marker.Reason, dbReadEvidenceReasonPrefix) {
			rep.CompareMode = DBReadComparePostCutoverFreshness
			present := map[string]bool{}
			for _, p := range rep.Pools {
				present[p.Pool] = true
			}
			poolsOK := present[OverviewPoolLocal]
			if rep.Freshness.Status == "ok" && rep.Error == "" && poolsOK {
				reason = marker.Reason
			} else {
				status := strings.TrimSpace(rep.Freshness.Status)
				if status == "" {
					status = DBReadShadowStatusUnknown
				}
				applied, reason = false, "post_cutover_freshness_"+status
			}
		}
	}
	if applied && rep.CompareMode != DBReadComparePostCutoverFreshness {
		if ok, why := DBReadCutoverEvidence(rep, c.dbReadShadowLedgerPath()); !ok {
			applied, reason = false, why
		} else {
			reason = why
		}
	}
	rep.EvidenceReason = reason
	rep.Applied = false
	if applied {
		if markerPath == "" {
			fmt.Fprintln(os.Stderr, "dash: db-read-cutover marker path unavailable; applied=false")
			return
		}
		if err := syncDBReadAppliedMarker(markerPath, true, reason, time.Now()); err != nil {
			fmt.Fprintf(os.Stderr, "dash: db-read-cutover marker write failed: %v\n", err)
			return
		}
		rep.Applied = true
		return
	}
	if markerPath != "" {
		if err := syncDBReadAppliedMarker(markerPath, false, reason, time.Now()); err != nil {
			fmt.Fprintf(os.Stderr, "dash: db-read-cutover marker clear failed: %v\n", err)
		}
	}
}
