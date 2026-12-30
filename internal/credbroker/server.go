package credbroker

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Server wires the data plane (loopback, token audience "lane") and the admin
// plane (unix socket, no token audience). The admin routes deliberately do not
// exist on the data plane: a stolen lane token that reaches the public listener
// gets a 404 and an audit row, not a management API.
type Server struct {
	Store *Store
	Audit *AuditLog
	Git   *GitRelay
	AI    *AIRelay
	API   *APIRelay
	// DirectMint is the capability-gated GitHub App installation-token mint
	// plane (Stage S1). Nil (the default) means /v1/git/mint is not registered.
	DirectMint *DirectMint
	// Bundle is the Stage5 delegated bundle-push plane. Nil (the default) means
	// the route does not exist at all.
	Bundle *BundlePush
	// Lease is the Stage6 lease-bootstrap issuance plane (admin socket only).
	// Nil (the default) means /v1/lease/* is not registered.
	Lease *LeaseIssuer
	// DeleteMerged is the trusted broker-internal delete-merged endpoint on the
	// admin socket. It is created by NewServer (default on per approval); the
	// request-time BRIDGE_CRED_DELETE_MERGED escape switch can deny every call.
	DeleteMerged *DeleteMerged
	// Promote is the trusted broker-internal promote verifier (admin socket
	// only). It is prepare-only and gated by BRIDGE_CRED_PROMOTE (default off).
	Promote *Promote
	// CapabilityOnly is the Stage8 fail-closed mode: when true the legacy
	// issue route only accepts requests bound to a lease. Off by default.
	CapabilityOnly bool

	// Keys is the encrypted entry keystore (nil when keystore is off). When it
	// is set, the issue routes check every grant against the entry policy, so a
	// capability can never reach further than the credential itself allows.
	Keys *KeyStore

	// DirectFetch is the opt-in GitHub App direct-fetch exchange (nil/off by
	// default). When off, no route is registered and the legacy git relay path
	// is unchanged.
	DirectFetch *DirectFetch

	entries map[string]Entry
}

func NewServer(store *Store, audit *AuditLog, entries map[string]Entry) *Server {
	s := &Server{
		Store:   store,
		Audit:   audit,
		Git:     NewGitRelay(store, audit, entries),
		AI:      NewAIRelay(store, audit, entries),
		API:     NewAPIRelay(store, audit, entries),
		entries: entries,
	}
	s.DeleteMerged = newDeleteMerged(audit, entries, s.Git)
	s.Promote = newPromote(audit, entries, s.Git)
	return s
}

// EnableBundlePush mounts the Stage5 bundle-push plane on the data plane. It is
// deliberately not called by NewServer: enabling it is an explicit operator
// decision (config.bundle_push), and while it is off no route is registered.
func (s *Server) EnableBundlePush(maxBytes int64) {
	s.Bundle = NewBundlePush(s.Store, s.Audit, s.entries, maxBytes)
}

// EnableLeaseBootstrap mounts the Stage6 lease-bootstrap admin routes. Like the
// bundle plane it is not enabled by NewServer: while it is off the admin socket
// answers /v1/lease/* with the mux's 404 and no token can be minted for a lease.
func (s *Server) EnableLeaseBootstrap() {
	s.Lease = NewLeaseIssuer(s.Store, s.Audit, s.entries)
}

// EnableDirectFetch mounts the GitHub App direct-fetch exchange on the data
// plane. It is explicit opt-in (config.direct_fetch): while off no route exists
// and no capability can obtain an installation token. The handler is bound to
// this server's capability store, and Store revocation hooks delete cached
// installation tokens upstream.
func (s *Server) EnableDirectFetch(cfg DirectFetchConfig) error {
	if cfg.Keys == nil {
		cfg.Keys = s.Keys
	}
	if cfg.Audit == nil {
		cfg.Audit = s.Audit
	}
	df, err := NewDirectFetch(cfg)
	if err != nil {
		return err
	}
	df.store = s.Store
	s.DirectFetch = df
	s.Store.AddRevokeHook(df.RevokeCapability)
	if cfg.Enforce {
		// Arm the relay refusal gate with the exchange's own repository
		// table, so mint and refusal can never disagree about which
		// repositories have a direct path.
		s.Git.SetDirectFetchEnforce(true, df.repoIDs)
	}
	return nil
}

