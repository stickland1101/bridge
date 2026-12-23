package credbroker

import (
	"encoding/base64"
	"net/http"
	"strings"
	"time"
)

// GET /v1/capability/self (data plane).
//
// A lane holding an opaque capability token previously had no way to ask
// "what may this token do?" before acting: git push --dry-run never reaches
// the broker's authorization gate, so a merge lane only learned that its
// grant lacked merge_ref=refs/heads/beta by being refused twice at push
// time. This endpoint is the self-service answer: it authenticates with the
// caller's own capability token (the same bearer/Basic shapes the git relay
// accepts) and returns only that token's grant coordinates.
//
// Contract:
//   - GET only; any other method is 405.
//   - Auth: Authorization: Bearer <token>, Authorization: Basic
//     base64("x-access-token:<token>") (the credential-helper shape), or
//     X-Api-Key: <token>. No token -> 401 code=token-missing; unknown token
//     -> 401 code=token-invalid; expired -> 401 code=token-expired;
//     revoked -> 401 code=token-revoked. Denials use the same JSON shape as
//     the rest of the data plane (writeDenial).
//   - Success (200): the token's own coordinates only — id (the same 12-hex
//     prefix the issue response and audit rows already expose), kind, repo
//     binding, lane/lease/trace/session/backend, issued/expires/max-expires,
//     renew_count, status, and per-grant entry/ops/ref_allow/ref_deny/
//     force/delete plus the normalized merge_ref (the resolved integration
//     target for both the explicit merge_ref form and the legacy
//     allow_integration form), grant_type ("merge"/"standard"/"invalid"),
//     and the AI/API scope fields (models/quotas/hosts). A top-level
//     merge_refs array lists every resolved merge target so a merge lane can
//     check for refs/heads/beta without walking grants.
//   - Never returned: the plaintext token, token_sha256, or any upstream
//     credential/secret value. Grants hold references only, and this handler
//     builds a dedicated DTO instead of serializing Capability, whose
//     token_sha256 field must never leave the broker.
//   - The admin plane is untouched: POST /v1/capability and friends stay
//     unix-socket only and remain 404 on the data plane.

// capabilitySelfGrant is the wire form of one grant. It mirrors Grant's
// coordinates but normalizes the merge binding: MergeRef is the resolved
// integration target (see mergeGrantTarget), so the legacy
// allow_integration spelling surfaces identically to the explicit form.
type capabilitySelfGrant struct {
	Entry            string   `json:"entry"`
	Ops              []string `json:"ops"`
	RefAllow         []string `json:"ref_allow,omitempty"`
	RefDeny          []string `json:"ref_deny,omitempty"`
	Force            bool     `json:"force"`
	Delete           bool     `json:"delete"`
	MergeRef         string   `json:"merge_ref,omitempty"`
	AllowIntegration bool     `json:"allow_integration,omitempty"`
	GrantType        string   `json:"grant_type"`
	Models           []string `json:"models,omitempty"`
	QuotaRequests    int      `json:"quota_requests,omitempty"`
	QuotaTokens      int64    `json:"quota_tokens,omitempty"`
	Hosts            []string `json:"hosts,omitempty"`
}

// capabilitySelfResponse is the wire form of the caller's own capability
// record. Deliberately NOT Capability: that struct carries TokenSHA256.
type capabilitySelfResponse struct {
	ID           string                `json:"id"`
	Kind         string                `json:"kind"`
	Repo         string                `json:"repo"`
	Lane         string                `json:"lane,omitempty"`
	Lease        string                `json:"lease,omitempty"`
	Trace        string                `json:"trace,omitempty"`
	Session      string                `json:"session,omitempty"`
	Backend      string                `json:"backend,omitempty"`
	Status       string                `json:"status"`
	IssuedAt     time.Time             `json:"issued_at"`
	ExpiresAt    time.Time             `json:"expires_at"`
	MaxExpiresAt *time.Time            `json:"max_expires_at,omitempty"`
	RenewCount   int                   `json:"renew_count"`
	Grants       []capabilitySelfGrant `json:"grants"`
	MergeRefs    []string              `json:"merge_refs"`
}

// capabilitySelfToken extracts the presented capability from the request.
// Bearer is accepted for every token prefix (cbt_/cbk_/cba_); Basic accepts
// a password with any of those prefixes (the git credential helper emits
// cbt_); X-Api-Key is the AI plane's fallback and is accepted for symmetry.
func capabilitySelfToken(r *http.Request) string {
	if tok := tokenFromRequest(r); tok != "" {
		return tok
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) > 5 && strings.EqualFold(auth[:5], "basic") {
		if raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(auth[5:])); err == nil {
			if i := strings.IndexByte(string(raw), ':'); i >= 0 {
				if pw := strings.TrimSpace(string(raw)[i+1:]); pw != "" {
					for _, prefix := range []string{TokenPrefixGit, TokenPrefixAI, TokenPrefixAPI} {
						if strings.HasPrefix(pw, prefix) {
							return pw
						}
					}
				}
			}
		}
	}
	if k := strings.TrimSpace(r.Header.Get("X-Api-Key")); k != "" {
		return k
	}
	return ""
}

