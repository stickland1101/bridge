package credbroker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// KeyStoreOptions selects the persistence mode for a KeyStore.
//
// Source:
//   - "" (default): "db" when DB is non-nil, otherwise legacy keys.json.
//   - "db": bridge.db is authoritative (DB first, keys.json read fallback).
//   - "keys_json": escape hatch; read/write keys.json only, ignoring DB rows.
//
// DualWriteKeys defaults to on for the observation period: every successful
// DB mutation is mirrored to keys.json so an operator can flip the escape
// switch without losing updates. Set DisableKeysJSONMirror once observation is
// complete (DB writes + keys.json read-only fallback).
type KeyStoreOptions struct {
	DB                    SecretStore
	Source                string
	DisableKeysJSONMirror bool
}

// OpenKeyStoreWithOptions opens the keystore in unified-DB or legacy mode.
// DB read failures at open are fail-stale: if keys.json exists its entries are
// loaded as the last-known-good cold fallback; afterwards reads keep serving
// the in-memory cache (last-known-good) even if the DB later blips.
func OpenKeyStoreWithOptions(path string, masterKey []byte, audit *AuditLog, opts KeyStoreOptions) (*KeyStore, error) {
	k, err := newKeyStoreSkeleton(path, masterKey, audit)
	if err != nil {
		return nil, err
	}
	source := normalizeKeySource(opts.Source, opts.DB != nil)
	if opts.DB == nil || source == "keys_json" {
		k.source = "keys_json"
		if path == "" {
			return k, nil
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, fmt.Errorf("cred-keystore: state dir: %w", err)
		}
		recs, _, err := loadKeyRecordsInto(k, path, true)
		if err != nil {
			return nil, err
		}
		k.recs = recs
		return k, nil
	}

	k.source = "db"
	k.secrets = opts.DB
	k.dualWriteKeys = !opts.DisableKeysJSONMirror

	var legacy map[string]*keyRecord
	if path != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, fmt.Errorf("cred-keystore: state dir: %w", err)
		}
		recs, _, err := loadKeyRecordsInto(k, path, true)
		if err != nil {
			return nil, err
		}
		legacy = recs
	}
	k.legacyRecs = cloneRecordMap(legacy)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	rows, dbErr := opts.DB.LoadSecrets(ctx)
	cancel()
	if dbErr != nil {
		// Cold-start DB outage with keys.json present: fall back to keys.json
		// instead of crashing or serving an empty store.
		k.dbErr = dbErr.Error()
		k.recs = cloneRecordMap(legacy)
		return k, nil
	}
	k.recs = make(map[string]*keyRecord, len(rows))
	for _, row := range rows {
		rec := secretRecordFromRow(row)
		k.recs[rec.Name] = rec
		k.dbNames[rec.Name] = true
	}
	// DB wins per name; entries present only in keys.json remain readable until
	// the one-time import copies them into bridge.db.
	for name, rec := range legacy {
		if _, ok := k.recs[name]; !ok {
			k.recs[name] = cloneKeyRecord(rec)
		}
	}
	return k, nil
}

func normalizeKeySource(source string, hasDB bool) string {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "", "auto":
		if hasDB {
			return "db"
		}
		return "keys_json"
	case "db", "bridge.db", "sqlite":
		return "db"
	case "keys_json", "keys.json", "legacy", "file":
		return "keys_json"
	default:
		return strings.ToLower(strings.TrimSpace(source))
	}
}

// KeySource reports the active secret persistence mode ("db" or "keys_json").
func (k *KeyStore) KeySource() string { return k.source }

// DBError reports a cold-start DB read error retained for diagnostics; it is
// empty once the DB loaded successfully.
func (k *KeyStore) DBError() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.dbErr
}

// LastMirrorError reports the most recent keys.json observation mirror error.
func (k *KeyStore) LastMirrorError() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.lastMirrorErr
}

func (k *KeyStore) dbMode() bool {
	return k.secrets != nil && k.source == "db"
}

func (k *KeyStore) invalidateCacheLocked(name string) {
	if k.cache != nil {
		delete(k.cache, name)
	}
}

// SecretRecordFromRow conversion is shared by open and import helpers.
func secretRecordFromRow(r SecretRecord) *keyRecord {
	rec := r
	if rec.EncVersion <= 0 {
		rec.EncVersion = 1
	}
	if rec.Cipher == "" {
		rec.Cipher = CipherName
	}
	return &rec
}

func cloneKeyRecord(rec *keyRecord) *keyRecord {
	if rec == nil {
		return nil
	}
	c := *rec
	c.Policy = cloneKeyPolicy(rec.Policy)
	return &c
}

func cloneKeyPolicy(p KeyPolicy) KeyPolicy {
	p.Ops = append([]string(nil), p.Ops...)
	p.Repos = append([]string(nil), p.Repos...)
	p.Refs = append([]string(nil), p.Refs...)
	p.Hosts = append([]string(nil), p.Hosts...)
	p.Models = append([]string(nil), p.Models...)
	return p
}

func cloneRecordMap(in map[string]*keyRecord) map[string]*keyRecord {
	out := make(map[string]*keyRecord, len(in))
	for name, rec := range in {
		out[name] = cloneKeyRecord(rec)
	}
	return out
}

