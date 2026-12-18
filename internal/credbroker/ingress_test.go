package credbroker

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// TestDataPlaneIngressPrefix proves the public /v1/cred route is a pure alias:
// health and git routes work with the prefix, the bare routes are unchanged,
// and no admin route becomes reachable. A request without a token keeps the
// 401 shape so an ingress can be probed safely.
func TestDataPlaneIngressPrefix(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())
	data := httptest.NewServer(e.server.DataHandler())
	defer data.Close()

	get := func(path, auth string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, data.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return resp.StatusCode, string(body)
	}

	for _, path := range []string{"/healthz", DataPathPrefix + "/healthz"} {
		code, body := get(path, "")
		if code != http.StatusOK || !strings.Contains(body, `"ok":true`) {
			t.Fatalf("%s health = %d %q", path, code, body)
		}
		for _, want := range []string{`"data_source":"broker_process"`, `"fresh_for_s":5`, `"checked_at":`} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s health body missing %s: %q", path, want, body)
			}
		}
	}

	gitPath := GitPathPrefix + "git%2Ftest/owner/demo.git/info/refs?service=git-upload-pack"
	for _, path := range []string{gitPath, DataPathPrefix + gitPath} {
		if code, body := get(path, ""); code != http.StatusUnauthorized {
			t.Fatalf("%s without token = %d %q, want 401", path, code, body)
		}
	}

	for _, path := range []string{
		DataPathPrefix + "/v1/capability",
		DataPathPrefix + "/v1/capability/list",
		DataPathPrefix + "/v1/lease/bootstrap",
		DataPathPrefix + "/admin/entries",
	} {
		if code, _ := get(path, e.token); code != http.StatusNotFound {
			t.Fatalf("%s = %d, admin/unknown route must be 404", path, code)
		}
	}

	raw, err := os.ReadFile(e.auditFn)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, `"code":"token-missing"`) {
		t.Fatalf("missing-token request was not audited: %s", text)
	}
	if !strings.Contains(text, `"code":"route-not-found"`) {
		t.Fatalf("unknown prefixed route was not audited: %s", text)
	}
	if strings.Contains(text, e.token) || strings.Contains(text, bundleTestSecret) {
		t.Fatal("audit log contains a token or upstream secret")
	}
}

// TestGitDataPlanePrefixes proves the direct /v1/git edge and the legacy
// /v1/cred/v1/git alias are the same capability-checked relay: a real git
// client can ls-remote through both, with the Bearer shape and with the Basic
// shape a credential helper emits, using both the escaped and the
// multi-segment entry spelling. Without a capability both prefixes refuse
// before any upstream call.
func TestGitDataPlanePrefixes(t *testing.T) {
	e := newE2E(t, defaultE2EGrants())
	want := e.bareRev("refs/heads/main")
	if want == "" {
		t.Fatal("fixture upstream main is missing")
	}
	repo := "owner/demo.git"
	cases := []struct{ name, path, auth string }{
		{"direct escaped bearer", GitPathPrefix + "git%2Ftest/" + repo, "Authorization: Bearer " + e.token},
		{"prefixed escaped basic", DataPathPrefix + GitPathPrefix + "git%2Ftest/" + repo, "Authorization: Basic " + basicAuth("x-access-token", e.token)},
		{"direct multi-segment bearer", GitPathPrefix + "git/test/" + repo, "Authorization: Bearer " + e.token},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := e.run("", "-c", "http.extraHeader="+tc.auth, "ls-remote", e.relay.URL+tc.path, "refs/heads/main")
			if err != nil {
				t.Fatalf("ls-remote: %v\n%s", err, out)
			}
			if !strings.Contains(out, want) {
				t.Fatalf("ls-remote = %q, want main %s", out, want)
			}
		})
	}
	for _, prefix := range []string{GitPathPrefix, DataPathPrefix + GitPathPrefix} {
		resp, err := http.Get(e.relay.URL + prefix + "git%2Ftest/" + repo + "/info/refs?service=git-upload-pack")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s without token = %d, want 401", prefix, resp.StatusCode)
		}
		if !strings.Contains(resp.Header.Get("WWW-Authenticate"), "Basic") {
			t.Fatalf("%s challenge = %q, want Basic", prefix, resp.Header.Get("WWW-Authenticate"))
		}
	}
}
