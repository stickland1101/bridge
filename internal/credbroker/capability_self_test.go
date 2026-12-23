package credbroker

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const capabilitySelfSecretSentinel = "upstream-secret-sentinel-do-not-leak-42"

func capabilitySelfServer(t *testing.T, store *Store) *httptest.Server {
	t.Helper()
	t.Setenv("CAPABILITY_SELF_UPSTREAM_SECRET", capabilitySelfSecretSentinel)
	audit, err := OpenAuditLog("")
	if err != nil {
		t.Fatalf("OpenAuditLog: %v", err)
	}
	entries := map[string]Entry{
		"git/test": {
			Name:     "git/test",
			Upstream: "https://github.com",
			Username: "x-access-token",
			TokenEnv: "CAPABILITY_SELF_UPSTREAM_SECRET",
		},
	}
	srv := httptest.NewServer(NewServer(store, audit, entries).DataHandler())
	t.Cleanup(srv.Close)
	return srv
}

func capabilitySelfGet(t *testing.T, url, auth string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, string(body)
}

func TestCapabilitySelfReturnsOwnGrantsWithoutSecrets(t *testing.T) {
	store := newTestStore(t)
	tok, cap := issue(t, store, IssueInput{
		Trace: "tr-self", Lane: "lane-self", Lease: "lease-self",
		Repo: "stickland1101/bridge.git", TTL: time.Hour,
		Grants: []Grant{{
			Entry: "git/test", Ops: []string{OpFetch, OpPush},
			RefAllow: []string{"refs/heads/fix/*", "refs/heads/feat/*"},
			RefDeny:  []string{"refs/heads/main", "refs/heads/beta"},
		}},
	})
	srv := capabilitySelfServer(t, store)

	for _, path := range []string{
		"/v1/capability/self",
		DataPathPrefix + "/v1/capability/self",
	} {
		code, body := capabilitySelfGet(t, srv.URL+path, "Bearer "+tok)
		if code != http.StatusOK {
			t.Fatalf("%s = %d %s, want 200", path, code, body)
		}
		var resp capabilitySelfResponse
		if err := json.Unmarshal([]byte(body), &resp); err != nil {
			t.Fatalf("%s decode: %v (%s)", path, err, body)
		}
		if resp.ID != cap.ID || resp.Kind != KindGit || resp.Repo != "stickland1101/bridge.git" {
			t.Fatalf("%s unexpected identity: %+v", path, resp)
		}
		if resp.Lane != "lane-self" || resp.Lease != "lease-self" || resp.Trace != "tr-self" {
			t.Fatalf("%s unexpected coordinates: %+v", path, resp)
		}
		if !resp.ExpiresAt.After(resp.IssuedAt) || resp.Status != StatusActive {
			t.Fatalf("%s unexpected lifecycle: %+v", path, resp)
		}
		if len(resp.Grants) != 1 || resp.Grants[0].Entry != "git/test" ||
			len(resp.Grants[0].Ops) != 2 || resp.Grants[0].GrantType != "standard" ||
			resp.Grants[0].MergeRef != "" {
			t.Fatalf("%s unexpected grants: %+v", path, resp.Grants)
		}
		if len(resp.MergeRefs) != 0 {
			t.Fatalf("%s merge_refs = %v, want empty for a standard grant", path, resp.MergeRefs)
		}
		for _, forbidden := range []string{
			tok, cap.TokenSHA256, "token_sha256",
			capabilitySelfSecretSentinel, "CAPABILITY_SELF_UPSTREAM_SECRET",
		} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("%s body leaks %q: %s", path, forbidden, body)
			}
		}
	}

	// The credential-helper Basic shape must work too: git clients only ever
	// produce that form, so a lane script reusing git's auth must succeed.
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+tok))
	if code, body := capabilitySelfGet(t, srv.URL+"/v1/capability/self", basic); code != http.StatusOK {
		t.Fatalf("Basic form = %d %s, want 200", code, body)
	}

	// The admin capability routes stay off the data plane even though /self
	// is now mounted there.
	for _, path := range []string{"/v1/capability", "/v1/capability/list", "/v1/capability/renew", "/v1/capability/revoke"} {
		if code, body := capabilitySelfGet(t, srv.URL+path, "Bearer "+tok); code != http.StatusNotFound {
			t.Fatalf("%s on data plane = %d %s, want 404", path, code, body)
		}
	}

	// GET only.
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/capability/self", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST /v1/capability/self = %d, want 405", resp.StatusCode)
	}
}

