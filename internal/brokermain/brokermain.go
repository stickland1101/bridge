// Package brokermain is trunk gate #6: the broker main-permission model.
// Sessions hold capabilities without main; only the broker land endpoint may
// move main, and only after self-verifying GREEN + fast-forward + allowlist.
package brokermain

import "strings"

type Actor string

const (
	ActorSession Actor = "session"
	ActorBroker  Actor = "broker"
)

type Request struct {
	Actor        Actor
	Repo         string
	Ref          string
	CurrentMain  string
	Candidate    string
	ExpectedMain string
	Green        bool
	FastForward  bool
	Force        bool
	Allowlist    []string
}

type Verdict struct {
	Allow  bool
	State  string // would-land | allowed | denied
	Reason string
}

func validSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func normRef(ref string) string { return strings.TrimPrefix(ref, "refs/heads/") }

// Judge evaluates gates in priority order; first failing gate names the denial.
func Judge(r Request) Verdict {
	ref := normRef(r.Ref)
	isSessionRef := false
	for _, prefix := range []string{"feat/", "fix/"} {
		isSessionRef = isSessionRef || (strings.HasPrefix(ref, prefix) && len(ref) > len(prefix))
	}
	allowlisted := false
	for _, a := range r.Allowlist {
		allowlisted = allowlisted || a == r.Repo
	}
	broker := r.Actor == ActorBroker
	gates := []struct {
		bad    bool
		reason string
	}{
		{r.Repo == "" || r.Ref == "" || !validSHA(r.CurrentMain) || !validSHA(r.Candidate) ||
			!validSHA(r.ExpectedMain) || (r.Actor != ActorSession && !broker), "invalid-request"},
		{r.Actor == ActorSession && ref == "main", "session-main-forbidden"},
		{!allowlisted, "repo-not-allowlisted"},
		{ref != "main" && !isSessionRef, "ref-not-allowed"},
		{broker && ref != "main", "broker-main-only"},
		{r.Force, "force-forbidden"},
		{r.Candidate == r.CurrentMain, "noop"},
		{broker && r.ExpectedMain != r.CurrentMain, "stale-base"},
		{broker && !r.Green, "not-green"},
		{broker && !r.FastForward, "non-fast-forward"},
	}
	for _, g := range gates {
		if g.bad {
			return Verdict{State: "denied", Reason: g.reason}
		}
	}
	if broker {
		return Verdict{Allow: true, State: "would-land", Reason: "ok"}
	}
	return Verdict{Allow: true, State: "allowed", Reason: "ok"}
}

// AuditLine is the true-row keyword line for would-land/denied audit rows.
func AuditLine(r Request, v Verdict) string {
	return "broker_main state=" + v.State + " reason=" + v.Reason + " repo=" + r.Repo +
		" ref=" + normRef(r.Ref) + " candidate=" + r.Candidate
}
