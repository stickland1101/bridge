package bridgedb

// Supply-watermark sampling and alert derivation.
//
// The primary supply number is relay_agents: the executor registrations that
// the relay actually accepted (relay-status groups[].agents / members). This is
// the spawnable/registered view. provider_status "active" means a runtime was
// allocated and its kernel was ready; it does not prove bootstrap registration,
// relay mount, or checkout readiness, so it is recorded only as
// provider_active and active_minus_agents for diagnosis. The watermark must
// never be built from the provider-active count.
//
// One collection round writes one pool_watermark row per pool. A missing or
// stale relay observation is stored with relay_observed=0: the numbers are
// still visible, but low-water alerts require fresh relay evidence and never
// fire from an unknown source. Alerts are deduped by rule+object and close
// automatically when the condition recovers.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	SupplyPoolColab      = "colab"
	SupplyPoolKaggle     = "kaggle"
	SupplyPoolModelScope = "modelscope"
	SupplyPoolResident   = "resident"

	SupplyRuleTotalAgentsLow = "total_relay_agents_low"
	SupplyRulePoolAgentsLow  = "pool_agents_low"
	SupplyRuleActiveGap      = "active_agents_gap"
	SupplyRuleTelemetry      = "telemetry_growth"
	SupplyRuleDiskFree       = "disk_free_low"
	SupplyRuleWatermarkStale = "watermark_stale"

	SupplyAlertOpen   = "open"
	SupplyAlertClosed = "closed"
)

// SupplyPolicy holds alert thresholds (not capacity caps). Every threshold is
// configurable; the zero value is filled from DefaultSupplyPolicy.
type SupplyPolicy struct {
	TotalAgentsLow       int   `json:"total_agents_low"`
	TotalAgentsForMS     int64 `json:"total_agents_for_ms"`
	PoolAgentsImmediate  int   `json:"pool_agents_immediate"`
	PoolAgentsLow        int   `json:"pool_agents_low"`
	PoolAgentsForMS      int64 `json:"pool_agents_for_ms"`
	ActiveGap            int   `json:"active_gap"`
	ActiveGapForMS       int64 `json:"active_gap_for_ms"`
	TelemetryBytesPerDay int64 `json:"telemetry_bytes_per_day"`
	DFFreeMinBytes       int64 `json:"df_free_min_bytes"`
	TelemetryMinSpanMS   int64 `json:"telemetry_min_span_ms"`
	SampleMaxGapMS       int64 `json:"sample_max_gap_ms"`
	RelayMaxAgeMS        int64 `json:"relay_max_age_ms"`
	StaleHoldMS          int64 `json:"stale_hold_ms"`
	StaleAlertDisabled   bool  `json:"stale_alert_disabled,omitempty"`
}

// DefaultSupplyPolicy: total relay agents <=1 for 15m; any pool <2
// immediately or <3 for 10m. The 3-agent low line comes from 2026-12-19 when
// Colab held 3-5 machines and had zero total wipeouts; the 2-agent immediate
// line is the last single-leg state before 2026-12-20's four all-dead waves.
// Active-vs-agents gap >=1 for 10m catches the 09:18 false positive.
func DefaultSupplyPolicy() SupplyPolicy {
	return SupplyPolicy{
		TotalAgentsLow:       1,
		TotalAgentsForMS:     15 * 60 * 1000,
		PoolAgentsImmediate:  2,
		PoolAgentsLow:        3,
		PoolAgentsForMS:      10 * 60 * 1000,
		ActiveGap:            1,
		ActiveGapForMS:       10 * 60 * 1000,
		TelemetryBytesPerDay: 200 << 20,
		DFFreeMinBytes:       5 << 30,
		TelemetryMinSpanMS:   60 * 60 * 1000,
		SampleMaxGapMS:       15 * 60 * 1000,
		RelayMaxAgeMS:        5 * 60 * 1000,
		StaleHoldMS:          60 * 60 * 1000,
	}
}

func (p SupplyPolicy) normalized() SupplyPolicy {
	d := DefaultSupplyPolicy()
	if p.TotalAgentsLow <= 0 {
		p.TotalAgentsLow = d.TotalAgentsLow
	}
	if p.TotalAgentsForMS <= 0 {
		p.TotalAgentsForMS = d.TotalAgentsForMS
	}
	if p.PoolAgentsImmediate <= 0 {
		p.PoolAgentsImmediate = d.PoolAgentsImmediate
	}
	if p.PoolAgentsLow <= 0 {
		p.PoolAgentsLow = d.PoolAgentsLow
	}
	if p.PoolAgentsForMS <= 0 {
		p.PoolAgentsForMS = d.PoolAgentsForMS
	}
	if p.ActiveGap <= 0 {
		p.ActiveGap = d.ActiveGap
	}
	if p.ActiveGapForMS <= 0 {
		p.ActiveGapForMS = d.ActiveGapForMS
	}
	if p.TelemetryBytesPerDay <= 0 {
		p.TelemetryBytesPerDay = d.TelemetryBytesPerDay
	}
	if p.DFFreeMinBytes <= 0 {
		p.DFFreeMinBytes = d.DFFreeMinBytes
	}
	if p.TelemetryMinSpanMS <= 0 {
		p.TelemetryMinSpanMS = d.TelemetryMinSpanMS
	}
	if p.SampleMaxGapMS <= 0 {
		p.SampleMaxGapMS = d.SampleMaxGapMS
	}
	if p.RelayMaxAgeMS <= 0 {
		p.RelayMaxAgeMS = d.RelayMaxAgeMS
	}
	if p.StaleHoldMS <= 0 {
		p.StaleHoldMS = d.StaleHoldMS
	}
	return p
}

