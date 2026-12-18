package credtools

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// CRED-HELPER-CBT-2248: cbt_ reaches only the broker; GitHub remotes rewrite
// to broker form; everything else gets silence. Fake token shapes only.

const (
	fakeCBT    = "cbt_0123456789abcdef0123456789abcdef"
	fakeBroker = "https://code.stickland.top/v1/cred"
	fakePrefix = "https://code.stickland.top/v1/cred/v1/git/git/github/"
)

func runHelper(t *testing.T, env map[string]string, req string) string {
	t.Helper()
	var out bytes.Buffer
	if code := RunGitHelper([]string{"get"}, fakeEnv(env), strings.NewReader(req), &out); code != 0 {
		t.Fatalf("helper exit = %d, want 0", code)
	}
	return out.String()
}

func TestBrokerGitRemoteForms(t *testing.T) {
	cases := []struct{ name, broker, remote, want string }{
		{"https", fakeBroker, "https://github.com/stickland1101/bridge.git", fakePrefix + "stickland1101/bridge.git"},
		{"https no .git", fakeBroker, "https://github.com/stickland1101/bridge", fakePrefix + "stickland1101/bridge.git"},
		{"http", fakeBroker, "http://github.com/stickland1101/bridge.git", fakePrefix + "stickland1101/bridge.git"},
		{"scp ssh", fakeBroker, "git@github.com:stickland1101/bridge.git", fakePrefix + "stickland1101/bridge.git"},
		{"ssh url", fakeBroker, "ssh://git@github.com/stickland1101/bridge.git", fakePrefix + "stickland1101/bridge.git"},
		{"bare host", fakeBroker, "github.com/stickland1101/bridge.git", fakePrefix + "stickland1101/bridge.git"},
		{"trailing slash", fakeBroker, "https://github.com/stickland1101/bridge.git/", fakePrefix + "stickland1101/bridge.git"},
		{"broker trailing slash", fakeBroker + "/", "https://github.com/a/b.git", fakePrefix + "a/b.git"},
		{"broker bare host", "https://code.stickland.top", "https://github.com/a/b.git", "https://code.stickland.top/v1/git/git/github/a/b.git"},
		{"broker with port", "http://127.0.0.1:18996/v1/cred", "https://github.com/a/b.git", "http://127.0.0.1:18996/v1/cred/v1/git/git/github/a/b.git"},
		{"already broker idempotent", fakeBroker, fakePrefix + "a/b.git", fakePrefix + "a/b.git"},
		{"broker url already /v1/git", fakePrefix, "https://github.com/a/b.git", fakePrefix + "a/b.git"},
		{"reject other host", fakeBroker, "https://gitlab.com/a/b.git", ""},
		{"reject lookalike", fakeBroker, "https://github.com.evil.example/a/b.git", ""},
		{"reject embedded creds", fakeBroker, "https://user:pass@github.com/a/b.git", ""},
		{"reject extra segment", fakeBroker, "https://github.com/a/b/issues", ""},
		{"reject missing repo", fakeBroker, "https://github.com/a", ""},
		{"reject query", fakeBroker, "https://github.com/a/b.git?x=1", ""},
		{"reject dotdot", fakeBroker, "https://github.com/../b.git", ""},
		{"reject empty", fakeBroker, "", ""},
		{"reject bad broker", "not a url", "https://github.com/a/b.git", ""},
		{"reject broker userinfo", "https://user@code.stickland.top/v1/cred", "https://github.com/a/b.git", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := BrokerGitRemote(tc.broker, tc.remote)
			if tc.want == "" {
				if ok || got != "" {
					t.Fatalf("= %q,%v want reject", got, ok)
				}
				return
			}
			if !ok || got != tc.want {
				t.Fatalf("= %q,%v want %q,true", got, ok, tc.want)
			}
		})
	}
	if got, ok := BrokerRemotePrefix(fakeBroker); !ok || got != fakePrefix {
		t.Fatalf("prefix = %q,%v want %q,true", got, ok, fakePrefix)
	}
}

