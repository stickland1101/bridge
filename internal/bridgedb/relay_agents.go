package bridgedb

// Phase-2 relay agent current-state mirror. relay_agents is materialized from
// the same complete relay observation that feeds relay_groups/pool_watermark:
// one row per relay-accepted agent, classified to by_pool (colab/kaggle/
// resident) with the source heartbeat timestamp as freshness. The JSON status
// file remains authoritative; this table exists so dash/keeper can read real
// rows and so stale observations are explicit UNKNOWN instead of an empty 0.
//
// Retention is explicit: the writer prunes rows absent from the current
// snapshot after 60s (same safety window as relay_groups), and
// PruneRelayAgents provides an operator maintenance exit for rows older than
// the freshness horizon. Tokens/enrollment codes/remote addresses are never
// stored.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/stickland1101/bridge/internal/backendname"
)

const (
	// RelayAgentAbsentPruneMS matches SyncRelayGroups' 60s absent-row guard.
	RelayAgentAbsentPruneMS = int64(60_000)
	// DefaultRelayAgentRetentionMS is the explicit expired-row retention exit.
	DefaultRelayAgentRetentionMS = int64(5 * 60 * 1000)
)

type relayAgentMetadata struct {
	Pool         string `json:"pool"`
	ByPool       string `json:"by_pool"`
	ObservedAtMS int64  `json:"observed_at_ms"`
	Freshness    string `json:"freshness"`
}

// RelayAgentRetentionPolicy controls explicit relay_agents expiry cleanup.
type RelayAgentRetentionPolicy struct {
	MaxAgeMS int64 `json:"max_age_ms"`
	DryRun   bool  `json:"dry_run,omitempty"`
}

// RelayAgentPruneResult reports one relay_agents retention pass.
type RelayAgentPruneResult struct {
	Matched   int64 `json:"matched"`
	Deleted   int64 `json:"deleted"`
	Remaining int64 `json:"remaining"`
	CutoffMS  int64 `json:"cutoff_ms"`
	MaxAgeMS  int64 `json:"max_age_ms"`
	DryRun    bool  `json:"dry_run,omitempty"`
}

// PruneRelayAgents removes agent rows whose freshness timestamp is older than
// MaxAgeMS. It is explicit-only (writes never call it implicitly beyond the
// 60s absent-row prune) and safe to retry.
func (s *Store) PruneRelayAgents(ctx context.Context, p RelayAgentRetentionPolicy) (RelayAgentPruneResult, error) {
	if s == nil || s.db == nil {
		return RelayAgentPruneResult{}, fmt.Errorf("%w: nil store", ErrInvalid)
	}
	if s.degraded != "" {
		return RelayAgentPruneResult{}, fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	if p.MaxAgeMS < 0 {
		return RelayAgentPruneResult{}, fmt.Errorf("%w: relay agent retention must be >= 0", ErrInvalid)
	}
	maxAge := p.MaxAgeMS
	if maxAge == 0 {
		maxAge = DefaultRelayAgentRetentionMS
	}
	cutoff := s.nowMS() - maxAge
	res := RelayAgentPruneResult{CutoffMS: cutoff, MaxAgeMS: maxAge, DryRun: p.DryRun}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM relay_agents WHERE last_seen_at < ?`, cutoff).Scan(&res.Matched); err != nil {
		return RelayAgentPruneResult{}, fmt.Errorf("bridgedb: count expired relay agents: %w", err)
	}
	res.Deleted = res.Matched
	if p.DryRun || res.Matched == 0 {
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM relay_agents`).Scan(&res.Remaining); err != nil {
			return RelayAgentPruneResult{}, fmt.Errorf("bridgedb: count relay agents: %w", err)
		}
		return res, nil
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM relay_agents WHERE last_seen_at < ?`, cutoff); err != nil {
		return RelayAgentPruneResult{}, fmt.Errorf("bridgedb: prune relay agents: %w", err)
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM relay_agents`).Scan(&res.Remaining); err != nil {
		return RelayAgentPruneResult{}, fmt.Errorf("bridgedb: count relay agents after prune: %w", err)
	}
	return res, nil
}

