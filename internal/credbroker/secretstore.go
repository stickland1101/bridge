package credbroker

import (
	"context"
	"time"
)

// SecretRecord is the on-disk/DB representation of one encrypted keystore
// entry. It mirrors the legacy keys.json record shape so an entry can move
// between the two stores without re-recording its value; Cipher/Nonce/Data
// carry only AEAD ciphertext material.
type SecretRecord struct {
	Name            string    `json:"name"`
	Kind            string    `json:"kind"`
	Username        string    `json:"username,omitempty"`
	Upstream        string    `json:"upstream,omitempty"`
	Policy          KeyPolicy `json:"policy"`
	Fingerprint     string    `json:"fingerprint"`
	Version         int       `json:"version"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
	ExpiresAt       time.Time `json:"expires_at,omitempty"`
	RotateAfterDays int       `json:"rotate_after_days,omitempty"`
	LastUsedAt      time.Time `json:"last_used_at,omitempty"`
	UseCount        int64     `json:"use_count,omitempty"`

	Cipher     string `json:"cipher"`
	Nonce      string `json:"nonce"`      // base64 raw-std, 12 bytes
	Data       string `json:"ciphertext"` // base64 raw-std, GCM sealed
	EncVersion int    `json:"-"`          // DB encryption format version (1 = AES-256-GCM)
}

// keyRecord is the historical internal name used by keystore.go.
type keyRecord = SecretRecord

// SecretStore is the optional unified-DB persistence backend for KeyStore.
// Writes must persist the record and its audit event atomically; reads return
// only ciphertext plus non-secret metadata. It is implemented in credevents
// (which imports credbroker for audit adapters) to avoid an import cycle.
type SecretStore interface {
	LoadSecrets(ctx context.Context) ([]SecretRecord, error)
	UpsertSecretWithEvent(ctx context.Context, rec SecretRecord, ev Event) error
	ImportSecretsWithEvent(ctx context.Context, recs []SecretRecord, ev Event) error
	DeleteSecretWithEvent(ctx context.Context, name string, ev Event) error
}
