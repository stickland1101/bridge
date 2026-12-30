// Package deploymanifest implements the shared deploy manifest schema and a
// read-only precheck that compares a manifest against observed deployment
// artifacts and configuration hashes.
//
// Credential values are never stored in the manifest or printed by this
// package: config entries carry only key name, source, and sha256 of the value.
package deploymanifest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const SchemaVersion = 1

// UnknownValue marks a manifest field that could not be observed. The schema
// accepts it, but precheck always grades it UNKNOWN: parked, with no advance
// and no rollback.
const UnknownValue = "UNKNOWN"

var (
	sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// Manifest files are tiny. Reject oversized input instead of reading it all.
	maxManifestBytes = int64(1 << 20)
)

// Manifest is the deploy manifest shared by parallel deploy lanes.
type Manifest struct {
	Version    int            `json:"version"`
	CreatedAt  string         `json:"created_at"`
	ReleaseID  string         `json:"release_id"`
	Components Components     `json:"components"`
	Config     Config         `json:"config"`
	KnownGood  *string        `json:"known_good"`
	Rollback   map[string]any `json:"rollback"`
	Pins       *Pins          `json:"pins,omitempty"`
	// Declarative is the optional gate-7 declarative deploy spec. When
	// present it is validated on every read; absent keeps old manifests valid.
	Declarative *DeclarativeSpec `json:"declarative,omitempty"`
}

type Components struct {
	BridgeImage  Component `json:"bridge_image"`
	AcpRemote    Component `json:"acp_remote"`
	LeaseBin     Component `json:"lease_bin"`
	LocalBin     Component `json:"local_bin"`
	ColabHarness Component `json:"colab_harness"`
}

// Component identifies a deployed artifact. Image/harness components carry a
// tag; binary components carry a version. Both always carry a content sha256.
type Component struct {
	Tag     string `json:"tag,omitempty"`
	Version string `json:"version,omitempty"`
	SHA256  string `json:"sha256"`
}

type Config struct {
	Keys []ConfigKey `json:"keys"`
}

// ConfigKey records where a configuration value comes from and its hash.
// It intentionally has no value field; unknown JSON fields are rejected.
type ConfigKey struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	Hash   string `json:"hash"`
}

// ComponentNames returns the fixed five deployment components in stable order.
func ComponentNames() []string {
	return []string{"bridge_image", "acp_remote", "lease_bin", "local_bin", "colab_harness"}
}

func isTagComponent(name string) bool {
	return name == "bridge_image" || name == "colab_harness"
}

// Validate checks the manifest schema, including version, required fields,
// component shape, config key hashes, and rollback/known_good presence.
func Validate(m *Manifest) error {
	if m == nil {
		return errors.New("manifest is nil")
	}
	if m.Version != SchemaVersion {
		return fmt.Errorf("unsupported manifest version %d (want %d)", m.Version, SchemaVersion)
	}
	if _, err := time.Parse(time.RFC3339, m.CreatedAt); err != nil {
		return fmt.Errorf("created_at must be RFC3339: %q", m.CreatedAt)
	}
	if strings.TrimSpace(m.ReleaseID) == "" {
		return errors.New("release_id is required")
	}
	if m.KnownGood != nil && strings.TrimSpace(*m.KnownGood) == "" {
		return errors.New("known_good must be null or a release_id")
	}
	if m.Rollback == nil {
		return errors.New("rollback is required (use {} when empty)")
	}

	components := []struct {
		name string
		c    Component
	}{
		{"bridge_image", m.Components.BridgeImage},
		{"acp_remote", m.Components.AcpRemote},
		{"lease_bin", m.Components.LeaseBin},
		{"local_bin", m.Components.LocalBin},
		{"colab_harness", m.Components.ColabHarness},
	}
	for _, item := range components {
		if err := validateComponent(item.name, item.c); err != nil {
			return err
		}
	}

	if err := validatePins(m.Pins); err != nil {
		return err
	}
	if m.Declarative != nil {
		if err := ValidateDeclarativeSpec(*m.Declarative); err != nil {
			return fmt.Errorf("declarative: %w", err)
		}
	}

	if m.Config.Keys == nil {
		return errors.New("config.keys is required (use [] when empty)")
	}
	seen := map[string]bool{}
	for i, k := range m.Config.Keys {
		if strings.TrimSpace(k.Name) == "" {
			return fmt.Errorf("config.keys[%d].name is required", i)
		}
		if strings.TrimSpace(k.Source) == "" {
			return fmt.Errorf("config key %q: source is required", k.Name)
		}
		if !hashOrUnknown(k.Hash) {
			return fmt.Errorf("config key %q: hash must be 64 lowercase hex characters or UNKNOWN", k.Name)
		}
		if seen[k.Name] {
			return fmt.Errorf("config key %q duplicated", k.Name)
		}
		seen[k.Name] = true
	}
	return nil
}

func hashOrUnknown(value string) bool {
	return value == UnknownValue || sha256Re.MatchString(value)
}

func validateComponent(name string, c Component) error {
	if !hashOrUnknown(c.SHA256) {
		return fmt.Errorf("component %s: sha256 must be 64 lowercase hex characters or UNKNOWN", name)
	}
	if isTagComponent(name) {
		if strings.TrimSpace(c.Tag) == "" {
			return fmt.Errorf("component %s: tag is required", name)
		}
		if c.Version != "" {
			return fmt.Errorf("component %s: version field is not allowed (use tag)", name)
		}
		return nil
	}
	if strings.TrimSpace(c.Version) == "" {
		return fmt.Errorf("component %s: version is required", name)
	}
	if c.Tag != "" {
		return fmt.Errorf("component %s: tag field is not allowed (use version)", name)
	}
	return nil
}

// ReadFile parses and validates a manifest file. Old/bad JSON, unknown fields,
// missing required fields, and trailing garbage are rejected.
func ReadFile(path string) (*Manifest, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > maxManifestBytes {
		return nil, fmt.Errorf("manifest too large (%d bytes)", info.Size())
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxManifestBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxManifestBytes {
		return nil, errors.New("manifest too large")
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	for _, key := range []string{"version", "created_at", "release_id", "components", "config", "known_good", "rollback"} {
		if _, ok := top[key]; !ok {
			return nil, fmt.Errorf("parse manifest: required field %q missing", key)
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errors.New("parse manifest: trailing JSON value")
		}
		return nil, fmt.Errorf("parse manifest trailing data: %w", err)
	}
	if err := Validate(&m); err != nil {
		return nil, err
	}
	return &m, nil
}

// WriteFile validates and atomically writes a manifest. Invalid manifests are
// rejected before touching the destination.
func WriteFile(path string, m *Manifest) error {
	if err := Validate(m); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".deploy-manifest-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func hashBytes(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