func TestCapabilitySelfRejectsMissingUnknownExpiredRevoked(t *testing.T) {
	store := newTestStore(t)
	base := time.Now().UTC().Truncate(time.Second)
	store.SetClock(func() time.Time { return base })
	tok, _ := issue(t, store, IssueInput{
		Trace: "tr-self-deny", Repo: "acme/demo", TTL: time.Hour,
		Grants: []Grant{{Entry: "git/test", Ops: []string{OpFetch}}},
	})
	srv := capabilitySelfServer(t, store)

	assertDenial := func(name, auth string, wantCode DenialCode) {
		t.Helper()
		code, body := capabilitySelfGet(t, srv.URL+"/v1/capability/self", auth)
		if code != http.StatusUnauthorized {
			t.Fatalf("%s = %d %s, want 401", name, code, body)
		}
		if !strings.Contains(body, `"code":"`+string(wantCode)+`"`) {
			t.Fatalf("%s body = %s, want code %s", name, body, wantCode)
		}
		if strings.Contains(body, tok) {
			t.Fatalf("%s denial leaks the token: %s", name, body)
		}
	}

	assertDenial("no token", "", CodeTokenMissing)
	assertDenial("unknown token", "Bearer cbt_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", CodeTokenInvalid)

	revokedTok, _ := issue(t, store, IssueInput{
		Trace: "tr-self-revoked", Repo: "acme/demo", TTL: time.Hour,
		Grants: []Grant{{Entry: "git/test", Ops: []string{OpFetch}}},
	})
	if _, err := store.Revoke(revokedTok, "test"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	assertDenial("revoked", "Bearer "+revokedTok, CodeTokenRevoked)

	// Expire the first token by advancing the store clock past its TTL.
	store.SetClock(func() time.Time { return base.Add(2 * time.Hour) })
	assertDenial("expired", "Bearer "+tok, CodeTokenExpired)
}

func TestCapabilitySelfMergeGrantCoordinatesVisible(t *testing.T) {
	cases := []struct {
		name  string
		grant Grant
	}{
		{
			name: "explicit merge_ref",
			grant: Grant{
				Entry: "git/test", Ops: []string{OpFetch, OpPush},
				RefAllow: []string{"refs/heads/fix/*"}, MergeRef: MergeRefBeta,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestStore(t)
			tok, cap := issue(t, store, IssueInput{
				Trace: "tr-self-merge", Repo: "stickland1101/bridge", TTL: time.Hour,
				Grants: []Grant{tc.grant},
			})
			srv := capabilitySelfServer(t, store)
			code, body := capabilitySelfGet(t, srv.URL+"/v1/capability/self", "Bearer "+tok)
			if code != http.StatusOK {
				t.Fatalf("self = %d %s, want 200", code, body)
			}
			var resp capabilitySelfResponse
			if err := json.Unmarshal([]byte(body), &resp); err != nil {
				t.Fatalf("decode: %v (%s)", err, body)
			}
			if len(resp.MergeRefs) != 1 || resp.MergeRefs[0] != MergeRefBeta {
				t.Fatalf("merge_refs = %v, want [%s] (merge lane pre-push check)", resp.MergeRefs, MergeRefBeta)
			}
			if len(resp.Grants) != 1 || resp.Grants[0].MergeRef != MergeRefBeta ||
				resp.Grants[0].GrantType != "merge" {
				t.Fatalf("grant coordinates = %+v, want merge_ref=%s grant_type=merge", resp.Grants, MergeRefBeta)
			}
			if strings.Contains(body, tok) || strings.Contains(body, cap.TokenSHA256) ||
				strings.Contains(body, capabilitySelfSecretSentinel) {
				t.Fatalf("body leaks token/hash/secret: %s", body)
			}
		})
	}

	// The legacy allow_integration spelling can only be minted through lease
	// bootstrap (see TestAllowIntegrationOnlyFromLeaseBootstrap); its
	// resolved target must surface as merge_ref identically.
	t.Run("legacy allow_integration", func(t *testing.T) {
		store := newTestStore(t)
		in, err := integrationLeaseSpec().Normalize(nil)
		if err != nil {
			t.Fatalf("Normalize: %v", err)
		}
		tok, cap, err := store.Issue(in)
		if err != nil {
			t.Fatalf("Issue: %v", err)
		}
		srv := capabilitySelfServer(t, store)
		code, body := capabilitySelfGet(t, srv.URL+"/v1/capability/self", "Bearer "+tok)
		if code != http.StatusOK {
			t.Fatalf("self = %d %s, want 200", code, body)
		}
		var resp capabilitySelfResponse
		if err := json.Unmarshal([]byte(body), &resp); err != nil {
			t.Fatalf("decode: %v (%s)", err, body)
		}
		if len(resp.MergeRefs) != 1 || resp.MergeRefs[0] != MergeRefBeta {
			t.Fatalf("merge_refs = %v, want [%s]", resp.MergeRefs, MergeRefBeta)
		}
		found := false
		for _, g := range resp.Grants {
			if g.MergeRef == MergeRefBeta && g.GrantType == "merge" && g.AllowIntegration {
				found = true
			}
		}
		if !found {
			t.Fatalf("no normalized legacy merge grant in %+v", resp.Grants)
		}
		if strings.Contains(body, tok) || strings.Contains(body, cap.TokenSHA256) {
			t.Fatalf("body leaks token/hash: %s", body)
		}
	})
}

func TestCapabilitySelfAIKeyViaXAPIKeyNoStoreNoSecrets(t *testing.T) {
	store := newTestStore(t)
	key, cap := issue(t, store, IssueInput{
		Kind: KindAI, Trace: "tr-self-ai", Lane: "lane-ai", TTL: time.Hour,
		Grants: []Grant{{
			Entry: "ai/test", Ops: []string{OpChat},
			Models: []string{"gpt-*"}, QuotaTokens: 100,
		}},
	})
	srv := capabilitySelfServer(t, store)

	req, err := http.NewRequest(http.MethodGet, srv.URL+DataPathPrefix+"/v1/capability/self", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Api-Key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("self = %d %s, want 200", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got := resp.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var out capabilitySelfResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode: %v (%s)", err, body)
	}
	if out.ID != cap.ID || out.Kind != KindAI || out.Lane != "lane-ai" {
		t.Fatalf("unexpected identity: %+v", out)
	}
	if len(out.Grants) != 1 || out.Grants[0].Entry != "ai/test" ||
		len(out.Grants[0].Models) != 1 || out.Grants[0].Models[0] != "gpt-*" ||
		out.Grants[0].QuotaTokens != 100 || out.Grants[0].GrantType != "standard" {
		t.Fatalf("unexpected AI grant coordinates: %+v", out.Grants)
	}
	for _, forbidden := range []string{
		key, cap.TokenSHA256, "token_sha256",
		capabilitySelfSecretSentinel, "CAPABILITY_SELF_UPSTREAM_SECRET",
	} {
		if strings.Contains(string(body), forbidden) {
			t.Fatalf("body leaks %q: %s", forbidden, body)
		}
	}

	// Basic auth also accepts AI capability keys (same helper shape as git).
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+key))
	if code, body := capabilitySelfGet(t, srv.URL+"/v1/capability/self", basic); code != http.StatusOK {
		t.Fatalf("Basic AI key = %d %s, want 200", code, body)
	} else if strings.Contains(body, key) || strings.Contains(body, cap.TokenSHA256) {
		t.Fatalf("Basic response leaks token/hash: %s", body)
	}
}

