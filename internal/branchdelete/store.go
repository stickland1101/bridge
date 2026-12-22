package branchdelete

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// ManifestStore is the persistence seam for proposals. A nil store is allowed
// for a response-only dry run; the broker wires the unified DB when available.
type ManifestStore interface {
	SaveManifest(ctx context.Context, m Manifest) error
}

// ManifestRow is the queryable projection of one manifest candidate. The full
// manifest JSON stays beside it so no field is lost when the schema grows.
type ManifestRow struct {
	ManifestID   string
	Repo         string
	TargetRef    string
	TargetHead   string
	Branch       string
	Ref          string
	ExpectedHead string
	LiveHead     string
	Tier         string
	State        string
	CreatedAtMS  int64
	ExpiresAtMS  int64
}

// SQLStore persists manifests in bridge.db. The table is created by the
// bridgedb timestamp migration; this type never creates schema itself.
type SQLStore struct {
	DB  *sql.DB
	Now func() time.Time
}

func NewSQLStore(db *sql.DB) *SQLStore { return &SQLStore{DB: db} }

func (s *SQLStore) now() time.Time {
	if s != nil && s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *SQLStore) SaveManifest(ctx context.Context, m Manifest) error {
	if s == nil || s.DB == nil {
		return fmt.Errorf("manifest store: database is unavailable")
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("manifest store: marshal: %w", err)
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("manifest store: begin: %w", err)
	}
	defer tx.Rollback()
	now := s.now().UTC()
	created := m.CreatedAt.UTC()
	if m.CreatedAt.IsZero() {
		created = now
	}
	expires := m.ExpiresAt.UTC()
	if m.ExpiresAt.IsZero() {
		expires = created.Add(DefaultTTL)
	}
	createdMS := created.UnixMilli()
	expiresMS := expires.UnixMilli()
	for _, c := range m.Candidates {
		if c.Branch == "" || c.Ref == "" {
			continue
		}
		var exists int
		err := tx.QueryRowContext(ctx,
			`SELECT 1 FROM branch_delete_manifests WHERE manifest_id = ? AND branch = ?`,
			m.ManifestID, c.Branch).Scan(&exists)
		if err == nil {
			// Same manifest replayed: idempotent, never resurrect an invalid row.
			continue
		}
		if err != sql.ErrNoRows {
			return fmt.Errorf("manifest store: lookup %s %s: %w", m.ManifestID, c.Branch, err)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE branch_delete_manifests
			    SET state = 'invalid', invalidated_at_ms = ?, invalidated_reason = 'superseded-by-new-manifest'
			  WHERE repo = ? AND branch = ? AND state = 'shadow'`,
			now.UnixMilli(), m.Repo, c.Branch); err != nil {
			return fmt.Errorf("manifest store: invalidate %s %s: %w", m.Repo, c.Branch, err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO branch_delete_manifests
			 (manifest_id, repo, target_ref, target_head, branch, ref, expected_head, live_head,
			  tier, classification, deletable, ahead_by, behind_by, state, created_at_ms,
			  expires_at_ms, invalidated_at_ms, invalidated_reason, manifest_json)
			 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,'shadow',?,?,0,'',?)`,
			m.ManifestID, m.Repo, m.TargetRef, m.TargetHead, c.Branch, c.Ref, c.ExpectedHead, c.LiveHead,
			c.Tier, c.Classification, boolInt(c.Deletable), c.AheadBy, c.BehindBy,
			createdMS, expiresMS, string(raw)); err != nil {
			return fmt.Errorf("manifest store: insert %s %s: %w", m.ManifestID, c.Branch, err)
		}
		// The proposal is itself a broker observation. It is written in the
		// same transaction so a manifest never exists without its event.
		ev := BranchEvent{
			Repo: m.Repo, Branch: c.Branch, Ref: c.Ref, Head: c.ExpectedHead,
			Kind: KindPropose, Source: SourceBroker,
			ExternalID: m.ManifestID + ":" + c.Branch,
			ObservedAt: created,
			PayloadJSON: marshalPayload(map[string]any{
				"manifest_id": m.ManifestID, "execute": false, "tier": c.Tier,
			}),
		}
		ev.IdempotencyKey = EventKey(ev)
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO branch_events
			 (repo, branch, ref, head, kind, source, external_id, idempotency_key,
			  observed_at_ms, payload_json, created_at_ms)
			 VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
			ev.Repo, ev.Branch, ev.Ref, ev.Head, ev.Kind, ev.Source, ev.ExternalID,
			ev.IdempotencyKey, ev.ObservedAt.UnixMilli(), ev.PayloadJSON, now.UnixMilli()); err != nil {
			return fmt.Errorf("manifest store: propose event %s %s: %w", m.ManifestID, c.Branch, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("manifest store: commit: %w", err)
	}
	return nil
}

// InvalidateBranch invalidates every active manifest for one branch. It is
// called on a same-name recreate, where the old manifest describes a branch
// incarnation that no longer exists.
func (s *SQLStore) InvalidateBranch(ctx context.Context, repo, branch, reason string) (int64, error) {
	if s == nil || s.DB == nil {
		return 0, fmt.Errorf("manifest store: database is unavailable")
	}
	if reason == "" {
		reason = "branch-recreated"
	}
	res, err := s.DB.ExecContext(ctx,
		`UPDATE branch_delete_manifests
		    SET state = 'invalid', invalidated_at_ms = ?, invalidated_reason = ?
		  WHERE repo = ? AND branch = ? AND state = 'shadow'`,
		s.now().UTC().UnixMilli(), reason, repo, branch)
	if err != nil {
		return 0, fmt.Errorf("manifest store: invalidate %s %s: %w", repo, branch, err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ExpireManifests marks TTL-elapsed manifests expired.
func (s *SQLStore) ExpireManifests(ctx context.Context, now time.Time) (int64, error) {
	if s == nil || s.DB == nil {
		return 0, fmt.Errorf("manifest store: database is unavailable")
	}
	res, err := s.DB.ExecContext(ctx,
		`UPDATE branch_delete_manifests SET state = 'expired'
		  WHERE state = 'shadow' AND expires_at_ms <= ?`, now.UTC().UnixMilli())
	if err != nil {
		return 0, fmt.Errorf("manifest store: expire: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ActiveManifestRows is a read-only inspection helper for tests and CLI output.
func (s *SQLStore) ActiveManifestRows(ctx context.Context, repo, branch string) ([]ManifestRow, error) {
	if s == nil || s.DB == nil {
		return nil, fmt.Errorf("manifest store: database is unavailable")
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT manifest_id, repo, target_ref, target_head, branch, ref, expected_head, live_head,
		        tier, state, created_at_ms, expires_at_ms
		   FROM branch_delete_manifests
		  WHERE repo = ? AND branch = ? AND state = 'shadow'
		  ORDER BY created_at_ms DESC`, repo, branch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ManifestRow
	for rows.Next() {
		var r ManifestRow
		if err := rows.Scan(&r.ManifestID, &r.Repo, &r.TargetRef, &r.TargetHead, &r.Branch, &r.Ref,
			&r.ExpectedHead, &r.LiveHead, &r.Tier, &r.State, &r.CreatedAtMS, &r.ExpiresAtMS); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