func TestCapabilityTokenNeverSentToGitHubOrOtherHosts(t *testing.T) {
	env := map[string]string{"BRIDGE_CRED_TOKEN": fakeCBT, "BRIDGE_CRED_URL": fakeBroker}
	denied := []string{
		"protocol=https\nhost=github.com\npath=stickland1101/bridge.git\n\n",
		"protocol=https\nhost=api.github.com\n\n",
		"protocol=https\nhost=github.com.evil.example\n\n",
		"protocol=https\nhost=example.com\n\n",
		"protocol=https\nhost=code.stickland.top.evil.example\n\n",
		"protocol=https\n\n",
		"protocol=ssh\nhost=code.stickland.top\n\n",
		"protocol=https\nhost=code.stickland.top:8443\n\n",
	}
	for _, req := range denied {
		if out := runHelper(t, env, req); out != "" {
			t.Fatalf("leaked credential for %q: %q", req, out)
		}
	}
	allowed := []string{
		"protocol=https\nhost=code.stickland.top\n\n",
		"protocol=https\nhost=code.stickland.top:443\n\n",
		"protocol=https\nhost=CODE.Stickland.TOP\n\n",
		"url=https://code.stickland.top/v1/cred/v1/git/git/github/a/b.git\n\n",
	}
	for _, req := range allowed {
		if out := runHelper(t, env, req); out != "username=x-access-token\npassword="+fakeCBT+"\n" {
			t.Fatalf("broker request %q got %q", req, out)
		}
	}
	// Broker on a non-default port: bare host (implicit 443) is a different
	// origin and must be denied; the explicit broker port is allowed.
	portEnv := map[string]string{"BRIDGE_CRED_TOKEN": fakeCBT, "BRIDGE_CRED_URL": "https://code.stickland.top:8443/v1/cred"}
	if out := runHelper(t, portEnv, "protocol=https\nhost=code.stickland.top\n\n"); out != "" {
		t.Fatalf("implicit-443 request leaked to :8443 broker token: %q", out)
	}
	if out := runHelper(t, portEnv, "protocol=https\nhost=code.stickland.top:8443\n\n"); out == "" {
		t.Fatal("explicit broker port refused")
	}
	// No usable broker URL: capability token fails closed for any host.
	for _, e := range []map[string]string{
		{"BRIDGE_CRED_TOKEN": fakeCBT},
		{"BRIDGE_CRED_TOKEN": fakeCBT, "BRIDGE_CRED_URL": ":::nope"},
	} {
		for _, req := range []string{"protocol=https\nhost=github.com\n\n", "protocol=https\nhost=code.stickland.top\n\n"} {
			if out := runHelper(t, e, req); out != "" {
				t.Fatalf("fail-closed leak: %q", out)
			}
		}
	}
}

func TestLegacyDirectTokenCompatibility(t *testing.T) {
	legacy := "ghp_fakelegacy0000000000000000000000"
	env := map[string]string{"BRIDGE_CRED_TOKEN": legacy}
	if out := runHelper(t, env, "protocol=https\nhost=github.com\n\n"); out != "username=x-access-token\npassword="+legacy+"\n" {
		t.Fatalf("legacy direct token broken: %q", out)
	}
	envURL := map[string]string{"BRIDGE_CRED_TOKEN": legacy, "BRIDGE_CRED_URL": fakeBroker}
	if out := runHelper(t, envURL, "protocol=https\nhost=github.com\n\n"); out != "" {
		t.Fatalf("capability-plane lane leaked to github.com: %q", out)
	}
	if out := runHelper(t, envURL, "protocol=https\nhost=code.stickland.top\n\n"); out == "" {
		t.Fatal("capability-plane lane refused broker host")
	}
}

