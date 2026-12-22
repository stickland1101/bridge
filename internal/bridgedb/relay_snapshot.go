package bridgedb

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
)

const (
	maxRelaySnapshotGroups = 64
	maxRelayNamesPerGroup  = 128
	MaxRelaySnapshotBytes  = 256 << 10
)

// RelaySnapshot is the v1 owner input. It is a complete observation from ONE
// relay publisher, not a patch or authenticated registry of agent identities.
// Only policy aliases and counts are accepted, not diagnostic text, URLs,
// addresses, arbitrary metadata, or credentials.
type RelaySnapshot struct {
	ObservedAtMS int64                `json:"observed_at_ms"`
	Groups       []ObservedRelayGroup `json:"groups"`
}

type ObservedRelayGroup struct {
	Port     int      `json:"port"`
	Enabled  bool     `json:"enabled"`
	Agents   int      `json:"agents"`
	Members  []string `json:"members"`
	Backends []string `json:"backends"`
}

// RelayObservation describes the last successfully committed snapshot.
// Revision changes with rows, not heartbeats. It is not an event cursor.
type RelayObservation struct {
	RelaySnapshot
	Revision int64 `json:"revision"`
}

var relayAlias = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

func normalizedRelayNames(names []string) ([]string, error) {
	if len(names) > maxRelayNamesPerGroup {
		return nil, ErrInvalid
	}
	out := append([]string{}, names...)
	slices.Sort(out)
	for i, name := range out {
		if !relayAlias.MatchString(name) || (i > 0 && name == out[i-1]) {
			return nil, ErrInvalid
		}
	}
	return out, nil
}

func normalizeRelaySnapshot(in RelaySnapshot, now int64) ([]ObservedRelayGroup, string, error) {
	if in.ObservedAtMS <= 0 || in.ObservedAtMS > now+30_000 || in.Groups == nil || len(in.Groups) > maxRelaySnapshotGroups {
		return nil, "", ErrInvalid
	}
	rows := append([]ObservedRelayGroup{}, in.Groups...)
	slices.SortFunc(rows, func(a, b ObservedRelayGroup) int { return cmp.Compare(a.Port, b.Port) })
	for i := range rows {
		g := &rows[i]
		if g.Port < 1 || g.Port > 65535 || g.Agents < 0 || g.Agents > 1_000_000 || (i > 0 && g.Port == rows[i-1].Port) {
			return nil, "", ErrInvalid
		}
		var err error
		if g.Members, err = normalizedRelayNames(g.Members); err != nil {
			return nil, "", err
		}
		if g.Backends, err = normalizedRelayNames(g.Backends); err != nil {
			return nil, "", err
		}
		// relay_groups uses the existing v1 metadata width bound.
		raw, _ := json.Marshal(g)
		if len(raw) > 4096 {
			return nil, "", ErrInvalid
		}
	}
	canonical, _ := json.Marshal(rows)
	if len(canonical) > MaxRelaySnapshotBytes-128 {
		return nil, "", ErrInvalid
	}
	sum := sha256.Sum256(canonical)
	return rows, hex.EncodeToString(sum[:]), nil
}

