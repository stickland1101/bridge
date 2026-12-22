package credbroker

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockGitHub struct {
	t                      *testing.T
	srv                    *httptest.Server
	pub                    *rsa.PublicKey
	appID, installID, rID  int64
	repo                   string
	mu                     sync.Mutex
	mintCalls, deleteCalls int
	lastBody               map[string]json.RawMessage
	tokens                 map[string]string
	deleted                []string
	failMint               bool
}

func newMockGitHub(t *testing.T, pub *rsa.PublicKey, appID, installID, rID int64, repo string) *mockGitHub {
	m := &mockGitHub{t: t, pub: pub, appID: appID, installID: installID, rID: rID, repo: repo, tokens: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		prefix := fmt.Sprintf("/app/installations/%d", m.installID)
		if r.Method == http.MethodDelete && r.URL.Path == prefix+"/access_tokens" {
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			m.mu.Lock()
			m.deleteCalls++
			delete(m.tokens, tok)
			m.deleted = append(m.deleted, tok)
			m.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if err := m.verifyJWT(r.Header.Get("Authorization")); err != nil {
			m.t.Logf("mock JWT verify: %v", err)
			http.Error(w, `{"message":"bad credentials"}`, http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == prefix+"/repositories":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1,
				"repositories": []map[string]any{{"id": m.rID, "full_name": m.repo}}})
		case r.Method == http.MethodPost && r.URL.Path == prefix+"/access_tokens":
			var raw map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
				http.Error(w, `{"message":"bad json"}`, http.StatusUnprocessableEntity)
				return
			}
			idsRaw, ok := raw["repository_ids"]
			if !ok {
				http.Error(w, `{"message":"repository_ids required"}`, http.StatusUnprocessableEntity)
				return
			}
			var ids []int64
			if json.Unmarshal(idsRaw, &ids) != nil || len(ids) != 1 || ids[0] != m.rID {
				http.Error(w, `{"message":"single repository_ids required"}`, http.StatusUnprocessableEntity)
				return
			}
			var perms map[string]string
			_ = json.Unmarshal(raw["permissions"], &perms)
			access := perms["contents"]
			if access != "read" && access != "write" {
				http.Error(w, `{"message":"contents permission required"}`, http.StatusUnprocessableEntity)
				return
			}
			m.mu.Lock()
			m.mintCalls++
			m.lastBody = raw
			if m.failMint {
				m.mu.Unlock()
				http.Error(w, `{"message":"injected failure"}`, http.StatusBadGateway)
				return
			}
			tok := fmt.Sprintf("ghs_fixture_%d_abcdefghijklmnopqrstuvwxyz0123456789", m.mintCalls)
			m.tokens[tok] = access
			m.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token": tok, "expires_at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
				"permissions": map[string]string{"contents": access}})
		default:
			http.NotFound(w, r)
		}
	})
	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockGitHub) verifyJWT(auth string) error {
	if !strings.HasPrefix(auth, "Bearer ") {
		return fmt.Errorf("missing bearer")
	}
	parts := strings.Split(strings.TrimPrefix(auth, "Bearer "), ".")
	if len(parts) != 3 {
		return fmt.Errorf("bad JWT")
	}
	hdr, _ := base64.RawURLEncoding.DecodeString(parts[0])
	var h struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}
	if json.Unmarshal(hdr, &h) != nil || h.Alg != "RS256" || h.Typ != "JWT" {
		return fmt.Errorf("bad header")
	}
	cl, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct {
		Iss int64 `json:"iss"`
		Iat int64 `json:"iat"`
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(cl, &c) != nil || c.Iss != m.appID {
		return fmt.Errorf("bad claims")
	}
	now := time.Now().Unix()
	if c.Iat > now+5 || c.Exp <= now || c.Exp-c.Iat > 600 {
		return fmt.Errorf("bad times")
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	d := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	return rsa.VerifyPKCS1v15(m.pub, crypto.SHA256, d[:], sig)
}

type directFixture struct {
	t    *testing.T
	gh   *mockGitHub
	kf   *keyFixture
	srv  *Server
	http *httptest.Server
	key  string
}

func newDirectFixture(t *testing.T) *directFixture {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	const appID, installID, rID = int64(9001), int64(4242), int64(778899)
	gh := newMockGitHub(t, key.Public().(*rsa.PublicKey), appID, installID, rID, "acme/demo")
	kf := newKeyFixture(t)
	kf.put(KeyInput{Name: "git/app-key", Kind: KindGitApp, Username: "x-access-token", Upstream: "https://github.com",
		Policy: KeyPolicy{Ops: []string{OpFetch, OpPush}, Repos: []string{"acme/demo"}, Refs: []string{"refs/heads/fix/*"}}, Secret: pemText})
	store, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &Config{Keystore: true, KeyFile: kf.master, DirectGit: true,
		AdminSocket: filepath.Join(shortSocketDir(t), "admin.sock"), StateDir: kf.dir,
		Entries: []Entry{{Name: "git/app", Kind: KindGitApp, Username: "x-access-token", Upstream: "https://github.com",
			KeyRef: "git/app-key", AppID: appID, InstallID: installID, APIBase: gh.srv.URL}}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("config: %v", err)
	}
	cfg.BindKeyStore(kf.ks)
	srv := NewServer(store, kf.ks.audit, cfg.EntryMap())
	srv.SetKeyStore(kf.ks)
	srv.EnableDirectGit()
	api := httptest.NewServer(srv.DataHandler())
	t.Cleanup(api.Close)
	return &directFixture{t: t, gh: gh, kf: kf, srv: srv, http: api, key: pemText}
}

func (f *directFixture) issue(ops []string, repo string) string {
	f.t.Helper()
	tok, _, err := f.srv.Store.Issue(IssueInput{Lane: "lane", Lease: "lease", Repo: repo, TTL: 5 * time.Minute,
		Grants: []Grant{{Entry: "git/app", Ops: ops, RefAllow: []string{"refs/heads/fix/*"}}}})
	if err != nil {
		f.t.Fatalf("issue: %v", err)
	}
	return tok
}

func (f *directFixture) do(method, token string, body any) (int, []byte, map[string]any) {
	f.t.Helper()
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	req, _ := http.NewRequest(method, f.http.URL+directMintPath, bytes.NewReader(b))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(buf.Bytes(), &out)
	return resp.StatusCode, buf.Bytes(), out
}

func TestDirectGitFlagAndPEM(t *testing.T) {
	var cfg Config
	if cfg.DirectGit {
		t.Fatal("direct_git must default off")
	}
	entry := Entry{Name: "git/app", Kind: KindGitApp, Username: "x", Upstream: "https://github.com", KeyRef: "k", AppID: 1, InstallID: 2}
	bad := &Config{Keystore: true, KeyFile: "/tmp/k", AdminSocket: "/tmp/s.sock", StateDir: "/tmp/s", Entries: []Entry{entry}}
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "requires direct_git=true") {
		t.Fatalf("flag-off validation: %v", err)
	}
	noKS := &Config{DirectGit: true, AdminSocket: "/tmp/s.sock", StateDir: "/tmp/s", Entries: []Entry{entry}}
	if err := noKS.Validate(); err == nil || !strings.Contains(err.Error(), "direct_git requires keystore") {
		t.Fatalf("no-keystore validation: %v", err)
	}
	good := &Config{Keystore: true, KeyFile: "/tmp/k", DirectGit: true, AdminSocket: "/tmp/s.sock", StateDir: "/tmp/s", Entries: []Entry{entry}}
	if err := good.Validate(); err != nil {
		t.Fatalf("valid config: %v", err)
	}
	if good.Entries[0].APIBase != "https://api.github.com" {
		t.Fatalf("default api base = %q", good.Entries[0].APIBase)
	}

	// Disabled route is absent.
	store, _ := OpenStore("")
	api := httptest.NewServer(NewServer(store, nil, nil).DataHandler())
	defer api.Close()
	req, _ := http.NewRequest(http.MethodPost, api.URL+directMintPath, strings.NewReader(`{"repo":"acme/demo"}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("disabled route = %d, want 404", resp.StatusCode)
	}

	// PEM import/rotation and static-secret refusal.
	f := newKeyFixture(t)
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	f.put(KeyInput{Name: "git/app-key", Kind: KindGitApp, Username: "x", Upstream: "https://github.com",
		Policy: KeyPolicy{Ops: []string{OpFetch}, Repos: []string{"acme/demo"}, Refs: []string{"refs/heads/fix/*"}}, Secret: pemText})
	f.assertNoPlaintext("BEGIN RSA PRIVATE KEY")
	f.assertNoPlaintext(pemText)
	bound := Entry{Name: "git/app", Kind: KindGitApp, KeyRef: "git/app-key", keys: f.ks}
	if _, err := bound.Secret(); err == nil {
		t.Fatal("git_app Secret() must refuse static resolution")
	}
	if got, err := bound.AppPrivateKey(); err != nil || got != pemText {
		t.Fatalf("AppPrivateKey: %v", err)
	}
	if _, err := f.ks.Put("admin", KeyInput{Name: "git/bad", Kind: KindGitApp, Secret: "not-pem"}, false); err == nil {
		t.Fatal("malformed git_app PEM accepted")
	}
}

func TestDirectGitMintCacheRevokeAudit(t *testing.T) {
	f := newDirectFixture(t)
	capTok := f.issue([]string{OpFetch, OpPush}, "acme/demo")
	status, raw, resp := f.do(http.MethodPost, capTok, map[string]any{"entry": "git/app", "repo": "acme/demo", "op": "fetch"})
	if status != http.StatusOK {
		t.Fatalf("mint status=%d body=%s", status, raw)
	}
	tok, _ := resp["token"].(string)
	fp, _ := resp["token_fingerprint"].(string)
	if !strings.HasPrefix(tok, "ghs_fixture_") || fp != tokenFingerprint(tok) || resp["access"] != "read" || resp["cached"] != false {
		t.Fatalf("mint response: %v", resp)
	}
	f.gh.mu.Lock()
	if f.gh.mintCalls != 1 {
		t.Fatalf("mint calls = %d", f.gh.mintCalls)
	}
	if _, ok := f.gh.lastBody["repository_ids"]; !ok || !strings.Contains(string(f.gh.lastBody["permissions"]), `"contents":"read"`) {
		t.Fatalf("upstream body shape: %v", f.gh.lastBody)
	}
	f.gh.mu.Unlock()
	if strings.Contains(string(raw), f.key) || strings.Contains(string(raw), "PRIVATE KEY") {
		t.Fatal("private key leaked in response")
	}
	// Cache hit.
	status, _, resp2 := f.do(http.MethodPost, capTok, map[string]any{"entry": "git/app", "repo": "acme/demo", "op": "fetch"})
	if status != http.StatusOK || resp2["token"] != tok || resp2["cached"] != true {
		t.Fatalf("cache hit: status=%d resp=%v", status, resp2)
	}
	// Lane endpoint refuses push mint even with push capability.
	status, rawPush, pr := f.do(http.MethodPost, capTok, map[string]any{"entry": "git/app", "repo": "acme/demo", "op": "push"})
	if status != http.StatusForbidden || pr["code"] != string(CodeOpNotAuthorized) || strings.Contains(string(rawPush), "ghs_fixture_") {
		t.Fatalf("push lane mint: status=%d body=%s", status, rawPush)
	}
	// Internal relay write token is separately minted with contents:write.
	writeTok, deny := f.srv.DirectGit.MintForRelay(t.Context(), "git/app", "acme/demo.git", OpPush)
	if deny != nil || writeTok == tok {
		t.Fatalf("write mint: deny=%v same=%v", deny, writeTok == tok)
	}
	f.gh.mu.Lock()
	if f.gh.mintCalls != 2 || !strings.Contains(string(f.gh.lastBody["permissions"]), `"contents":"write"`) {
		t.Fatalf("write upstream call mismatch: calls=%d perms=%s", f.gh.mintCalls, f.gh.lastBody["permissions"])
	}
	writeFP := tokenFingerprint(writeTok)
	f.gh.mu.Unlock()
	// DELETE revokes cached read token upstream.
	status, _, del := f.do(http.MethodDelete, capTok, map[string]any{"entry": "git/app", "repo": "acme/demo", "op": "fetch"})
	if status != http.StatusOK || del["revoked"] != true || del["token_fingerprint"] != fp {
		t.Fatalf("revoke: status=%d resp=%v", status, del)
	}
	f.gh.mu.Lock()
	if f.gh.deleteCalls != 1 || len(f.gh.deleted) != 1 || f.gh.deleted[0] != tok {
		t.Fatalf("upstream revoke mismatch: calls=%d deleted=%v", f.gh.deleteCalls, f.gh.deleted)
	}
	f.gh.mu.Unlock()
	status, _, del2 := f.do(http.MethodDelete, capTok, map[string]any{"entry": "git/app", "repo": "acme/demo", "op": "fetch"})
	if status != http.StatusOK || del2["revoked"] != false {
		t.Fatalf("second revoke: status=%d resp=%v", status, del2)
	}
	status, _, resp3 := f.do(http.MethodPost, capTok, map[string]any{"entry": "git/app", "repo": "acme/demo", "op": "fetch"})
	if status != http.StatusOK || resp3["token"] == tok || resp3["cached"] != false {
		t.Fatalf("post-revoke mint: status=%d resp=%v", status, resp3)
	}
	// Audit has fingerprints and no secret values.
	rawAudit, err := os.ReadFile(f.kf.auditPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{f.key, "BEGIN RSA PRIVATE KEY", tok, writeTok, capTok} {
		if bytes.Contains(rawAudit, []byte(secret)) {
			t.Fatalf("audit leaked secret material len=%d", len(secret))
		}
	}
	if !bytes.Contains(rawAudit, []byte("direct_git.mint")) || !bytes.Contains(rawAudit, []byte("direct_git.revoke")) ||
		!bytes.Contains(rawAudit, []byte(fp)) || !bytes.Contains(rawAudit, []byte(writeFP)) {
		t.Fatal("audit missing direct_git rows or fingerprints")
	}
}

func TestDirectGitDeniesAndAuditFailClosed(t *testing.T) {
	f := newDirectFixture(t)
	capTok := f.issue([]string{OpFetch}, "acme/demo")
	cases := []struct {
		name, tok string
		body      map[string]any
		status    int
		code      string
	}{
		{"missing token", "", map[string]any{"entry": "git/app", "repo": "acme/demo"}, 401, string(CodeTokenMissing)},
		{"wrong repo", capTok, map[string]any{"entry": "git/app", "repo": "acme/other"}, 403, string(CodeRepoNotAllowed)},
		{"wildcard", capTok, map[string]any{"entry": "git/app", "repo": "acme/*"}, 403, string(CodeRepoNotAllowed)},
		{"traversal", capTok, map[string]any{"entry": "git/app", "repo": "acme/../demo"}, 403, string(CodeRepoNotAllowed)},
		{"push op unauthorized", f.issue([]string{OpFetch}, "acme/demo"), map[string]any{"entry": "git/app", "repo": "acme/demo", "op": "push"}, 403, string(CodeOpNotAuthorized)},
		{"unknown entry", capTok, map[string]any{"entry": "git/missing", "repo": "acme/demo"}, 403, string(CodeEntryNotAllowed)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			status, raw, out := f.do(http.MethodPost, c.tok, c.body)
			if status != c.status || out["code"] != c.code {
				t.Fatalf("status=%d body=%s want %d/%s", status, raw, c.status, c.code)
			}
		})
	}
	// Implicit entry allowed for single git_app grant.
	req, _ := http.NewRequest(http.MethodPost, f.http.URL+directMintPath, strings.NewReader(`{"repo":"acme/demo","op":"fetch"}`))
	req.Header.Set("Authorization", "Bearer "+capTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("implicit entry mint = %d", resp.StatusCode)
	}
	f.gh.mu.Lock()
	if f.gh.mintCalls != 1 {
		t.Fatalf("denied requests reached upstream: %d", f.gh.mintCalls)
	}
	f.gh.failMint = true
	f.gh.mu.Unlock()
	f.do(http.MethodDelete, capTok, map[string]any{"entry": "git/app", "repo": "acme/demo", "op": "fetch"})
	status, raw, out := f.do(http.MethodPost, capTok, map[string]any{"entry": "git/app", "repo": "acme/demo", "op": "fetch"})
	if status != http.StatusBadGateway || out["code"] != string(CodeUpstreamError) || strings.Contains(string(raw), "injected") {
		t.Fatalf("upstream fail: status=%d body=%s", status, raw)
	}
	f.gh.mu.Lock()
	f.gh.failMint = false
	beforeDeletes := f.gh.deleteCalls
	f.gh.mu.Unlock()
	// Audit-down must revoke the newly minted token and return none.
	badAudit, _ := OpenAuditLog(filepath.Join(t.TempDir(), "audit-open.jsonl"))
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	badAudit.path = filepath.Join(blocker, "audit.jsonl")
	f.srv.DirectGit.audit = badAudit
	status, raw, out = f.do(http.MethodPost, capTok, map[string]any{"entry": "git/app", "repo": "acme/demo", "op": "fetch"})
	if status != http.StatusBadGateway || out["code"] != string(CodeAuditDown) || strings.Contains(string(raw), "ghs_fixture_") {
		t.Fatalf("audit fail: status=%d body=%s", status, raw)
	}
	f.gh.mu.Lock()
	if f.gh.deleteCalls != beforeDeletes+1 {
		t.Fatalf("audit-failed token not revoked: deletes before=%d after=%d", beforeDeletes, f.gh.deleteCalls)
	}
	f.gh.mu.Unlock()
	f.srv.DirectGit.cacheMu.Lock()
	defer f.srv.DirectGit.cacheMu.Unlock()
	if len(f.srv.DirectGit.cache) != 0 {
		t.Fatalf("audit-failed token cached: %d", len(f.srv.DirectGit.cache))
	}
}