func (s *Server) handleCapabilitySelf(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	deny := func(d *Denial, cap *Capability) {
		ev := Event{
			Actor: "lane", Event: "cap.self", Decision: "deny", Result: "denied",
			Code: string(d.Code), Detail: "method=" + r.Method + " path=" + r.URL.Path,
			Op: "self",
		}
		if cap != nil {
			ev.TokenID = cap.ID
			ev.Trace = cap.Trace
			ev.Session = cap.Session
			ev.Lane = cap.Lane
			ev.Backend = cap.Backend
			ev.Lease = cap.Lease
			ev.GrantType, ev.TargetRef = cap.auditGrants()
		}
		_ = s.Audit.Write(ev)
		status := statusFor(d.Code)
		if d.Code == CodeTokenInvalid {
			// statusFor has no mapping for token-invalid (AI plane answers
			// 401 itself); an unknown capability on this endpoint is an
			// authentication failure, not a policy refusal.
			status = http.StatusUnauthorized
		}
		writeDenial(w, status, d)
	}

	token := capabilitySelfToken(r)
	if strings.TrimSpace(token) == "" {
		deny(&Denial{Code: CodeTokenMissing, Op: "self", Hint: "no capability token presented"}, nil)
		return
	}
	cap, err := s.Store.Lookup(token)
	if err != nil {
		deny(&Denial{Code: CodeTokenInvalid, Op: "self", Hint: "capability is unknown, forged or tampered"}, nil)
		return
	}
	if d := cap.active(s.Store.clock()); d != nil {
		d.Op = "self"
		deny(d, cap)
		return
	}

	grantType, targetRef := cap.auditGrants()
	if err := s.Audit.Write(Event{
		Actor: "lane", Event: "cap.self", TokenID: cap.ID,
		Trace: cap.Trace, Session: cap.Session, Lane: cap.Lane,
		Backend: cap.Backend, Lease: cap.Lease, Op: "self",
		Decision: "allow", Result: "ok",
		GrantType: grantType, TargetRef: targetRef,
		Detail: "kind=" + cap.KindOrDefault() + " repo=" + cap.Repo,
	}); err != nil {
		writeDenial(w, http.StatusBadGateway, &Denial{Code: CodeAuditDown, Op: "self", Hint: "audit unavailable"})
		return
	}

	resp := capabilitySelfResponse{
		ID:         cap.ID,
		Kind:       cap.KindOrDefault(),
		Repo:       cap.Repo,
		Lane:       cap.Lane,
		Lease:      cap.Lease,
		Trace:      cap.Trace,
		Session:    cap.Session,
		Backend:    cap.Backend,
		Status:     StatusActive,
		IssuedAt:   cap.IssuedAt,
		ExpiresAt:  cap.ExpiresAt,
		RenewCount: cap.RenewCount,
		Grants:     []capabilitySelfGrant{},
		MergeRefs:  []string{},
	}
	// UNKNOWN is not zero: omit the hard deadline entirely when this
	// capability has none, instead of emitting time.Time's year-1 value that
	// a consumer would parse as a real, long-expired MAX.
	if !cap.MaxExpiresAt.IsZero() {
		max := cap.MaxExpiresAt
		resp.MaxExpiresAt = &max
	}
	seenMerge := map[string]bool{}
	for _, g := range cap.Grants {
		gt, _ := grantAuditType(g)
		sg := capabilitySelfGrant{
			Entry:            g.Entry,
			Ops:              append([]string(nil), g.Ops...),
			RefAllow:         append([]string(nil), g.RefAllow...),
			RefDeny:          append([]string(nil), g.RefDeny...),
			Force:            g.Force,
			Delete:           g.Delete,
			AllowIntegration: g.AllowIntegration,
			GrantType:        gt,
			Models:           append([]string(nil), g.Models...),
			QuotaRequests:    g.QuotaRequests,
			QuotaTokens:      g.QuotaTokens,
			Hosts:            append([]string(nil), g.Hosts...),
		}
		if target, has, merr := mergeGrantTarget(g); merr == nil && has {
			sg.MergeRef = target
			if !seenMerge[target] {
				seenMerge[target] = true
				resp.MergeRefs = append(resp.MergeRefs, target)
			}
		} else {
			// No valid resolved target: surface the raw declared value (if
			// any) with grant_type=invalid rather than silently claiming or
			// hiding a merge binding. Issue-time validation refuses such
			// grants, so this only covers hand-edited/legacy records.
			sg.MergeRef = strings.TrimSpace(g.MergeRef)
		}
		resp.Grants = append(resp.Grants, sg)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}
