package bridgedb

// Phase-1 relay current-state mirror. relay_groups stores the same display
// fields that relay-status.json carries, but never tokens, enrollment codes, or
// other credentials. relay_agents is intentionally left for phase 2: the
// legacy status file only exposes aggregate member names, not authenticated
// agent identities/addresses.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// RelayGroup is the unified current-state row for one relay listen group.
type RelayGroup struct {
	RelayGroupID string `json:"relay_group_id"`
	Name         string `json:"name"`
	Listen       string `json:"listen,omitempty"`
	Enabled      bool   `json:"enabled"`
	ControlState string `json:"control_state"`
	UpdatedAt    int64  `json:"updated_at"`
	MetadataJSON string `json:"metadata_json,omitempty"`
}

// StableID returns a deterministic UUID-shaped identifier for a legacy natural
// key. Phase 1 can therefore use relay group names/ports without rewriting the
// old files first; a future migration can keep the same IDs.
func StableID(namespace, key string) string {
	sum := sha256.Sum256([]byte(namespace + "\x00" + key))
	var b [16]byte
	copy(b[:], sum[:16])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	var dst [36]byte
	hex.Encode(dst[0:8], b[0:4])
	dst[8] = '-'
	hex.Encode(dst[9:13], b[4:6])
	dst[13] = '-'
	hex.Encode(dst[14:18], b[6:8])
	dst[18] = '-'
	hex.Encode(dst[19:23], b[8:10])
	dst[23] = '-'
	hex.Encode(dst[24:36], b[10:16])
	return string(dst[:])
}

// SyncRelayGroups upserts the complete current snapshot. prune removes rows
// older than 60s that are absent from groups, so a restarted relay process
// clears its own stale ports without deleting a concurrently-running process's
// fresh rows. Metadata must stay <=4096 bytes (schema v1 limit).
func (s *Store) SyncRelayGroups(ctx context.Context, groups []RelayGroup, prune bool) error {
	if s.degraded != "" {
		return fmt.Errorf("bridgedb: degraded: %s", s.degraded)
	}
	now := s.nowMS()
	seenNames := make(map[string]bool, len(groups))
	seenIDs := make(map[string]bool, len(groups))
	normalized := make([]RelayGroup, 0, len(groups))
	for _, g := range groups {
		g.Name = strings.TrimSpace(g.Name)
		if g.Name == "" {
			return fmt.Errorf("%w: relay group name required", ErrInvalid)
		}
		if seenNames[g.Name] {
			return fmt.Errorf("%w: duplicate relay group name %q", ErrInvalid, g.Name)
		}
		seenNames[g.Name] = true
		if g.RelayGroupID == "" {
			g.RelayGroupID = StableID("relay_group", g.Name)
		}
		if seenIDs[g.RelayGroupID] {
			return fmt.Errorf("%w: duplicate relay_group_id %q", ErrInvalid, g.RelayGroupID)
		}
		seenIDs[g.RelayGroupID] = true
		if g.ControlState == "" {
			if g.Enabled {
				g.ControlState = "active"
			} else {
				g.ControlState = "disabled"
			}
		}
		switch g.ControlState {
		case "active", "draining", "disabled":
		default:
			return fmt.Errorf("%w: relay control_state %q", ErrInvalid, g.ControlState)
		}
		if g.UpdatedAt == 0 {
			g.UpdatedAt = now
		}
		meta, err := normalizeJSON(g.MetadataJSON, 4096)
		if err != nil {
			return err
		}
		g.MetadataJSON = meta
		normalized = append(normalized, g)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("bridgedb: begin relay sync: %w", err)
	}
	defer tx.Rollback()
	// A phase-1 partial mirror cannot preserve a complete owner watermark.
	// Invalidate it transactionally when falling back to direct writers.
	if _, err := tx.ExecContext(ctx, `DELETE FROM source_observations WHERE source='relay'`); err != nil {
		return fmt.Errorf("bridgedb: invalidate relay observation: %w", err)
	}
	if prune {
		cutoff := now - 60_000
		if len(normalized) == 0 {
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM relay_groups WHERE updated_at < ?`, cutoff); err != nil {
				return fmt.Errorf("bridgedb: prune relay groups: %w", err)
			}
		} else {
			placeholders := strings.TrimRight(strings.Repeat("?,", len(normalized)), ",")
			args := make([]any, 0, len(normalized)+1)
			args = append(args, cutoff)
			for _, g := range normalized {
				args = append(args, g.Name)
			}
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM relay_groups WHERE updated_at < ? AND name NOT IN (`+placeholders+`)`, args...); err != nil {
				return fmt.Errorf("bridgedb: prune relay groups: %w", err)
			}
		}
	}
	for _, g := range normalized {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO relay_groups(relay_group_id,name,listen,enabled,control_state,updated_at,metadata_json)
			VALUES(?,?,?,?,?,?,?)
			ON CONFLICT(name) DO UPDATE SET
				relay_group_id=excluded.relay_group_id,
				listen=excluded.listen,
				enabled=excluded.enabled,
				control_state=excluded.control_state,
				updated_at=excluded.updated_at,
				metadata_json=excluded.metadata_json`,
			g.RelayGroupID, g.Name, g.Listen, boolInt(g.Enabled), g.ControlState,
			g.UpdatedAt, g.MetadataJSON)
		if err != nil {
			return fmt.Errorf("bridgedb: upsert relay group %q: %w", g.Name, err)
		}
	}
	// Phase-1/direct mirror path shares the exact same single writer as the
	// owner snapshot path so every relay producer materializes real agent rows.
	observedAtMS := int64(0)
	for _, g := range normalized {
		if g.UpdatedAt > observedAtMS {
			observedAtMS = g.UpdatedAt
		}
	}
	if err := syncRelayAgentsTx(ctx, tx, relayGroupsFromRows(normalized), observedAtMS, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("bridgedb: commit relay sync: %w", err)
	}
	return nil
}

// ListRelayGroups returns current rows sorted by stable group name.
func (s *Store) ListRelayGroups(ctx context.Context) ([]RelayGroup, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT relay_group_id,name,listen,enabled,control_state,updated_at,metadata_json
		 FROM relay_groups ORDER BY name ASC`)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: list relay groups: %w", err)
	}
	defer rows.Close()
	out := make([]RelayGroup, 0)
	for rows.Next() {
		var g RelayGroup
		var enabled int
		if err := rows.Scan(&g.RelayGroupID, &g.Name, &g.Listen, &enabled,
			&g.ControlState, &g.UpdatedAt, &g.MetadataJSON); err != nil {
			return nil, fmt.Errorf("bridgedb: scan relay group: %w", err)
		}
		g.Enabled = enabled != 0
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("bridgedb: iterate relay groups: %w", err)
	}
	return out, nil
}

// GetRelayGroup looks up by name (legacy id) for tests/CLI.
func (s *Store) GetRelayGroup(ctx context.Context, name string) (RelayGroup, error) {
	var g RelayGroup
	var enabled int
	err := s.db.QueryRowContext(ctx,
		`SELECT relay_group_id,name,listen,enabled,control_state,updated_at,metadata_json
		 FROM relay_groups WHERE name=?`, name).
		Scan(&g.RelayGroupID, &g.Name, &g.Listen, &enabled,
			&g.ControlState, &g.UpdatedAt, &g.MetadataJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return RelayGroup{}, ErrNotFound
	}
	if err != nil {
		return RelayGroup{}, fmt.Errorf("bridgedb: get relay group: %w", err)
	}
	g.Enabled = enabled != 0
	return g, nil
}
