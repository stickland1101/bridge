// Package versiondrift is the C-lane component version handshake and drift
// reader. It reports a stable build identity (version + sha256) for each
// bridge entry point and compares deployed component binaries against a
// reference release without ever treating an unversioned binary as PASS.
//
// It deliberately only *reads* the shared manifest schema (components ->
// {version|tag, sha256}); schema ownership stays in lane A and deploy ordering
// stays in lane B.
package versiondrift

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Component names follow the shared manifest schema.
const (
	ComponentBridgeImage  = "bridge_image"
	ComponentACPRemote    = "acp_remote"
	ComponentLeaseBin     = "lease_bin"
	ComponentLocalBin     = "local_bin"
	ComponentColabHarness = "colab_harness"
	SchemaVersion         = 1
	StatusOK              = "ok"
	StatusOld             = "old"
	StatusNewer           = "newer"
	StatusUnknown         = "unknown"
	StatusSHAMismatch     = "sha_mismatch"
	StatusUnobserved      = "unobserved"
)

// BuildInfo is the stable JSON form emitted by `version --json`.
type BuildInfo struct {
	Component string `json:"component"`
	Version   string `json:"version"`
	SHA256    string `json:"sha256"`
	Path      string `json:"path,omitempty"`
	GOOS      string `json:"goos,omitempty"`
	GOARCH    string `json:"goarch,omitempty"`
}

// FormatLine returns the fixed, parseable text form:
//
//	bridge <version> sha256=<64 hex>
//
// Existing callers that read token 2 (`awk '{print $2}'`) still get the
// version; callers that need the hash read the sha256= token or use --json.
func FormatLine(component, version, sha string) string {
	if strings.TrimSpace(component) == "" {
		component = "bridge"
	}
	if strings.TrimSpace(version) == "" {
		version = "UNKNOWN"
	}
	if strings.TrimSpace(sha) == "" {
		sha = "UNKNOWN"
	}
	return fmt.Sprintf("%s %s sha256=%s", component, version, sha)
}

// SelfInfo describes the currently running executable. The executable file
// hash is computed from the real file on disk; if that fails the hash is left
// empty (never fabricated).
func SelfInfo(component, version string) BuildInfo {
	exe, _ := os.Executable()
	if exe != "" {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
	}
	sha, _ := FileSHA256(exe)
	return BuildInfo{
		Component: component,
		Version:   strings.TrimSpace(version),
		SHA256:    sha,
		Path:      exe,
		GOOS:      runtime.GOOS,
		GOARCH:    runtime.GOARCH,
	}
}

// FileSHA256 hashes a file stream without loading large binaries into memory.
func FileSHA256(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("empty path")
	}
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

// ParseVersionOutput extracts a version and optional reported sha256 from
// either the JSON output or the fixed `<label> <version> sha256=<hex>` form.
// It also accepts legacy `bridge <version>` so old binaries remain readable.
func ParseVersionOutput(out string) (version, reportedSHA string) {
	raw := strings.TrimSpace(out)
	if raw == "" {
		return "", ""
	}
	if strings.HasPrefix(raw, "{") {
		var doc struct {
			Version string `json:"version"`
			SHA256  string `json:"sha256"`
		}
		if err := json.Unmarshal([]byte(raw), &doc); err == nil {
			return strings.TrimSpace(doc.Version), normalizeSHA(doc.SHA256)
		}
	}
	fields := strings.Fields(raw)
	if len(fields) < 2 {
		// A lone token is a label with no version; never invent one.
		return "", ""
	}
	version = strings.TrimSpace(fields[1])
	for _, f := range fields[2:] {
		switch {
		case strings.HasPrefix(f, "sha256="):
			reportedSHA = normalizeSHA(strings.TrimPrefix(f, "sha256="))
		case strings.HasPrefix(f, "sha256:"):
			reportedSHA = normalizeSHA(strings.TrimPrefix(f, "sha256:"))
		}
	}
	return version, reportedSHA
}

func normalizeSHA(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "sha256:")
	s = strings.TrimPrefix(s, "sha256=")
	if len(s) != 64 {
		return ""
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return ""
		}
	}
	return s
}

// Component is both one drift-report entry and one probed binary result.
type Component struct {
	Status          string `json:"status"`
	Version         string `json:"version,omitempty"`
	SHA256          string `json:"sha256,omitempty"`
	Path            string `json:"path,omitempty"`
	Label           string `json:"label,omitempty"`
	ExpectedVersion string `json:"expected_version,omitempty"`
	ExpectedSHA256  string `json:"expected_sha256,omitempty"`
	Behind          string `json:"behind,omitempty"`
	Impact          string `json:"impact,omitempty"`
	Message         string `json:"message,omitempty"`
	Reason          string `json:"reason,omitempty"`
}

