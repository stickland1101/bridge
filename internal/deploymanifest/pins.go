package deploymanifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const maxPinSourceBytes = 4096

// Pin records how a pinned deploy component's actual artifact can be probed.
// It carries only a probe kind and source locator, never credential values.
type Pin struct {
	Probe  string `json:"probe"`
	Source string `json:"source"`
}

// Pins optionally attaches explicit probe sources to a manifest's five
// components. Manifests without pins retain the original observe-dir contract.
type Pins struct {
	BridgeImage  *Pin `json:"bridge_image,omitempty"`
	AcpRemote    *Pin `json:"acp_remote,omitempty"`
	LeaseBin     *Pin `json:"lease_bin,omitempty"`
	LocalBin     *Pin `json:"local_bin,omitempty"`
	ColabHarness *Pin `json:"colab_harness,omitempty"`
}

// PinFile is the optional build input that supplies per-component probe
// sources plus expected version/tag and sha256 values.
type PinFile struct {
	Version    int               `json:"version"`
	Components PinFileComponents `json:"components"`
}

type PinFileComponents struct {
	BridgeImage  *PinFileComponent `json:"bridge_image,omitempty"`
	AcpRemote    *PinFileComponent `json:"acp_remote,omitempty"`
	LeaseBin     *PinFileComponent `json:"lease_bin,omitempty"`
	LocalBin     *PinFileComponent `json:"local_bin,omitempty"`
	ColabHarness *PinFileComponent `json:"colab_harness,omitempty"`
}

