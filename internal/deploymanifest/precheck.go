package deploymanifest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// State is the tri-state precheck result. Missing observations are UNKNOWN,
// never PASS.
type State string

const (
	PASS    State = "PASS"
	FAIL    State = "FAIL"
	UNKNOWN State = UnknownValue
)

// Check is one component or config key comparison in a precheck report.
type Check struct {
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	State    State  `json:"state"`
	Reason   string `json:"reason,omitempty"`
	Expected string `json:"expected,omitempty"`
	Actual   string `json:"actual,omitempty"`
	Probe    string `json:"probe,omitempty"`
}

// Report is the result of a read-only precheck.
type Report struct {
	Status    State   `json:"status"`
	ReleaseID string  `json:"release_id,omitempty"`
	Checks    []Check `json:"checks"`
}

// Precheck compares a manifest with the current observations in observeDir.
// It is strictly read-only: it opens/reads files and environment variables only.
func Precheck(manifestPath, observeDir string, getenv func(string) (string, bool)) (*Report, error) {
	if strings.TrimSpace(observeDir) == "" {
		return nil, fmt.Errorf("observe dir is required")
	}
	m, err := ReadFile(manifestPath)
	if err != nil {
		return nil, err
	}
	if getenv == nil {
		getenv = os.LookupEnv
	}
	report := &Report{ReleaseID: m.ReleaseID, Checks: make([]Check, 0, 10)}

	expectedComponents := []struct {
		name string
		c    Component
	}{
		{"bridge_image", m.Components.BridgeImage},
		{"acp_remote", m.Components.AcpRemote},
		{"lease_bin", m.Components.LeaseBin},
		{"local_bin", m.Components.LocalBin},
		{"colab_harness", m.Components.ColabHarness},
	}
	for _, item := range expectedComponents {
		var pin *Pin
		if m.Pins != nil {
			pin = m.Pins.forName(item.name)
		}
		report.Checks = append(report.Checks, checkComponent(observeDir, item.name, item.c, pin))
	}
	report.Checks = append(report.Checks, checkConfig(observeDir, m.Config.Keys, getenv)...)
	if m.Declarative != nil {
		report.Checks = append(report.Checks, gate7Check(*m.Declarative, observeDir))
	}
	report.Status = aggregate(report.Checks)
	return report, nil
}

func checkComponent(observeDir, name string, expected Component, pin *Pin) Check {
	check := Check{Name: name, Kind: "component"}
	wantVersion := expected.Version
	if isTagComponent(name) {
		wantVersion = expected.Tag
	}
	check.Expected = fmt.Sprintf("%s@%s", wantVersion, expected.SHA256)

	var actualVersion, actualSHA string
	if pin != nil {
		check.Probe = pin.Probe + ":" + pin.Source
		var err error
		actualVersion, actualSHA, err = probePinnedComponent(name, pin)
		if err != nil {
			check.State = UNKNOWN
			check.Reason = "pin probe unavailable: " + err.Error()
			return check
		}
		check.Actual = fmt.Sprintf("%s@%s", actualVersion, actualSHA)
		return compareComponent(check, wantVersion, expected, actualVersion, actualSHA)
	}

	artifactPath := filepath.Join(observeDir, name)
	var err error
	actualSHA, err = hashFile(artifactPath)
	if err != nil {
		if os.IsNotExist(err) {
			check.State = UNKNOWN
			check.Reason = "component artifact missing"
			return check
		}
		check.State = UNKNOWN
		check.Reason = "component artifact unreadable"
		check.Actual = err.Error()
		return check
	}
	versionPath := filepath.Join(observeDir, name+".version")
	rawVersion, err := os.ReadFile(versionPath)
	if err != nil {
		check.State = UNKNOWN
		if os.IsNotExist(err) {
			check.Reason = "component version file missing"
		} else {
			check.Reason = "component version file unreadable"
			check.Actual = err.Error()
		}
		return check
	}
	actualVersion = strings.TrimSpace(string(rawVersion))
	if actualVersion == "" {
		check.State = UNKNOWN
		check.Reason = "component version file empty"
		return check
	}
	check.Actual = fmt.Sprintf("%s@%s", actualVersion, actualSHA)
	return compareComponent(check, wantVersion, expected, actualVersion, actualSHA)
}