// Expectation is the release target for one component. Empty fields mean "no
// target supplied"; the global reference expectation may fill them.
type Expectation struct {
	Version string
	SHA256  string
}

// Spec describes one component probe.
type Spec struct {
	Name        string
	Path        string
	Label       string
	Expected    Expectation
	Reported    string // already-reported version (colab/harness/health interface)
	ReportedSHA string
	Now         time.Time
}

// ProbeBinary executes `<path> --version` and hashes the binary itself.
// A missing/unexecutable/no-version binary is UNKNOWN, never PASS.
func ProbeBinary(path string) Component {
	path = strings.TrimSpace(path)
	c := Component{Path: path}
	if path == "" {
		c.Status = StatusUnknown
		c.Reason = "path_missing"
		c.Message = "未提供组件路径，无法确认版本（UNKNOWN），不能视为 PASS"
		return c
	}
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		c.Status = StatusUnknown
		c.Reason = "missing"
		c.Message = "文件不存在或不可读，无法确认版本（UNKNOWN），不能视为 PASS"
		return c
	}
	sha, err := FileSHA256(path)
	if err != nil {
		c.Status = StatusUnknown
		c.Reason = "hash_failed"
		c.Message = "读取二进制 sha256 失败，无法确认版本（UNKNOWN），不能视为 PASS"
		return c
	}
	c.SHA256 = sha
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		c.Status = StatusUnknown
		c.Reason = "version_probe_failed"
		c.Message = "执行 --version 失败，无法确认版本（UNKNOWN），不能视为 PASS"
		return c
	}
	ver, _ := ParseVersionOutput(string(out))
	c.Version = ver
	if isUnversioned(ver) {
		c.Status = StatusUnknown
		c.Reason = "unversioned"
		c.Message = "二进制未报告可用的 version（UNKNOWN），不能视为 PASS"
		return c
	}
	// Probe succeeded; comparison (Check) fills OK/OLD/UNKNOWN.
	c.Status = ""
	return c
}

func isUnversioned(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	switch v {
	case "", "dev", "unknown", "unversioned", "none":
		return true
	}
	return false
}

// Check probes (or uses an already-reported version for) one component and
// compares it with its expectation. UNKNOWN is never promoted to OK, even if
// a hash happens to match.
func Check(spec Spec) Component {
	var c Component
	if strings.TrimSpace(spec.Path) != "" {
		c = ProbeBinary(spec.Path)
	} else {
		c = Component{Version: strings.TrimSpace(spec.Reported), SHA256: normalizeSHA(spec.ReportedSHA)}
		if isUnversioned(c.Version) {
			c.Status = StatusUnknown
			c.Reason = "unversioned"
			c.Message = "组件未报告 version（UNKNOWN），不能视为 PASS"
		}
	}
	if strings.TrimSpace(c.Path) == "" && strings.TrimSpace(spec.Reported) == "" && strings.TrimSpace(spec.ReportedSHA) == "" {
		// No path and no reported value (e.g. colab harness not configured).
		c.Status = StatusUnobserved
		c.Reason = "not_observed"
		c.Message = "本次未采集该组件；未验证不等于 PASS"
		if spec.Label != "" {
			c.Label = spec.Label
		}
		return c
	}
	c.Label = spec.Label
	c.ExpectedVersion = strings.TrimSpace(spec.Expected.Version)
	c.ExpectedSHA256 = normalizeSHA(spec.Expected.SHA256)
	if c.ExpectedVersion != "" {
		// Reference version may already be normalized; keep as-is.
		if c.ExpectedVersion == "dev" || c.ExpectedVersion == "UNKNOWN" {
			c.ExpectedVersion = ""
		}
	}

	if c.Status == StatusUnknown {
		// Preserve detail from ProbeBinary; add expected/impact context.
		c.Impact = impactFor(c.Name(spec.Name), c.Status, c.ExpectedVersion)
		if c.ExpectedVersion != "" {
			c.Message = fmt.Sprintf("%s（目标 %s）", c.Message, c.ExpectedVersion)
		}
		if c.Impact != "" {
			c.Message += "；影响：" + c.Impact
		}
		return c
	}

	name := c.Name(spec.Name)
	// Version comparison first: an old binary is OLD even if its hash differs.
	if c.ExpectedVersion != "" {
		cmp := compareVersions(c.Version, c.ExpectedVersion)
		switch {
		case cmp < 0:
			c.Status = StatusOld
			c.Reason = "version_old"
			c.Behind = describeBehind(c.Version, c.ExpectedVersion)
			c.Impact = impactFor(name, StatusOld, c.ExpectedVersion)
			c.Message = fmt.Sprintf("旧于目标：当前 %s，目标 %s；%s；影响：%s",
				c.Version, c.ExpectedVersion, c.Behind, c.Impact)
			return c
		case cmp > 0:
			c.Status = StatusNewer
			c.Reason = "version_newer"
			c.Behind = fmt.Sprintf("新于目标（%s → %s）", c.Version, c.ExpectedVersion)
			c.Impact = "组件比参考构建更新；可能尚未滚齐或参考选错，需核对发布清单"
			c.Message = fmt.Sprintf("新于目标：当前 %s，目标 %s；影响：%s",
				c.Version, c.ExpectedVersion, c.Impact)
			return c
		}
	}
	if c.ExpectedSHA256 != "" && c.SHA256 != "" && c.ExpectedSHA256 != c.SHA256 {
		c.Status = StatusSHAMismatch
		c.Reason = "sha256_mismatch"
		c.Impact = impactFor(name, StatusSHAMismatch, c.ExpectedVersion)
		c.Message = fmt.Sprintf("版本号相同（%s）但 sha256 不一致：当前 %s，期望 %s；影响：%s",
			c.Version, c.SHA256, c.ExpectedSHA256, c.Impact)
		return c
	}
	// Same version (or no expected version) and no hash contradiction.
	c.Status = StatusOK
	c.Reason = "matches_reference"
	c.Message = "与目标一致"
	return c
}

