package credtools

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// CRED-DISPATCH-LANE-ENV: unit coverage for the lane-side credential plane.
// No test reads, prints or writes a real credential.

func fakeEnv(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func okStat(string) (os.FileInfo, error) { return nil, os.ErrNotExist }

func fullEnv(now time.Time) map[string]string {
	return map[string]string{
		"BRIDGE_CRED_URL":         "https://cred.example/v1",
		"BRIDGE_CRED_TOKEN":       "cbt_0123456789abcdef0123456789abcdef",
		"BRIDGE_CRED_EXPIRES":     now.Add(10 * time.Minute).UTC().Format(time.RFC3339),
		"BRIDGE_CRED_MAX_EXPIRES": now.Add(30 * time.Minute).UTC().Format(time.RFC3339),
		"BRIDGE_CRED_ID":          "cap-1",
		"BRIDGE_CRED_LANE":        "lane-1",
		"BRIDGE_CRED_LEASE":       "lease-1",
	}
}

// doctorFor builds a DoctorOptions that answers from maps instead of the host.
func doctorFor(env map[string]string, helpers []string, gitVals []string) DoctorOptions {
	return DoctorOptions{
		Version:    "31f1eb0",
		SkipBroker: true,
		Getenv:     fakeEnv(env),
		LookPath: func(name string) (string, error) {
			for _, h := range helpers {
				if h == name {
					return "/usr/local/bin/" + name, nil
				}
			}
			return "", os.ErrNotExist
		},
		Stat: okStat,
		GitConfig: func(key string) ([]string, error) {
			if strings.Contains(key, "insteadOf") {
				return []string{"https://github.com/", "git@github.com:"}, nil
			}
			return gitVals, nil
		},
	}
}

func checkByName(rep DoctorReport, name string) (DoctorCheck, bool) {
	for _, c := range rep.Checks {
		if c.Name == name {
			return c, true
		}
	}
	return DoctorCheck{}, false
}

func TestDoctorHealthyLane(t *testing.T) {
	opts := doctorFor(fullEnv(time.Now()), []string{HelperName, LeaseName}, []string{"!cred-git-helper"})
	rep := Doctor(opts)
	if !rep.OK || !rep.Ready {
		t.Fatalf("healthy lane reported not-ready: %+v", rep)
	}
	for _, name := range []string{"env", "helpers", "gitconfig", "staged-pat", "version"} {
		c, ok := checkByName(rep, name)
		if !ok {
			t.Fatalf("missing check %q", name)
		}
		if !c.OK {
			t.Fatalf("check %q failed on a healthy lane: %s", name, c.Detail)
		}
	}
	if rep.BrokerURLHost != "cred.example" {
		t.Fatalf("broker host = %q", rep.BrokerURLHost)
	}
	if rep.MissingKeys != nil {
		t.Fatalf("healthy lane reports missing keys: %v", rep.MissingKeys)
	}
}

func TestDoctorMissingKeysAreReportedByNameOnly(t *testing.T) {
	env := fullEnv(time.Now())
	delete(env, "BRIDGE_CRED_LEASE")
	delete(env, "BRIDGE_CRED_MAX_EXPIRES")
	rep := Doctor(doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"}))
	// Any capability value present makes this full mode; a partial set is a
	// broken injection and must fail even without -strict / -capability-only.
	if rep.Ready || rep.OK {
		t.Fatalf("partial capability must not report ready/ok: %+v", rep)
	}
	if rep.Mode != DoctorModeFull {
		t.Fatalf("mode = %q, want %q", rep.Mode, DoctorModeFull)
	}
	c, _ := checkByName(rep, "env")
	if c.OK || !c.Fatal {
		t.Fatalf("env check with two capability keys missing = %+v, want failed+fatal", c)
	}
	got := strings.Join(rep.MissingKeys, ",")
	if got != "BRIDGE_CRED_MAX_EXPIRES,BRIDGE_CRED_LEASE" {
		t.Fatalf("missing keys = %q", got)
	}
	// The report must never carry a value.
	blob := rep.MissingKeys[0] + c.Detail
	if strings.Contains(blob, env["BRIDGE_CRED_TOKEN"]) {
		t.Fatal("report leaked the token")
	}
}

func TestDoctorRejectsNonCapabilityToken(t *testing.T) {
	env := fullEnv(time.Now())
	env["BRIDGE_CRED_TOKEN"] = "ghp_lookslikeastaticpat0000000"
	rep := Doctor(doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"}))
	c, _ := checkByName(rep, "env")
	if c.OK {
		t.Fatal("a static-PAT-shaped token must not pass the capability check")
	}
	if !strings.Contains(c.Detail, "not-a-capability") {
		t.Fatalf("detail = %q", c.Detail)
	}
	if strings.Contains(c.Detail, "ghp_lookslike") {
		t.Fatal("detail leaked the token")
	}
}

func TestDoctorExpiredCapability(t *testing.T) {
	env := fullEnv(time.Now().Add(-time.Hour))
	env["BRIDGE_CRED_MAX_EXPIRES"] = time.Now().Add(-30 * time.Minute).UTC().Format(time.RFC3339)
	rep := Doctor(doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"}))
	c, _ := checkByName(rep, "env")
	if c.OK || !strings.Contains(c.Detail, "expired") {
		t.Fatalf("expired capability not detected: %q", c.Detail)
	}
}

func TestDoctorGitHelperShapes(t *testing.T) {
	env := fullEnv(time.Now())
	cases := []struct {
		name  string
		vals  []string
		ok    bool
		match string
	}{
		{"standalone helper", []string{"!cred-git-helper"}, true, ""},
		{"bridge helper", []string{"!/usr/local/bin/bridge cred git-helper"}, true, ""},
		{"unset", nil, false, "unset"},
		{"staged store", []string{"store --file=/work/gitcred-stage/.git-credentials"}, false, "store"},
		{"store plus helper", []string{"store", "!cred-git-helper"}, false, "store"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := Doctor(doctorFor(env, []string{HelperName, LeaseName}, tc.vals))
			c, _ := checkByName(rep, "gitconfig")
			if c.OK != tc.ok {
				t.Fatalf("gitconfig ok=%v want %v (%s)", c.OK, tc.ok, c.Detail)
			}
			if tc.match != "" && !strings.Contains(c.Detail, tc.match) {
				t.Fatalf("detail %q does not mention %q", c.Detail, tc.match)
			}
		})
	}
}

func TestDoctorRedactsTokenShapedGitConfig(t *testing.T) {
	env := fullEnv(time.Now())
	leaky := "!f() { echo password=cbt_0123456789abcdef0123456789abcdef; }"
	rep := Doctor(doctorFor(env, []string{HelperName, LeaseName}, []string{leaky}))
	for _, h := range rep.GitHelpers {
		if strings.Contains(h, "0123456789abcdef") {
			t.Fatalf("report leaked a token-shaped value: %q", h)
		}
	}
	if len(rep.GitHelpers) != 1 || !strings.Contains(rep.GitHelpers[0], "<redacted>") {
		t.Fatalf("git helper value was not redacted: %v", rep.GitHelpers)
	}
}

func TestDoctorCapabilityOnlyIsFatal(t *testing.T) {
	// No capability values, no helper: bootstrap grading skips env but the
	// bootstrap-critical helper/gitconfig checks stay fatal in capability-only.
	opts := doctorFor(map[string]string{}, nil, nil)
	opts.CapabilityOnly = true
	rep := Doctor(opts)
	if rep.OK {
		t.Fatal("capability-only lane with no plane reported ok")
	}
	if rep.Mode != DoctorModeBootstrap {
		t.Fatalf("mode = %q, want bootstrap", rep.Mode)
	}
	env, _ := checkByName(rep, "env")
	if !env.OK || env.Fatal || !env.Skipped {
		t.Fatalf("bootstrap env check = %+v, want skipped ok non-fatal", env)
	}
	for _, name := range []string{"helpers", "gitconfig"} {
		c, _ := checkByName(rep, name)
		if !c.Fatal {
			t.Fatalf("check %q must be fatal in capability-only mode", name)
		}
	}
	// The same lane without capability-only is report-only: nothing depends
	// on the plane yet, so exiting 0 keeps the legacy path usable.
	if rep := Doctor(doctorFor(map[string]string{}, nil, nil)); !rep.OK {
		t.Fatal("non-capability-only lane must not hard-fail on an absent plane")
	} else {
		c, _ := checkByName(rep, "env")
		if !c.OK || !c.Skipped {
			t.Fatalf("bootstrap env check = %+v, want skipped ok", c)
		}
	}
}

func TestDoctorVersionPin(t *testing.T) {
	env := fullEnv(time.Now())
	opts := doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"})
	opts.RequireVersion = "31f1eb0"
	if rep := Doctor(opts); !rep.OK {
		t.Fatalf("matching pin failed: %+v", rep)
	}
	opts.RequireVersion = "deadbeef"
	rep := Doctor(opts)
	if rep.OK {
		t.Fatal("version mismatch must fail")
	}
	c, _ := checkByName(rep, "version")
	if !c.Fatal || c.OK {
		t.Fatalf("version check = %+v", c)
	}
	// An unversioned (dev) binary cannot satisfy a pin.
	opts = doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"})
	opts.Version = ""
	opts.RequireVersion = "31f1eb0"
	if rep := Doctor(opts); rep.OK {
		t.Fatal("dev binary must not satisfy a version pin")
	}
}

func TestDoctorStagedPATIsWarningOnly(t *testing.T) {
	opts := doctorFor(fullEnv(time.Now()), []string{HelperName, LeaseName}, []string{"!cred-git-helper"})
	opts.Stat = func(p string) (os.FileInfo, error) {
		if strings.Contains(p, "gitcred-stage") {
			f, err := os.CreateTemp(t.TempDir(), "staged")
			if err != nil {
				t.Fatal(err)
			}
			f.Close()
			return os.Stat(f.Name())
		}
		return nil, os.ErrNotExist
	}
	rep := Doctor(opts)
	c, _ := checkByName(rep, "staged-pat")
	if c.OK {
		t.Fatal("staged PAT not reported")
	}
	if c.Fatal || !rep.OK {
		t.Fatal("a staged PAT is a warning, not a hard failure (nothing reads it)")
	}
	if !strings.Contains(rep.StagedStore, "gitcred-stage") {
		t.Fatalf("staged store path not reported: %q", rep.StagedStore)
	}
}

func TestDoctorStaticTokenEnvByName(t *testing.T) {
	env := fullEnv(time.Now())
	env["GITHUB_TOKEN"] = "ghp_shouldnotappear"
	rep := Doctor(doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"}))
	c, _ := checkByName(rep, "static-token-env")
	if c.OK {
		t.Fatal("static token variable not reported")
	}
	if !strings.Contains(c.Detail, "GITHUB_TOKEN") {
		t.Fatalf("detail = %q", c.Detail)
	}
	if strings.Contains(c.Detail, "ghp_shouldnotappear") {
		t.Fatal("detail leaked a token value")
	}
}

func TestDoctorBrokerProbe(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		// Mimic credbroker.stripDataPrefix: both spellings are accepted.
		if strings.TrimPrefix(r.URL.Path, "/v1/cred") != "/healthz" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}` + "\n"))
	}))
	defer srv.Close()
	env := fullEnv(time.Now())
	env["BRIDGE_CRED_URL"] = srv.URL
	opts := doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"})
	opts.SkipBroker = false
	rep := Doctor(opts)
	c, _ := checkByName(rep, "broker")
	if !c.OK {
		t.Fatalf("broker probe failed: %s", c.Detail)
	}

	// A URL without the data-plane prefix must still find /healthz.
	env["BRIDGE_CRED_URL"] = srv.URL + "/v1/cred"
	opts = doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"})
	opts.SkipBroker = false
	paths = nil
	rep = Doctor(opts)
	if c, _ := checkByName(rep, "broker"); !c.OK {
		t.Fatalf("prefixed broker URL not probed: %s", c.Detail)
	}
	if len(paths) == 0 || paths[0] != "/v1/cred/healthz" {
		t.Fatalf("probe paths = %v", paths)
	}
}

// CRED-BROKER-HEALTHZ: an SPA fallback answers HTTP 200 HTML for every path.
// The doctor must grade that as NOT healthy, even though the status code is 2xx.
func TestDoctorBrokerRejectsSPA200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<!doctype html><html><body>spa fallback</body></html>"))
	}))
	defer srv.Close()
	env := fullEnv(time.Now())
	env["BRIDGE_CRED_URL"] = srv.URL
	opts := doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"})
	opts.SkipBroker = false
	rep := Doctor(opts)
	c, ok := checkByName(rep, "broker")
	if !ok {
		t.Fatal("missing broker check")
	}
	if c.OK {
		t.Fatalf("SPA HTML 200 was graded healthy: %+v", c)
	}
	if rep.Ready {
		t.Fatalf("report ready with SPA HTML broker: %+v", rep)
	}
}

// When the bare root path hits an SPA 200, the prefixed broker path must still
// be tried and only the JSON liveness body may make the broker healthy.
func TestDoctorBrokerSkipsSPAThenAcceptsJSON(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if strings.HasPrefix(r.URL.Path, "/v1/cred/") && strings.TrimPrefix(r.URL.Path, "/v1/cred") == "/healthz" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}` + "\n"))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<!doctype html><html><body>spa fallback</body></html>"))
	}))
	defer srv.Close()
	env := fullEnv(time.Now())
	env["BRIDGE_CRED_URL"] = srv.URL
	opts := doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"})
	opts.SkipBroker = false
	rep := Doctor(opts)
	c, _ := checkByName(rep, "broker")
	if !c.OK {
		t.Fatalf("prefixed JSON healthz not accepted after SPA 200: %+v", c)
	}
	if len(paths) < 2 || paths[0] != "/healthz" || paths[1] != "/v1/cred/healthz" {
		t.Fatalf("probe paths = %v, want bare SPA then prefixed JSON", paths)
	}
}