func compareComponent(check Check, wantVersion string, expected Component, actualVersion, actualSHA string) Check {
	if wantVersion == UnknownValue || expected.SHA256 == UnknownValue {
		check.State = UNKNOWN
		var reasons []string
		if wantVersion == UnknownValue {
			reasons = append(reasons, "expected version/tag UNKNOWN")
		}
		if expected.SHA256 == UnknownValue {
			reasons = append(reasons, "expected sha256 UNKNOWN")
		}
		check.Reason = strings.Join(reasons, "; ")
		return check
	}
	if actualVersion != wantVersion && actualSHA != expected.SHA256 {
		check.State = FAIL
		check.Reason = "version/tag and sha256 mismatch"
		return check
	}
	if actualVersion != wantVersion {
		check.State = FAIL
		check.Reason = "version/tag mismatch"
		return check
	}
	if actualSHA != expected.SHA256 {
		check.State = FAIL
		check.Reason = "sha256 mismatch"
		return check
	}
	check.State = PASS
	return check
}

func checkConfig(observeDir string, expectedKeys []ConfigKey, getenv func(string) (string, bool)) []Check {
	checks := make([]Check, 0, len(expectedKeys))
	index, present, err := readConfigIndex(observeDir)
	if err != nil || !present {
		reason := "config key index missing"
		if err != nil {
			reason = "config key index invalid: " + err.Error()
		}
		for _, k := range expectedKeys {
			checks = append(checks, Check{
				Name:     "config:" + k.Name,
				Kind:     "config",
				State:    UNKNOWN,
				Reason:   reason,
				Expected: k.Source + "#" + k.Hash,
			})
		}
		return checks
	}
	current := make(map[string]obsKey, len(index))
	duplicate := map[string]bool{}
	for _, k := range index {
		if _, ok := current[k.Name]; ok {
			duplicate[k.Name] = true
		}
		current[k.Name] = k
	}
	expectedByName := make(map[string]ConfigKey, len(expectedKeys))
	for _, k := range expectedKeys {
		expectedByName[k.Name] = k
		check := Check{
			Name:     "config:" + k.Name,
			Kind:     "config",
			Expected: k.Source + "#" + k.Hash,
		}
		if k.Source == UnknownValue || k.Hash == UnknownValue {
			check.State = UNKNOWN
			var reasons []string
			if k.Source == UnknownValue {
				reasons = append(reasons, "expected source UNKNOWN")
			}
			if k.Hash == UnknownValue {
				reasons = append(reasons, "expected hash UNKNOWN")
			}
			check.Reason = strings.Join(reasons, "; ")
			checks = append(checks, check)
			continue
		}
		cur, ok := current[k.Name]
		if !ok {
			check.State = UNKNOWN
			check.Reason = "config key missing from current index"
			checks = append(checks, check)
			continue
		}
		if duplicate[k.Name] {
			check.State = UNKNOWN
			check.Reason = "config key duplicated in current index"
			checks = append(checks, check)
			continue
		}
		raw, err := readConfigValue(observeDir, cur.Source, getenv)
		if err != nil {
			check.State = UNKNOWN
			check.Reason = "config source unavailable: " + err.Error()
			checks = append(checks, check)
			continue
		}
		actualHash := hashBytes(raw)
		check.Actual = cur.Source + "#" + actualHash
		switch {
		case cur.Source != k.Source:
			check.State = FAIL
			check.Reason = "config source changed"
		case actualHash != k.Hash:
			check.State = FAIL
			check.Reason = "config hash mismatch (value changed)"
		default:
			check.State = PASS
		}
		checks = append(checks, check)
	}
	for _, cur := range index {
		if _, ok := expectedByName[cur.Name]; ok {
			continue
		}
		checks = append(checks, Check{
			Name:   "config:" + cur.Name,
			Kind:   "config",
			State:  FAIL,
			Reason: "unexpected config key not in manifest",
			Actual: cur.Source,
		})
	}
	return checks
}

func aggregate(checks []Check) State {
	status := PASS
	for _, c := range checks {
		switch c.State {
		case FAIL:
			return FAIL
		case UNKNOWN:
			status = UNKNOWN
		}
	}
	return status
}