func TestInstallBrokerRemoteRewrite(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	path := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(path, []byte("[credential]\n\thelper = !cred-git-helper\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := InstallBrokerRemoteRewrite(path, fakeBroker); err != nil {
		t.Fatal(err)
	}
	key := "url." + fakePrefix + ".insteadOf"
	get := func() []string {
		out, err := exec.Command("git", "config", "--file", path, "--get-all", key).Output()
		if err != nil {
			return nil
		}
		return strings.Fields(string(out))
	}
	if vals := get(); len(vals) != 2 || vals[0] != "https://github.com/" || vals[1] != "git@github.com:" {
		t.Fatalf("insteadOf = %v", vals)
	}
	if err := InstallBrokerRemoteRewrite(path, fakeBroker); err != nil {
		t.Fatal(err)
	}
	if vals := get(); len(vals) != 2 {
		t.Fatalf("re-run not idempotent: %v", vals)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "cbt_") {
		t.Fatal("gitconfig contains a capability token")
	}
	if err := InstallBrokerRemoteRewrite(path, "not a url"); err == nil {
		t.Fatal("invalid broker URL should error")
	}
}

// A fresh process in an initially missing HOME must see the persisted rules
// without GIT_CONFIG_GLOBAL or per-command Git configuration.
func TestInstallBrokerRemoteRewriteCleanHome(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	root := t.TempDir()
	home := filepath.Join(root, "home")
	path := filepath.Join(home, ".gitconfig")
	for range 2 {
		if err := InstallBrokerRemoteRewrite(path, fakeBroker); err != nil {
			t.Fatal(err)
		}
	}
	if runtime.GOOS != "windows" {
		for p, want := range map[string]os.FileMode{home: 0o700, path: 0o600} {
			fi, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm() != want {
				t.Fatalf("mode of %s = %o, want %o", p, fi.Mode().Perm(), want)
			}
		}
	}
	env := []string{"HOME=" + home, "USERPROFILE=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "GIT_CONFIG_NOSYSTEM=1"}
	for _, v := range os.Environ() {
		k, _, _ := strings.Cut(strings.ToUpper(v), "=")
		if k == "PATH" || k == "SYSTEMROOT" {
			env = append(env, v)
		}
	}
	const suffix = "org/repo.git"
	const cnbPrefix = fakeBroker + "/v1/git/git/cnb/"
	for remote, want := range map[string]string{
		"https://github.com/" + suffix: fakePrefix + suffix,
		"git@github.com:" + suffix:     fakePrefix + suffix,
		"https://cnb.cool/" + suffix:   cnbPrefix + suffix,
		"git@cnb.cool:" + suffix:       cnbPrefix + suffix,
	} {
		cmd := exec.Command("git", "ls-remote", "--get-url", remote)
		cmd.Env, cmd.Dir = env, root
		if out, err := cmd.Output(); err != nil || strings.TrimSpace(string(out)) != want {
			t.Fatalf("persisted expansion for %s did not match the broker: %v", remote, err)
		}
	}
}

func TestInstallBrokerRemoteRewriteFailsOnConflictingExpansion(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	p := filepath.Join(t.TempDir(), ".gitconfig")
	if err := os.WriteFile(p, []byte("[url \"https://other.example/\"]\n\tinsteadOf = https://github.com/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := InstallBrokerRemoteRewrite(p, fakeBroker); err == nil || !strings.Contains(err.Error(), "did not resolve") {
		t.Fatalf("conflicting expansion must not be reported successful: %v", err)
	}
}

func TestDoctorBrokerRemoteCheck(t *testing.T) {
	env := fullEnv(time.Now())
	opts := doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"})
	opts.CapabilityOnly = true
	rep := Doctor(opts)
	c, found := checkByName(rep, "broker-remote")
	if !found || !c.OK || !rep.Ready {
		t.Fatalf("installed rewrite should be ready: found=%v check=%+v ready=%v", found, c, rep.Ready)
	}
	opts2 := doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"})
	opts2.CapabilityOnly = true
	opts2.GitConfig = func(key string) ([]string, error) {
		if strings.Contains(key, "insteadOf") {
			return nil, nil
		}
		return []string{"!cred-git-helper"}, nil
	}
	rep2 := Doctor(opts2)
	c2, _ := checkByName(rep2, "broker-remote")
	if c2.OK || !c2.Fatal || rep2.OK || rep2.Ready {
		t.Fatalf("missing rewrite must fail capability-only doctor: %+v ok=%v ready=%v", c2, rep2.OK, rep2.Ready)
	}
}

// New-lease regression across the four gitconfig states the field hits:
// missing file, empty file, helper-only file, and an existing wrong target.
func TestInstallBrokerRemoteRewriteRepairsAllConfigStates(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	const broker = "https://code.stickland.top/v1/cred"
	const prefix = "https://code.stickland.top/v1/cred/v1/git/git/github/"
	const key = "url." + prefix + ".insteadOf"
	cases := []struct {
		name       string
		setup      func(t *testing.T, path string)
		wantHelper bool
	}{
		{"absent", func(t *testing.T, path string) {
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"empty", func(t *testing.T, path string) {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"helper-only", func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("[credential]\n\thelper = !cred-git-helper\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"wrong-target", func(t *testing.T, path string) {
			raw := "[credential]\n\thelper = !cred-git-helper\n[url \"" + prefix + "\"]\n\tinsteadOf = https://wrong.example/\n"
			if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, "home")
			path := filepath.Join(home, ".gitconfig")
			if err := os.MkdirAll(home, 0o700); err != nil {
				t.Fatal(err)
			}
			tc.setup(t, path)
			if err := InstallBrokerRemoteRewrite(path, broker); err != nil {
				t.Fatalf("install rewrite: %v", err)
			}
			out, err := exec.Command("git", "config", "--file", path, "--get-all", key).Output()
			if err != nil {
				t.Fatalf("git config get-all: %v", err)
			}
			got := strings.Fields(string(out))
			if len(got) != 2 || !((got[0] == "https://github.com/" && got[1] == "git@github.com:") || (got[0] == "git@github.com:" && got[1] == "https://github.com/")) {
				t.Fatalf("insteadOf values = %v, want https://github.com/ + git@github.com:", got)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantHelper && !strings.Contains(string(raw), "!cred-git-helper") {
				t.Fatalf("existing helper was lost: %s", raw)
			}
			if strings.Contains(string(raw), "cbt_") || strings.Contains(string(raw), "wrong.example") {
				t.Fatalf("unexpected stale/secret content: %s", raw)
			}
			if runtime.GOOS != "windows" {
				fi, err := os.Stat(path)
				if err != nil || fi.Mode().Perm() != 0o600 {
					t.Fatalf("gitconfig mode = %v err=%v, want 0600", fi, err)
				}
			}
			// A fresh Git process must expand both upstreams to the exact broker prefix.
			env := []string{"HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "GIT_CONFIG_NOSYSTEM=1", "GIT_DIR=" + os.DevNull}
			for _, v := range os.Environ() {
				k, _, _ := strings.Cut(strings.ToUpper(v), "=")
				if k == "PATH" || k == "SYSTEMROOT" {
					env = append(env, v)
				}
			}
			for remote, want := range map[string]string{
				"https://github.com/org/repo.git": prefix + "org/repo.git",
				"git@github.com:org/repo.git":     prefix + "org/repo.git",
			} {
				cmd := exec.Command("git", "ls-remote", "--get-url", remote)
				cmd.Dir, cmd.Env = root, env
				gotURL, err := cmd.Output()
				if err != nil || strings.TrimSpace(string(gotURL)) != want {
					t.Fatalf("fresh git expansion of %s = %q,%v want %q", remote, strings.TrimSpace(string(gotURL)), err, want)
				}
			}
		})
	}
}

func TestDoctorBrokerRemoteCheckDefaultsWithoutURL(t *testing.T) {
	var checkedKey string
	opts := doctorFor(map[string]string{}, []string{HelperName, LeaseName}, []string{"!cred-git-helper"})
	opts.GitConfig = func(key string) ([]string, error) {
		if strings.Contains(key, "insteadOf") {
			checkedKey = key
			return []string{"https://github.com/", "git@github.com:"}, nil
		}
		return []string{"!cred-git-helper"}, nil
	}
	rep := Doctor(opts)
	c, found := checkByName(rep, "broker-remote")
	if !found || !c.OK {
		t.Fatalf("no-URL broker-remote should check canonical default: found=%v check=%+v", found, c)
	}
	wantPrefix := DefaultBrokerURL + BrokerGitEntryPath
	if !strings.Contains(checkedKey, wantPrefix) {
		t.Fatalf("checked key=%q, want default broker prefix %q", checkedKey, wantPrefix)
	}
}

func TestDoctorBrokerRemoteFalseOKStates(t *testing.T) {
	for _, tc := range []struct {
		name string
		vals []string
		want string
	}{
		{"helper-present-but-insteadOf-missing", nil, "broker git remote rewrite missing"},
		{"wrong-target", []string{"https://wrong.example/"}, "broker git remote rewrite wrong target"},
		{"mixed-wrong-target", []string{"https://github.com/", "https://wrong.example/"}, "broker git remote rewrite wrong target"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := fullEnv(time.Now())
			opts := doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"})
			opts.GitConfig = func(key string) ([]string, error) {
				if strings.Contains(key, "insteadOf") {
					return tc.vals, nil
				}
				return []string{"!cred-git-helper"}, nil
			}
			rep := Doctor(opts)
			c, found := checkByName(rep, "broker-remote")
			if !found || c.OK || rep.Ready || !strings.Contains(c.Detail, tc.want) {
				t.Fatalf("false-ready: found=%v check=%+v ready=%v ok=%v", found, c, rep.Ready, rep.OK)
			}
			// Helper check itself is still healthy: only the rewrite check fails.
			gh, _ := checkByName(rep, "gitconfig")
			if !gh.OK {
				t.Fatalf("helper check unexpectedly failed: %+v", gh)
			}
			// Capability-only makes it fatal and exits non-OK.
			opts.CapabilityOnly = true
			repFatal := Doctor(opts)
			cf, _ := checkByName(repFatal, "broker-remote")
			if cf.OK || !cf.Fatal || repFatal.OK || repFatal.Ready {
				t.Fatalf("capability-only false-ready: check=%+v ok=%v ready=%v", cf, repFatal.OK, repFatal.Ready)
			}
		})
	}
}