// SetKeyStore attaches the encrypted entry keystore. It is deliberately an
// explicit call (config.keystore): while it is not called, no entry can carry a
// key_ref (config validation refuses it) and every issue path behaves exactly
// as it did in Stage8.
func (s *Server) SetKeyStore(ks *KeyStore) {
	s.Keys = ks
	if ks == nil {
		return
	}
	for name, e := range s.entries {
		e.keys = ks
		s.entries[name] = e
	}
	if s.Lease != nil {
		s.Lease.entries = s.entries
		if s.Lease.Keys == nil {
			s.Lease.Keys = ks
		}
	}
}

// checkKeyGrant is the entry→capability ceiling. It is a no-op unless the
// keystore is enabled and the grant names a keystore-backed entry, which keeps
// the Stage1-8 issue path byte-identical when the keystore is off.
func (s *Server) checkKeyGrant(repo string, grants []Grant) error {
	if s.Keys == nil {
		return nil
	}
	for _, g := range grants {
		e, ok := s.entries[g.Entry]
		if !ok || strings.TrimSpace(e.KeyRef) == "" {
			continue
		}
		if err := s.Keys.CheckGrant(e.KeyRef, e.KindOrDefault(), repo, g); err != nil {
			return err
		}
	}
	return nil
}

// DataHandler is what binds to 127.0.0.1:18996 (and via the tunnel to
// colab.uglycat.cc/v1/cred/*).
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	// Liveness only: no entry count, no entry names. The one degradation
	// flag exposed is keys_json_mirror=error (no path/detail): a broken
	// mirror means the keys_json escape copy is stale, and operators must
	// see that before flipping the escape switch (E3). ok stays true —
	// the DB write path is healthy; this is not a liveness failure.
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if s.Keys != nil && s.Keys.LastMirrorError() != "" {
		_, _ = w.Write([]byte(`{"ok":true,"keys_json_mirror":"error"}` + "\n"))
		return
	}
	_, _ = w.Write([]byte(`{"ok":true}` + "\n"))
}

func (s *Server) DataHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealthz)
	// Capability self-service (data plane): a lane reads its own grant
	// coordinates with its own token. This is the one /v1/capability/*
	// route on the data plane; issue/renew/revoke/list stay admin-only
	// (see AdminHandler) and keep answering 404 here.
	mux.HandleFunc("/v1/capability/self", s.handleCapabilitySelf)
	if s.DirectFetch != nil {
		mux.Handle(DirectFetchPath, s.DirectFetch)
	}
	if s.DirectMint != nil {
		mux.Handle(DirectMintPath, s.DirectMint)
	} else {
		// Direct mint is off by default: keep the exact path indistinguishable
		// from any other unknown route instead of letting the /v1/git/ subtree
		// relay answer it as a malformed git request.
		mux.HandleFunc(DirectMintPath, func(w http.ResponseWriter, r *http.Request) {
			_ = s.Audit.Write(Event{
				Actor: "lane", Event: "deny", Code: "route-not-found",
				Decision: "deny", Result: "denied",
				Detail: "method=" + r.Method + " path=" + r.URL.Path,
			})
			http.NotFound(w, r)
		})
	}
	mux.Handle(GitPathPrefix, s.Git)
	mux.Handle("/v1/ai/", s.AI)
	mux.Handle("/v1/api/", s.API)
	if s.Bundle != nil {
		// Stage5, explicit opt-in only. Registering it conditionally keeps the
		// disabled broker byte-for-byte identical in behaviour: the catch-all
		// below answers /v1/bundle/... with the same 404 + audit row any unknown
		// route gets.
		mux.Handle("/v1/bundle/", s.Bundle)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_ = s.Audit.Write(Event{
			Actor: "lane", Event: "deny", Code: "route-not-found",
			Decision: "deny", Result: "denied",
			Detail: "method=" + r.Method + " path=" + r.URL.Path,
		})
		http.NotFound(w, r)
	})
	return stripDataPrefix(mux)
}

// DataPathPrefix is the public prefix the tunnel/ingress uses for the broker
// data plane (for example https://code.stickland.top/v1/cred). The broker
// accepts both the bare routes and this prefixed form so an ingress that
// forwards the path unchanged (Cloudflare direct to 18996) and one that strips
// it (nginx) behave the same. The admin plane is never behind this prefix.
const DataPathPrefix = "/v1/cred"