// PoolSignal is the per-pool context collect can read from local state files.
// SuccessorKnown=false is stored as SQL NULL (source unavailable); it is never
// guessed as "none".
type PoolSignal struct {
	CooldownUntilMax int64  `json:"cooldown_until_max,omitempty"`
	SuccessorState   string `json:"successor_state,omitempty"`
	SuccessorKnown   bool   `json:"successor_known,omitempty"`
}

// SupplyWatermarkInput is the typed collect -> owner payload. Relay/provider
// counts are read from the owner's DB; collect supplies signals that only the
// legacy files know (cooldown, successor, telemetry size, disk free).
type SupplyWatermarkInput struct {
	ObservedAtMS      int64                 `json:"observed_at_ms"`
	TelemetryBytes    int64                 `json:"telemetry_bytes,omitempty"`
	TelemetryObserved bool                  `json:"telemetry_observed,omitempty"`
	DFFreeBytes       int64                 `json:"df_free_bytes,omitempty"`
	DFObserved        bool                  `json:"df_observed,omitempty"`
	PoolSignals       map[string]PoolSignal `json:"pool_signals,omitempty"`
	Policy            SupplyPolicy          `json:"policy,omitempty"`
}

// SupplyAlertTransition is returned only for an open or close edge, never for
// a heartbeat update of an already-open alert.
type SupplyAlertTransition struct {
	AlertID      string `json:"alert_id"`
	DedupeKey    string `json:"dedupe_key"`
	Rule         string `json:"rule"`
	Object       string `json:"object"`
	State        string `json:"state"`
	Marker       string `json:"marker"`
	Summary      string `json:"summary"`
	ObservedAtMS int64  `json:"observed_at_ms"`
}

// SupplyPoolSummary is the latest watermark row for one pool.
type SupplyPoolSummary struct {
	Pool              string `json:"pool"`
	RelayAgents       int    `json:"relay_agents"`
	RelayObserved     bool   `json:"relay_observed"`
	ProviderActive    int    `json:"provider_active"`
	ProviderObserved  bool   `json:"provider_observed"`
	ActiveMinusAgents int    `json:"active_minus_agents"`
	CooldownUntilMax  int64  `json:"cooldown_until_max"`
	SuccessorState    string `json:"successor_state,omitempty"`
	ObservedAtMS      int64  `json:"observed_at_ms"`
}

// SupplyAlertSummary is one currently open alert.
type SupplyAlertSummary struct {
	DedupeKey    string `json:"dedupe_key"`
	Rule         string `json:"rule"`
	Object       string `json:"object"`
	Summary      string `json:"summary"`
	OpenedAtMS   int64  `json:"opened_at_ms"`
	LastSeenAtMS int64  `json:"last_seen_at_ms"`
}

// SupplySummary is the keeper/CLI one-shot view.
type SupplySummary struct {
	ObservedAtMS int64                `json:"observed_at_ms"`
	Pools        []SupplyPoolSummary  `json:"pools"`
	OpenAlerts   []SupplyAlertSummary `json:"open_alerts"`
}

// SupplyPoolFor classifies a backend/member name into one of the supply pools.
// Explicit provider/kind metadata wins over the name heuristic. Unknown local
// names fall into resident because that is the default local relay group; the
// raw name remains in the source table for later reconciliation.
func SupplyPoolFor(kind, provider, name string) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	p := strings.ToLower(strings.TrimSpace(provider))
	n := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.Contains(p, "colab"):
		return SupplyPoolColab
	case strings.Contains(p, "kaggle"):
		return SupplyPoolKaggle
	case strings.Contains(p, "modelscope"):
		return SupplyPoolModelScope
	}
	switch k {
	case SupplyPoolColab:
		return SupplyPoolColab
	case SupplyPoolKaggle:
		return SupplyPoolKaggle
	case SupplyPoolModelScope:
		return SupplyPoolModelScope
	case "resident", "local":
		return SupplyPoolResident
	}
	switch {
	case strings.Contains(n, "colab"):
		return SupplyPoolColab
	case strings.Contains(n, "kaggle"):
		return SupplyPoolKaggle
	case strings.Contains(n, "modelscope"):
		return SupplyPoolModelScope
	}
	return SupplyPoolResident
}

func supplyPoolRank(pool string) int {
	switch pool {
	case SupplyPoolColab:
		return 0
	case SupplyPoolKaggle:
		return 1
	case SupplyPoolModelScope:
		return 2
	case SupplyPoolResident:
		return 3
	}
	return 4
}

func sortSupplyPools(pools []string) {
	sort.Slice(pools, func(i, j int) bool {
		ri, rj := supplyPoolRank(pools[i]), supplyPoolRank(pools[j])
		if ri != rj {
			return ri < rj
		}
		return pools[i] < pools[j]
	})
}

type supplyClassifier struct {
	byName map[string]string
	pools  map[string]bool
}

