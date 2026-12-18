package credtools

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A 2xx from /healthz is not an OK. An empty body (the old fixture shape), a
// non-JSON landing page and explicit ok=false must all FAIL the broker check
// with the reason naming the missing item; a real liveness body passes.
func TestDoctorBrokerBodyContentVerification(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		wantOK     bool
		wantDetail string
	}{
		{"2xx empty body is not ok", http.StatusOK, "", false, "body unreadable JSON"},
		{"2xx non-json is not ok", http.StatusOK, "<html>ok</html>", false, "body unreadable JSON"},
		{"2xx missing ok is not ok", http.StatusOK, `{"status":"up"}`, false, "body missing ok"},
		{"2xx ok=false is not ok", http.StatusOK, `{"ok":false}`, false, "body ok=false"},
		{"2xx ok=true with source passes", http.StatusOK,
			`{"ok":true,"data_source":"broker_process"}`, true, "ok=true data_source=broker_process"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			env := fullEnv(time.Now())
			env["BRIDGE_CRED_URL"] = srv.URL
			opts := doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"})
			opts.SkipBroker = false
			opts.RequireCapability = true
			rep := Doctor(opts)
			c, ok := checkByName(rep, "broker")
			if !ok {
				t.Fatal("broker check missing")
			}
			if c.OK != tc.wantOK {
				t.Fatalf("broker ok=%v want %v detail=%q", c.OK, tc.wantOK, c.Detail)
			}
			if !strings.Contains(c.Detail, tc.wantDetail) {
				t.Fatalf("broker detail %q does not mention %q", c.Detail, tc.wantDetail)
			}
			if !tc.wantOK && rep.OK {
				t.Fatalf("failed broker probe left report ok=true: %+v", rep)
			}
		})
	}
}

