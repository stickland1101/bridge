package xplatform549a

// plan-549a5946 cross-platform abstraction, ported from blue-1903
// x549a/xplatform.py (sha256 e2ef2b16). Behaviour and error strings
// mirror the Python module; declarations are freshly built per call
// (the blue-step deep-copy isolation, by construction in Go).

import (
	"fmt"
	"strings"
	"time"
)

const (
	PayloadSHA256      = "60640c9fa26fa122ff1cc32b1943448cf7d7def8dbe47162a2a93b39f293c114"
	ThenHash549        = "766c776f1932f2e291f6e19b4755b2a5d4e0eb6c5d0a8d6ee729546c49a8475b"
	ThenHash441        = "0f663b5f66508e7ba2a8e3a47886caba3fa000558e45d37b366ba74d03ff8c83"
	ExpectedSourceHost = "8.221.108.244"
	MaxEvidenceAgeH    = 48
)

// Gates is the G1-G6 checklist (names from the payload checklist doc).
var Gates = map[string]string{
	"G1": "capability true row (health fields + capability-match decision)",
	"G2": "wrapper root-fix true row (install + --self-check rc=0)",
	"G3": "true session dual-snapshot byte growth + first turn_end",
	"G4": "git push true row (ls-remote/clone/marker push/branch delete)",
	"G5": "mcp_tunnel increment 0 across canary scale-up",
	"G6": "disabled until PASS + rollback ready (flag readback)",
}

var gateOrder = []string{"G1", "G2", "G3", "G4", "G5", "G6"}

var osAliases = map[string]string{
	"windows": "windows", "win32": "windows", "win": "windows",
	"linux": "linux", "darwin": "darwin", "macos": "darwin",
	"mac": "darwin", "osx": "darwin",
}

var contractKeys = []string{"platform", "path", "process", "service"}
var contractFaces = contractKeys[1:] // path / process / service

// Declaration is a capability declaration for one platform.
type Declaration struct {
	Platform     string            `json:"platform"`
	Supported    bool              `json:"supported"`
	Capabilities map[string]any    `json:"capabilities"`
	Contract     map[string]string `json:"contract"`
	Reason       string            `json:"reason,omitempty"`
}

func posixCapabilities(serviceManager, processModel string) map[string]any {
	return map[string]any{
		"shell": "sh", "path_style": "posix",
		"process_model":       processModel,
		"signals":             []string{"term", "int", "kill", "hup", "quit", "usr1", "usr2"},
		"service_manager":     serviceManager,
		"executable_suffix":   "",
		"path_list_separator": ":",
	}
}

// declaration builds a fresh declaration (contract derived from
// capabilities; linux contract process spelling differs).
func declaration(platform string) (Declaration, bool) {
	var caps map[string]any
	contractProcess := ""
	switch platform {
	case "windows":
		caps = map[string]any{
			"shell": "powershell", "fallback_shell": "cmd.exe",
			"path_style": "windows", "process_model": "job-object",
			"signals":             []string{"ctrl-c", "ctrl-break"},
			"service_manager":     "scm",
			"executable_suffix":   ".exe",
			"path_list_separator": ";",
		}
	case "linux":
		caps = posixCapabilities("systemd", "process-group+pdeathsig")
		contractProcess = "process-group"
	case "darwin":
		caps = posixCapabilities("launchd", "process-group")
	default:
		return Declaration{}, false
	}
	if contractProcess == "" {
		contractProcess = caps["process_model"].(string)
	}
	return Declaration{
		Platform:     platform,
		Supported:    true,
		Capabilities: caps,
		Contract: map[string]string{
			"platform": platform,
			"path":     caps["path_style"].(string),
			"process":  contractProcess,
			"service":  caps["service_manager"].(string),
		},
	}, true
}

// Accepted spellings beyond the canonical contract value (fail-closed).
var extraAliases = map[string]map[string][]string{
	"windows": {"process": {"job_object"}, "service": {"windows-service", "sc"}},
	"linux":   {"process": {"process-group+pdeathsig"}, "service": {"systemctl"}},
	"darwin":  {"service": {"launchctl"}},
}