// PublishRelaySnapshot atomically replaces complete relay current state and
// records its coverage. Identical retransmissions have no side effects;
// advancing a heartbeat changes only the source watermark. The append-only
// events log receives a row only for a structural change.
func (s *Store) PublishRelaySnapshot(ctx context.Context, in RelaySnapshot) (RelayObservation, error) {
	now := s.nowMS()
	groups, fingerprint, err := normalizeRelaySnapshot(in, now)
	if err != nil {
		return RelayObservation{}, err
	}
	var revision int64
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		var previousAt int64
		var previousHash string
		err := tx.QueryRowContext(ctx, `SELECT revision, observed_at_ms, fingerprint FROM source_observations WHERE source='relay'`).
			Scan(&revision, &previousAt, &previousHash)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if in.ObservedAtMS < previousAt || in.ObservedAtMS == previousAt && fingerprint != previousHash {
			return ErrConflict
		}
		if in.ObservedAtMS == previousAt {
			return nil
		}
		if fingerprint != previousHash {
			revision++
			if _, err = tx.ExecContext(ctx, `DELETE FROM relay_groups`); err != nil {
				return err
			}
			for _, g := range groups {
				name := strconv.Itoa(g.Port)
				state := "disabled"
				if g.Enabled {
					state = "active"
				}
				metadata, _ := json.Marshal(g)
				if _, err = tx.ExecContext(ctx, `INSERT INTO relay_groups
					(relay_group_id,name,enabled,control_state,updated_at,metadata_json) VALUES(?,?,?,?,?,?)`,
					StableID("relay_group", name), name, boolInt(g.Enabled), state, in.ObservedAtMS, string(metadata)); err != nil {
					return err
				}
			}
			payload := fmt.Sprintf(`{"revision":%d,"row_count":%d}`, revision, len(groups))
			if _, err = tx.ExecContext(ctx, `INSERT INTO events
				(event_id,occurred_at,received_at,source,instance_id,level,kind,payload_json)
				VALUES(?,?,?,?,?,'info','relay.snapshot_changed',?)`,
				newUUID(), in.ObservedAtMS, now, SourceBridge, s.instanceID, payload); err != nil {
				return err
			}
		}
		// The complete snapshot owns the full current agent set; advance
		// last_seen_at on every heartbeat even when the shape is unchanged so
		// freshness reflects the latest observation rather than the last edge.
		if err = syncRelayAgentsTx(ctx, tx, groups, in.ObservedAtMS, now); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO source_observations (source,revision,observed_at_ms,row_count,fingerprint)
			VALUES('relay',?,?,?,?) ON CONFLICT(source) DO UPDATE SET revision=excluded.revision,
			observed_at_ms=excluded.observed_at_ms, row_count=excluded.row_count, fingerprint=excluded.fingerprint`,
			revision, in.ObservedAtMS, len(groups), fingerprint)
		return err
	})
	if err != nil {
		return RelayObservation{}, err
	}
	in.Groups = groups
	return RelayObservation{RelaySnapshot: in, Revision: revision}, nil
}

// ReadRelayObservation loads the owner cache at startup. A single SELECT
// gives it a consistent watermark and row set, including an observed zero.
func (s *Store) ReadRelayObservation(ctx context.Context) (RelayObservation, error) {
	if s.degraded != "" {
		return RelayObservation{}, ErrSchemaTooNew
	}
	rows, err := s.db.QueryContext(ctx, `SELECT o.revision, o.observed_at_ms, o.row_count, o.fingerprint, r.metadata_json
		FROM source_observations o LEFT JOIN relay_groups r ON 1=1
		WHERE o.source='relay' ORDER BY CAST(r.name AS INTEGER) LIMIT ?`, maxRelaySnapshotGroups+1)
	if err != nil {
		return RelayObservation{}, err
	}
	defer rows.Close()
	out := RelayObservation{RelaySnapshot: RelaySnapshot{Groups: []ObservedRelayGroup{}}}
	var count int
	var fingerprint string
	for rows.Next() {
		var metadata sql.NullString
		if err := rows.Scan(&out.Revision, &out.ObservedAtMS, &count, &fingerprint, &metadata); err != nil {
			return RelayObservation{}, err
		}
		if metadata.Valid {
			var g ObservedRelayGroup
			if err := json.Unmarshal([]byte(metadata.String), &g); err != nil || g.Port < 1 || g.Port > 65535 {
				return RelayObservation{}, errors.New("bridgedb: malformed relay observation row")
			}
			out.Groups = append(out.Groups, g)
		}
	}
	if err := rows.Err(); err != nil {
		return RelayObservation{}, err
	}
	if out.Revision == 0 {
		return RelayObservation{}, ErrNotFound
	}
	if count != len(out.Groups) {
		return RelayObservation{}, errors.New("bridgedb: incomplete relay observation")
	}
	// Validate persisted rows, including the integrity of an observation that
	// predates this process's clock. The reader applies the freshness policy.
	groups, hash, err := normalizeRelaySnapshot(out.RelaySnapshot, out.ObservedAtMS)
	if err != nil || hash != fingerprint {
		return RelayObservation{}, errors.New("bridgedb: relay observation fingerprint mismatch")
	}
	out.Groups = groups
	return out, nil
}