func loadSupplyClassifierTx(ctx context.Context, tx *sql.Tx) (*supplyClassifier, error) {
	c := &supplyClassifier{byName: map[string]string{}, pools: map[string]bool{}}
	rows, err := tx.QueryContext(ctx, `SELECT backend,kind FROM leases WHERE backend <> ''`)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: supply classify leases: %w", err)
	}
	for rows.Next() {
		var name, kind string
		if err := rows.Scan(&name, &kind); err != nil {
			rows.Close()
			return nil, err
		}
		if _, ok := c.byName[name]; !ok {
			c.byName[name] = SupplyPoolFor(kind, "", name)
		}
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT name,kind,metadata_json FROM backends`)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: supply classify backends: %w", err)
	}
	for rows.Next() {
		var name, kind, meta string
		if err := rows.Scan(&name, &kind, &meta); err != nil {
			rows.Close()
			return nil, err
		}
		provider := ""
		if strings.TrimSpace(meta) != "" {
			var m map[string]any
			if json.Unmarshal([]byte(meta), &m) == nil {
				if v, ok := m["provider"].(string); ok {
					provider = v
				}
			}
		}
		c.byName[name] = SupplyPoolFor(kind, provider, name)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *supplyClassifier) classify(name string) string {
	if c == nil {
		return SupplyPoolFor("", "", name)
	}
	pool, ok := c.byName[name]
	if !ok {
		pool = SupplyPoolFor("", "", name)
	}
	c.pools[pool] = true
	return pool
}

func relayAgentsByPool(groups []ObservedRelayGroup, classify func(string) string) map[string]int {
	out := map[string]int{}
	for _, g := range groups {
		if g.Agents <= 0 {
			continue
		}
		members := append([]string(nil), g.Members...)
		sort.Strings(members)
		attributed := 0
		for _, m := range members {
			if attributed >= g.Agents {
				break
			}
			out[classify(m)]++
			attributed++
		}
		extra := g.Agents - attributed
		if extra <= 0 {
			continue
		}
		weights := map[string]int{}
		for _, b := range g.Backends {
			weights[classify(b)]++
		}
		if len(weights) == 0 {
			weights[SupplyPoolResident] = 1
		}
		distributeSupplyAgents(out, weights, extra)
	}
	return out
}

// relayObservedPools returns the pools that relay groups actually cover. A
// pool absent here must not be written with relay_observed=1: that would turn
// "relay did not report this pool" into a measured zero.
func relayObservedPools(groups []ObservedRelayGroup, classify func(string) string) map[string]bool {
	out := map[string]bool{}
	for _, g := range groups {
		named := false
		seen := map[string]bool{}
		for _, names := range [][]string{g.Members, g.Backends} {
			for _, name := range names {
				name = strings.TrimSpace(name)
				if name == "" || seen[name] {
					continue
				}
				seen[name] = true
				named = true
				out[classify(name)] = true
			}
		}
		if !named && g.Agents > 0 {
			// relayAgentsByPool falls back to resident for a group with no
			// member/backend names.
			out[SupplyPoolResident] = true
		}
	}
	return out
}

func distributeSupplyAgents(out map[string]int, weights map[string]int, n int) {
	keys := make([]string, 0, len(weights))
	total := 0
	for k, w := range weights {
		keys = append(keys, k)
		total += w
	}
	sort.Strings(keys)
	assigned := 0
	for _, k := range keys {
		part := n * weights[k] / total
		out[k] += part
		assigned += part
	}
	for i := 0; assigned < n; i++ {
		out[keys[i%len(keys)]]++
		assigned++
	}
}

type supplyProviderRow struct {
	Provider string
	Backend  string
	Kind     string
	State    string
}

func providerActiveByPool(rows []supplyProviderRow, classify func(string) string) (map[string]int, map[string]bool) {
	active := map[string]int{}
	observed := map[string]bool{}
	for _, r := range rows {
		pool := SupplyPoolFor(r.Kind, r.Provider, r.Backend)
		if r.Provider == "" && r.Kind == "" {
			pool = classify(r.Backend)
		}
		observed[pool] = true
		if strings.EqualFold(r.State, "active") {
			active[pool]++
		}
	}
	return active, observed
}

func supplyFresh(nowMS, atMS, maxAgeMS int64) bool {
	age := nowMS - atMS
	return age <= maxAgeMS && age >= -60*1000
}

func loadRelayForWatermarkTx(ctx context.Context, tx *sql.Tx) (groups []ObservedRelayGroup, observedAtMS int64, hasObservation bool, err error) {
	err = tx.QueryRowContext(ctx, `SELECT observed_at_ms FROM source_observations WHERE source='relay'`).Scan(&observedAtMS)
	switch {
	case err == sql.ErrNoRows:
		err = nil
	case err != nil:
		return nil, 0, false, fmt.Errorf("bridgedb: supply relay observation: %w", err)
	default:
		hasObservation = true
	}
	rows, err := tx.QueryContext(ctx, `SELECT metadata_json, updated_at FROM relay_groups ORDER BY CAST(name AS INTEGER), name`)
	if err != nil {
		return nil, 0, false, fmt.Errorf("bridgedb: supply relay groups: %w", err)
	}
	defer rows.Close()
	var latestGroupUpdateMS int64
	for rows.Next() {
		var meta sql.NullString
		var updatedAtMS int64
		if err := rows.Scan(&meta, &updatedAtMS); err != nil {
			return nil, 0, false, err
		}
		if updatedAtMS > latestGroupUpdateMS {
			latestGroupUpdateMS = updatedAtMS
		}
		if !meta.Valid {
			continue
		}
		// relay_groups metadata has two historical shapes: the owner's
		// ObservedRelayGroup and the phase-1 importer's {version,pid,status}
		// wrapper. Both carry only aliases/counts, never credentials.
		var g ObservedRelayGroup
		if err := json.Unmarshal([]byte(meta.String), &g); err != nil || g.Port < 1 {
			var wrapped struct {
				Status struct {
					ID       string   `json:"id"`
					Enabled  bool     `json:"enabled"`
					Agents   int      `json:"agents"`
					Members  []string `json:"members"`
					Backends []string `json:"backends"`
				} `json:"status"`
			}
			if err := json.Unmarshal([]byte(meta.String), &wrapped); err != nil {
				continue
			}
			g = ObservedRelayGroup{
				Port: atoiPort(wrapped.Status.ID), Enabled: wrapped.Status.Enabled,
				Agents: wrapped.Status.Agents, Members: wrapped.Status.Members,
				Backends: wrapped.Status.Backends,
			}
		}
		if g.Port < 1 || g.Port > 65535 {
			continue
		}
		groups = append(groups, g)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, false, err
	}
	// A phase-1 relay mirror has no owner observation row (SyncRelayGroups
	// deliberately invalidates it). relay_groups.updated_at still carries the
	// relay status heartbeat time, so use it as the observation time instead
	// of treating imported groups as fresh forever.
	if !hasObservation && latestGroupUpdateMS > 0 {
		observedAtMS = latestGroupUpdateMS
		hasObservation = true
	}
	return groups, observedAtMS, hasObservation, nil
}

func loadProviderRowsTx(ctx context.Context, tx *sql.Tx) ([]supplyProviderRow, error) {
	rows, err := tx.QueryContext(ctx, `SELECT provider,backend,kind,state FROM provider_status`)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: supply provider status: %w", err)
	}
	defer rows.Close()
	var out []supplyProviderRow
	for rows.Next() {
		var r supplyProviderRow
		if err := rows.Scan(&r.Provider, &r.Backend, &r.Kind, &r.State); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func supplyPools(agents, active map[string]int, signals map[string]PoolSignal, classifier *supplyClassifier) []string {
	set := map[string]bool{
		SupplyPoolColab: true, SupplyPoolKaggle: true, SupplyPoolResident: true,
	}
	for _, m := range []map[string]int{agents, active} {
		for pool := range m {
			set[pool] = true
		}
	}
	for pool := range signals {
		set[pool] = true
	}
	if classifier != nil {
		for pool := range classifier.pools {
			if pool == SupplyPoolModelScope {
				set[pool] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for pool := range set {
		out = append(out, pool)
	}
	sortSupplyPools(out)
	return out
}

// RecordSupplyWatermark appends one round of pool samples, then derives and
// upserts alerts. It returns only open/close edges for inbox notification.
func (s *Store) RecordSupplyWatermark(ctx context.Context, in SupplyWatermarkInput) ([]SupplyAlertTransition, error) {
	if s.degraded != "" {
		return nil, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if in.ObservedAtMS <= 0 {
		in.ObservedAtMS = s.nowMS()
	}
	in.Policy = in.Policy.normalized()
	nowMS := in.ObservedAtMS
	var transitions []SupplyAlertTransition
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		classifier, err := loadSupplyClassifierTx(ctx, tx)
		if err != nil {
			return err
		}
		groups, relayAtMS, hasRelayObs, err := loadRelayForWatermarkTx(ctx, tx)
		if err != nil {
			return err
		}
		relayObserved := hasRelayObs && supplyFresh(nowMS, relayAtMS, in.Policy.RelayMaxAgeMS)
		if !hasRelayObs && len(groups) > 0 {
			relayObserved = true
		}
		agents := relayAgentsByPool(groups, classifier.classify)
		observedPools := relayObservedPools(groups, classifier.classify)
		providerRows, err := loadProviderRowsTx(ctx, tx)
		if err != nil {
			return err
		}
		active, providerObserved := providerActiveByPool(providerRows, classifier.classify)
		pools := supplyPools(agents, active, in.PoolSignals, classifier)
		for _, pool := range pools {
			sig := in.PoolSignals[pool]
			var successor any
			if sig.SuccessorKnown {
				successor = sig.SuccessorState
			}
			relayN := agents[pool]
			poolRelayObserved := relayObserved && observedPools[pool]
			activeN := active[pool]
			if _, err := tx.ExecContext(ctx, `INSERT INTO pool_watermark
				(observed_at_ms,pool,relay_agents,relay_observed,provider_active,provider_observed,
				 active_minus_agents,cooldown_until_max,successor_state,telemetry_bytes,
				 telemetry_observed,df_free_bytes,df_observed)
				VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
				ON CONFLICT(pool,observed_at_ms) DO UPDATE SET
				 relay_agents=excluded.relay_agents, relay_observed=excluded.relay_observed,
				 provider_active=excluded.provider_active, provider_observed=excluded.provider_observed,
				 active_minus_agents=excluded.active_minus_agents,
				 cooldown_until_max=excluded.cooldown_until_max,
				 successor_state=excluded.successor_state,
				 telemetry_bytes=excluded.telemetry_bytes,
				 telemetry_observed=excluded.telemetry_observed,
				 df_free_bytes=excluded.df_free_bytes, df_observed=excluded.df_observed`,
				nowMS, pool, relayN, boolInt(poolRelayObserved), activeN, boolInt(providerObserved[pool]),
				activeN-relayN, sig.CooldownUntilMax, successor, in.TelemetryBytes,
				boolInt(in.TelemetryObserved), in.DFFreeBytes, boolInt(in.DFObserved)); err != nil {
				return fmt.Errorf("bridgedb: supply watermark insert %s: %w", pool, err)
			}
		}
		samples, err := loadSupplySamplesTx(ctx, tx, nowMS-24*60*60*1000, nowMS)
		if err != nil {
			return err
		}
		staleTr, err := evaluateSupplyStaleTx(ctx, tx, in)
		if err != nil {
			return err
		}
		alertTrs, err := evaluateSupplyAlertsTx(ctx, tx, in, samples, pools)
		if err != nil {
			return err
		}
		if staleTr != nil {
			transitions = append(transitions, *staleTr)
		}
		transitions = append(transitions, alertTrs...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return transitions, nil
}

type supplyPoolSample struct {
	RelayAgents       int
	RelayObserved     bool
	ProviderActive    int
	ProviderObserved  bool
	ActiveMinusAgents int
	TelemetryBytes    int64
	TelemetryObserved bool
	DFFreeBytes       int64
	DFObserved        bool
}

type supplyWatermarkSample struct {
	AtMS  int64
	Pools map[string]supplyPoolSample
}

func (s supplyWatermarkSample) relayTotal() (int, bool) {
	total := 0
	known := false
	for _, p := range s.Pools {
		if p.RelayObserved {
			known = true
			total += p.RelayAgents
		}
	}
	return total, known
}

func (s supplyWatermarkSample) telemetry() (int64, bool) {
	var best int64
	known := false
	for _, p := range s.Pools {
		if p.TelemetryObserved {
			if !known || p.TelemetryBytes > best {
				best = p.TelemetryBytes
			}
			known = true
		}
	}
	return best, known
}

func (s supplyWatermarkSample) dfFree() (int64, bool) {
	var best int64
	known := false
	for _, p := range s.Pools {
		if p.DFObserved {
			if !known || p.DFFreeBytes < best {
				best = p.DFFreeBytes
			}
			known = true
		}
	}
	return best, known
}

func loadSupplySamplesTx(ctx context.Context, tx *sql.Tx, fromMS, toMS int64) ([]supplyWatermarkSample, error) {
	rows, err := tx.QueryContext(ctx, `SELECT observed_at_ms,pool,relay_agents,relay_observed,
		provider_active,provider_observed,active_minus_agents,telemetry_bytes,
		telemetry_observed,df_free_bytes,df_observed
		FROM pool_watermark WHERE observed_at_ms >= ? AND observed_at_ms <= ?
		ORDER BY observed_at_ms,pool`, fromMS, toMS)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: supply samples: %w", err)
	}
	defer rows.Close()
	byAt := map[int64]*supplyWatermarkSample{}
	for rows.Next() {
		var atMS int64
		var pool string
		var p supplyPoolSample
		var relayObs, providerObs, telemetryObs, dfObs int
		if err := rows.Scan(&atMS, &pool, &p.RelayAgents, &relayObs, &p.ProviderActive,
			&providerObs, &p.ActiveMinusAgents, &p.TelemetryBytes, &telemetryObs,
			&p.DFFreeBytes, &dfObs); err != nil {
			return nil, err
		}
		p.RelayObserved = relayObs != 0
		p.ProviderObserved = providerObs != 0
		p.TelemetryObserved = telemetryObs != 0
		p.DFObserved = dfObs != 0
		sample := byAt[atMS]
		if sample == nil {
			sample = &supplyWatermarkSample{AtMS: atMS, Pools: map[string]supplyPoolSample{}}
			byAt[atMS] = sample
		}
		sample.Pools[pool] = p
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]supplyWatermarkSample, 0, len(byAt))
	for _, sample := range byAt {
		out = append(out, *sample)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].AtMS < out[j].AtMS })
	return out, nil
}

func supplyStreakStart(samples []supplyWatermarkSample, nowMS, maxGapMS int64,
	pred func(supplyWatermarkSample) (known, active bool)) (startMS int64, ok bool) {
	if len(samples) == 0 {
		return 0, false
	}
	if nowMS-samples[len(samples)-1].AtMS > maxGapMS {
		return 0, false
	}
	prevMS := int64(0)
	for i := len(samples) - 1; i >= 0; i-- {
		sample := samples[i]
		known, active := pred(sample)
		if !known || !active {
			break
		}
		if prevMS != 0 && prevMS-sample.AtMS > maxGapMS {
			break
		}
		startMS = sample.AtMS
		prevMS = sample.AtMS
	}
	if startMS == 0 {
		return 0, false
	}
	return startMS, true
}

func supplyMarker(rule, object, state string) string {
	raw := "SUPPLY-" + rule + "-" + object + "-" + strings.ToUpper(state)
	m := strings.Map(func(r rune) rune {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		}
		return '-'
	}, raw)
	if len(m) > 200 {
		m = m[:200]
	}
	return m
}

func supplyDur(ms int64) string {
	if ms <= 0 {
		return "0s"
	}
	return time.Duration(ms * int64(time.Millisecond)).String()
}

// supplyStaleCheckpoint is the previous-sample checkpoint plus the open
// watermark_stale alert. Loading both first lets the state machine decide each
// precondition (unknown previous sample, disabled rule, open alert, hold
// window) independently from the writes it performs.
type supplyStaleCheckpoint struct {
	prevSampleAtMS int64
	hasOpen        bool
	openID         string
	openSummary    string
	openedAtMS     int64
	lastSeenAtMS   int64
}

func (c supplyStaleCheckpoint) ageMS(nowMS int64) int64 { return nowMS - c.prevSampleAtMS }

func (c supplyStaleCheckpoint) stale(nowMS, maxGapMS int64) bool {
	return c.prevSampleAtMS > 0 && c.ageMS(nowMS) > maxGapMS
}

// holdAnchorMS is the latest checkpoint at which the stale condition was
// actually observed. Using opened_at_ms alone closes the alert on the first
// healthy round after an outage longer than the hold, even though recovery
// just happened. Recovery polls deliberately do not move last_seen_at_ms, so
// the hold expires instead of sliding forward forever.
func (c supplyStaleCheckpoint) holdAnchorMS() int64 {
	if c.lastSeenAtMS > c.openedAtMS {
		return c.lastSeenAtMS
	}
	return c.openedAtMS
}

func (c supplyStaleCheckpoint) holdActive(nowMS, holdMS int64) bool {
	return nowMS-c.holdAnchorMS() < holdMS
}

func loadSupplyStaleCheckpointTx(ctx context.Context, tx *sql.Tx, nowMS int64) (supplyStaleCheckpoint, error) {
	var c supplyStaleCheckpoint
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(observed_at_ms),0) FROM pool_watermark
		WHERE observed_at_ms < ?`, nowMS).Scan(&c.prevSampleAtMS); err != nil {
		return c, fmt.Errorf("bridgedb: supply stale lookup: %w", err)
	}
	dedupe := SupplyRuleWatermarkStale + ":supply"
	err := tx.QueryRowContext(ctx, `SELECT alert_id,summary,opened_at_ms,last_seen_at_ms
		FROM supply_alerts WHERE dedupe_key=? AND state='open' LIMIT 1`, dedupe).
		Scan(&c.openID, &c.openSummary, &c.openedAtMS, &c.lastSeenAtMS)
	switch {
	case err == nil:
		c.hasOpen = true
	case err != sql.ErrNoRows:
		return c, fmt.Errorf("bridgedb: supply stale alert lookup %s: %w", dedupe, err)
	}
	return c, nil
}

