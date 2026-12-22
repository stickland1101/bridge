package credbroker

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeGitHubDirect struct {
	t          *testing.T
	srv        *httptest.Server
	mu         sync.Mutex
	mints      []map[string]any
	jwtAuth    []string
	deletes    []string
	expiresIn  time.Duration
	nextToken  int
	failStatus int
}

func newFakeGitHubDirect(t *testing.T) *fakeGitHubDirect {
	f := &fakeGitHubDirect{t: t, expiresIn: time.Hour}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failStatus != 0 {
			http.Error(w, "upstream failure", f.failStatus)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/196115378/access_tokens":
			f.jwtAuth = append(f.jwtAuth, r.Header.Get("Authorization"))
			var decoded map[string]any
			if err := json.Unmarshal(body, &decoded); err != nil {
				f.t.Errorf("mint body is not JSON: %v (%s)", err, body)
			}
			f.mints = append(f.mints, decoded)
			f.nextToken++
			token := "ghs_fake_direct_" + strings.Repeat("A", f.nextToken)
			resp := map[string]any{
				"token":      token,
				"expires_at": time.Now().Add(f.expiresIn).UTC().Format(time.RFC3339),
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(resp)
		case r.Method == http.MethodDelete && r.URL.Path == "/installation/token":
			f.deletes = append(f.deletes, r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusNoContent)
		default:
			f.t.Errorf("unexpected fake GitHub request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func directFetchKeyPEM(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der := x509.MarshalPKCS1PrivateKey(key)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der})
	// Keystore secrets are single-line; production stores base64(PEM).
	return key, base64.StdEncoding.EncodeToString(pemBytes)
}

func newDirectFetchFixture(t *testing.T) (*fakeGitHubDirect, *keyFixture, *Server, string, *rsa.PrivateKey) {
	t.Helper()
	gh := newFakeGitHubDirect(t)
	kf := newKeyFixture(t)
	priv, secret := directFetchKeyPEM(t)
	kf.put(KeyInput{
		Name:     DirectFetchEntry,
		Kind:     KindGit,
		Username: "app:6345853/installation:196115378",
		Upstream: "https://github.com",
		Policy: KeyPolicy{
			Ops:   []string{OpFetch},
			Repos: []string{"stickland1101/bridge"},
		},
		Secret: secret,
	})
	store := newTestStore(t)
	audit, err := OpenAuditLog(kf.auditPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(store, audit, map[string]Entry{})
	srv.Keys = kf.ks
	if err := srv.EnableDirectFetch(DirectFetchConfig{Keys: kf.ks, Audit: audit, APIBaseURL: gh.srv.URL}); err != nil {
		t.Fatalf("EnableDirectFetch: %v", err)
	}
	return gh, kf, srv, secret, priv
}

func issueDirectFetch(t *testing.T, store *Store, repo string, ops []string, trace string) (string, *Capability) {
	t.Helper()
	if ops == nil {
		ops = []string{OpFetch}
	}
	g := Grant{Entry: DirectFetchEntry, Ops: ops}
	for _, op := range ops {
		if op == OpPush {
			g.RefAllow = []string{"refs/heads/fix/*"}
		}
	}
	tok, cap, err := store.Issue(IssueInput{
		Trace: trace, Lane: "lane-direct-canary", Lease: "lease-direct-canary",
		Repo: repo, TTL: 10 * time.Minute,
		Grants: []Grant{g},
	})
	if err != nil {
		t.Fatalf("issue direct capability: %v", err)
	}
	return tok, cap
}

func postDirectFetch(t *testing.T, base, token, body string) (int, map[string]any, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+DirectFetchPath, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out, string(raw)
}

func TestDirectFetchMintNarrowingJWTClaimsCacheAndRevoke(t *testing.T) {
	gh, kf, srv, secret, priv := newDirectFetchFixture(t)
	data := httptest.NewServer(srv.DataHandler())
	defer data.Close()
	store := srv.Store

	tok, cap := issueDirectFetch(t, store, "stickland1101/bridge", []string{OpFetch}, "tr-direct-1")
	code, body, raw := postDirectFetch(t, data.URL, tok, `{"repo":"stickland1101/bridge.git"}`)
	if code != http.StatusOK {
		t.Fatalf("mint = %d %s", code, raw)
	}
	instToken, _ := body["token"].(string)
	if !strings.HasPrefix(instToken, "ghs_fake_direct_") {
		t.Fatalf("response token = %q", instToken)
	}
	if body["username"] != "x-access-token" {
		t.Fatalf("response username = %v", body["username"])
	}
	if strings.Contains(raw, secret) || strings.Contains(raw, "PRIVATE KEY") {
		t.Fatal("direct-fetch response leaked the App private key")
	}
	if len(gh.mints) != 1 {
		t.Fatalf("mints = %d, want 1", len(gh.mints))
	}
	mint := gh.mints[0]
	if len(mint) != 2 {
		t.Fatalf("mint body keys = %v, want only repository_ids+permissions", mint)
	}
	ids, ok := mint["repository_ids"].([]any)
	if !ok || len(ids) != 1 || ids[0].(float64) != 1463997650 {
		t.Fatalf("repository_ids = %#v, want [1463997650]", mint["repository_ids"])
	}
	perms, ok := mint["permissions"].(map[string]any)
	if !ok || len(perms) != 2 || perms["contents"] != "read" || perms["metadata"] != "read" {
		t.Fatalf("permissions = %#v, want contents:read metadata:read only", mint["permissions"])
	}

	// Verify the App JWT signature and claims.
	auth := gh.jwtAuth[0]
	if !strings.HasPrefix(auth, "Bearer ") {
		t.Fatalf("GitHub Authorization = %q", auth)
	}
	parts := strings.Split(strings.TrimPrefix(auth, "Bearer "), ".")
	if len(parts) != 3 {
		t.Fatalf("JWT parts = %d", len(parts))
	}
	headerRaw, _ := base64.RawURLEncoding.DecodeString(parts[0])
	claimsRaw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	var header map[string]any
	var claims map[string]any
	if err := json.Unmarshal(headerRaw, &header); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(claimsRaw, &claims); err != nil {
		t.Fatal(err)
	}
	if header["alg"] != "RS256" {
		t.Fatalf("JWT alg = %v", header["alg"])
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&priv.PublicKey, crypto.SHA256, digest[:], sig); err != nil {
		t.Fatalf("JWT RS256 signature did not verify: %v", err)
	}
	nowUnix := time.Now().Unix()
	if int64(claims["iss"].(float64)) != 6345853 {
		t.Fatalf("iss = %v", claims["iss"])
	}
	iat := int64(claims["iat"].(float64))
	exp := int64(claims["exp"].(float64))
	if iat > nowUnix-50 || iat < nowUnix-70 {
		t.Fatalf("iat = %d, want about now-60", iat)
	}
	if exp <= nowUnix || exp > nowUnix+180 {
		t.Fatalf("exp = %d, want <= now+180 and in the future", exp)
	}

	// Same capability+repo is served from cache: no second GitHub mint.
	code, body2, raw2 := postDirectFetch(t, data.URL, tok, `{"repo":"stickland1101/bridge"}`)
	if code != http.StatusOK || body2["token"] != instToken {
		t.Fatalf("cached mint = %d %s", code, raw2)
	}
	if len(gh.mints) != 1 {
		t.Fatalf("cache missed: mints=%d", len(gh.mints))
	}

	// A different capability for the same repo mints its own token.
	tok2, _ := issueDirectFetch(t, store, "stickland1101/bridge", []string{OpFetch}, "tr-direct-2")
	code, _, raw3 := postDirectFetch(t, data.URL, tok2, `{"repo":"stickland1101/bridge"}`)
	if code != http.StatusOK {
		t.Fatalf("second capability mint = %d %s", code, raw3)
	}
	if len(gh.mints) != 2 {
		t.Fatalf("per-capability cache merged tokens: mints=%d", len(gh.mints))
	}

	// Push-only capability cannot use the fetch exchange.
	tokPush, _ := issueDirectFetch(t, store, "stickland1101/bridge", []string{OpPush}, "tr-direct-push")
	code, _, raw4 := postDirectFetch(t, data.URL, tokPush, `{"repo":"stickland1101/bridge"}`)
	if code != http.StatusForbidden || !strings.Contains(raw4, string(CodeOpNotAuthorized)) {
		t.Fatalf("push-only direct fetch = %d %s", code, raw4)
	}

	// Repo binding mismatch fails closed before any mint.
	code, _, raw5 := postDirectFetch(t, data.URL, tok, `{"repo":"stickland1101/other"}`)
	if code != http.StatusForbidden || !strings.Contains(raw5, string(CodeRepoNotAllowed)) {
		t.Fatalf("cross-repo direct fetch = %d %s", code, raw5)
	}
	if len(gh.mints) != 2 {
		t.Fatalf("denied request minted upstream: mints=%d", len(gh.mints))
	}

	// Revocation settles at GitHub with DELETE /installation/token.
	if _, err := store.Revoke(tok, "test-settlement"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if len(gh.deletes) != 1 || gh.deletes[0] != "Bearer "+instToken {
		t.Fatalf("deletes = %#v, want one DELETE for the cached installation token", gh.deletes)
	}
	code, _, raw6 := postDirectFetch(t, data.URL, tok, `{"repo":"stickland1101/bridge"}`)
	if code != http.StatusUnauthorized || !strings.Contains(raw6, string(CodeTokenRevoked)) {
		t.Fatalf("revoked direct fetch = %d %s", code, raw6)
	}

	// Audit rows carry coordinates/fingerprint only, never any secret value.
	auditRaw, _ := os.ReadFile(kf.auditPath)
	audit := string(auditRaw)
	for _, forbidden := range []string{instToken, tok, tok2, tokPush, secret, "PRIVATE KEY"} {
		if strings.Contains(audit, forbidden) {
			t.Fatalf("audit leaked secret-like value %.16q", forbidden)
		}
	}
	if !strings.Contains(audit, "direct-fetch.mint") || !strings.Contains(audit, "lane-direct-canary") ||
		!strings.Contains(audit, "stickland1101/bridge") ||
		!strings.Contains(audit, `"fingerprint":`) || !strings.Contains(audit, `"expires_at":`) {
		t.Fatalf("audit missing direct-fetch coordinates/expiry/fingerprint: %s", audit)
	}
	_ = cap
}

func TestDirectFetchRejectsInstallationTokenOverOneHour(t *testing.T) {
	gh, kf, srv, _, _ := newDirectFetchFixture(t)
	gh.expiresIn = time.Hour + 10*time.Minute
	data := httptest.NewServer(srv.DataHandler())
	defer data.Close()
	tok, _ := issueDirectFetch(t, srv.Store, "stickland1101/bridge", []string{OpFetch}, "tr-direct-ttl")
	code, body, raw := postDirectFetch(t, data.URL, tok, `{"repo":"stickland1101/bridge"}`)
	if code != http.StatusBadGateway || !strings.Contains(raw, string(CodeUpstreamError)) {
		t.Fatalf("over-1h expiry mint = %d %s, want 502 upstream-error", code, raw)
	}
	if _, leaked := body["token"]; leaked || strings.Contains(raw, "ghs_fake_direct_") {
		t.Fatalf("over-1h expiry response leaked token: %s", raw)
	}
	if len(gh.mints) != 1 {
		t.Fatalf("over-1h expiry upstream mints = %d, want 1 attempted mint", len(gh.mints))
	}
	auditRaw, _ := os.ReadFile(kf.auditPath)
	for _, line := range strings.Split(strings.TrimSpace(string(auditRaw)), "\n") {
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		if ev.Event == "direct-fetch.mint" && ev.Decision == "allow" {
			t.Fatalf("over-1h token was audited as an allowed mint: %s", line)
		}
	}
}

func TestDirectFetchBatchRevokeSettlesTokens(t *testing.T) {
	gh, _, srv, _, _ := newDirectFetchFixture(t)
	data := httptest.NewServer(srv.DataHandler())
	defer data.Close()
	tok, _ := issueDirectFetch(t, srv.Store, "stickland1101/bridge", []string{OpFetch}, "tr-direct-batch")
	code, body, raw := postDirectFetch(t, data.URL, tok, `{"repo":"stickland1101/bridge"}`)
	if code != http.StatusOK {
		t.Fatalf("mint = %d %s", code, raw)
	}
	inst := body["token"].(string)
	n, err := srv.Store.RevokeByTrace("tr-direct-batch", "turn-end")
	if err != nil || n != 1 {
		t.Fatalf("RevokeByTrace = %d, %v", n, err)
	}
	if len(gh.deletes) != 1 || gh.deletes[0] != "Bearer "+inst {
		t.Fatalf("deletes = %#v, want one DELETE for %q", gh.deletes, inst)
	}
}

func TestDirectFetchDefaultOffAndMethodAuth(t *testing.T) {
	gh, _, srv, _, _ := newDirectFetchFixture(t)
	_ = gh
	// Default server (never enabled) has no direct-fetch route: 404 + audit.
	plain := NewServer(newTestStore(t), srv.Audit, map[string]Entry{})
	data := httptest.NewServer(plain.DataHandler())
	defer data.Close()
	if code, _, _ := postDirectFetch(t, data.URL, "cbt_whatever", `{"repo":"stickland1101/bridge"}`); code != http.StatusNotFound {
		t.Fatalf("disabled route = %d, want 404", code)
	}

	on := httptest.NewServer(srv.DataHandler())
	defer on.Close()
	// No token: 401 before parsing the body.
	if code, _, raw := postDirectFetch(t, on.URL, "", `{}`); code != http.StatusUnauthorized || !strings.Contains(raw, string(CodeTokenMissing)) {
		t.Fatalf("missing token = %d %s", code, raw)
	}
	req, _ := http.NewRequest(http.MethodGet, on.URL+DirectFetchPath, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET direct-fetch = %d, want 405", resp.StatusCode)
	}
	_ = srv.Store
	_ = gh
}

// Single-repo pinning is owner/name exact. A bare repository name must never
// resolve a capability for a different owner to this installation's repo id.
func TestDirectFetchRepoIDRequiresExactOwnerRepo(t *testing.T) {
	d := &DirectFetch{repoIDs: map[string]int64{
		"bridge":               1463997650,
		"stickland1101/bridge": 111,
	}}
	if id, ok := d.repoID("stickland1101/bridge"); !ok || id != 111 {
		t.Fatalf("exact repo id = %d,%v; want 111,true", id, ok)
	}
	if id, ok := d.repoID("STICKLAND1101/Bridge.git"); !ok || id != 111 {
		t.Fatalf("case-insensitive exact repo id = %d,%v; want 111,true", id, ok)
	}
	if id, ok := d.repoID("evil/bridge"); ok {
		t.Fatalf("cross-owner repo resolved to id %d via bare-name match; want no match", id)
	}
	if _, ok := d.repoID("stickland1101/other"); ok {
		t.Fatal("unmapped repo resolved; want no match")
	}
}

func TestDirectFetchDefaultRepoIDsAreOwnerQualified(t *testing.T) {
	ids := defaultDirectFetchRepoIDs()
	if len(ids) != 5 {
		t.Fatalf("default repo ids = %d, want 5", len(ids))
	}
	for key, id := range ids {
		if !strings.HasPrefix(key, "stickland1101/") || id <= 0 {
			t.Fatalf("default repo id key %q id %d is not owner-qualified", key, id)
		}
	}
}
