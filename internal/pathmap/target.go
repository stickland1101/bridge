package pathmap

import (
	"sort"
	"strings"

	"github.com/stickland1101/bridge/internal/remotepath"
)

// Target describes one executor landing point. Rules are written for the
// control plane (Linux), but a resident Windows executor needs Windows paths
// on every wire field: Exec cwd, ACP cwd, adapter, env files, MCP wrapper.
type Target struct {
	Windows bool
	Root    string // executor root, normally C:\work
	Session string // per-lane directory name under root\lanes
}

// IsWindows accepts the health spellings used by serve ("windows",
// "windows_amd64", "win32") without tying the control plane to runtime.GOOS.
func IsWindows(osName string) bool {
	s := strings.ToLower(strings.TrimSpace(osName))
	return s == "windows" || s == "win32" || strings.HasPrefix(s, "windows_") || strings.HasPrefix(s, "windows/")
}

func sanitizeSession(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	out := strings.Trim(b.String(), ".-")
	if out == "" {
		return "session"
	}
	return out
}

func windowsRootOf(p string) string {
	p = remotepath.Clean(p)
	if strings.HasPrefix(p, `\\`) {
		// UNC: keep \\server\share as the root.
		rest := strings.TrimPrefix(p, `\\`)
		parts := strings.Split(rest, `\`)
		if len(parts) >= 2 {
			return `\\` + parts[0] + `\` + parts[1]
		}
		return p
	}
	if len(p) < 3 || p[1] != ':' {
		return `C:\work`
	}
	vol := p[:2]
	rest := strings.TrimLeft(p[2:], `\/`)
	if i := strings.IndexAny(rest, `\/`); i >= 0 {
		rest = rest[:i]
	}
	if rest == "" {
		return vol + `\`
	}
	return vol + `\` + rest
}

// WindowsRoot derives the executor root. child_home is authoritative when it
// is already Windows (C:\work\.home => C:\work); otherwise the first Windows
// path_map target wins; the documented resident default is C:\work.
func WindowsRoot(childHome string, rules map[string]string) string {
	if remotepath.IsWindowsAbs(childHome) {
		p := remotepath.Clean(childHome)
		if strings.EqualFold(remotepath.Base(p), ".home") {
			if i := strings.LastIndexAny(p, `\/`); i > 0 {
				return strings.TrimRight(p[:i], `\/`)
			}
		}
		return windowsRootOf(p)
	}
	keys := make([]string, 0, len(rules))
	for k := range rules {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if v := rules[k]; remotepath.IsWindowsAbs(v) {
			return windowsRootOf(v)
		}
	}
	return `C:\work`
}

func sessionTmp(t Target) string {
	return joinWindows(t.Root, `lanes\`+sanitizeSession(t.Session)+`\tmp`)
}

func joinWindows(base, rest string) string {
	base = strings.TrimRight(remotepath.Clean(base), `\/`)
	rest = strings.TrimLeft(strings.ReplaceAll(rest, "/", `\`), `\/`)
	if rest == "" {
		return base
	}
	return base + `\` + rest
}

func resolveRuleTarget(v string, rules map[string]string, t Target) string {
	if remotepath.IsWindowsAbs(v) {
		return remotepath.Clean(v)
	}
	if !strings.HasPrefix(v, "/") {
		return v
	}
	// Prefer an operator-provided Windows mapping (longest prefix wins via Map).
	if mapped := Map(v, rules); mapped != v && remotepath.IsWindowsAbs(mapped) {
		return remotepath.Clean(mapped)
	}
	if v == "/tmp" || strings.HasPrefix(v, "/tmp/") {
		return joinWindows(sessionTmp(t), strings.TrimPrefix(v, "/tmp"))
	}
	if v == "/work" || strings.HasPrefix(v, "/work/") {
		return joinWindows(t.Root, strings.TrimPrefix(v, "/work"))
	}
	return joinWindows(t.Root, strings.TrimPrefix(v, "/"))
}

// EffectiveRules returns rules whose targets are usable on the executor.
// Linux targets are kept untouched for Linux. For Windows every Unix target is
// resolved to a Windows one (so reverse mapping still works) and /tmp is added
// when the operator did not map it, because codeg pins -cwd /tmp.
func EffectiveRules(rules map[string]string, t Target) map[string]string {
	out := make(map[string]string, len(rules)+2)
	for k, v := range rules {
		out[k] = v
	}
	if !t.Windows {
		return out
	}
	for k, v := range rules {
		out[k] = resolveRuleTarget(v, rules, t)
	}
	if _, ok := out["/tmp"]; !ok {
		out["/tmp"] = sessionTmp(t)
	}
	return out
}

// MapTarget maps one path for a target. On Windows an absolute Unix input must
// never be returned unchanged: the serve's resolvePath rejects it as not
// absolute (the mkdir 403 trace).
func MapTarget(p string, rules map[string]string, t Target) string {
	if p == "" || !t.Windows {
		return Map(p, rules)
	}
	if remotepath.IsWindowsAbs(p) {
		return remotepath.Clean(p)
	}
	eff := EffectiveRules(rules, t)
	if mapped := Map(p, eff); mapped != p && remotepath.IsWindowsAbs(mapped) {
		return remotepath.Clean(mapped)
	}
	if strings.HasPrefix(p, "/") {
		if p == "/tmp" || strings.HasPrefix(p, "/tmp/") {
			return joinWindows(sessionTmp(t), strings.TrimPrefix(p, "/tmp"))
		}
		if p == "/work" || strings.HasPrefix(p, "/work/") {
			return joinWindows(t.Root, strings.TrimPrefix(p, "/work"))
		}
		return joinWindows(t.Root, strings.TrimPrefix(p, "/"))
	}
	return p
}