func (c Component) Name(fallback string) string {
	if fallback != "" {
		return fallback
	}
	return "component"
}

// Report is the drift output. The top-level names align with the shared
// manifest schema (version/created_at/release_id/components) while each
// component adds the drift-only fields (status/behind/impact/message).
type Report struct {
	Version    int                  `json:"version"`
	CreatedAt  string               `json:"created_at"`
	ReleaseID  string               `json:"release_id,omitempty"`
	OK         bool                 `json:"ok"`
	Reference  *ReferenceInfo       `json:"reference,omitempty"`
	Components map[string]Component `json:"components"`
	Problems   []string             `json:"problems,omitempty"`
}

type ReferenceInfo struct {
	Version string `json:"version,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	Path    string `json:"path,omitempty"`
}

func NewReport(now time.Time, releaseID string, ref *ReferenceInfo, components map[string]Component) Report {
	if now.IsZero() {
		now = time.Now()
	}
	r := Report{
		Version:    SchemaVersion,
		CreatedAt:  now.UTC().Format(time.RFC3339),
		ReleaseID:  releaseID,
		OK:         true,
		Reference:  ref,
		Components: components,
	}
	names := make([]string, 0, len(components))
	for name := range components {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		c := components[name]
		if c.Status == StatusUnobserved {
			continue
		}
		if c.Status != StatusOK {
			r.OK = false
			label := name
			if c.Label != "" {
				label += "(" + c.Label + ")"
			}
			detail := c.Message
			if detail == "" {
				detail = c.Status
			}
			r.Problems = append(r.Problems, fmt.Sprintf("%s=%s: %s", label, c.Status, detail))
		}
	}
	return r
}

// RenderText renders a human-readable report. Every component is listed by
// name, including the fourth copy (~/.local/bin/bridge), so drift is never
// hidden behind a boolean. Unknown is printed literally as UNKNOWN.
func RenderText(r Report) string {
	var b strings.Builder
	verdict := "PASS"
	if !r.OK {
		verdict = "DRIFT"
	}
	fmt.Fprintf(&b, "VERSION-DRIFT %s components=%d", verdict, len(r.Components))
	if r.ReleaseID != "" {
		fmt.Fprintf(&b, " release_id=%s", r.ReleaseID)
	}
	if r.Reference != nil && r.Reference.Version != "" {
		fmt.Fprintf(&b, " reference=%s", r.Reference.Version)
	}
	b.WriteByte('\n')
	names := make([]string, 0, len(r.Components))
	for name := range r.Components {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		c := r.Components[name]
		label := name
		if c.Label != "" {
			label += "(" + c.Label + ")"
		}
		status := strings.ToUpper(c.Status)
		if c.Status == StatusUnknown {
			status = "UNKNOWN"
		}
		version := c.Version
		if version == "" {
			version = "UNKNOWN"
		}
		fmt.Fprintf(&b, "  %-14s %-12s version=%s", label, status, version)
		if c.ExpectedVersion != "" {
			fmt.Fprintf(&b, " expected=%s", c.ExpectedVersion)
		}
		if c.SHA256 != "" {
			fmt.Fprintf(&b, " sha256=%s", c.SHA256)
		}
		if c.Path != "" {
			fmt.Fprintf(&b, " path=%s", c.Path)
		}
		if c.Behind != "" {
			fmt.Fprintf(&b, " 落后=%s", c.Behind)
		}
		if c.Message != "" {
			fmt.Fprintf(&b, " 说明=%s", c.Message)
		}
		b.WriteByte('\n')
	}
	for _, p := range r.Problems {
		fmt.Fprintf(&b, "PROBLEM %s\n", p)
	}
	return b.String()
}

// ManifestExpectations reads only component expectations from the shared
// manifest JSON. Never writes or validates lane-A schema; unknown keys are
// ignored. Credential values are expected to be absent (keys+hash only).
func ManifestExpectations(path string) (releaseID string, expects map[string]Expectation, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", nil, err
	}
	var doc struct {
		Version    int    `json:"version"`
		ReleaseID  string `json:"release_id"`
		Components map[string]struct {
			Tag     string `json:"tag"`
			Version string `json:"version"`
			SHA256  string `json:"sha256"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", nil, fmt.Errorf("parse manifest %s: %w", path, err)
	}
	out := make(map[string]Expectation, len(doc.Components))
	for name, c := range doc.Components {
		expectedVersion := strings.TrimSpace(c.Version)
		if expectedVersion == "" {
			expectedVersion = strings.TrimSpace(c.Tag)
		}
		expectedSHA := normalizeSHA(c.SHA256)
		if expectedVersion == "" && expectedSHA == "" {
			continue
		}
		out[name] = Expectation{Version: expectedVersion, SHA256: expectedSHA}
	}
	return strings.TrimSpace(doc.ReleaseID), out, nil
}