// syncRelayAgentsTx is the single writer implementation for relay_agents. It
// is called inside the same transaction that replaces relay_groups, so the
// group count and per-agent rows cannot diverge on a crash.
func syncRelayAgentsTx(ctx context.Context, tx *sql.Tx, groups []ObservedRelayGroup, observedAtMS, nowMS int64) error {
	if observedAtMS <= 0 {
		observedAtMS = nowMS
	}
	classifier, err := loadSupplyClassifierTx(ctx, tx)
	if err != nil {
		return err
	}
	type agentRow struct {
		id       string
		groupID  string
		backend  string
		name     string
		state    string
		pool     string
		metaJSON string
	}
	freshness := "fresh"
	if observedAtMS > nowMS+60_000 || nowMS-observedAtMS > DefaultRelayAgentRetentionMS {
		freshness = "stale"
	}
	seen := map[string]bool{}
	rows := make([]agentRow, 0)
	groupSeen := map[string]bool{}
	// Deterministic complete snapshot: sort by port (same order as owner
	// normalization) and per-group member list.
	sorted := append([]ObservedRelayGroup(nil), groups...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Port < sorted[j].Port })
	backendSet := func(g ObservedRelayGroup) map[string]bool {
		out := map[string]bool{}
		for _, b := range g.Backends {
			out[strings.TrimSpace(b)] = true
		}
		return out
	}
	add := func(g ObservedRelayGroup, groupID string, name, backend, pool string) error {
		// One writable identity: legacy agent/unicom-win spellings are
		// normalized before the unique key, so the mirror cannot hold two
		// rows for the same resident backend. Raw names remain in relay-status
		// (the authoritative source) until the alias exit date.
		name = backendname.Canonical(name)
		backend = backendname.Canonical(backend)
		if name == "" {
			return nil
		}
		key := groupID + "\x00" + name
		if seen[key] {
			return nil
		}
		seen[key] = true
		meta := relayAgentMetadata{
			Pool: pool, ByPool: pool, ObservedAtMS: observedAtMS, Freshness: freshness,
		}
		raw, _ := json.Marshal(meta)
		state := "online"
		if !g.Enabled {
			state = "offline"
		}
		rows = append(rows, agentRow{
			id: StableID("relay_agent", key), groupID: groupID, backend: backend,
			name: name, state: state, pool: pool, metaJSON: string(raw),
		})
		return nil
	}
	for _, g := range sorted {
		if g.Port < 1 || g.Port > 65535 || g.Agents <= 0 {
			continue
		}
		groupName := fmt.Sprintf("%d", g.Port)
		groupID := StableID("relay_group", groupName)
		groupSeen[groupID] = true
		backends := backendSet(g)
		members := append([]string(nil), g.Members...)
		sort.Strings(members)
		attributed := 0
		for _, m := range members {
			if attributed >= g.Agents {
				break
			}
			pool := classifier.classify(m)
			backend := ""
			if backends[m] {
				backend = m
			}
			if err := add(g, groupID, m, backend, pool); err != nil {
				return err
			}
			attributed++
		}
		extra := g.Agents - attributed
		if extra <= 0 {
			continue
		}
		// Relay status carries the accepted count plus policy member aliases;
		// when count exceeds named members, distribute the anonymous remainder
		// by backend pool weights (resident fallback) deterministically.
		weights := map[string]int{}
		for _, b := range g.Backends {
			weights[classifier.classify(b)]++
		}
		if len(weights) == 0 {
			weights[SupplyPoolResident] = 1
		}
		keys := make([]string, 0, len(weights))
		total := 0
		for k, w := range weights {
			keys = append(keys, k)
			total += w
		}
		sort.Strings(keys)
		assigned := 0
		extraPools := make([]string, 0, extra)
		for _, k := range keys {
			part := extra * weights[k] / total
			for i := 0; i < part; i++ {
				extraPools = append(extraPools, k)
			}
			assigned += part
		}
		for i := 0; assigned < extra; i++ {
			extraPools = append(extraPools, keys[i%len(keys)])
			assigned++
		}
		for i, pool := range extraPools {
			name := fmt.Sprintf("anonymous-%03d", i+1)
			if err := add(g, groupID, name, "", pool); err != nil {
				return err
			}
		}
	}
	cutoff := nowMS - RelayAgentAbsentPruneMS
	if len(rows) == 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM relay_agents WHERE last_seen_at < ?`, cutoff); err != nil {
			return fmt.Errorf("bridgedb: prune relay agents: %w", err)
		}
	} else {
		placeholders := strings.TrimRight(strings.Repeat("?,", len(rows)), ",")
		args := make([]any, 0, len(rows)+1)
		args = append(args, cutoff)
		for _, r := range rows {
			args = append(args, r.id)
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM relay_agents WHERE last_seen_at < ? AND relay_agent_id NOT IN (`+placeholders+`)`, args...); err != nil {
			return fmt.Errorf("bridgedb: prune stale relay agents: %w", err)
		}
	}
	for _, r := range rows {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO relay_agents(relay_agent_id,relay_group_id,backend_id,name,state,remote_addr,version,connected_at,last_seen_at,reason,metadata_json)
			VALUES(?,?,?,?,?,'','',?,?, '',?)
			ON CONFLICT(relay_group_id,name) DO UPDATE SET
				relay_agent_id=excluded.relay_agent_id,
				backend_id=excluded.backend_id,
				state=excluded.state,
				last_seen_at=excluded.last_seen_at,
				reason='',
				metadata_json=excluded.metadata_json`,
			r.id, r.groupID, r.backend, r.name, r.state, observedAtMS, observedAtMS, r.metaJSON); err != nil {
			return fmt.Errorf("bridgedb: upsert relay agent %q: %w", r.name, err)
		}
	}
	return nil
}

// relayGroupsFromRows converts RelayGroup metadata (both owner metadata and
// phase-1 wrapper shapes) back into the canonical observation shape used by
// the shared agent mirror.
func relayGroupsFromRows(rows []RelayGroup) []ObservedRelayGroup {
	out := make([]ObservedRelayGroup, 0, len(rows))
	for _, row := range rows {
		g := ObservedRelayGroup{Port: atoiPort(row.Name), Enabled: row.Enabled}
		meta := strings.TrimSpace(row.MetadataJSON)
		if meta != "" && meta != "{}" {
			var observed ObservedRelayGroup
			if err := json.Unmarshal([]byte(meta), &observed); err == nil && observed.Port >= 1 && observed.Port <= 65535 {
				g = observed
			} else {
				var wrapped struct {
					Status struct {
						ID       string   `json:"id"`
						Enabled  bool     `json:"enabled"`
						Agents   int      `json:"agents"`
						Members  []string `json:"members"`
						Backends []string `json:"backends"`
					} `json:"status"`
				}
				if err := json.Unmarshal([]byte(meta), &wrapped); err == nil {
					port := atoiPort(wrapped.Status.ID)
					if port >= 1 && port <= 65535 {
						g = ObservedRelayGroup{
							Port: port, Enabled: wrapped.Status.Enabled,
							Agents: wrapped.Status.Agents, Members: wrapped.Status.Members,
							Backends: wrapped.Status.Backends,
						}
					}
				}
			}
		}
		if g.Port < 1 || g.Port > 65535 {
			continue
		}
		out = append(out, g)
	}
	return out
}

// RelayAgentSummary is a current relay_agents row for CLI/tests.
type RelayAgentSummary struct {
	RelayAgentID string `json:"relay_agent_id"`
	GroupID      string `json:"relay_group_id"`
	Name         string `json:"name"`
	State        string `json:"state"`
	LastSeenAt   int64  `json:"last_seen_at"`
	Pool         string `json:"pool"`
}

// ListRelayAgents returns current relay_agents rows with metadata pool.
func (s *Store) ListRelayAgents(ctx context.Context) ([]RelayAgentSummary, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT relay_agent_id,relay_group_id,name,state,last_seen_at,metadata_json
		FROM relay_agents ORDER BY relay_group_id,name`)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: list relay agents: %w", err)
	}
	defer rows.Close()
	out := make([]RelayAgentSummary, 0)
	for rows.Next() {
		var r RelayAgentSummary
		var meta string
		if err := rows.Scan(&r.RelayAgentID, &r.GroupID, &r.Name, &r.State, &r.LastSeenAt, &meta); err != nil {
			return nil, fmt.Errorf("bridgedb: scan relay agent: %w", err)
		}
		var m relayAgentMetadata
		if json.Unmarshal([]byte(meta), &m) == nil {
			r.Pool = m.Pool
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("bridgedb: iterate relay agents: %w", err)
	}
	return out, nil
}
