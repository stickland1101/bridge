// Package unicomgate judges whether the unicom-win resident may be enabled.
// Enable requires native Windows (no WSL2), known arch, platform capability
// probes, whitelist + canary, and an owned unexpired handle. Missing != ok.
package unicomgate

import "strings"

type Probe struct {
	OS, Arch, Env string
	ShellOK, PathsOK, ProcessOK, ServiceOK, WhitelistOK, CanaryOK bool
	Owner, Handle string
	DeadlineUnix, NowUnix int64
}

type Verdict struct {
	OK bool
	Blockers []string
}

func JudgeUnicomEnable(p Probe) Verdict {
	var b []string
	add := func(cond bool, name string) { if cond { b = append(b, name) } }
	add(strings.TrimSpace(p.OS) == "", "os_unknown")
	add(strings.TrimSpace(p.OS) != "" && p.OS != "windows", "os_not_windows")
	add(p.Arch != "amd64" && p.Arch != "arm64", "arch_unknown")
	add(strings.TrimSpace(p.Env) == "", "env_unknown")
	add(strings.TrimSpace(p.Env) != "" && p.Env != "native", "env_not_native")
	for _, c := range []struct{ok bool; name string}{
		{p.ShellOK, "shell_not_ok"}, {p.PathsOK, "paths_not_ok"},
		{p.ProcessOK, "process_not_ok"}, {p.ServiceOK, "service_not_ok"},
		{p.WhitelistOK, "whitelist_not_ok"}, {p.CanaryOK, "canary_not_ok"},
	} { add(!c.ok, c.name) }
	add(strings.TrimSpace(p.Owner) == "", "owner_missing")
	add(strings.TrimSpace(p.Handle) == "", "handle_missing")
	add(p.NowUnix == 0, "now_missing")
	add(p.DeadlineUnix == 0, "deadline_missing")
	add(p.DeadlineUnix != 0 && p.NowUnix != 0 && p.DeadlineUnix <= p.NowUnix, "deadline_expired")
	return Verdict{OK: len(b) == 0, Blockers: b}
}

func AuditLine(v Verdict) string {
	if v.OK { return "unicom_enable_ok=true" }
	return "unicom_enable_ok=false blockers=" + strings.Join(v.Blockers, ",")
}