func contractAliases(osName, face string) []string {
	decl, _ := declaration(osName)
	allowed := []string{decl.Contract[face]}
	allowed = append(allowed, extraAliases[osName][face]...)
	// Python renders sorted(allowed); dedup not needed (extras differ).
	out := append([]string{}, allowed...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// NormalizeOSValue normalizes an OS spelling; unrecognized or
// non-string -> "unknown", never guessed.
func NormalizeOSValue(raw any) string {
	s, ok := raw.(string)
	if !ok {
		return "unknown"
	}
	s = strings.ReplaceAll(strings.TrimSpace(strings.ToLower(s)), "\\", "/")
	s = strings.Split(s, "/")[0]
	parts := strings.Fields(s)
	if len(parts) == 0 {
		return "unknown"
	}
	if osName, ok := osAliases[parts[0]]; ok {
		return osName
	}
	return "unknown"
}

// NormalizeOS is NormalizeOSValue for a plain string.
func NormalizeOS(raw string) string { return NormalizeOSValue(raw) }

// CapabilityDeclaration returns the declaration for rawOS; unknown
// grants nothing (fail-closed). Each call returns fresh maps/slices,
// so mutating a returned declaration cannot pollute later ones.
func CapabilityDeclaration(rawOS any) Declaration {
	osName := NormalizeOSValue(rawOS)
	if decl, ok := declaration(osName); ok {
		return decl
	}
	contract := map[string]string{}
	for _, k := range contractKeys {
		contract[k] = "UNKNOWN"
	}
	return Declaration{
		Platform:     "unknown",
		Supported:    false,
		Capabilities: map[string]any{},
		Contract:     contract,
		Reason: fmt.Sprintf("unsupported platform %s: fail-closed, "+
			"no capabilities granted", pyRepr(rawOS)),
	}
}

func isUnknown(v any) bool {
	s, ok := v.(string)
	return !ok || strings.TrimSpace(s) == "" ||
		strings.ToUpper(strings.TrimSpace(s)) == "UNKNOWN"
}

// ValidateContract returns errors for a platform/path/process/service
// contract (empty = valid). Every face must be present, non-empty,
// non-UNKNOWN, and consistent with the declared platform.
func ValidateContract(contract map[string]any) []string {
	if contract == nil {
		return []string{notAnObject("contract", nil)}
	}
	var errors []string
	for _, key := range contractKeys {
		if isUnknown(contract[key]) {
			errors = append(errors, fmt.Sprintf("contract.%s: missing/empty/UNKNOWN", key))
		}
	}
	if len(errors) > 0 {
		return errors
	}
	osName := NormalizeOSValue(contract["platform"])
	if osName == "unknown" {
		return []string{fmt.Sprintf("contract.platform: unsupported %s (fail-closed)",
			pyRepr(contract["platform"]))}
	}
	for _, face := range contractFaces {
		allowed := contractAliases(osName, face)
		value := strings.ToLower(strings.TrimSpace(contract[face].(string)))
		found := false
		for _, a := range allowed {
			if value == a {
				found = true
			}
		}
		if !found {
			quoted := make([]string, len(allowed))
			for i, a := range allowed {
				quoted[i] = pyRepr(a)
			}
			errors = append(errors, fmt.Sprintf(
				"contract.%s: %s inconsistent with platform %s (want one of [%s])",
				face, pyRepr(contract[face]), osName, strings.Join(quoted, ", ")))
		}
	}
	return errors
}

// ValidateGates returns errors for a G1-G6 checklist mapping
// (empty = all six pass, no extras).
func ValidateGates(gates map[string]any) []string {
	if gates == nil {
		return []string{notAnObject("gates", nil)}
	}
	var errors []string
	for _, gate := range gateOrder {
		if gates[gate] != "pass" {
			errors = append(errors, fmt.Sprintf("gates.%s: %s != 'pass' (%s)",
				gate, pyRepr(gates[gate]), Gates[gate]))
		}
	}
	for _, extra := range sortedKeys(gates) {
		if _, ok := Gates[extra]; !ok {
			errors = append(errors, fmt.Sprintf("gates.%s: unknown gate", extra))
		}
	}
	return errors
}

func parseTS(raw any) (time.Time, error) {
	s := strings.TrimSpace(fmt.Sprintf("%v", raw))
	layouts := []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if ts, err := time.Parse(layout, s); err == nil {
			if ts.Location() == time.UTC || strings.ContainsAny(s, "+Zz") {
				return ts, nil
			}
			return ts, nil // naive treated as UTC, as in Python
		}
	}
	return time.Time{}, fmt.Errorf("Invalid isoformat string: %s", pyRepr(s))
}

// EvidenceResult mirrors the Python {"ok","checks","errors"} shape.
type EvidenceResult struct {
	OK     bool            `json:"ok"`
	Checks map[string]bool `json:"checks"`
	Errors []string        `json:"errors"`
}

type checks struct {
	result EvidenceResult
}

func (c *checks) record(name string, ok bool, err string) {
	c.result.Checks[name] = ok
	if !ok {
		c.result.Errors = append(c.result.Errors, err)
	}
}

func (c *checks) absorb(name string, sub []string) {
	c.result.Checks[name] = len(sub) == 0
	c.result.Errors = append(c.result.Errors, sub...)
}

// ValidateEvidence validates an evidence record's structure and
// readiness criteria. OK only means the supplied record satisfies
// every criterion; it does not prove it came from a real host.
// A zero now means the current time.
func ValidateEvidence(ev map[string]any, now time.Time) EvidenceResult {
	return ValidateEvidenceOpts(ev, now, ExpectedSourceHost, MaxEvidenceAgeH)
}

// ValidateEvidenceOpts is ValidateEvidence with host/age overrides.
func ValidateEvidenceOpts(ev map[string]any, now time.Time, expectedHost string, maxAgeH float64) EvidenceResult {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if ev == nil {
		return EvidenceResult{OK: false, Checks: map[string]bool{},
			Errors: []string{"evidence: not an object"}}
	}
	out := &checks{result: EvidenceResult{
		Checks: map[string]bool{}, Errors: []string{}}}
	out.record("source_host", ev["source_host"] == expectedHost,
		fmt.Sprintf("source_host: %s != %s",
			pyRepr(ev["source_host"]), pyRepr(expectedHost)))
	if ts, err := parseTS(ev["collected_at"]); err == nil {
		ageH := now.Sub(ts).Hours()
		out.record("collected_at_fresh", ageH >= -1 && ageH <= maxAgeH,
			fmt.Sprintf("collected_at: age %.1fh outside [-1, %v]h", ageH, trimNum(maxAgeH)))
	} else {
		out.record("collected_at_fresh", false,
			fmt.Sprintf("collected_at: unparsable %s (%v)",
				pyRepr(ev["collected_at"]), err))
	}
	sha, alias := ev["payload_sha256"], ev["payload_sha"]
	shaOK := (sha == PayloadSHA256 || alias == PayloadSHA256) &&
		!(truthy(sha) && truthy(alias) && sha != alias)
	shown := sha
	if !truthy(shown) {
		shown = alias
	}
	out.record("payload_sha", shaOK,
		fmt.Sprintf("payload_sha256: %s != %s (or alias conflict)",
			pyRepr(shown), pyRepr(PayloadSHA256)))
	gates, _ := ev["gates"].(map[string]any)
	out.absorb("gates_g1_g6", ValidateGates(gates))
	contract, _ := ev["contract"].(map[string]any)
	out.absorb("contract_no_unknown_consistent", ValidateContract(contract))
	enabled, isBool := ev["unicom_enabled"].(bool)
	out.record("unicom_enabled", isBool && enabled,
		fmt.Sprintf("unicom_enabled: %s is not true "+
			"(unicom remains disabled until real-host acceptance)",
			pyRepr(ev["unicom_enabled"])))
	rows, isInt := strictInt(ev["true_session_rows"])
	out.record("true_session_rows", isInt && rows >= 1,
		fmt.Sprintf("true_session_rows: %s is not an int >= 1 "+
			"(no true session row proven)", pyRepr(ev["true_session_rows"])))
	out.result.OK = true
	for _, ok := range out.result.Checks {
		if !ok {
			out.result.OK = false
		}
	}
	return out.result
}

func trimNum(f float64) string {
	if f == float64(int64(f)) {
		return fmt.Sprintf("%d", int64(f))
	}
	return fmt.Sprintf("%v", f)
}
