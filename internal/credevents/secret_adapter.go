package credevents

import (
	"context"
	"encoding/json"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
)

// BrokerSecretStore adapts credbroker's SecretStore contract onto the unified
// bridge.db. It never spools secrets and never exposes plaintext.
type BrokerSecretStore struct {
	Sink *Sink
}

func NewBrokerSecretStore(s *Sink) *BrokerSecretStore {
	return &BrokerSecretStore{Sink: s}
}

func msTime(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

func secretRecordToRow(rec credbroker.SecretRecord) (SecretRow, error) {
	policy, err := json.Marshal(rec.Policy)
	if err != nil {
		return SecretRow{}, err
	}
	if len(policy) == 0 || string(policy) == "null" {
		policy = []byte("{}")
	}
	enc := rec.EncVersion
	if enc <= 0 {
		enc = 1
	}
	return SecretRow{
		Name: rec.Name, Kind: rec.Kind, Cipher: rec.Cipher, EncVersion: enc,
		Nonce: rec.Nonce, Ciphertext: rec.Data, Version: rec.Version,
		Fingerprint: rec.Fingerprint, Username: rec.Username,
		Upstream: rec.Upstream, PolicyJSON: string(policy),
		CreatedAtMS: unixMS(rec.CreatedAt), UpdatedAtMS: unixMS(rec.UpdatedAt),
		ExpiresAtMS: unixMS(rec.ExpiresAt), RotateAfterDays: rec.RotateAfterDays,
		LastUsedAtMS: unixMS(rec.LastUsedAt), UseCount: rec.UseCount,
	}, nil
}

func secretRowToRecord(row SecretRow) credbroker.SecretRecord {
	var policy credbroker.KeyPolicy
	if row.PolicyJSON != "" {
		_ = json.Unmarshal([]byte(row.PolicyJSON), &policy)
	}
	return credbroker.SecretRecord{
		Name: row.Name, Kind: row.Kind, Username: row.Username,
		Upstream: row.Upstream, Policy: policy, Fingerprint: row.Fingerprint,
		Version: row.Version, CreatedAt: msTime(row.CreatedAtMS),
		UpdatedAt: msTime(row.UpdatedAtMS), ExpiresAt: msTime(row.ExpiresAtMS),
		RotateAfterDays: row.RotateAfterDays, LastUsedAt: msTime(row.LastUsedAtMS),
		UseCount: row.UseCount, Cipher: row.Cipher, Nonce: row.Nonce,
		Data: row.Ciphertext, EncVersion: row.EncVersion,
	}
}

func brokerEventToEvent(ev credbroker.Event) Event {
	row := Event{
		Actor: ev.Actor, Event: ev.Event, Entry: ev.Entry, Kind: ev.Kind,
		Capability: ev.TokenID, Trace: ev.Trace, Session: ev.Session,
		Lane: ev.Lane, Lease: ev.Lease, Backend: ev.Backend, Repo: ev.Repo,
		Ref: ev.Ref, Op: ev.Op, Scope: ev.Scope, GrantType: ev.GrantType,
		TargetRef: ev.TargetRef, Decision: ev.Decision, Code: ev.Code,
		Reason: ev.Code, Result: ev.Result, Detail: ev.Detail,
		MetadataJSON: "{}",
	}
	if ev.TS != "" {
		if t, err := time.Parse(time.RFC3339Nano, ev.TS); err == nil {
			row.TS = t.UTC().UnixMilli()
		}
	}
	return row
}

func (b *BrokerSecretStore) LoadSecrets(ctx context.Context) ([]credbroker.SecretRecord, error) {
	if b == nil || b.Sink == nil {
		return nil, ErrDegraded
	}
	rows, err := b.Sink.LoadSecrets(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]credbroker.SecretRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, secretRowToRecord(row))
	}
	return out, nil
}

func (b *BrokerSecretStore) UpsertSecretWithEvent(ctx context.Context, rec credbroker.SecretRecord, ev credbroker.Event) error {
	if b == nil || b.Sink == nil {
		return ErrDegraded
	}
	row, err := secretRecordToRow(rec)
	if err != nil {
		return err
	}
	return b.Sink.UpsertSecretWithEvent(ctx, row, brokerEventToEvent(ev))
}

func (b *BrokerSecretStore) ImportSecretsWithEvent(ctx context.Context, recs []credbroker.SecretRecord, ev credbroker.Event) error {
	if b == nil || b.Sink == nil {
		return ErrDegraded
	}
	rows := make([]SecretRow, 0, len(recs))
	for _, rec := range recs {
		row, err := secretRecordToRow(rec)
		if err != nil {
			return err
		}
		rows = append(rows, row)
	}
	return b.Sink.ImportSecretsWithEvent(ctx, rows, brokerEventToEvent(ev))
}

func (b *BrokerSecretStore) DeleteSecretWithEvent(ctx context.Context, name string, ev credbroker.Event) error {
	if b == nil || b.Sink == nil {
		return ErrDegraded
	}
	return b.Sink.DeleteSecretWithEvent(ctx, name, brokerEventToEvent(ev))
}
