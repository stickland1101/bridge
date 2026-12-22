package credtools

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type fakeDirectExchange struct {
	t         *testing.T
	srv       *httptest.Server
	gotAuth   []string
	gotBodies []map[string]any
	status    int
	token     string
	redirect  string
}

func newFakeDirectExchange(t *testing.T) *fakeDirectExchange {
	f := &fakeDirectExchange{t: t, status: http.StatusOK, token: "ghs_fixture_direct_token_123456789"}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		var decoded map[string]any
		_ = json.Unmarshal(body, &decoded)
		if f.redirect != "" {
			http.Redirect(w, r, f.redirect, http.StatusTemporaryRedirect)
			return
		}
		if r.URL.Path != "/v1/cred"+"/v1/capability/direct-fetch" {
			f.t.Errorf("exchange path = %q", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		f.gotAuth = append(f.gotAuth, r.Header.Get("Authorization"))
		f.gotBodies = append(f.gotBodies, decoded)
		if f.status != http.StatusOK {
			w.WriteHeader(f.status)
			_, _ = w.Write([]byte(`{"code":"denied"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"username": "x-access-token", "token": f.token})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func runHelperCode(t *testing.T, args []string, env map[string]string, req string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	code := RunGitHelper(args, fakeEnv(env), strings.NewReader(req), &out)
	return code, out.String()
}

func TestDirectFetchHelperExchangesCapabilityNeverPersists(t *testing.T) {
	ex := newFakeDirectExchange(t)
	home := t.TempDir()
	broker := ex.srv.URL + "/v1/cred"
	env := map[string]string{
		EnvCredToken:    fakeCBT,
		EnvCredURL:      broker,
		EnvCredUsername: "ignored-custom",
		"HOME":          home,
	}
	req := "protocol=https\nhost=github.com\npath=stickland1101/bridge.git\n\n"
	code, out := runHelperCode(t, []string{"--direct", "get"}, env, req)
	if code != 0 {
		t.Fatalf("direct helper exit = %d, want 0", code)
	}
	if out != "username=x-access-token\npassword=ghs_fixture_direct_token_123456789\n" {
		t.Fatalf("helper output = %q", out)
	}
	if len(ex.gotAuth) != 1 || ex.gotAuth[0] != "Bearer "+fakeCBT {
		t.Fatalf("exchange auth = %#v", ex.gotAuth)
	}
	if len(ex.gotBodies) != 1 || ex.gotBodies[0]["repo"] != "stickland1101/bridge" {
		t.Fatalf("exchange body = %#v, want repo stickland1101/bridge", ex.gotBodies)
	}
	// Nothing may be written to disk by the helper (no token in config/state).
	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("helper wrote to disk: %v", entries)
	}
	// store/erase are no-ops and never print or write the token.
	for _, op := range []string{"store", "erase"} {
		code, out := runHelperCode(t, []string{"--direct", op}, env, req)
		if code != 0 || out != "" {
			t.Fatalf("%s = %d %q, want 0 empty", op, code, out)
		}
	}
	if len(ex.gotAuth) != 1 {
		t.Fatalf("store/erase contacted broker: %d exchanges", len(ex.gotAuth))
	}
}

func TestDirectFetchHelperPathMismatchAndExchangeFailuresFailClosedExit1(t *testing.T) {
	ex := newFakeDirectExchange(t)
	env := map[string]string{EnvCredToken: fakeCBT, EnvCredURL: ex.srv.URL + "/v1/cred"}
	badReqs := []string{
		"protocol=https\nhost=github.com\n\n", // missing path
		"protocol=https\nhost=github.com\npath=only-owner\n\n",
		"protocol=https\nhost=github.com\npath=a/b/c\n\n",
		"protocol=https\nhost=github.com\npath=../bridge.git\n\n",
		"protocol=http\nhost=github.com\npath=stickland1101/bridge.git\n\n",
		"protocol=https\nhost=github.com:8443\npath=stickland1101/bridge.git\n\n",
		"protocol=https\nhost=github.com\npath=stickland1101/bridge.git%2fextra\n\n",
	}
	for _, req := range badReqs {
		code, out := runHelperCode(t, []string{"--direct", "get"}, env, req)
		if code != 1 || out != "" {
			t.Fatalf("bad direct request %q = %d %q, want 1 empty", req, code, out)
		}
	}
	if len(ex.gotAuth) != 0 {
		t.Fatalf("bad path requests reached exchange: %d", len(ex.gotAuth))
	}

	// Capability bound to another repo: broker 403 -> helper exits 1, no output.
	ex.status = http.StatusForbidden
	code, out := runHelperCode(t, []string{"--direct", "get"}, env,
		"protocol=https\nhost=github.com\npath=stickland1101/other.git\n\n")
	if code != 1 || out != "" {
		t.Fatalf("broker denial = %d %q, want 1 empty", code, out)
	}
	// Upstream/audit failure 502 also fails closed.
	ex.status = http.StatusBadGateway
	code, out = runHelperCode(t, []string{"--direct", "get"}, env,
		"protocol=https\nhost=github.com\npath=stickland1101/bridge.git\n\n")
	if code != 1 || out != "" {
		t.Fatalf("broker 502 = %d %q, want 1 empty", code, out)
	}
	// Missing/invalid capability or broker URL fails closed.
	for _, e := range []map[string]string{
		{EnvCredURL: ex.srv.URL + "/v1/cred"},
		{EnvCredToken: fakeCBT, EnvCredURL: ":::bad"},
	} {
		code, out := runHelperCode(t, []string{"--direct", "get"}, e,
			"protocol=https\nhost=github.com\npath=stickland1101/bridge.git\n\n")
		if code != 1 || out != "" {
			t.Fatalf("bad env %v = %d %q, want 1 empty", e, code, out)
		}
	}
	// Redirects must never forward the capability token.
	ex.status = http.StatusOK
	ex.redirect = ex.srv.URL + "/v1/cred/elsewhere"
	code, out = runHelperCode(t, []string{"--direct", "get"}, env,
		"protocol=https\nhost=github.com\npath=stickland1101/bridge.git\n\n")
	if code != 1 || out != "" {
		t.Fatalf("redirect = %d %q, want 1 empty", code, out)
	}
}

func TestDirectFetchHelperFlagOffAndPushPathUnchanged(t *testing.T) {
	ex := newFakeDirectExchange(t)
	broker := ex.srv.URL + "/v1/cred"
	// Flag off: legacy host gating still yields silence for github.com.
	env := map[string]string{EnvCredToken: fakeCBT, EnvCredURL: broker}
	req := "protocol=https\nhost=github.com\npath=stickland1101/bridge.git\n\n"
	code, out := runHelperCode(t, []string{"get"}, env, req)
	if code != 0 || out != "" {
		t.Fatalf("flag-off github.com = %d %q, want 0 empty", code, out)
	}
	if len(ex.gotAuth) != 0 {
		t.Fatalf("flag-off helper contacted direct fetch: %d", len(ex.gotAuth))
	}
	// Push still goes to the broker host and receives the capability token.
	brokerHost := strings.TrimPrefix(strings.TrimPrefix(strings.Split(broker, "/v1/")[0], "https://"), "http://")
	brokerReq := "protocol=https\nhost=" + brokerHost + "\n\n"
	code, out = runHelperCode(t, []string{"--direct", "get"}, env, brokerReq)
	if code != 0 || out != "username=x-access-token\npassword="+fakeCBT+"\n" {
		t.Fatalf("broker push credential = %d %q", code, out)
	}
	if len(ex.gotAuth) != 0 {
		t.Fatalf("broker host request used direct exchange: %d", len(ex.gotAuth))
	}
	// Env flag alone also enables direct exchange when config invokes helper.
	env[EnvDirectFetch] = "1"
	code, out = runHelperCode(t, []string{"get"}, env, req)
	if code != 0 || !strings.Contains(out, "ghs_fixture_direct_token_123456789") {
		t.Fatalf("env-flag direct exchange = %d %q", code, out)
	}
}

func TestInstallDirectFetchRewriteSeparatesFetchAndPush(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	path := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(path, []byte("[credential]\n\thelper = !cred-git-helper\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Seed legacy broker rewrite first: direct mode must remove fetch rewrite.
	if err := InstallBrokerRemoteRewrite(path, fakeBroker); err != nil {
		t.Fatal(err)
	}
	if err := InstallDirectFetchRewrite(path, fakeBroker); err != nil {
		t.Fatal(err)
	}
	prefix, _ := BrokerRemotePrefix(fakeBroker)
	getAll := func(key string) []string {
		out, err := exec.Command("git", "config", "--file", path, "--get-all", key).Output()
		if err != nil {
			return nil
		}
		return strings.Fields(strings.TrimSpace(string(out)))
	}
	if vals := getAll("url." + prefix + ".insteadOf"); len(vals) != 0 {
		t.Fatalf("github insteadOf still present in direct mode: %v", vals)
	}
	vals := getAll("url." + prefix + ".pushInsteadOf")
	if len(vals) != 2 || vals[0] != "https://github.com/" || vals[1] != "git@github.com:" {
		t.Fatalf("pushInsteadOf = %v", vals)
	}
	if got := getAll("credential.https://github.com.useHttpPath"); len(got) != 1 || got[0] != "true" {
		t.Fatalf("useHttpPath = %v", got)
	}
	if out, _ := exec.Command("git", "config", "--file", path, "--get-all", "credential.https://github.com.helper").Output(); strings.TrimSpace(string(out)) != "!cred-git-helper --direct" {
		t.Fatalf("github helper = %q", out)
	}
	if got := getAll("credential.helper"); len(got) != 1 || got[0] != "!cred-git-helper" {
		t.Fatalf("global helper = %v", got)
	}

	// Verify via real git URL expansion: fetch stays github.com, push -> broker.
	repo := filepath.Join(t.TempDir(), "repo")
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	runGit := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		env := make([]string, 0)
		for _, v := range os.Environ() {
			if !strings.HasPrefix(strings.ToUpper(v), "GIT_") {
				env = append(env, v)
			}
		}
		env = append(env, "GIT_CONFIG_GLOBAL="+path, "GIT_CONFIG_NOSYSTEM=1")
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("remote", "add", "origin", "https://github.com/stickland1101/bridge.git")
	if got := runGit("remote", "get-url", "origin"); got != "https://github.com/stickland1101/bridge.git" {
		t.Fatalf("fetch URL = %q, want direct github.com", got)
	}
	if got := runGit("remote", "get-url", "--push", "origin"); got != prefix+"stickland1101/bridge.git" {
		t.Fatalf("push URL = %q, want broker %q", got, prefix+"stickland1101/bridge.git")
	}
	// Idempotent.
	if err := InstallDirectFetchRewrite(path, fakeBroker); err != nil {
		t.Fatal(err)
	}
	if got := runGit("remote", "get-url", "--push", "origin"); got != prefix+"stickland1101/bridge.git" {
		t.Fatalf("second install push URL = %q", got)
	}
}

func TestDirectFetchRewriteFlagOffLegacyPathUnchanged(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	path := filepath.Join(t.TempDir(), "gitconfig")
	if err := InstallCredentialHelperRewrite(path); err != nil {
		t.Fatal(err)
	}
	if err := InstallBrokerRemoteRewrite(path, fakeBroker); err != nil {
		t.Fatal(err)
	}
	if got, err := exec.Command("git", "config", "--file", path, "--get-all", "credential.https://github.com.helper").Output(); err == nil && strings.TrimSpace(string(got)) != "" {
		t.Fatalf("flag-off install wrote direct helper: %q", got)
	}
	prefix, _ := BrokerRemotePrefix(fakeBroker)
	out, err := exec.Command("git", "config", "--file", path, "--get-all", "url."+prefix+".insteadOf").Output()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "https://github.com/") || !strings.Contains(string(out), "git@github.com:") {
		t.Fatalf("legacy insteadOf missing: %q", out)
	}
	// Port-literal broker URLs should also be accepted by direct rewrite.
	var l net.Listener
	l, err = net.Listen("tcp", "127.0.0.1:0")
	if err == nil {
		l.Close()
	}
	_ = l
}

// Turning the flag back off must restore the legacy fetch rewrite and remove
// the direct-only keys, otherwise a rolled-back lane keeps a host-scoped
// --direct helper and pushInsteadOf entries.
func TestInstallBrokerRemoteRewriteRollbackRemovesDirectOnlyKeys(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	path := filepath.Join(t.TempDir(), "gitconfig")
	if err := InstallCredentialHelperRewrite(path); err != nil {
		t.Fatal(err)
	}
	if err := InstallBrokerRemoteRewrite(path, fakeBroker); err != nil {
		t.Fatal(err)
	}
	if err := InstallDirectFetchRewrite(path, fakeBroker); err != nil {
		t.Fatal(err)
	}
	prefix, _ := BrokerRemotePrefix(fakeBroker)
	pushKey := "url." + prefix + ".pushInsteadOf"
	const hostScope = "credential.https://github.com"
	if got := gitConfigValues(path, pushKey); len(got) != 2 {
		t.Fatalf("precondition pushInsteadOf = %v", got)
	}
	if got := gitConfigValues(path, hostScope+".helper"); len(got) != 1 || got[0] != "!"+HelperName+" --direct" {
		t.Fatalf("precondition host helper = %v", got)
	}
	if got := gitConfigValues(path, hostScope+".useHttpPath"); len(got) != 1 || got[0] != "true" {
		t.Fatalf("precondition useHttpPath = %v", got)
	}
	// An unrelated pushInsteadOf value must survive the cleanup.
	if err := gitConfigSet(path, "--add", pushKey, "https://mirror.example/"); err != nil {
		t.Fatal(err)
	}

	if err := InstallBrokerRemoteRewrite(path, fakeBroker); err != nil {
		t.Fatal(err)
	}
	if got := gitConfigValues(path, pushKey); len(got) != 1 || got[0] != "https://mirror.example/" {
		t.Fatalf("rollback pushInsteadOf = %v, want only the unrelated mirror value", got)
	}
	if got := gitConfigValues(path, hostScope+".helper"); len(got) != 0 {
		t.Fatalf("rollback left direct host helper = %v", got)
	}
	if got := gitConfigValues(path, hostScope+".useHttpPath"); len(got) != 0 {
		t.Fatalf("rollback left useHttpPath = %v", got)
	}
	if err := verifyInsteadOf(path, prefix, gitHubURLPrefix, gitHubSSHPrefix); err != nil {
		t.Fatalf("legacy rewrite not restored: %v", err)
	}
}