func (c supplyStaleCheckpoint) observeStaleTx(ctx context.Context, tx *sql.Tx, nowMS, maxGapMS int64) (*SupplyAlertTransition, error) {
	ageMS := c.ageMS(nowMS)
	summary := fmt.Sprintf("supply watermark stale: last sample %s old > %s (observed_at_ms=%d)",
		supplyDur(ageMS), supplyDur(maxGapMS), c.prevSampleAtMS)
	if c.hasOpen {
		if _, err := tx.ExecContext(ctx, `UPDATE supply_alerts SET last_seen_at_ms=?,
			observed_value=?,threshold_value=?,summary=?,updated_at_ms=? WHERE alert_id=?`,
			nowMS, float64(ageMS), float64(maxGapMS), summary, nowMS, c.openID); err != nil {
			return nil, err
		}
		return nil, nil
	}
	dedupe := SupplyRuleWatermarkStale + ":supply"
	alertID := StableID("supply_alert", fmt.Sprintf("%s\x00%d", dedupe, nowMS))
	if _, err := tx.ExecContext(ctx, `INSERT INTO supply_alerts
		(alert_id,dedupe_key,rule,object,state,severity,opened_at_ms,last_seen_at_ms,
		 closed_at_ms,observed_value,threshold_value,summary,updated_at_ms)
		VALUES(?,?,?,'supply','open','critical',?,?,0,?,?,?,?)`,
		alertID, dedupe, SupplyRuleWatermarkStale, nowMS, nowMS,
		float64(ageMS), float64(maxGapMS), summary, nowMS); err != nil {
		return nil, fmt.Errorf("bridgedb: supply stale alert open %s: %w", dedupe, err)
	}
	return &SupplyAlertTransition{
		AlertID: alertID, DedupeKey: dedupe, Rule: SupplyRuleWatermarkStale, Object: "supply",
		State: SupplyAlertOpen, Marker: supplyMarker(SupplyRuleWatermarkStale, "supply", SupplyAlertOpen),
		Summary: summary, ObservedAtMS: nowMS,
	}, nil
}

