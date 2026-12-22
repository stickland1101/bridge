package credtools

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestGitHelperDirectMode(t *testing.T) {
	var calls atomic.Int32
	var lastReq map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != directMintEndpointPath {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer cbt_fixture_capability" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&lastReq)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token": "ghs_fixture_installation_token", "op": "fetch", "access": "read", "repo": "acme/demo",
		})
	}))
	defer srv.Close()

	env := func(extra map[string]string) func(string) string {
		m := map[string]string{
			EnvCredURL: srv.URL, EnvCredToken: "cbt_fixture_capability",
			EnvDirectGit: "1", EnvDirectEntry: "git/app",
		}
		for k, v := range extra {
			m[k] = v
		}
		return func(k string) string { return m[k] }
	}
	req := "protocol=https\nhost=github.com\npath=acme/demo.git\n\n"
	var out strings.Builder
	if code := RunGitHelper([]string{"get"}, env(nil), strings.NewReader(req), &out); code != 0 {
		t.Fatalf("get code=%d", code)
	}
	if got := out.String(); got != "username=x-access-token\npassword=ghs_fixture_installation_token\n" {
		t.Fatalf("get output=%q", got)
	}
	if calls.Load() != 1 || lastReq["repo"] != "acme/demo" || lastReq["op"] != "fetch" || lastReq["entry"] != "git/app" {
		t.Fatalf("mint call mismatch: calls=%d req=%v", calls.Load(), lastReq)
	}

	// store/erase are no-ops in memory: no broker call, no output.
	for _, op := range []string{"store", "erase"} {
		out.Reset()
		if code := RunGitHelper([]string{op}, env(nil), strings.NewReader(req), &out); code != 0 || out.Len() != 0 {
			t.Fatalf("%s: code=%d out=%q", op, code, out.String())
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("store/erase contacted broker: %d", calls.Load())
	}

	// Flag off: direct mode must not be used, and no token printed to github.com.
	out.Reset()
	RunGitHelper([]string{"get"}, env(map[string]string{EnvDirectGit: "0"}), strings.NewReader(req), &out)
	if out.Len() != 0 || calls.Load() != 1 {
		t.Fatalf("flag off leaked or called: out=%q calls=%d", out.String(), calls.Load())
	}

	badReq := []string{
		"protocol=http\nhost=github.com\npath=acme/demo.git\n\n",
		"protocol=https\nhost=evil.example\npath=acme/demo.git\n\n",
		"protocol=https\nhost=github.com:443\npath=acme/demo.git\n\n",
		"protocol=https\nhost=github.com\npath=acme\n\n",
		"protocol=https\nhost=github.com\npath=acme/demo/extra.git\n\n",
		"protocol=https\nhost=github.com\npath=acme/../demo.git\n\n",
		"protocol=https\nhost=github.com\n\n",
	}
	for _, r := range badReq {
		out.Reset()
		RunGitHelper([]string{"get"}, env(nil), strings.NewReader(r), &out)
		if out.Len() != 0 || calls.Load() != 1 {
			t.Fatalf("bad request %q: out=%q calls=%d", r, out.String(), calls.Load())
		}
	}

	// A response that is not fetch/read or reuses the capability token is rejected.
	for _, body := range []string{
		`{"token":"ghs_write","op":"push","access":"write","repo":"acme/demo"}`,
		`{"token":"ghs_read","op":"fetch","access":"write","repo":"acme/demo"}`,
		`{"token":"ghs_read","op":"fetch","access":"read","repo":"acme/other"}`,
		`{"token":"cbt_fixture_capability","op":"fetch","access":"read","repo":"acme/demo"}`,
		`{"token":"ghs_bad token","op":"fetch","access":"read","repo":"acme/demo"}`,
	} {
		badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(body))
		}))
		out.Reset()
		RunGitHelper([]string{"get"}, env(map[string]string{EnvCredURL: badSrv.URL}), strings.NewReader(req), &out)
		badSrv.Close()
		if out.Len() != 0 {
			t.Fatalf("unsafe direct response accepted (%s): %q", body, out.String())
		}
	}
}
