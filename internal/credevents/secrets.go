package credevents

import (
	"context"
	"database/sql"
	"fmt"
)

// SecretRow is one encrypted keystore entry in bridge.db. It stores only the
// AEAD ciphertext/nonce, encryption format version and non-secret metadata;
// the plaintext value and the master key never enter this row.
type SecretRow struct {
	Name            string
	Kind            string
	Cipher          string
	EncVersion      int
	Nonce           string
	Ciphertext      string
	Version         int
	Fingerprint     string
	Username        string
	Upstream        string
	PolicyJSON      string
	CreatedAtMS     int64
	UpdatedAtMS     int64
	ExpiresAtMS     int64
	RotateAfterDays int
	LastUsedAtMS    int64
	UseCount        int64
}

func (r *SecretRow) normalizeAndValidate() error {
	if r.Name == "" || len(r.Name) > 128 {
		return fmt.Errorf("%w: secret name invalid", ErrInvalid)
	}
	if r.Cipher == "" {
		r.Cipher = "aes-256-gcm"
	}
	if r.EncVersion <= 0 {
		r.EncVersion = 1
	}
	if r.Version <= 0 {
		r.Version = 1
	}
	if r.PolicyJSON == "" {
		r.PolicyJSON = "{}"
	}
	if r.Nonce == "" || r.Ciphertext == "" {
		return fmt.Errorf("%w: secret ciphertext required", ErrInvalid)
	}
	if len(r.Kind) > 32 || len(r.Cipher) > 64 || len(r.Nonce) > 128 ||
		len(r.Ciphertext) > 65536 || len(r.Fingerprint) > 128 ||
		len(r.Username) > 512 || len(r.Upstream) > 2048 || len(r.PolicyJSON) > 8192 {
		return fmt.Errorf("%w: secret column too large", ErrInvalid)
	}
	return nil
}

// LoadSecrets reads all encrypted store rows (metadata + ciphertext only).
func (s *Store) LoadSecrets(ctx context.Context) ([]SecretRow, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("%w: nil store", ErrInvalid)
	}
	if s.degraded != "" {
		return nil, fmt.Errorf("%w: %s", ErrDegraded, s.degraded)
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT name,kind,cipher,enc_version,nonce,ciphertext,version,fingerprint,
       username,upstream,policy_json,created_at,updated_at,expires_at,
       rotate_after_days,last_used_at,use_count
FROM cred_secrets ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("credevents: load secrets: %w", err)
	}
	defer rows.Close()
	var out []SecretRow
	for rows.Next() {
		var r SecretRow
		if err := rows.Scan(&r.Name, &r.Kind, &r.Cipher, &r.EncVersion, &r.Nonce,
			&r.Ciphertext, &r.Version, &r.Fingerprint, &r.Username, &r.Upstream,
			&r.PolicyJSON, &r.CreatedAtMS, &r.UpdatedAtMS, &r.ExpiresAtMS,
			&r.RotateAfterDays, &r.LastUsedAtMS, &r.UseCount); err != nil {
			return nil, fmt.Errorf("credevents: scan secret: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("credevents: iterate secrets: %w", err)
	}
	return out, nil
}

func (s *Store) insertEventTx(ctx context.Context, tx *sql.Tx, e *Event) error {
	if e.TS == 0 {
		e.TS = s.nowMS()
	}
	if e.EventID == "" {
		e.EventID = newID()
	}
	if e.MetadataJSON == "" {
		e.MetadataJSON = "{}"
	}
	if err := cleanEvent(e); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx,
		`INSERT INTO cred_events(event_id,ts,actor,event,entry,kind,capability_id,trace,session_id,lane_id,lease_id,backend,repo,ref,op,scope,grant_type,target_ref,decision,code,result,reason,detail,metadata_json)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(event_id) DO NOTHING`,
		e.EventID, e.TS, e.Actor, e.Event, e.Entry, e.Kind, e.Capability,
		e.Trace, e.Session, e.Lane, e.Lease, e.Backend, e.Repo, e.Ref,
		e.Op, e.Scope, e.GrantType, e.TargetRef, e.Decision, e.Code,
		e.Result, e.Reason, e.Detail, e.MetadataJSON)
	if err != nil {
		return fmt.Errorf("credevents: append event in secret tx: %w", err)
	}
	return nil
}

