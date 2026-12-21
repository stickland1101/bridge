package deployorder

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
)

const SchemaVersion = 1

var sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)

const maxManifestBytes = int64(1 << 20)

func isTagComponent(name string) bool {
	return name == "bridge_image" || name == "colab_harness"
}

// ValidateManifest checks the version=1 deploy manifest JSON shape defined by
// feat/deploy-manifest-schema-20261217 without creating a second schema.
func ValidateManifest(m *Manifest) error {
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
	items := []struct {
		name string
		c    Component
	}{
		{"bridge_image", m.Components.BridgeImage},
		{"acp_remote", m.Components.AcpRemote},
		{"lease_bin", m.Components.LeaseBin},
		{"local_bin", m.Components.LocalBin},
		{"colab_harness", m.Components.ColabHarness},
	}
	for _, item := range items {
		if !sha256Re.MatchString(item.c.SHA256) {
			return fmt.Errorf("component %s: sha256 must be 64 lowercase hex characters", item.name)
		}
		if isTagComponent(item.name) {
			if strings.TrimSpace(item.c.Tag) == "" {
				return fmt.Errorf("component %s: tag is required", item.name)
			}
			if item.c.Version != "" {
				return fmt.Errorf("component %s: version field is not allowed (use tag)", item.name)
			}
		} else {
			if strings.TrimSpace(item.c.Version) == "" {
				return fmt.Errorf("component %s: version is required", item.name)
			}
			if item.c.Tag != "" {
				return fmt.Errorf("component %s: tag field is not allowed (use version)", item.name)
			}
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
		if !sha256Re.MatchString(k.Hash) {
			return fmt.Errorf("config key %q: hash must be 64 lowercase hex characters", k.Name)
		}
		if seen[k.Name] {
			return fmt.Errorf("config key %q duplicated", k.Name)
		}
		seen[k.Name] = true
	}
	return nil
}

func ReadManifest(path string) (*Manifest, error) {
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
	if err := ValidateManifest(&m); err != nil {
		return nil, err
	}
	return &m, nil
}