func cloneRecordSlice(in []*keyRecord) []keyRecord {
	out := make([]keyRecord, 0, len(in))
	for _, rec := range in {
		if rec != nil {
			out = append(out, *cloneKeyRecord(rec))
		}
	}
	return out
}

func (k *KeyStore) mirrorKeysJSONLocked() {
	if !k.dualWriteKeys || k.path == "" {
		return
	}
	if err := k.saveLocked(); err != nil {
		k.lastMirrorErr = err.Error()
		return
	}
	k.lastMirrorErr = ""
}

func (k *KeyStore) writeLegacyAuditFile(ev Event) {
	if k.audit == nil {
		return
	}
	_ = k.audit.WriteFileOnly(ev)
}

// persistUpsertLocked writes the record through the active backend. In DB mode
// the record and audit event share one SQLite transaction; no separate audit
// write is issued for cred_events (JSONL is a transition copy only).
func (k *KeyStore) persistUpsertLocked(rec *keyRecord, ev Event) error {
	if !k.dbMode() {
		if err := k.saveLocked(); err != nil {
			return err
		}
		if err := k.auditKey(ev); err != nil {
			return err
		}
		k.invalidateCacheLocked(rec.Name)
		return nil
	}
	if err := k.secrets.UpsertSecretWithEvent(context.Background(), *rec, ev); err != nil {
		return err
	}
	k.dbNames[rec.Name] = true
	k.invalidateCacheLocked(rec.Name)
	k.mirrorKeysJSONLocked()
	k.writeLegacyAuditFile(ev)
	return nil
}

// persistDeleteLocked removes the record through the active backend.
func (k *KeyStore) persistDeleteLocked(old *keyRecord, ev Event) error {
	if !k.dbMode() {
		if err := k.saveLocked(); err != nil {
			return err
		}
		if err := k.auditKey(ev); err != nil {
			return err
		}
		k.invalidateCacheLocked(old.Name)
		return nil
	}
	if err := k.secrets.DeleteSecretWithEvent(context.Background(), old.Name, ev); err != nil {
		return err
	}
	delete(k.dbNames, old.Name)
	k.invalidateCacheLocked(old.Name)
	k.mirrorKeysJSONLocked()
	k.writeLegacyAuditFile(ev)
	return nil
}

// LegacyImportResult is the verification/accounting summary of the one-time
// keys.json -> bridge.db import. Names are non-secret entry names; values and
// ciphertext are never included.
type LegacyImportResult struct {
	Total    int      `json:"total"`
	Existing int      `json:"existing"`
	Imported int      `json:"imported"`
	Names    []string `json:"names,omitempty"`
}

// ImportLegacy copies entries that exist only in keys.json into bridge.db
// without re-recording or logging values. Every candidate is decrypted in
// memory first to prove the ciphertext is usable under the current master key;
// MAC/key mismatches abort instead of copying unreadable records. Existing DB
// entries always win and are never overwritten. Re-running is idempotent.
func (k *KeyStore) ImportLegacy(ctx context.Context) (LegacyImportResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	res := LegacyImportResult{Total: len(k.legacyRecs), Names: []string{}}
	if !k.dbMode() {
		return res, fmt.Errorf("cred-keystore: import requires db source")
	}
	names := make([]string, 0, len(k.legacyRecs))
	for name := range k.legacyRecs {
		names = append(names, name)
	}
	sort.Strings(names)
	candidates := make([]*keyRecord, 0)
	for _, name := range names {
		rec := k.legacyRecs[name]
		if rec == nil {
			continue
		}
		if k.dbNames[name] {
			res.Existing++
			continue
		}
		sec, err := k.openLocked(rec)
		if err != nil {
			return res, fmt.Errorf("cred-keystore: legacy entry %s cannot be decrypted: %w", name, err)
		}
		if strings.TrimSpace(sec.Secret) == "" {
			return res, fmt.Errorf("cred-keystore: legacy entry %s decrypts to an empty value", name)
		}
		candidates = append(candidates, cloneKeyRecord(rec))
	}
	if len(candidates) == 0 {
		return res, nil
	}
	// All verified candidates plus one import audit row commit atomically:
	// a corrupt legacy file or DB failure never leaves a half-imported DB.
	rows := make([]SecretRecord, 0, len(candidates))
	candNames := make([]string, 0, len(candidates))
	for _, rec := range candidates {
		rows = append(rows, *rec)
		candNames = append(candNames, rec.Name)
	}
	sort.Strings(candNames)
	res.Names = candNames
	ev := Event{Actor: "admin", Event: "key.import.legacy",
		Decision: "allow", Result: "ok",
		Detail: fmt.Sprintf("source=keys.json entries=%d names=%s", len(rows), strings.Join(candNames, ","))}
	if err := k.secrets.ImportSecretsWithEvent(ctx, rows, ev); err != nil {
		res.Names = []string{}
		res.Imported = 0
		return res, err
	}
	for _, rec := range candidates {
		k.dbNames[rec.Name] = true
		k.recs[rec.Name] = cloneKeyRecord(rec)
		k.invalidateCacheLocked(rec.Name)
		res.Imported++
	}
	k.writeLegacyAuditFile(ev)
	return res, nil
}