func upsertSecretTx(ctx context.Context, tx *sql.Tx, r *SecretRow) error {
	if err := r.normalizeAndValidate(); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO cred_secrets(name,kind,cipher,enc_version,nonce,ciphertext,version,
 fingerprint,username,upstream,policy_json,created_at,updated_at,expires_at,
 rotate_after_days,last_used_at,use_count)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(name) DO UPDATE SET
 kind=excluded.kind, cipher=excluded.cipher, enc_version=excluded.enc_version,
 nonce=excluded.nonce, ciphertext=excluded.ciphertext, version=excluded.version,
 fingerprint=excluded.fingerprint, username=excluded.username,
 upstream=excluded.upstream, policy_json=excluded.policy_json,
 created_at=excluded.created_at, updated_at=excluded.updated_at,
 expires_at=excluded.expires_at, rotate_after_days=excluded.rotate_after_days,
 last_used_at=excluded.last_used_at, use_count=excluded.use_count`,
		r.Name, r.Kind, r.Cipher, r.EncVersion, r.Nonce, r.Ciphertext, r.Version,
		r.Fingerprint, r.Username, r.Upstream, r.PolicyJSON, r.CreatedAtMS,
		r.UpdatedAtMS, r.ExpiresAtMS, r.RotateAfterDays, r.LastUsedAtMS, r.UseCount)
	if err != nil {
		return fmt.Errorf("credevents: upsert secret: %w", err)
	}
	return nil
}

// UpsertSecretWithEvent writes one encrypted entry and its audit event in the
// same SQLite transaction: either both commit or neither does.
func (s *Store) UpsertSecretWithEvent(ctx context.Context, rec SecretRow, ev Event) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("%w: nil store", ErrInvalid)
	}
	if s.degraded != "" {
		return fmt.Errorf("%w: %s", ErrDegraded, s.degraded)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("credevents: begin secret tx: %w", err)
	}
	defer tx.Rollback()
	if err := s.insertEventTx(ctx, tx, &ev); err != nil {
		return err
	}
	if err := upsertSecretTx(ctx, tx, &rec); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("credevents: commit secret tx: %w", err)
	}
	return nil
}

// ImportSecretsWithEvent writes a batch of imported entries (plus one import
// audit event) in a single transaction. Used by the one-time keys.json import.
func (s *Store) ImportSecretsWithEvent(ctx context.Context, recs []SecretRow, ev Event) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("%w: nil store", ErrInvalid)
	}
	if s.degraded != "" {
		return fmt.Errorf("%w: %s", ErrDegraded, s.degraded)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("credevents: begin import tx: %w", err)
	}
	defer tx.Rollback()
	if err := s.insertEventTx(ctx, tx, &ev); err != nil {
		return err
	}
	for i := range recs {
		if err := upsertSecretTx(ctx, tx, &recs[i]); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("credevents: commit import tx: %w", err)
	}
	return nil
}

// DeleteSecretWithEvent deletes one encrypted entry and its audit event in the
// same transaction.
func (s *Store) DeleteSecretWithEvent(ctx context.Context, name string, ev Event) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("%w: nil store", ErrInvalid)
	}
	if s.degraded != "" {
		return fmt.Errorf("%w: %s", ErrDegraded, s.degraded)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("credevents: begin delete tx: %w", err)
	}
	defer tx.Rollback()
	if err := s.insertEventTx(ctx, tx, &ev); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM cred_secrets WHERE name=?`, name)
	if err != nil {
		return fmt.Errorf("credevents: delete secret: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: secret %s", ErrNotFound, name)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("credevents: commit delete tx: %w", err)
	}
	return nil
}