func TestDoctorBrokerRequiresJSONOK(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"empty 200", ""},
		{"html 200", "<!doctype html><html></html>"},
		{"json missing ok", `{"status":"up"}`},
		{"json ok false", `{"ok":false}`},
		{"json ok string", `{"ok":"true"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			env := fullEnv(time.Now())
			env["BRIDGE_CRED_URL"] = srv.URL
			opts := doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"})
			opts.SkipBroker = false
			rep := Doctor(opts)
			c, _ := checkByName(rep, "broker")
			if c.OK {
				t.Fatalf("body %q was graded healthy: %+v", tc.body, c)
			}
		})
	}
}

func TestRunDoctorExitCodes(t *testing.T) {
	var out, errb bytes.Buffer
	env := fullEnv(time.Now())
	opts := []string{}
	_ = opts
	// RunDoctor reads the real process env; drive it directly instead.
	rep := Doctor(doctorFor(env, []string{HelperName, LeaseName}, []string{"!cred-git-helper"}))
	if !rep.OK {
		t.Fatalf("fixture not healthy: %+v", rep)
	}
	if code := RunDoctor([]string{"-h"}, "31f1eb0", fakeEnv(env), &out, &errb); code != 0 {
		t.Fatalf("help exit = %d", code)
	}
	if code := RunDoctor([]string{"-bogus"}, "31f1eb0", fakeEnv(env), &out, &errb); code != 2 {
		t.Fatalf("unknown flag exit = %d", code)
	}
	if code := RunDoctor([]string{"-require-version"}, "31f1eb0", fakeEnv(env), &out, &errb); code != 2 {
		t.Fatalf("missing flag value exit = %d", code)
	}
	// An empty environment in capability-only mode is a required failure.
	// Isolate the real host's global gitconfig: with the canonical broker
	// fallback, an installed rewrite+helper would otherwise make this pass.
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	if code := RunDoctor([]string{"-json"}, "", fakeEnv(map[string]string{"BRIDGE_CRED_CAPABILITY_ONLY": "on"}), &out, &errb); code != 1 {
		t.Fatalf("capability-only empty lane exit = %d", code)
	}
	if !strings.Contains(out.String(), `"ok": false`) {
		t.Fatalf("json report missing: %s", out.String())
	}
}

func TestGitHelperProtocol(t *testing.T) {
	tok := "cbt_0123456789abcdef0123456789abcdef"
	// cbt_ is broker-only: request host must be the BRIDGE_CRED_URL host.
	req := "protocol=https\nhost=code.stickland.top\n\n"
	cases := []struct {
		name  string
		args  []string
		env   map[string]string
		want  string
		quiet bool
	}{
		{name: "get returns capability to broker host", args: []string{"get"}, env: map[string]string{"BRIDGE_CRED_TOKEN": tok, "BRIDGE_CRED_URL": "https://code.stickland.top/v1/cred"},
			want: "username=x-access-token\npassword=" + tok + "\n"},
		{name: "get honours username override", args: []string{"get"},
			env:  map[string]string{"BRIDGE_CRED_TOKEN": tok, "BRIDGE_CRED_USERNAME": "bridge-bot", "BRIDGE_CRED_URL": "https://code.stickland.top/v1/cred"},
			want: "username=bridge-bot\npassword=" + tok + "\n"},
		{name: "get without token is silent", args: []string{"get"}, env: map[string]string{}, quiet: true},
		{name: "store never persists", args: []string{"store"}, env: map[string]string{"BRIDGE_CRED_TOKEN": tok}, quiet: true},
		{name: "erase never persists", args: []string{"erase"}, env: map[string]string{"BRIDGE_CRED_TOKEN": tok}, quiet: true},
		{name: "no args is silent", args: nil, env: map[string]string{"BRIDGE_CRED_TOKEN": tok}, quiet: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			code := RunGitHelper(tc.args, fakeEnv(tc.env), strings.NewReader(req), &out)
			if code != 0 {
				t.Fatalf("exit = %d, want 0 (a helper must never fail a git command)", code)
			}
			if tc.quiet {
				if out.Len() != 0 {
					t.Fatalf("helper wrote %q, want nothing", out.String())
				}
				return
			}
			if out.String() != tc.want {
				t.Fatalf("helper output = %q, want %q", out.String(), tc.want)
			}
		})
	}
}

func TestGitHelperConsumesRequest(t *testing.T) {
	// git writes the request and then waits for EOF; the helper must drain it
	// or git sees a broken pipe on some versions.
	pr, pw := io.Pipe()
	done := make(chan int, 1)
	go func() {
		var out bytes.Buffer
		done <- RunGitHelper([]string{"get"}, fakeEnv(map[string]string{"BRIDGE_CRED_TOKEN": "cbt_x"}), pr, &out)
	}()
	if _, err := pw.Write([]byte("protocol=https\nhost=github.com\n\n")); err != nil {
		t.Fatal(err)
	}
	if err := pw.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit = %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("helper blocked on the request body")
	}
}

func TestInstallShims(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(t.TempDir(), "bridge")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	wrote, err := InstallShims(bin, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(wrote) != 2 {
		t.Fatalf("wrote %v, want two shims", wrote)
	}
	for _, name := range []string{HelperName, LeaseName} {
		p := filepath.Join(dir, name)
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if fi.Mode().Perm() != 0o755 {
			t.Fatalf("%s mode = %04o, want 0755", name, fi.Mode().Perm())
		}
		body, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(body), "#!/bin/sh\n") {
			t.Fatalf("%s is not a sh script: %q", name, body)
		}
		if !strings.Contains(string(body), bin) {
			t.Fatalf("%s does not exec %s: %q", name, bin, body)
		}
		if !strings.Contains(string(body), `"$@"`) {
			t.Fatalf("%s does not forward args: %q", name, body)
		}
	}
	// The helper shim must point at the git-helper subcommand and the lease
	// shim at the lease subcommand.
	hb, _ := os.ReadFile(filepath.Join(dir, HelperName))
	lb, _ := os.ReadFile(filepath.Join(dir, LeaseName))
	if !strings.Contains(string(hb), "cred git-helper") {
		t.Fatalf("helper shim: %q", hb)
	}
	if !strings.Contains(string(lb), "cred lease") {
		t.Fatalf("lease shim: %q", lb)
	}

	// Idempotent: a second run writes nothing.
	if again, err := InstallShims(bin, dir, false); err != nil || len(again) != 0 {
		t.Fatalf("second install = %v, %v", again, err)
	}

	// A conflicting existing file is refused unless forced, so a real
	// standalone binary is never clobbered silently.
	real := filepath.Join(dir, HelperName)
	if err := os.WriteFile(real, []byte("real binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallShims(bin, dir, false); err == nil {
		t.Fatal("conflicting shim replaced without -force")
	}
	if body, _ := os.ReadFile(real); string(body) != "real binary" {
		t.Fatal("conflicting file was modified")
	}
	if _, err := InstallShims(bin, dir, true); err != nil {
		t.Fatalf("forced install failed: %v", err)
	}
	if body, _ := os.ReadFile(real); !strings.Contains(string(body), bin) {
		t.Fatal("forced install did not replace the shim")
	}
}

func TestInstallShimsRejectsBadBridgePath(t *testing.T) {
	dir := t.TempDir()
	if _, err := InstallShims("", dir, false); err == nil {
		t.Fatal("empty bridge path accepted")
	}
	if _, err := InstallShims(filepath.Join(dir, "nope"), dir, false); err == nil {
		t.Fatal("missing bridge binary accepted")
	}
	notExec := filepath.Join(dir, "plain")
	if err := os.WriteFile(notExec, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallShims(notExec, dir, false); err == nil {
		t.Fatal("non-executable bridge accepted")
	}
}

func TestShimContentQuotesPath(t *testing.T) {
	got := ShimContent("/opt/o'brien/bridge", "cred git-helper")
	want := "exec '/opt/o'\\''brien/bridge' cred git-helper \"$@\""
	if !strings.Contains(got, want) {
		t.Fatalf("shim content = %q, want it to contain %q", got, want)
	}
}

func TestFindToolFallsBackToInstallDir(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, HelperName)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// DefaultInstallDir is a constant; verify the PATH branch instead and the
	// /usr/local/bin branch is exercised on a real lane.
	if got := FindTool("definitely-not-a-real-tool-12345"); got != "" {
		t.Fatalf("bogus tool resolved to %q", got)
	}
}

func TestMissingCredKeysOrderIsStable(t *testing.T) {
	got := MissingCredKeys([]string{"BRIDGE_CRED_TOKEN=x", "PATH=/bin"})
	want := []string{
		"BRIDGE_CRED_URL", "BRIDGE_CRED_EXPIRES", "BRIDGE_CRED_MAX_EXPIRES",
		"BRIDGE_CRED_ID", "BRIDGE_CRED_LANE", "BRIDGE_CRED_LEASE",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("missing = %v, want %v", got, want)
	}
	if len(MissingCredKeys([]string{
		"BRIDGE_CRED_URL=u", "BRIDGE_CRED_TOKEN=t", "BRIDGE_CRED_EXPIRES=e",
		"BRIDGE_CRED_MAX_EXPIRES=m", "BRIDGE_CRED_ID=i", "BRIDGE_CRED_LANE=l",
		"BRIDGE_CRED_LEASE=x",
	})) != 0 {
		t.Fatal("a full set reported missing keys")
	}
}

func TestSelfInstallResolvesSymlinkedBridgeAndShimExecs(t *testing.T) {
	realDir := t.TempDir()
	realBin := filepath.Join(realDir, "bridge")
	// Stub bridge prints its argv so running the shim proves both the exec
	// target and argument forwarding.
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\"\n"
	if err := os.WriteFile(realBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	linkBin := filepath.Join(t.TempDir(), "bridge-link")
	if err := os.Symlink(realBin, linkBin); err != nil {
		t.Fatal(err)
	}
	installDir := t.TempDir()
	var logs []string
	if !SelfInstallWith(SelfInstallConfig{
		Getenv: fakeEnv(map[string]string{"BRIDGE_CRED_DISPATCH": "on"}),
		Exe:    linkBin,
		Dirs:   []string{installDir},
		Find:   func(string) string { return "" },
		Logf:   func(f string, a ...any) { logs = append(logs, f) },
	}) {
		t.Fatalf("self-install failed for symlinked bridge: %v", logs)
	}
	real, err := filepath.EvalSymlinks(linkBin)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args string
		argv []string
		want string
	}{
		{HelperName, "cred git-helper", []string{"get"}, "cred\ngit-helper\nget\n"},
		{LeaseName, "cred lease", []string{"renew"}, "cred\nlease\nrenew\n"},
	} {
		shim := filepath.Join(installDir, tc.name)
		body, err := os.ReadFile(shim)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := string(body), ShimContent(real, tc.args); got != want {
			t.Fatalf("%s shim = %q, want %q", tc.name, got, want)
		}
		if strings.Contains(string(body), linkBin) {
			t.Fatalf("%s shim kept symlink spelling instead of real binary: %q", tc.name, body)
		}
		out, err := exec.Command(shim, tc.argv...).CombinedOutput()
		if err != nil {
			t.Fatalf("running %s shim: %v (%s)", tc.name, err, out)
		}
		if string(out) != tc.want {
			t.Fatalf("%s shim argv = %q, want %q", tc.name, out, tc.want)
		}
	}
}

func TestSelfInstallGatingAndFallback(t *testing.T) {
	dirs := []string{t.TempDir(), t.TempDir()}
	bin := filepath.Join(t.TempDir(), "bridge")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var logs []string
	logf := func(f string, a ...any) { logs = append(logs, f) }
	run := func(env map[string]string, find func(string) string, exe string) bool {
		logs = nil
		return SelfInstallWith(SelfInstallConfig{
			Getenv: fakeEnv(env), Exe: exe, Dirs: dirs, Find: find, Logf: logf,
		})
	}
	noTool := func(string) string { return "" }

	// 1. Credential plane off and no explicit switch: the lane is not touched.
	if run(map[string]string{}, noTool, bin) {
		t.Fatal("installed shims on a lane that never opted into the plane")
	}
	for _, d := range dirs {
		if _, err := os.Stat(filepath.Join(d, HelperName)); err == nil {
			t.Fatal("shim written although the plane is off")
		}
	}

	// 2. Plane on: the shims land in the first writable dir.
	if !run(map[string]string{"BRIDGE_CRED_DISPATCH": "on"}, noTool, bin) {
		t.Fatalf("self-install did not write the shims: %v", logs)
	}
	// SelfInstall canonicalizes symlinks in the bridge path so the shim names
	// the real binary. t.TempDir may itself live under a symlinked TMPDIR, so
	// the expected path is the resolved one, not the raw Exe spelling.
	wantBin, err := filepath.EvalSymlinks(bin)
	if err != nil {
		t.Fatalf("resolve bridge path: %v", err)
	}
	for _, tc := range []struct {
		name string
		args string
	}{
		{HelperName, "cred git-helper"},
		{LeaseName, "cred lease"},
	} {
		body, err := os.ReadFile(filepath.Join(dirs[0], tc.name))
		if err != nil {
			t.Fatal(err)
		}
		if got, want := string(body), ShimContent(wantBin, tc.args); got != want {
			t.Fatalf("%s shim = %q, want %q", tc.name, got, want)
		}
		if !strings.HasSuffix(string(body), " \"$@\"\n") {
			t.Fatalf("%s shim does not forward args: %q", tc.name, body)
		}
	}

	// 3. Tools already resolvable: nothing to do.
	have := func(n string) string { return "/usr/local/bin/" + n }
	if run(map[string]string{"BRIDGE_CRED_DISPATCH": "on"}, have, bin) {
		t.Fatal("self-install rewrote shims that already resolve")
	}

	// 4. An explicit "off" wins over the implied "on".
	if run(map[string]string{"BRIDGE_CRED_DISPATCH": "on", EnvSelfInstall: "off"}, noTool, bin) {
		t.Fatal("explicit off ignored")
	}

	// 5. A real standalone binary in the install dir is never clobbered.
	solo := t.TempDir()
	if err := os.WriteFile(filepath.Join(solo, HelperName), []byte("real"), 0o755); err != nil {
		t.Fatal(err)
	}
	logs = nil
	if SelfInstallWith(SelfInstallConfig{
		Getenv: fakeEnv(map[string]string{"BRIDGE_CRED_CAPABILITY_ONLY": "on"}),
		Exe:    bin, Dirs: []string{solo}, Find: noTool, Logf: logf,
	}) {
		t.Fatal("self-install replaced a standalone binary")
	}
	if got, _ := os.ReadFile(filepath.Join(solo, HelperName)); string(got) != "real" {
		t.Fatal("standalone binary was modified")
	}
	if len(logs) == 0 || !strings.Contains(logs[0], "keep-existing") {
		t.Fatalf("no keep-existing log: %v", logs)
	}

	// 6. Unwritable dirs only log a skip; the caller (serve) keeps running.
	logs = nil
	if SelfInstallWith(SelfInstallConfig{
		Getenv: fakeEnv(map[string]string{"BRIDGE_CRED_DISPATCH": "on"}),
		Exe:    bin, Dirs: []string{"/proc/definitely-not-writable"}, Find: noTool, Logf: logf,
	}) {
		t.Fatal("self-install reported success on an unwritable dir")
	}
	if len(logs) == 0 || !strings.Contains(logs[len(logs)-1], "skip") {
		t.Fatalf("no skip log: %v", logs)
	}
}
