package credbroker

import (
	"strings"

	"github.com/stickland1101/bridge/internal/brokermain"
)

// JudgeBrokerMainLand is the production caller for trunk gate #6: the broker
// land endpoint judges every main move through brokermain (session capability
// has no main; broker self-verifies GREEN+FF+allowlist before would-land).
func JudgeBrokerMainLand(req brokermain.Request) brokermain.Verdict {
	return brokermain.Judge(req)
}

// auditBrokerMainPush is the trunk-gate-6 production wiring: every
// receive-pack command that survived AuthorizePush + ancestry is judged
// through the broker main-permission model as a session actor and written
// to the audit log as one broker_main row per non-delete command. It is
// shadow-only by design: AuthorizePush/checkAncestry remain the enforcement
// path, so this never blocks or alters a push; it produces the true-row
// evidence (broker_main state=allowed|denied ...) and the sample base for a
// future enforce flip. The allowlist dimension is the capability-bound repo
// itself (entry binding already scoped it); the judge re-checks ref/actor
// shape, session-main denial, and noop.
func (g *GitRelay) auditBrokerMainPush(cap *Capability, rt *gitRoute, cmds []pushCommand) {
	repo := strings.TrimSuffix(rt.repo, ".git")
	for _, cmd := range cmds {
		if isZeroOID(cmd.New) {
			continue // deletion: judged by the delete gate, not the land model
		}
		req := brokermain.Request{
			Actor: brokermain.ActorSession, Repo: repo, Ref: cmd.Ref,
			CurrentMain: cmd.Old, Candidate: cmd.New, ExpectedMain: cmd.Old,
			FastForward: true, // ancestry already proved before this call
			Allowlist:   []string{repo},
		}
		v := JudgeBrokerMainLand(req)
		ev := eventFor(cap)
		ev.Event = "broker_main"
		ev.Entry = rt.entryName
		ev.Op = OpPush
		ev.Repo = repo
		ev.Ref = cmd.Ref
		ev.Scope = cmd.Ref
		ev.Decision = "deny"
		if v.Allow {
			ev.Decision = "allow"
		}
		ev.Result = "shadow"
		ev.Detail = brokermain.AuditLine(req, v) + " mode=shadow"
		_ = g.audit.Write(ev) // shadow evidence only; never fail the push
	}
}
