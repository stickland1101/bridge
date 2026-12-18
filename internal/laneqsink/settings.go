package laneqsink

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// DefaultSettingsPaths returns the two Pi settings files that must be
// synchronized. It deliberately does NOT include ~/.claude/settings.json:
// that file belongs to acp-remote's Claude path.
func DefaultSettingsPaths(home string) []string {
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return []string{
		filepath.Join(home, ".pi", "agent", "settings.json"),
		filepath.Join(home, ".config", "bridge", "pi-sync", "settings.json"),
	}
}

type settingsSnapshot struct {
	paths []string
	files map[string][]byte
}

func atomicWriteFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".settings-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func validateSettingsJSON(raw []byte) error {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return fmt.Errorf("invalid settings JSON: %w", err)
	}
	if obj == nil {
		return errors.New("invalid settings JSON: not an object")
	}
	return nil
}

func readSettingsSnapshot(paths []string) (*settingsSnapshot, error) {
	if len(paths) == 0 {
		return nil, errors.New("no settings paths configured")
	}
	seen := map[string]bool{}
	snap := &settingsSnapshot{paths: append([]string(nil), paths...), files: map[string][]byte{}}
	for _, p := range paths {
		if p == "" || seen[p] {
			return nil, fmt.Errorf("invalid/duplicate settings path %q", p)
		}
		seen[p] = true
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("read settings %s: %w", p, err)
		}
		if err := validateSettingsJSON(raw); err != nil {
			return nil, fmt.Errorf("settings %s: %w", p, err)
		}
		snap.files[p] = append([]byte(nil), raw...)
	}
	return snap, nil
}

func renderSettings(raw []byte, b Binding) ([]byte, error) {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	obj["defaultProvider"] = b.Provider
	obj["defaultModel"] = b.Model
	obj["defaultThinkingLevel"] = b.Thinking
	comp := map[string]any{}
	if existing, ok := obj["compaction"].(map[string]any); ok {
		for k, v := range existing {
			comp[k] = v
		}
	}
	comp["reserveTokens"] = b.ReserveTokens
	obj["compaction"] = comp
	out, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func bindingFromSettings(raw []byte) (Binding, error) {
	var doc struct {
		DefaultProvider      string `json:"defaultProvider"`
		DefaultModel         string `json:"defaultModel"`
		DefaultThinkingLevel string `json:"defaultThinkingLevel"`
		Compaction           struct {
			ReserveTokens int `json:"reserveTokens"`
		} `json:"compaction"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return Binding{}, err
	}
	return Binding{
		Provider:      doc.DefaultProvider,
		Model:         doc.DefaultModel,
		Thinking:      doc.DefaultThinkingLevel,
		ReserveTokens: doc.Compaction.ReserveTokens,
	}, nil
}

func verifySettingsReadback(paths []string, want Binding) error {
	var first Binding
	for i, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("readback %s: %w", p, err)
		}
		got, err := bindingFromSettings(raw)
		if err != nil {
			return fmt.Errorf("readback %s: %w", p, err)
		}
		if got != want {
			return fmt.Errorf("settings readback mismatch at %s: got %+v want %+v", p, got, want)
		}
		if i == 0 {
			first = got
		} else if got != first {
			return fmt.Errorf("settings paths out of sync at %s", p)
		}
	}
	return nil
}

// switchSettings writes both settings files atomically and verifies readback.
// On any failure it restores the original bytes. The returned snapshot is the
// exact original state used by restoreSettings.
func (s *Service) switchSettings(b Binding) (*settingsSnapshot, error) {
	snap, err := readSettingsSnapshot(s.cfg.SettingsPaths)
	if err != nil {
		return nil, err
	}
	write := s.cfg.writeSettings
	if write == nil {
		write = atomicWriteFile
	}
	written := make([]string, 0, len(snap.paths))
	for _, p := range snap.paths {
		next, err := renderSettings(snap.files[p], b)
		if err != nil {
			_ = restoreSnapshotWith(snap, write)
			return nil, fmt.Errorf("render settings %s: %w", p, err)
		}
		if err := write(p, next); err != nil {
			_ = restoreSnapshotWith(snap, write)
			return nil, fmt.Errorf("write settings %s: %w", p, err)
		}
		written = append(written, p)
	}
	if err := verifySettingsReadback(snap.paths, b); err != nil {
		_ = restoreSnapshotWith(snap, write)
		return nil, err
	}
	_ = written
	return snap, nil
}

func restoreSnapshotWith(snap *settingsSnapshot, write func(string, []byte) error) error {
	if snap == nil {
		return errors.New("nil settings snapshot")
	}
	for _, p := range snap.paths {
		if err := write(p, snap.files[p]); err != nil {
			return fmt.Errorf("restore settings %s: %w", p, err)
		}
	}
	for _, p := range snap.paths {
		got, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("restore readback %s: %w", p, err)
		}
		if !bytes.Equal(got, snap.files[p]) {
			return fmt.Errorf("restore readback mismatch at %s", p)
		}
	}
	return nil
}

func (s *Service) restoreSettings(snap *settingsSnapshot) error {
	write := s.cfg.writeSettings
	if write == nil {
		write = atomicWriteFile
	}
	return restoreSnapshotWith(snap, write)
}