func (c supplyStaleCheckpoint) holdTx(ctx context.Context, tx *sql.Tx, nowMS int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE supply_alerts SET updated_at_ms=? WHERE alert_id=?`, nowMS, c.openID)
	return err
}

func (c supplyStaleCheckpoint) closeTx(ctx context.Context, tx *sql.Tx, nowMS int64) (*SupplyAlertTransition, error) {
	dedupe := SupplyRuleWatermarkStale + ":supply"
	if _, err := tx.ExecContext(ctx, `UPDATE supply_alerts SET state='closed',
		closed_at_ms=?,last_seen_at_ms=?,updated_at_ms=? WHERE alert_id=? AND state='open'`,
		nowMS, nowMS, nowMS, c.openID); err != nil {
		return nil, fmt.Errorf("bridgedb: supply stale alert close %s: %w", dedupe, err)
	}
	return &SupplyAlertTransition{
		AlertID: c.openID, DedupeKey: dedupe, Rule: SupplyRuleWatermarkStale, Object: "supply",
		State: SupplyAlertClosed, Marker: supplyMarker(SupplyRuleWatermarkStale, "supply", SupplyAlertClosed),
		Summary: "recovered: " + c.openSummary, ObservedAtMS: nowMS,
	}, nil
}

// evaluateSupplyStaleTx alerts when a new round arrives after a gap longer
// than SampleMaxGapMS. This is the only rule that looks at the previous sample
// checkpoint rather than the current one: a stopped collector cannot evaluate
// anything, but the first round after the stop must not silently resume. The
// alert is held for StaleHoldMS after the latest stale checkpoint so a keeper
// poll can still see it.
func evaluateSupplyStaleTx(ctx context.Context, tx *sql.Tx, in SupplyWatermarkInput) (*SupplyAlertTransition, error) {
	pol := in.Policy
	nowMS := in.ObservedAtMS
	c, err := loadSupplyStaleCheckpointTx(ctx, tx, nowMS)
	if err != nil {
		return nil, err
	}
	if pol.StaleAlertDisabled {
		return nil, nil
	}
	if c.stale(nowMS, pol.SampleMaxGapMS) {
		return c.observeStaleTx(ctx, tx, nowMS, pol.SampleMaxGapMS)
	}
	if !c.hasOpen {
		return nil, nil
	}
	if c.holdActive(nowMS, pol.StaleHoldMS) {
		return nil, c.holdTx(ctx, tx, nowMS)
	}
	return c.closeTx(ctx, tx, nowMS)
}

func applySupplyRuleTx(ctx context.Context, tx *sql.Tx, samples []supplyWatermarkSample,
	nowMS, maxGapMS int64, rule, object, severity, summary string,
	observedValue, thresholdValue float64, requiredMS int64,
	pred func(supplyWatermarkSample) (known, active bool)) (*SupplyAlertTransition, error) {
	if len(samples) == 0 {
		return nil, nil
	}
	known, active := pred(samples[len(samples)-1])
	if !known {
		return nil, nil
	}
	dedupe := rule + ":" + object
	var openID, openSummary string
	err := tx.QueryRowContext(ctx, `SELECT alert_id,summary FROM supply_alerts
		WHERE dedupe_key=? AND state='open' LIMIT 1`, dedupe).Scan(&openID, &openSummary)
	hasOpen := err == nil
	if err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("bridgedb: supply alert lookup %s: %w", dedupe, err)
	}
	if active {
		if hasOpen {
			_, err := tx.ExecContext(ctx, `UPDATE supply_alerts SET last_seen_at_ms=?,
				observed_value=?,threshold_value=?,summary=?,updated_at_ms=? WHERE alert_id=?`,
				nowMS, observedValue, thresholdValue, summary, nowMS, openID)
			return nil, err
		}
		startMS, ok := supplyStreakStart(samples, nowMS, maxGapMS, pred)
		if !ok || nowMS-startMS < requiredMS {
			return nil, nil
		}
		alertID := StableID("supply_alert", fmt.Sprintf("%s\x00%d", dedupe, nowMS))
		if _, err := tx.ExecContext(ctx, `INSERT INTO supply_alerts
			(alert_id,dedupe_key,rule,object,state,severity,opened_at_ms,last_seen_at_ms,
			 closed_at_ms,observed_value,threshold_value,summary,updated_at_ms)
			VALUES(?,?,?,?,'open',?,?,?,0,?,?,?,?)`,
			alertID, dedupe, rule, object, severity, nowMS, nowMS,
			observedValue, thresholdValue, summary, nowMS); err != nil {
			return nil, fmt.Errorf("bridgedb: supply alert open %s: %w", dedupe, err)
		}
		return &SupplyAlertTransition{
			AlertID: alertID, DedupeKey: dedupe, Rule: rule, Object: object,
			State: SupplyAlertOpen, Marker: supplyMarker(rule, object, SupplyAlertOpen),
			Summary: summary, ObservedAtMS: nowMS,
		}, nil
	}
	if !hasOpen {
		return nil, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE supply_alerts SET state='closed',
		closed_at_ms=?,last_seen_at_ms=?,updated_at_ms=? WHERE alert_id=? AND state='open'`,
		nowMS, nowMS, nowMS, openID); err != nil {
		return nil, fmt.Errorf("bridgedb: supply alert close %s: %w", dedupe, err)
	}
	return &SupplyAlertTransition{
		AlertID: openID, DedupeKey: dedupe, Rule: rule, Object: object,
		State: SupplyAlertClosed, Marker: supplyMarker(rule, object, SupplyAlertClosed),
		Summary: "recovered: " + openSummary, ObservedAtMS: nowMS,
	}, nil
}

