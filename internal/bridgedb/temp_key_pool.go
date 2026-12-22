package bridgedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

const (
	// TempKeyPoolTable stores the temp-key pool metadata. It never stores a
	// secret value or value fingerprint: the material lives only in the
	// credential keystore and the pool row carries the cred:// reference.
	TempKeyPoolTable = "temp_key_pool"

	TempKeyPoolStatePooled   = "pooled"
	TempKeyPoolStateIsolated = "isolated"
	TempKeyPoolStateRetiring = "retiring"
)

// TempKeyPoolEntry is one pooled temp key's non-secret metadata.
type TempKeyPoolEntry struct {
	Name          string `json:"name"`
	Entry         string `json:"entry"`
	Provider      string `json:"provider"`
	BaseURL       string `json:"base_url"`
	Model         string `json:"model"`
	API           string `json:"api"`
	CredRef       string `json:"cred_ref"`
	State         string `json:"state"`
	ProbeStatus   string `json:"probe_status"`
	ProbeChatHTTP int    `json:"probe_chat_http"`
	ProbeToolHTTP int    `json:"probe_tool_http"`
	ProbeRequests int    `json:"probe_requests"`
	ProbeAtMS     int64  `json:"probe_at_ms"`
	ExpiresAtMS   int64  `json:"expires_at_ms,omitempty"`
	IsolatedAtMS  int64  `json:"isolated_at_ms,omitempty"`
	IsolateReason string `json:"isolate_reason,omitempty"`
	// ConsecutiveFailures/QualityFailures are the gate's durable evidence. A
	// successful probe or an explicit reset clears them.
	ConsecutiveFailures int   `json:"consecutive_failures"`
	QualityFailures     int   `json:"quality_failures"`
	LastFailureAtMS     int64 `json:"last_failure_at_ms,omitempty"`
	// RetireAtMS marks a key that must leave the pool but still has in-flight
	// users. The secret and row stay until the in-flight count drains.
	RetireAtMS  int64 `json:"retire_at_ms,omitempty"`
	CreatedAtMS int64 `json:"created_at_ms"`
	UpdatedAtMS int64 `json:"updated_at_ms"`
}

func normalizeTempKeyPoolEntry(in TempKeyPoolEntry, nowMS int64) (TempKeyPoolEntry, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Entry = strings.TrimSpace(in.Entry)
	in.Provider = strings.TrimSpace(in.Provider)
	in.BaseURL = strings.TrimSpace(in.BaseURL)
	in.Model = strings.TrimSpace(in.Model)
	in.API = strings.TrimSpace(in.API)
	in.CredRef = strings.TrimSpace(in.CredRef)
	in.State = strings.TrimSpace(in.State)
	in.ProbeStatus = strings.TrimSpace(in.ProbeStatus)
	in.IsolateReason = strings.TrimSpace(in.IsolateReason)
	if in.API == "" {
		in.API = "openai-completions"
	}
	if in.State == "" {
		in.State = TempKeyPoolStatePooled
	}
	if in.ProbeStatus == "" {
		in.ProbeStatus = "ok"
	}
	if in.Name == "" || in.Entry == "" || in.Provider == "" || in.BaseURL == "" ||
		in.Model == "" || in.CredRef == "" {
		return in, fmt.Errorf("%w: temp key pool entry missing required field", ErrInvalid)
	}
	if !strings.HasPrefix(in.Entry, "ai/") {
		return in, fmt.Errorf("%w: temp key keystore entry %q must be ai/<name>", ErrInvalid, in.Entry)
	}
	if in.CredRef != "cred://"+in.Entry {
		return in, fmt.Errorf("%w: temp key cred_ref must be cred://%s", ErrInvalid, in.Entry)
	}
	if in.ProbeAtMS <= 0 {
		in.ProbeAtMS = nowMS
	}
	if in.UpdatedAtMS <= 0 {
		in.UpdatedAtMS = nowMS
	}
	if in.CreatedAtMS <= 0 {
		in.CreatedAtMS = in.UpdatedAtMS
	}
	return in, nil
}