var semverRe = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:[-+].*)?$`)

func parseSemver(v string) (maj, min, pat int, ok bool) {
	m := semverRe.FindStringSubmatch(strings.TrimSpace(v))
	if len(m) != 4 {
		return 0, 0, 0, false
	}
	a, e1 := strconv.Atoi(m[1])
	b, e2 := strconv.Atoi(m[2])
	c, e3 := strconv.Atoi(m[3])
	if e1 != nil || e2 != nil || e3 != nil {
		return 0, 0, 0, false
	}
	return a, b, c, true
}

func compareVersions(actual, expected string) int {
	if actual == expected {
		return 0
	}
	amaj, amin, apat, aok := parseSemver(actual)
	emaj, emin, epat, eok := parseSemver(expected)
	if aok && eok {
		if amaj != emaj {
			if amaj < emaj {
				return -1
			}
			return 1
		}
		if amin != emin {
			if amin < emin {
				return -1
			}
			return 1
		}
		if apat != epat {
			if apat < epat {
				return -1
			}
			return 1
		}
	}
	// Non-semver release strings (git short SHA / date): different means the
	// deployed build is not the target. Treat it as old when a version is
	// reported at all; the report shows both strings explicitly.
	return -1
}

func describeBehind(actual, expected string) string {
	amaj, amin, apat, aok := parseSemver(actual)
	emaj, emin, epat, eok := parseSemver(expected)
	if aok && eok {
		dMaj, dMin, dPat := emaj-amaj, emin-amin, epat-apat
		var parts []string
		if dMaj > 0 {
			parts = append(parts, fmt.Sprintf("%d 个主版本", dMaj))
		}
		if dMin > 0 {
			parts = append(parts, fmt.Sprintf("%d 个次版本", dMin))
		}
		if dPat > 0 {
			parts = append(parts, fmt.Sprintf("%d 个补丁", dPat))
		}
		if len(parts) > 0 {
			return fmt.Sprintf("落后 %s（%s → %s）", strings.Join(parts, "、"), actual, expected)
		}
	}
	return fmt.Sprintf("至少落后 1 个发布版本（%s → %s；版本串非 semver，无法从字符串精确计算提交数）",
		actual, expected)
}

func impactFor(name, status, expected string) string {
	switch status {
	case StatusUnknown:
		return "UNKNOWN 不能当 PASS；无法确认该入口是否具备新协议/凭据握手，请换用带 version 输出的构建并核对路径"
	case StatusSHAMismatch:
		return "版本号相同但 sha256/二进制字节不同，不可复现或被替换；需从可信发布产物重新部署"
	case StatusOld:
		switch name {
		case ComponentBridgeImage:
			return "容器内 bridge 旧于目标；缺少新版本握手/凭据能力，需重建镜像并滚动部署"
		case ComponentACPRemote:
			return "acp-remote 旧于目标；dispatch/凭据握手可能不兼容，需更新 tarball 并重渲染 remote specs"
		case ComponentLeaseBin:
			return "租约卷 /opt/bridge-bin/bridge 旧于目标；lane 启动的 bridge 与服务端协议可能不一致，需同步新二进制"
		case ComponentLocalBin:
			return "第四份 ~/.local/bin/bridge 旧客户端仍在；手工/运维调用会连旧执行端或缺少新凭据握手能力，请更新或移除该副本"
		case ComponentColabHarness:
			return "colab harness 旧于目标；租约内 ACP/bridge 能力落后，需重发 colab 镜像"
		default:
			return fmt.Sprintf("组件旧于目标 %s；可能缺少新协议/凭据能力，按部署清单更新", expected)
		}
	}
	return ""
}