// GitPathPrefix is the public smart-HTTP git data plane. It is the same
// capability-checked GitRelay as DataPathPrefix+GitPathPrefix; the edge may
// expose it directly (deploy/watchdog/canonical/code.stickland.top) so git
// traffic has a route of its own instead of sharing the credential-issuance
// location. Keeping it a named constant ties the nginx contract and the Go
// tests to one spelling.
const GitPathPrefix = "/v1/git/"

// stripDataPrefix removes DataPathPrefix before routing. Only the data plane
// is wrapped; admin routes are not reachable through either spelling.
func stripDataPrefix(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p != DataPathPrefix && !strings.HasPrefix(p, DataPathPrefix+"/") {
			h.ServeHTTP(w, r)
			return
		}
		r2 := new(http.Request)
		*r2 = *r
		u := *r.URL
		u.Path = strings.TrimPrefix(p, DataPathPrefix)
		if u.Path == "" {
			u.Path = "/"
		}
		// RawPath, when set, is the escaped form; keep it consistent with Path.
		if u.RawPath != "" {
			rp := strings.TrimPrefix(u.RawPath, DataPathPrefix)
			if rp == "" {
				rp = "/"
			}
			u.RawPath = rp
		}
		r2.URL = &u
		h.ServeHTTP(w, r2)
	})
}

// AdminHandler is mounted on a 0600 unix socket only.
func (s *Server) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/v1/capability", s.handleIssue)
	// The runner verifies fresh handoffs locally through the admin socket.
	// This is the same token-authenticated inspection as on the data plane.
	mux.HandleFunc("/v1/capability/self", s.handleCapabilitySelf)
	mux.HandleFunc("/v1/capability/renew", s.handleRenew)
	mux.HandleFunc("/v1/capability/revoke", s.handleRevoke)
	mux.HandleFunc("/v1/capability/list", s.handleList)
	mux.HandleFunc("/v1/ai/key", s.handleAIKey)
	mux.HandleFunc("/v1/ai/usage", s.handleAIUsage)
	if s.DeleteMerged != nil {
		// Trusted local-only deletion: admin unix socket only, no capability
		// token is issued or accepted by this path.
		mux.HandleFunc(deleteMergedPath, s.DeleteMerged.ServeHTTP)
		// The propose shadow is read-only but still admin-socket only: it
		// reads live upstream refs with the broker credential and must never
		// be reachable from the data plane.
		mux.HandleFunc(proposeDeletePath, s.DeleteMerged.ServeProposeHTTP)
	}
	if s.Promote != nil {
		// Prepare-only trusted promote verifier: admin unix socket only, no
		// capability token issued or accepted, and it never pushes.
		mux.HandleFunc(promotePath, s.Promote.ServeHTTP)
	}
	if s.Keys != nil {
		// Keystore admin surface: only on the 0600 unix socket, never on the
		// data plane. No decrypt/resolve endpoint exists here.
		mux.HandleFunc("/v1/keystore/list", s.handleKeystoreList)
		mux.HandleFunc("/v1/keystore/put", s.handleKeystorePut)
		mux.HandleFunc("/v1/keystore/rotate", s.handleKeystoreRotate)
		mux.HandleFunc("/v1/keystore/delete", s.handleKeystoreDelete)
	}
	if s.Lease != nil {
		// Stage6, explicit opt-in only. The admin plane stays a unix socket;
		// disabling it removes the routes, not just the handlers.
		mux.HandleFunc("/v1/lease/bootstrap", s.handleLeaseBootstrap)
		mux.HandleFunc("/v1/lease/renew", s.handleLeaseRenew)
		mux.HandleFunc("/v1/lease/watch", s.handleLeaseWatch)
		mux.HandleFunc("/v1/lease/end", s.handleLeaseEnd)
		// Stage7: the dispatch/bootstrap path reuses a lease capability here
		// (share for the lease's own lane, one-hop derive for another lane).
		mux.HandleFunc("/v1/lease/derive", s.handleLeaseDerive)
	}
	return mux
}