func TestCapabilitySelfContractRepoRefAllowDeleteNoSecrets(t *testing.T) {
	store := newTestStore(t)
	const repo = "stickland1101/bridge.git"
	wantAllow := []string{"refs/heads/fix/*", "refs/heads/feat/*"}
	tok, cap := issue(t, store, IssueInput{
		Trace: "tr-self-delete", Lane: "lane-delete", Lease: "lease-delete",
		Repo: repo, TTL: time.Hour,
		Grants: []Grant{{
			Entry: "git/test", Ops: []string{OpFetch, OpPush},
			RefAllow: wantAllow,
			RefDeny:  []string{"refs/heads/main"},
			Delete:   true,
		}},
	})
	srv := capabilitySelfServer(t, store)

	for _, path := range []string{
		"/v1/capability/self",
		DataPathPrefix + "/v1/capability/self",
	} {
		code, body := capabilitySelfGet(t, srv.URL+path, "Bearer "+tok)
		if code != http.StatusOK {
			t.Fatalf("%s = %d %s, want 200", path, code, body)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &raw); err != nil {
			t.Fatalf("%s decode raw: %v (%s)", path, err, body)
		}
		if _, leaked := raw["token_sha256"]; leaked {
			t.Fatalf("%s exposes token_sha256: %s", path, body)
		}
		if _, leaked := raw["token"]; leaked {
			t.Fatalf("%s exposes token: %s", path, body)
		}
		var resp capabilitySelfResponse
		if err := json.Unmarshal([]byte(body), &resp); err != nil {
			t.Fatalf("%s decode: %v (%s)", path, err, body)
		}
		if resp.Repo != repo {
			t.Fatalf("%s repo = %q, want %q", path, resp.Repo, repo)
		}
		if len(resp.Grants) != 1 {
			t.Fatalf("%s grants = %+v, want 1", path, resp.Grants)
		}
		g := resp.Grants[0]
		if !g.Delete {
			t.Fatalf("%s delete grant not surfaced: %+v", path, g)
		}
		if len(g.RefAllow) != len(wantAllow) {
			t.Fatalf("%s ref_allow = %v, want %v", path, g.RefAllow, wantAllow)
		}
		for i := range wantAllow {
			if g.RefAllow[i] != wantAllow[i] {
				t.Fatalf("%s ref_allow = %v, want %v", path, g.RefAllow, wantAllow)
			}
		}
		for _, forbidden := range []string{
			tok, cap.TokenSHA256, "token_sha256",
			capabilitySelfSecretSentinel, "CAPABILITY_SELF_UPSTREAM_SECRET",
		} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("%s body leaks %q: %s", path, forbidden, body)
			}
		}
	}

	// A rejected method is still a response from this endpoint and must not be
	// cacheable, just like success and auth denials.
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/capability/self", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST /v1/capability/self = %d, want 405", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("405 Cache-Control = %q, want no-store", got)
	}
}

// UNKNOWN is not zero: a capability with no hard deadline must omit
// max_expires_at rather than serialize time.Time's zero value (year 1), which
// consumers would otherwise treat as an already-elapsed real expiry. A known
// renew_count=0 stays present because zero is a valid count.
func TestCapabilitySelfUnknownMaxIsOmittedNotZero(t *testing.T) {
	resp := capabilitySelfResponse{
		ID: "cap-1", Status: StatusActive,
		IssuedAt: time.Now().Add(-time.Minute), ExpiresAt: time.Now().Add(time.Hour), RenewCount: 0,
		Grants: []capabilitySelfGrant{}, MergeRefs: []string{},
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "0001-01-01") || strings.Contains(string(raw), `"max_expires_at"`) {
		t.Fatalf("unknown max_expires_at leaked as a value: %s", raw)
	}
	if !strings.Contains(string(raw), `"renew_count":0`) {
		t.Fatalf("known renew_count=0 must stay present: %s", raw)
	}

	known := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	resp.MaxExpiresAt = &known
	raw, err = json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"max_expires_at":"`+known.Format(time.RFC3339)+`"`) {
		t.Fatalf("known max_expires_at missing: %s", raw)
	}
}