func supplyTelemetryRate(samples []supplyWatermarkSample, minSpanMS int64) (rate float64, bytes int64, known bool) {
	var firstAt, lastAt, firstBytes, lastBytes int64
	found := false
	for _, sample := range samples {
		b, ok := sample.telemetry()
		if !ok {
			continue
		}
		if !found {
			firstAt, firstBytes = sample.AtMS, b
			found = true
		}
		lastAt, lastBytes = sample.AtMS, b
	}
	if !found || lastAt <= firstAt {
		return 0, 0, false
	}
	if lastBytes < firstBytes {
		return 0, 0, false // counter reset/rotation, not growth
	}
	span := lastAt - firstAt
	if span < minSpanMS {
		return 0, 0, false
	}
	rate = float64(lastBytes-firstBytes) * float64(24*60*60*1000) / float64(span)
	return rate, lastBytes, true
}

func evaluateSupplyAlertsTx(ctx context.Context, tx *sql.Tx, in SupplyWatermarkInput,
	samples []supplyWatermarkSample, pools []string) ([]SupplyAlertTransition, error) {
	if len(samples) == 0 {
		return nil, nil
	}
	pol := in.Policy
	nowMS := in.ObservedAtMS
	latest := samples[len(samples)-1]
	var out []SupplyAlertTransition
	add := func(tr *SupplyAlertTransition, err error) error {
		if err != nil {
			return err
		}
		if tr != nil {
			out = append(out, *tr)
		}
		return nil
	}

	if total, known := latest.relayTotal(); known {
		summary := fmt.Sprintf("total relay_agents=%d <= %d for %s", total, pol.TotalAgentsLow, supplyDur(pol.TotalAgentsForMS))
		if err := add(applySupplyRuleTx(ctx, tx, samples, nowMS, pol.SampleMaxGapMS,
			SupplyRuleTotalAgentsLow, "total", "critical", summary,
			float64(total), float64(pol.TotalAgentsLow), pol.TotalAgentsForMS,
			func(s supplyWatermarkSample) (bool, bool) {
				t, known := s.relayTotal()
				return known, known && t <= pol.TotalAgentsLow
			})); err != nil {
			return nil, err
		}
	}

	for _, pool := range pools {
		row, ok := latest.Pools[pool]
		if !ok {
			continue
		}
		agents := row.RelayAgents
		summary := fmt.Sprintf("%s relay_agents=%d (<%d immediate or <%d for %s)",
			pool, agents, pol.PoolAgentsImmediate, pol.PoolAgentsLow, supplyDur(pol.PoolAgentsForMS))
		required := pol.PoolAgentsForMS
		if agents < pol.PoolAgentsImmediate {
			required = 0
		}
		if err := add(applySupplyRuleTx(ctx, tx, samples, nowMS, pol.SampleMaxGapMS,
			SupplyRulePoolAgentsLow, pool, "warn", summary,
			float64(agents), float64(pol.PoolAgentsLow), required,
			func(s supplyWatermarkSample) (bool, bool) {
				p, ok := s.Pools[pool]
				if !ok || !p.RelayObserved {
					return false, false
				}
				return true, p.RelayAgents < pol.PoolAgentsLow
			})); err != nil {
			return nil, err
		}

		if row.ProviderObserved {
			summary := fmt.Sprintf("%s provider_active=%d relay_agents=%d gap=%d for %s",
				pool, row.ProviderActive, row.RelayAgents, row.ActiveMinusAgents, supplyDur(pol.ActiveGapForMS))
			if err := add(applySupplyRuleTx(ctx, tx, samples, nowMS, pol.SampleMaxGapMS,
				SupplyRuleActiveGap, pool, "warn", summary,
				float64(row.ActiveMinusAgents), float64(pol.ActiveGap), pol.ActiveGapForMS,
				func(s supplyWatermarkSample) (bool, bool) {
					p, ok := s.Pools[pool]
					if !ok || !p.RelayObserved || !p.ProviderObserved {
						return false, false
					}
					return true, p.ActiveMinusAgents >= pol.ActiveGap
				})); err != nil {
				return nil, err
			}
		}
	}

	rate, telemetryBytes, rateKnown := supplyTelemetryRate(samples, pol.TelemetryMinSpanMS)
	if rateKnown {
		summary := fmt.Sprintf("telemetry growth %.1f MiB/day > %.1f MiB/day (bytes=%d)",
			rate/float64(1<<20), float64(pol.TelemetryBytesPerDay)/float64(1<<20), telemetryBytes)
		if err := add(applySupplyRuleTx(ctx, tx, samples, nowMS, pol.SampleMaxGapMS,
			SupplyRuleTelemetry, "telemetry", "warn", summary,
			rate, float64(pol.TelemetryBytesPerDay), 0,
			func(s supplyWatermarkSample) (bool, bool) {
				if s.AtMS != nowMS {
					return false, false
				}
				return true, rate > float64(pol.TelemetryBytesPerDay)
			})); err != nil {
			return nil, err
		}
	}

	if free, ok := latest.dfFree(); ok {
		summary := fmt.Sprintf("df_free=%.1f GiB < %.1f GiB", float64(free)/float64(1<<30), float64(pol.DFFreeMinBytes)/float64(1<<30))
		if err := add(applySupplyRuleTx(ctx, tx, samples, nowMS, pol.SampleMaxGapMS,
			SupplyRuleDiskFree, "disk", "critical", summary,
			float64(free), float64(pol.DFFreeMinBytes), 0,
			func(s supplyWatermarkSample) (bool, bool) {
				if s.AtMS != nowMS {
					return false, false
				}
				free, ok := s.dfFree()
				return ok, ok && free < pol.DFFreeMinBytes
			})); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// SupplySummary returns the latest per-pool watermark and all open alerts.
func (s *Store) SupplySummary(ctx context.Context) (SupplySummary, error) {
	if s.degraded != "" {
		return SupplySummary{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	var out SupplySummary
	rows, err := s.db.QueryContext(ctx, `SELECT observed_at_ms,pool,relay_agents,relay_observed,
		provider_active,provider_observed,active_minus_agents,cooldown_until_max,successor_state
		FROM pool_watermark WHERE observed_at_ms=(SELECT MAX(observed_at_ms) FROM pool_watermark)
		ORDER BY pool`)
	if err != nil {
		return SupplySummary{}, fmt.Errorf("bridgedb: supply summary: %w", err)
	}
	for rows.Next() {
		var p SupplyPoolSummary
		var relayObs, providerObs int
		var successor sql.NullString
		if err := rows.Scan(&p.ObservedAtMS, &p.Pool, &p.RelayAgents, &relayObs,
			&p.ProviderActive, &providerObs, &p.ActiveMinusAgents,
			&p.CooldownUntilMax, &successor); err != nil {
			rows.Close()
			return SupplySummary{}, err
		}
		p.RelayObserved = relayObs != 0
		p.ProviderObserved = providerObs != 0
		if successor.Valid {
			p.SuccessorState = successor.String
		}
		if p.ObservedAtMS > out.ObservedAtMS {
			out.ObservedAtMS = p.ObservedAtMS
		}
		out.Pools = append(out.Pools, p)
	}
	if err := rows.Close(); err != nil {
		return SupplySummary{}, err
	}
	sort.Slice(out.Pools, func(i, j int) bool { return supplyPoolRank(out.Pools[i].Pool) < supplyPoolRank(out.Pools[j].Pool) })
	arows, err := s.db.QueryContext(ctx, `SELECT dedupe_key,rule,object,summary,opened_at_ms,last_seen_at_ms
		FROM supply_alerts WHERE state='open' ORDER BY rule,object`)
	if err != nil {
		return SupplySummary{}, fmt.Errorf("bridgedb: supply open alerts: %w", err)
	}
	defer arows.Close()
	for arows.Next() {
		var a SupplyAlertSummary
		if err := arows.Scan(&a.DedupeKey, &a.Rule, &a.Object, &a.Summary, &a.OpenedAtMS, &a.LastSeenAtMS); err != nil {
			return SupplySummary{}, err
		}
		out.OpenAlerts = append(out.OpenAlerts, a)
	}
	return out, arows.Err()
}

func atoiPort(v string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(v))
	return n
}