// UpsertTempKeyPool writes one pool row using the unified DB single-writer
// rules. It returns the persisted row. No secret material is accepted.
func (s *Store) UpsertTempKeyPool(ctx context.Context, in TempKeyPoolEntry) (TempKeyPoolEntry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	nowMS := s.nowMS()
	var normalized TempKeyPoolEntry
	var err error
	normalized, err = normalizeTempKeyPoolEntry(in, nowMS)
	if err != nil {
		return TempKeyPoolEntry{}, err
	}
	err = s.WithTx(ctx, func(tx *sql.Tx) error {
		var created int64
		err := tx.QueryRowContext(ctx, `SELECT created_at_ms FROM temp_key_pool WHERE name=?`, normalized.Name).Scan(&created)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("bridgedb: read temp_key_pool: %w", err)
		}
		if errors.Is(err, sql.ErrNoRows) {
			if normalized.CreatedAtMS <= 0 || normalized.CreatedAtMS > normalized.UpdatedAtMS {
				normalized.CreatedAtMS = normalized.UpdatedAtMS
			}
		} else {
			normalized.CreatedAtMS = created
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO temp_key_pool
			(name,entry,provider,base_url,model,api,cred_ref,state,probe_status,
			 probe_chat_http,probe_tool_http,probe_requests,probe_at_ms,
			 expires_at_ms,isolated_at_ms,isolate_reason,consecutive_failures,
			 quality_failures,last_failure_at_ms,retire_at_ms,
			 created_at_ms,updated_at_ms)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(name) DO UPDATE SET
				entry=excluded.entry,
				provider=excluded.provider,
				base_url=excluded.base_url,
				model=excluded.model,
				api=excluded.api,
				cred_ref=excluded.cred_ref,
				state=excluded.state,
				probe_status=excluded.probe_status,
				probe_chat_http=excluded.probe_chat_http,
				probe_tool_http=excluded.probe_tool_http,
				probe_requests=excluded.probe_requests,
				probe_at_ms=excluded.probe_at_ms,
				expires_at_ms=excluded.expires_at_ms,
				isolated_at_ms=excluded.isolated_at_ms,
				isolate_reason=excluded.isolate_reason,
				consecutive_failures=excluded.consecutive_failures,
				quality_failures=excluded.quality_failures,
				last_failure_at_ms=excluded.last_failure_at_ms,
				retire_at_ms=excluded.retire_at_ms,
				updated_at_ms=excluded.updated_at_ms`,
			normalized.Name, normalized.Entry, normalized.Provider, normalized.BaseURL,
			normalized.Model, normalized.API, normalized.CredRef, normalized.State,
			normalized.ProbeStatus, normalized.ProbeChatHTTP, normalized.ProbeToolHTTP,
			normalized.ProbeRequests, normalized.ProbeAtMS,
			normalized.ExpiresAtMS, normalized.IsolatedAtMS, normalized.IsolateReason,
			normalized.ConsecutiveFailures, normalized.QualityFailures,
			normalized.LastFailureAtMS, normalized.RetireAtMS,
			normalized.CreatedAtMS, normalized.UpdatedAtMS)
		if err != nil {
			return fmt.Errorf("bridgedb: upsert temp_key_pool: %w", err)
		}
		return nil
	})
	if err != nil {
		return TempKeyPoolEntry{}, err
	}
	return normalized, nil
}

// GetTempKeyPool returns one pool row or ErrNotFound.
func (s *Store) GetTempKeyPool(ctx context.Context, name string) (TempKeyPoolEntry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return TempKeyPoolEntry{}, fmt.Errorf("%w: temp key name empty", ErrInvalid)
	}
	row := s.db.QueryRowContext(ctx, `SELECT name,entry,provider,base_url,model,api,cred_ref,
		state,probe_status,probe_chat_http,probe_tool_http,probe_requests,probe_at_ms,
		expires_at_ms,isolated_at_ms,isolate_reason,consecutive_failures,
		quality_failures,last_failure_at_ms,retire_at_ms,
		created_at_ms,updated_at_ms FROM temp_key_pool WHERE name=?`, name)
	var e TempKeyPoolEntry
	if err := row.Scan(&e.Name, &e.Entry, &e.Provider, &e.BaseURL, &e.Model, &e.API,
		&e.CredRef, &e.State, &e.ProbeStatus, &e.ProbeChatHTTP, &e.ProbeToolHTTP,
		&e.ProbeRequests, &e.ProbeAtMS, &e.ExpiresAtMS, &e.IsolatedAtMS,
		&e.IsolateReason, &e.ConsecutiveFailures, &e.QualityFailures,
		&e.LastFailureAtMS, &e.RetireAtMS, &e.CreatedAtMS, &e.UpdatedAtMS); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return TempKeyPoolEntry{}, ErrNotFound
		}
		return TempKeyPoolEntry{}, fmt.Errorf("bridgedb: get temp_key_pool: %w", err)
	}
	return e, nil
}

// ListTempKeyPool returns all pool rows, newest first.
func (s *Store) ListTempKeyPool(ctx context.Context) ([]TempKeyPoolEntry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := s.db.QueryContext(ctx, `SELECT name,entry,provider,base_url,model,api,cred_ref,
		state,probe_status,probe_chat_http,probe_tool_http,probe_requests,probe_at_ms,
		expires_at_ms,isolated_at_ms,isolate_reason,consecutive_failures,
		quality_failures,last_failure_at_ms,retire_at_ms,
		created_at_ms,updated_at_ms FROM temp_key_pool
		ORDER BY updated_at_ms DESC, name ASC`)
	if err != nil {
		return nil, fmt.Errorf("bridgedb: list temp_key_pool: %w", err)
	}
	defer rows.Close()
	out := []TempKeyPoolEntry{}
	for rows.Next() {
		var e TempKeyPoolEntry
		if err := rows.Scan(&e.Name, &e.Entry, &e.Provider, &e.BaseURL, &e.Model, &e.API,
			&e.CredRef, &e.State, &e.ProbeStatus, &e.ProbeChatHTTP, &e.ProbeToolHTTP,
			&e.ProbeRequests, &e.ProbeAtMS, &e.ExpiresAtMS, &e.IsolatedAtMS,
			&e.IsolateReason, &e.ConsecutiveFailures, &e.QualityFailures,
			&e.LastFailureAtMS, &e.RetireAtMS, &e.CreatedAtMS, &e.UpdatedAtMS); err != nil {
			return nil, fmt.Errorf("bridgedb: scan temp_key_pool: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("bridgedb: iterate temp_key_pool: %w", err)
	}
	return out, nil
}

// DeleteTempKeyPool removes one pool row and reports whether it existed.
func (s *Store) DeleteTempKeyPool(ctx context.Context, name string) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return false, fmt.Errorf("%w: temp key name empty", ErrInvalid)
	}
	var changed int64
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM temp_key_pool WHERE name=?`, name)
		if err != nil {
			return fmt.Errorf("bridgedb: delete temp_key_pool: %w", err)
		}
		changed, err = res.RowsAffected()
		if err != nil {
			return fmt.Errorf("bridgedb: delete temp_key_pool rows: %w", err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return changed > 0, nil
}