// Capability scope must come from the real /v1/capability/self content, not
// from the mere presence of a token in env. The token goes in the Bearer
// header and must never appear in the report.
func TestDoctorCapabilityScopeContentVerification(t *testing.T) {
	token := "cbt_0123456789abcdef0123456789abcdef"
	var gotAuth, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimPrefix(r.URL.Path, "/v1/cred") == "/healthz" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"data_source":"broker_process"}`))
			return
		}
		if strings.TrimPrefix(r.URL.Path, "/v1/cred") == "/v1/capability/self" {
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			if gotAuth != "Bearer "+token {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"code":"token-invalid"}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"cap-1","status":"active","repo":"owner/demo.git","grants":[{"entry":"git/test","ops":["fetch"]}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	env := fullEnv(time.Now())
	env["BRIDGE_CRED_URL"] = srv.URL
	opts := doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"})
	opts.SkipBroker = false
	opts.RequireCapability = true
	rep := Doctor(opts)
	c, _ := checkByName(rep, "capability-scope")
	if !c.OK || !strings.Contains(c.Detail, "owner/demo.git") || !strings.Contains(c.Detail, "grants=1") {
		t.Fatalf("capability-scope = %+v", c)
	}
	if gotAuth != "Bearer "+token {
		t.Fatalf("probe Authorization = %q, want Bearer header", gotAuth)
	}
	if gotPath != "/v1/capability/self" && gotPath != "/v1/cred/v1/capability/self" {
		t.Fatalf("probe path = %q", gotPath)
	}
	if !rep.OK || !rep.Ready {
		t.Fatalf("valid scope not ready: %+v", rep)
	}
	raw, _ := json.Marshal(rep)
	if strings.Contains(string(raw), token) {
		t.Fatalf("report leaked capability token: %s", raw)
	}

	for _, tc := range []struct{ body, wantDetail string }{
		{`{"id":"cap-1","status":"active","repo":"owner/demo.git","grants":[]}`, "scope missing grants"},
		{`{"id":"cap-other","status":"active","repo":"owner/demo.git","grants":[{"entry":"git/test","ops":["fetch"]}]}`, "!= BRIDGE_CRED_ID"},
		{`{"id":"cap-1","status":"revoked","repo":"owner/demo.git","grants":[{"entry":"git/test","ops":["fetch"]}]}`, `status "revoked" != active`},
	} {
		t.Run(tc.wantDetail, func(t *testing.T) {
			srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.TrimPrefix(r.URL.Path, "/v1/cred") == "/healthz" {
					_, _ = w.Write([]byte(`{"ok":true}`))
					return
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv2.Close()
			env := fullEnv(time.Now())
			env["BRIDGE_CRED_URL"] = srv2.URL
			opts := doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"})
			opts.SkipBroker = false
			opts.RequireCapability = true
			rep := Doctor(opts)
			c, _ := checkByName(rep, "capability-scope")
			if c.OK || !c.Fatal || !strings.Contains(c.Detail, tc.wantDetail) {
				t.Fatalf("capability-scope = %+v, want fail %q", c, tc.wantDetail)
			}
			if rep.OK {
				t.Fatalf("failed capability scope left report ok=true: %+v", rep)
			}
		})
	}
}

func TestDoctorCheckoutHeadContentVerification(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	t.Run("empty repo fails checkout check", func(t *testing.T) {
		dir := t.TempDir()
		runGit(t, dir, "init", "-q")
		opts := doctorFor(fullEnv(time.Now()), []string{HelperName, LeaseName}, []string{"!cred-git-helper"})
		opts.CheckoutDir = dir
		rep := Doctor(opts)
		c, ok := checkByName(rep, "checkout")
		if !ok || c.OK || !c.Fatal {
			t.Fatalf("empty checkout = %+v (present=%v), want failed fatal", c, ok)
		}
		if !strings.Contains(c.Detail, "HEAD has no commit") {
			t.Fatalf("detail = %q", c.Detail)
		}
		if rep.OK {
			t.Fatal("empty checkout left doctor ok=true")
		}
	})
	t.Run("missing .git fails checkout check", func(t *testing.T) {
		dir := t.TempDir()
		opts := doctorFor(fullEnv(time.Now()), []string{HelperName, LeaseName}, []string{"!cred-git-helper"})
		opts.CheckoutDir = dir
		rep := Doctor(opts)
		c, _ := checkByName(rep, "checkout")
		if c.OK || !c.Fatal || !strings.Contains(c.Detail, ".git missing") {
			t.Fatalf("missing checkout = %+v", c)
		}
	})
	t.Run("committed checkout passes", func(t *testing.T) {
		dir := t.TempDir()
		runGit(t, dir, "init", "-q")
		runGit(t, dir, "-c", "user.email=a@b.invalid", "-c", "user.name=t", "commit", "--allow-empty", "-m", "init", "-q")
		opts := doctorFor(fullEnv(time.Now()), []string{HelperName, LeaseName}, []string{"!cred-git-helper"})
		opts.CheckoutDir = dir
		rep := Doctor(opts)
		c, _ := checkByName(rep, "checkout")
		if !c.OK || !strings.Contains(c.Detail, "HEAD resolves to a commit") {
			t.Fatalf("valid checkout = %+v", c)
		}
		if !rep.OK || !rep.Ready {
			t.Fatalf("valid checkout not ready: %+v", rep)
		}
	})
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "HOME="+t.TempDir())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// An unreadable ~/.gitconfig (directory/broken permissions) makes git exit 1
// with stderr warnings. That must not be reported as "credential.helper
// unset"; it is an unreadable config and fails closed when the lane requires
// the capability contract. It must also stay a single flattened line.
func TestDoctorUnreadableGitconfigAndNoEnvFailClosed(t *testing.T) {
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, ".gitconfig"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	opts := DoctorOptions{
		Version: "31f1eb0", RequireCapability: true, SkipBroker: true,
		Getenv:   fakeEnv(map[string]string{}),
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
		Stat:     okStat,
		CheckoutProbe: func(string) (bool, string) {
			return true, "checkout HEAD resolves to a commit"
		},
	}
	rep := Doctor(opts)
	if rep.OK {
		t.Fatalf("no-env unreadable-gitconfig lane reported ok=true: %+v", rep)
	}
	gc, _ := checkByName(rep, "gitconfig")
	if gc.OK || !gc.Fatal {
		t.Fatalf("gitconfig = %+v, want failed fatal", gc)
	}
	if !strings.Contains(gc.Detail, "git config unreadable") {
		t.Fatalf("gitconfig detail = %q, want unreadable", gc.Detail)
	}
	if strings.Contains(gc.Detail, "credential.helper unset") {
		t.Fatalf("unreadable gitconfig was mislabeled as unset: %q", gc.Detail)
	}
	if strings.Contains(gc.Detail, "\n") {
		t.Fatalf("gitconfig detail is not one line: %q", gc.Detail)
	}
	for _, name := range []string{"env", "broker-remote"} {
		c, _ := checkByName(rep, name)
		if c.OK {
			t.Fatalf("%s = %+v, want failed", name, c)
		}
	}
	br, _ := checkByName(rep, "broker-remote")
	if !strings.Contains(br.Detail, "cannot verify capability scope") {
		t.Fatalf("broker-remote detail = %q", br.Detail)
	}
}

func TestGitConfigValueUnreadableWarningFails(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, ".gitconfig"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	vals, err := gitConfigValue(DoctorOptions{}, "credential.helper")
	if err == nil {
		t.Fatalf("unreadable gitconfig treated as unset: vals=%v", vals)
	}
	detail := err.Error()
	if !strings.Contains(detail, "Is a directory") && !strings.Contains(detail, "unable to access") {
		t.Fatalf("error does not carry git's warning: %q", detail)
	}
	if strings.Contains(detail, "\n") {
		t.Fatalf("error is not flattened to one line: %q", detail)
	}
}
