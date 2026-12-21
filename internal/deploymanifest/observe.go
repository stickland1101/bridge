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
	"strings"
	"time"
)

// BuildOptions controls manifest creation from an observed deployment fixture.
type BuildOptions struct {
	ObserveDir string
	PinFile    string
	ReleaseID  string
	CreatedAt  string
	KnownGood  *string
	Rollback   map[string]any
	Getenv     func(string) (string, bool)
}

type obsComponent struct {
	Tag     string
	Version string
	SHA256  string
}

type obsKey struct {
	Name   string `json:"name"`
	Source string `json:"source"`
}

// Build reads the five observed components and config key hashes from
// ObserveDir and returns a validated manifest. Credential values are hashed in
// memory and never placed in the manifest.
func Build(opts BuildOptions) (*Manifest, error) {
	if strings.TrimSpace(opts.ObserveDir) == "" {
		return nil, errors.New("observe dir is required")
	}
	if strings.TrimSpace(opts.ReleaseID) == "" {
		return nil, errors.New("release id is required")
	}
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.LookupEnv
	}
	createdAt := strings.TrimSpace(opts.CreatedAt)
	if createdAt == "" {
		createdAt = time.Now().UTC().Format(time.RFC3339)
	}
	rollback := opts.Rollback
	if rollback == nil {
		rollback = map[string]any{}
	}

	var components map[string]obsComponent
	var pins *Pins
	if strings.TrimSpace(opts.PinFile) != "" {
		pf, err := loadPinFile(opts.PinFile)
		if err != nil {
			return nil, err
		}
		components, pins = buildPinnedComponents(pf)
	} else {
		var err error
		components, err = observeAllComponents(opts.ObserveDir)
		if err != nil {
			return nil, err
		}
	}
	index, present, err := readConfigIndex(opts.ObserveDir)
	if err != nil {
		return nil, err
	}
	configKeys := make([]ConfigKey, 0)
	if present {
		seen := map[string]bool{}
		for _, ok := range index {
			if strings.TrimSpace(ok.Name) == "" || strings.TrimSpace(ok.Source) == "" {
				return nil, errors.New("config key index entry requires name and source")
			}
			if seen[ok.Name] {
				return nil, fmt.Errorf("config key %q duplicated in index", ok.Name)
			}
			seen[ok.Name] = true
			raw, err := readConfigValue(opts.ObserveDir, ok.Source, getenv)
			if err != nil {
				return nil, fmt.Errorf("config key %q: %w", ok.Name, err)
			}
			configKeys = append(configKeys, ConfigKey{
				Name:   ok.Name,
				Source: ok.Source,
				Hash:   hashBytes(raw),
			})
		}
	}

	m := &Manifest{
		Version:   SchemaVersion,
		CreatedAt: createdAt,
		ReleaseID: opts.ReleaseID,
		Components: Components{
			BridgeImage:  Component{Tag: components["bridge_image"].Tag, SHA256: components["bridge_image"].SHA256},
			AcpRemote:    Component{Version: components["acp_remote"].Version, SHA256: components["acp_remote"].SHA256},
			LeaseBin:     Component{Version: components["lease_bin"].Version, SHA256: components["lease_bin"].SHA256},
			LocalBin:     Component{Version: components["local_bin"].Version, SHA256: components["local_bin"].SHA256},
			ColabHarness: Component{Tag: components["colab_harness"].Tag, SHA256: components["colab_harness"].SHA256},
		},
		Config:    Config{Keys: configKeys},
		KnownGood: opts.KnownGood,
		Rollback:  rollback,
		Pins:      pins,
	}
	if err := Validate(m); err != nil {
		return nil, err
	}
	return m, nil
}

func observeAllComponents(observeDir string) (map[string]obsComponent, error) {
	out := map[string]obsComponent{}
	for _, name := range ComponentNames() {
		artifactPath := filepath.Join(observeDir, name)
		sum, err := hashFile(artifactPath)
		if err != nil {
			return nil, fmt.Errorf("observe component %s artifact: %w", name, err)
		}
		versionPath := filepath.Join(observeDir, name+".version")
		rawVersion, err := os.ReadFile(versionPath)
		if err != nil {
			return nil, fmt.Errorf("observe component %s version: %w", name, err)
		}
		v := strings.TrimSpace(string(rawVersion))
		if v == "" {
			return nil, fmt.Errorf("observe component %s: version file is empty", name)
		}
		if isTagComponent(name) {
			out[name] = obsComponent{Tag: v, SHA256: sum}
		} else {
			out[name] = obsComponent{Version: v, SHA256: sum}
		}
	}
	return out, nil
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func readConfigIndex(observeDir string) ([]obsKey, bool, error) {
	path := filepath.Join(observeDir, "config-keys.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var keys []obsKey
	if err := dec.Decode(&keys); err != nil {
		return nil, false, fmt.Errorf("parse config-keys.json: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, false, errors.New("parse config-keys.json: trailing JSON value")
		}
		return nil, false, fmt.Errorf("parse config-keys.json trailing data: %w", err)
	}
	return keys, true, nil
}

func readConfigValue(observeDir, source string, getenv func(string) (string, bool)) ([]byte, error) {
	switch {
	case strings.HasPrefix(source, "env:"):
		name := strings.TrimPrefix(source, "env:")
		if name == "" {
			return nil, errors.New("empty env source name")
		}
		v, ok := getenv(name)
		if !ok {
			return nil, fmt.Errorf("source %s missing", source)
		}
		return []byte(v), nil
	case strings.HasPrefix(source, "file:"):
		rel := strings.TrimPrefix(source, "file:")
		if rel == "" {
			return nil, errors.New("empty file source path")
		}
		path := rel
		if !filepath.IsAbs(path) {
			path = filepath.Join(observeDir, path)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("source %s unreadable: %w", source, err)
		}
		return raw, nil
	default:
		return nil, fmt.Errorf("unsupported config source %q", source)
	}
}