type issueRequest struct {
	Kind    string  `json:"kind"`
	Trace   string  `json:"trace"`
	Session string  `json:"session"`
	Lane    string  `json:"lane"`
	Backend string  `json:"backend"`
	Lease   string  `json:"lease"`
	Repo    string  `json:"repo"`
	TTLSec  int     `json:"ttl_s"`
	MaxTTLS int     `json:"max_ttl_s"`
	Grants  []Grant `json:"grants"`
}

type issueResponse struct {
	Token     string    `json:"token"`
	ID        string    `json:"id"`
	ExpiresAt time.Time `json:"expires_at"`
	MaxExpiry time.Time `json:"max_expires_at"`
	capabilityBinding
}

func (s *Server) handleIssue(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req issueRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if len(req.Grants) == 0 {
		// Fall back to the conservative default for the declared entries.
		http.Error(w, "grants[] required", http.StatusBadRequest)
		return
	}
	if err := s.checkKeyGrant(req.Repo, req.Grants); err != nil {
		_ = s.Audit.Write(Event{
			Actor: "acp-remote", Event: "deny", Code: denialCodeOf(err),
			Trace: req.Trace, Session: req.Session, Lane: req.Lane,
			Backend: req.Backend, Decision: "deny", Result: "denied",
			Detail: "keystore policy: " + err.Error(),
		})
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	if s.CapabilityOnly && strings.TrimSpace(req.Lease) == "" {
		// Stage8 fail-closed: in capability-only mode every token must be
		// bound to a lease so lease end/death can revoke it. Refuse an
		// unbound per-dispatch capability rather than minting one that
		// outlives the lane's lifecycle.
		_ = s.Audit.Write(Event{
			Actor: "acp-remote", Event: "deny", Code: "lease-required",
			Trace: req.Trace, Session: req.Session, Lane: req.Lane,
			Backend: req.Backend, Decision: "deny", Result: "denied",
			Detail: "capability-only: lease binding required",
		})
		http.Error(w, "capability-only: lease binding required", http.StatusForbidden)
		return
	}
	token, cap, err := s.Store.Issue(IssueInput{
		Kind:  req.Kind,
		Trace: req.Trace, Session: req.Session, Lane: req.Lane,
		Backend: req.Backend, Lease: req.Lease, Repo: req.Repo,
		TTL:    time.Duration(req.TTLSec) * time.Second,
		MaxTTL: time.Duration(req.MaxTTLS) * time.Second,
		Grants: req.Grants,
	})
	if err != nil {
		s.writeLeaseError(w, err)
		return
	}
	entries := make([]string, 0, len(cap.Grants))
	for _, g := range cap.Grants {
		entries = append(entries, g.Entry)
	}
	grantType, targetRef := cap.auditGrants()
	if err := s.Audit.Write(Event{
		Actor: "acp-remote", Event: "cap.issue", TokenID: cap.ID,
		Trace: cap.Trace, Session: cap.Session, Lane: cap.Lane,
		Backend: cap.Backend, Lease: cap.Lease, Repo: cap.Repo,
		Kind: cap.KindOrDefault(), Entry: strings.Join(entries, ","),
		Decision: "allow", Result: "ok",
		GrantType: grantType, TargetRef: targetRef,
		Detail: fmt.Sprintf("kind=%s repo=%s entries=%s grant_type=%s target_ref=%s ttl=%s",
			cap.KindOrDefault(), cap.Repo, strings.Join(entries, ","), grantType, targetRef,
			cap.ExpiresAt.Sub(cap.IssuedAt)),
	}); err != nil {
		// Fail closed: a token that cannot be accounted for is not issued.
		_, _ = s.Store.Revoke(token, "audit-unavailable")
		http.Error(w, "audit unavailable", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, issueResponse{
		Token: token, ID: cap.ID, ExpiresAt: cap.ExpiresAt,
		MaxExpiry: cap.MaxExpiresAt, capabilityBinding: cap.binding(),
	})
}

type renewRequest struct {
	Token  string `json:"token"`
	TTLSec int    `json:"ttl_s"`
}

func (s *Server) handleRenew(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req renewRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	cap, err := s.Store.Renew(req.Token, time.Duration(req.TTLSec)*time.Second)
	if err != nil {
		var d *Denial
		code := ""
		if errors.As(err, &d) {
			code = string(d.Code)
		}
		ev := Event{Actor: "acp-remote", Event: "cap.renew", Decision: "deny",
			Result: "denied", Code: code, Detail: err.Error()}
		if c, lerr := s.Store.Lookup(req.Token); lerr == nil && c != nil {
			ev.Kind = c.KindOrDefault()
			ev.Trace, ev.Session, ev.Lane = c.Trace, c.Session, c.Lane
			ev.Backend, ev.Lease, ev.Repo = c.Backend, c.Lease, c.Repo
		}
		_ = s.Audit.Write(ev)
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	grantType, targetRef := cap.auditGrants()
	if err := s.Audit.Write(Event{
		Actor: "acp-remote", Event: "cap.renew", TokenID: cap.ID, Trace: cap.Trace,
		Session: cap.Session, Lane: cap.Lane, Backend: cap.Backend, Lease: cap.Lease,
		Repo: cap.Repo, Kind: cap.KindOrDefault(), Decision: "allow", Result: "ok",
		GrantType: grantType, TargetRef: targetRef,
		Detail: fmt.Sprintf("renew_count=%d expires_at=%s", cap.RenewCount, cap.ExpiresAt.Format(time.RFC3339)),
	}); err != nil {
		http.Error(w, "audit unavailable", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": cap.ID, "expires_at": cap.ExpiresAt, "renew_count": cap.RenewCount,
	})
}

type revokeRequest struct {
	Token  string `json:"token"`
	Trace  string `json:"trace"`
	Lease  string `json:"lease"`
	Reason string `json:"reason"`
}

func (s *Server) handleRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req revokeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	switch {
	case req.Token != "":
		cap, err := s.Store.Revoke(req.Token, reasonOr(req.Reason, "admin"))
		if err != nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_ = s.Audit.Write(Event{Actor: "admin", Event: "cap.revoke", TokenID: cap.ID,
			Trace: cap.Trace, Session: cap.Session, Lane: cap.Lane, Lease: cap.Lease,
			Repo: cap.Repo, Kind: cap.KindOrDefault(), Decision: "allow", Result: "ok",
			Detail: "reason=" + reasonOr(req.Reason, "admin")})
		writeJSON(w, http.StatusOK, map[string]any{"revoked": 1})
	case req.Trace != "":
		n, err := s.Store.RevokeByTrace(req.Trace, reasonOr(req.Reason, "turn-end"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = s.Audit.Write(Event{Actor: "acp-remote", Event: "cap.revoke", Trace: req.Trace,
			Decision: "allow", Result: "ok", Detail: fmt.Sprintf("matched=%d", n)})
		writeJSON(w, http.StatusOK, map[string]any{"revoked": n})
	case req.Lease != "":
		n, err := s.Store.RevokeByLease(req.Lease, reasonOr(req.Reason, "lease-dead"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = s.Audit.Write(Event{Actor: "watchdog", Event: "cap.revoke", Lease: req.Lease,
			Decision: "allow", Result: "ok", Detail: fmt.Sprintf("matched=%d", n)})
		writeJSON(w, http.StatusOK, map[string]any{"revoked": n})
	default:
		http.Error(w, "token, trace or lease required", http.StatusBadRequest)
	}
}

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"capabilities": s.Store.List()})
}

// aiKeyRequest is the admin-plane (unix socket) shape for minting one per-lane
// virtual key. It is the same issue surface as /v1/capability, just with the
// AI dimension spelled out so the dispatcher does not have to build a Grant.
type aiKeyRequest struct {
	Lane          string   `json:"lane"`
	Trace         string   `json:"trace"`
	Session       string   `json:"session"`
	Backend       string   `json:"backend"`
	Lease         string   `json:"lease"`
	Entry         string   `json:"entry"`
	Models        []string `json:"models"`
	Ops           []string `json:"ops,omitempty"`
	QuotaRequests int      `json:"quota_requests,omitempty"`
	QuotaTokens   int64    `json:"quota_tokens,omitempty"`
	TTLSec        int      `json:"ttl_s,omitempty"`
	MaxTTLSec     int      `json:"max_ttl_s,omitempty"`
}

type aiKeyResponse struct {
	Key           string    `json:"key"`
	ID            string    `json:"id"`
	Lane          string    `json:"lane"`
	Entry         string    `json:"entry"`
	Models        []string  `json:"models"`
	QuotaRequests int       `json:"quota_requests,omitempty"`
	QuotaTokens   int64     `json:"quota_tokens,omitempty"`
	ExpiresAt     time.Time `json:"expires_at"`
	MaxExpiry     time.Time `json:"max_expires_at"`
}

// handleAIKey mints a per-lane AI virtual key. The plaintext key is returned
// exactly once (same discipline as the git capability); it is never stored and
// never audited.
func (s *Server) handleAIKey(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req aiKeyRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	ops := req.Ops
	if len(ops) == 0 {
		ops = []string{OpChat, OpModels}
	}
	if err := s.checkKeyGrant("", []Grant{{Entry: req.Entry, Ops: ops, Models: req.Models}}); err != nil {
		_ = s.Audit.Write(Event{
			Actor: "acp-remote", Event: "deny", Code: denialCodeOf(err),
			Trace: req.Trace, Session: req.Session, Lane: req.Lane,
			Backend: req.Backend, Decision: "deny", Result: "denied",
			Detail: "keystore policy: " + err.Error(),
		})
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	token, cap, err := s.Store.Issue(IssueInput{
		Kind: KindAI, Trace: req.Trace, Session: req.Session, Lane: req.Lane,
		Backend: req.Backend, Lease: req.Lease,
		TTL:    time.Duration(req.TTLSec) * time.Second,
		MaxTTL: time.Duration(req.MaxTTLSec) * time.Second,
		Grants: []Grant{{
			Entry: req.Entry, Ops: ops, Models: req.Models,
			QuotaRequests: req.QuotaRequests, QuotaTokens: req.QuotaTokens,
		}},
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.Audit.Write(Event{
		Actor: "acp-remote", Event: "cap.issue", TokenID: cap.ID, Kind: "ai",
		Trace: cap.Trace, Session: cap.Session, Lane: cap.Lane,
		Backend: cap.Backend, Lease: cap.Lease,
		Decision: "allow", Result: "ok",
		Detail: fmt.Sprintf("kind=ai entry=%s models=%s quota_requests=%d quota_tokens=%d ttl=%s",
			req.Entry, strings.Join(req.Models, ","), req.QuotaRequests, req.QuotaTokens,
			cap.ExpiresAt.Sub(cap.IssuedAt)),
	}); err != nil {
		_, _ = s.Store.Revoke(token, "audit-unavailable")
		http.Error(w, "audit unavailable", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, aiKeyResponse{
		Key: token, ID: cap.ID, Lane: cap.Lane, Entry: req.Entry, Models: req.Models,
		QuotaRequests: req.QuotaRequests, QuotaTokens: req.QuotaTokens,
		ExpiresAt: cap.ExpiresAt, MaxExpiry: cap.MaxExpiresAt,
	})
}

// handleAIUsage reports per-key quotas and counters for the admin plane. It
// never returns a key value or a hash of one.
func (s *Server) handleAIUsage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"virtual_keys": s.Store.AIUsage()})
}

func reasonOr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

// denialCodeOf extracts the audit code from a *Denial, falling back to a
// generic policy code so a keystore refusal is never recorded as a success.
func denialCodeOf(err error) string {
	var d *Denial
	if errors.As(err, &d) {
		return string(d.Code)
	}
	return "key-policy-denied"
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeDenial writes a small JSON refusal. It never includes request headers
// or bodies; only the code and the policy coordinates.
func writeDenial(w http.ResponseWriter, status int, d *Denial) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if status == http.StatusUnauthorized {
		// A Basic challenge is what makes a git client ask its credential
		// helper for the capability token; without it git gives up instead of
		// retrying with credentials.
		w.Header().Set("WWW-Authenticate", `Basic realm="cred-broker"`)
	}
	body := map[string]any{
		"code": string(d.Code), "entry": d.Entry, "op": d.Op,
		"scope": d.Scope, "hint": d.Hint,
	}
	if d.RetryAfter > 0 {
		// Transient refusal (renew-too-soon): advertise the wait both as a
		// standard Retry-After header (whole seconds, rounded up) and as a
		// precise retry_after_s body field (milliseconds).
		secs := int64((d.RetryAfter + time.Second - time.Nanosecond) / time.Second)
		w.Header().Set("Retry-After", strconv.FormatInt(secs, 10))
		ms := int64((d.RetryAfter + time.Millisecond - time.Nanosecond) / time.Millisecond)
		body["retry_after_s"] = float64(ms) / 1000
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