type PinFileComponent struct {
	Probe   string `json:"probe"`
	Source  string `json:"source"`
	Tag     string `json:"tag,omitempty"`
	Version string `json:"version,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
}

func (p *Pins) forName(name string) *Pin {
	if p == nil {
		return nil
	}
	switch name {
	case "bridge_image":
		return p.BridgeImage
	case "acp_remote":
		return p.AcpRemote
	case "lease_bin":
		return p.LeaseBin
	case "local_bin":
		return p.LocalBin
	case "colab_harness":
		return p.ColabHarness
	default:
		return nil
	}
}

func (p *Pins) entries() []struct {
	name string
	pin  *Pin
} {
	return []struct {
		name string
		pin  *Pin
	}{
		{"bridge_image", p.forName("bridge_image")},
		{"acp_remote", p.forName("acp_remote")},
		{"lease_bin", p.forName("lease_bin")},
		{"local_bin", p.forName("local_bin")},
		{"colab_harness", p.forName("colab_harness")},
	}
}

func validatePin(name string, pin *Pin) error {
	if pin == nil {
		return nil
	}
	if pin.Probe != "file" && pin.Probe != "docker-image" {
		return fmt.Errorf("pin %s: probe must be file or docker-image", name)
	}
	if pin.Probe == "docker-image" && name != "bridge_image" {
		return fmt.Errorf("pin %s: docker-image probe is only valid for bridge_image", name)
	}
	source := pin.Source
	if strings.TrimSpace(source) == "" {
		return fmt.Errorf("pin %s: source is required", name)
	}
	if len(source) > maxPinSourceBytes || strings.ContainsRune(source, 0) ||
		strings.ContainsAny(source, "\r\n") {
		return fmt.Errorf("pin %s: source is invalid or too long", name)
	}
	return nil
}

func validatePins(p *Pins) error {
	if p == nil {
		return nil
	}
	for _, item := range p.entries() {
		if err := validatePin(item.name, item.pin); err != nil {
			return err
		}
	}
	return nil
}

func loadPinFile(path string) (*PinFile, error) {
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
		return nil, fmt.Errorf("pin file too large (%d bytes)", info.Size())
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxManifestBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxManifestBytes {
		return nil, errors.New("pin file too large")
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("parse pin file: %w", err)
	}
	for _, key := range []string{"version", "components"} {
		if _, ok := top[key]; !ok {
			return nil, fmt.Errorf("parse pin file: required field %q missing", key)
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var pf PinFile
	if err := dec.Decode(&pf); err != nil {
		return nil, fmt.Errorf("parse pin file: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errors.New("parse pin file: trailing JSON value")
		}
		return nil, fmt.Errorf("parse pin file trailing data: %w", err)
	}
	if pf.Version != 1 {
		return nil, fmt.Errorf("unsupported pin file version %d (want 1)", pf.Version)
	}
	if err := validatePinFileComponents(&pf.Components); err != nil {
		return nil, err
	}
	return &pf, nil
}

func validatePinFileComponent(name string, c *PinFileComponent) error {
	if c == nil {
		return nil
	}
	pin := Pin{Probe: c.Probe, Source: c.Source}
	if err := validatePin(name, &pin); err != nil {
		return err
	}
	if isTagComponent(name) {
		if strings.TrimSpace(c.Version) != "" {
			return fmt.Errorf("pin %s: version field is not allowed (use tag)", name)
		}
	} else if strings.TrimSpace(c.Tag) != "" {
		return fmt.Errorf("pin %s: tag field is not allowed (use version)", name)
	}
	sha := strings.TrimSpace(c.SHA256)
	if sha != "" && sha != UnknownValue && !sha256Re.MatchString(sha) {
		return fmt.Errorf("pin %s: sha256 must be 64 lowercase hex characters, UNKNOWN, or omitted", name)
	}
	return nil
}

func validatePinFileComponents(c *PinFileComponents) error {
	if c == nil {
		return errors.New("pin file components is required")
	}
	for _, item := range []struct {
		name string
		c    *PinFileComponent
	}{
		{"bridge_image", c.BridgeImage},
		{"acp_remote", c.AcpRemote},
		{"lease_bin", c.LeaseBin},
		{"local_bin", c.LocalBin},
		{"colab_harness", c.ColabHarness},
	} {
		if err := validatePinFileComponent(item.name, item.c); err != nil {
			return err
		}
	}
	return nil
}

// buildPinnedComponents returns manifest components and embedded probe pins
// from the explicit pin file. Components without a pin entry stay UNKNOWN.
func buildPinnedComponents(pf *PinFile) (map[string]obsComponent, *Pins) {
	out := make(map[string]obsComponent, len(ComponentNames()))
	for _, name := range ComponentNames() {
		if isTagComponent(name) {
			out[name] = obsComponent{Tag: UnknownValue, SHA256: UnknownValue}
		} else {
			out[name] = obsComponent{Version: UnknownValue, SHA256: UnknownValue}
		}
	}
	pins := &Pins{}
	entries := []struct {
		name string
		c    *PinFileComponent
	}{
		{"bridge_image", pf.Components.BridgeImage},
		{"acp_remote", pf.Components.AcpRemote},
		{"lease_bin", pf.Components.LeaseBin},
		{"local_bin", pf.Components.LocalBin},
		{"colab_harness", pf.Components.ColabHarness},
	}
	hasPin := false
	for _, item := range entries {
		if item.c == nil {
			continue
		}
		hasPin = true
		ver := strings.TrimSpace(item.c.Version)
		if isTagComponent(item.name) {
			ver = strings.TrimSpace(item.c.Tag)
		}
		if ver == "" {
			ver = UnknownValue
		}
		sha := strings.TrimSpace(item.c.SHA256)
		if sha == "" {
			sha = UnknownValue
		}
		var comp obsComponent
		if isTagComponent(item.name) {
			comp = obsComponent{Tag: ver, SHA256: sha}
		} else {
			comp = obsComponent{Version: ver, SHA256: sha}
		}
		out[item.name] = comp
		pin := &Pin{Probe: item.c.Probe, Source: item.c.Source}
		switch item.name {
		case "bridge_image":
			pins.BridgeImage = pin
		case "acp_remote":
			pins.AcpRemote = pin
		case "lease_bin":
			pins.LeaseBin = pin
		case "local_bin":
			pins.LocalBin = pin
		case "colab_harness":
			pins.ColabHarness = pin
		}
	}
	if !hasPin {
		return out, nil
	}
	return out, pins
}
