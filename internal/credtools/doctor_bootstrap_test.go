package credtools

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const doctorBootstrapTestBroker = "https://code.stickland.top/v1/cred"

// Unit coverage for the bootstrap/full grading split in Doctor. The live
// failure was refs/cred doctor: URL-only bootstrap was graded as a required
// 1/7 env failure. Partial capability must stay a hard failure.
func TestDoctorBootstrapGrading(t *testing.T) {
	helpers := []string{HelperName, LeaseName}
	helperVals := []string{"!cred-git-helper"}
	urlOnly := map[string]string{"BRIDGE_CRED_URL": "https://cred.example/v1"}

	t.Run("bootstrap skips env but verifies helper gitconfig rewrite", func(t *testing.T) {
		rep := Doctor(doctorFor(urlOnly, helpers, helperVals))
		if rep.Mode != DoctorModeBootstrap || !rep.OK || !rep.Ready {
			t.Fatalf("bootstrap report = mode:%q ok:%v ready:%v checks:%+v", rep.Mode, rep.OK, rep.Ready, rep.Checks)
		}
		env, _ := checkByName(rep, "env")
		if !env.OK || env.Fatal || !env.Skipped || !strings.Contains(env.Detail, "bootstrap: no capability yet") {
			t.Fatalf("env check = %+v", env)
		}
		if len(rep.MissingKeys) != 6 {
			t.Fatalf("bootstrap missing keys = %v, want six capability names", rep.MissingKeys)
		}
		for _, name := range []string{"helpers", "gitconfig", "broker-remote"} {
			c, _ := checkByName(rep, name)
			if !c.OK {
				t.Fatalf("bootstrap %s check failed: %+v", name, c)
			}
		}
	})

	t.Run("bootstrap broken rewrite fails rc non-zero", func(t *testing.T) {
		opts := doctorFor(urlOnly, helpers, helperVals)
		opts.GitConfig = func(key string) ([]string, error) {
			if strings.Contains(key, "insteadOf") {
				return []string{"https://wrong.example/"}, nil
			}
			return helperVals, nil
		}
		rep := Doctor(opts)
		if rep.Mode != DoctorModeBootstrap || rep.OK || rep.Ready {
			t.Fatalf("broken rewrite report = mode:%q ok:%v ready:%v", rep.Mode, rep.OK, rep.Ready)
		}
		c, _ := checkByName(rep, "broker-remote")
		if c.OK || !c.Fatal {
			t.Fatalf("broker-remote = %+v, want failed fatal", c)
		}
		if env, _ := checkByName(rep, "env"); !env.Skipped || !env.OK {
			t.Fatalf("env must remain skipped in bootstrap mode: %+v", env)
		}
	})

	t.Run("bootstrap broken helper fails rc non-zero", func(t *testing.T) {
		rep := Doctor(doctorFor(urlOnly, helpers, []string{"store"}))
		if rep.Mode != DoctorModeBootstrap || rep.OK || rep.Ready {
			t.Fatalf("broken helper report = mode:%q ok:%v ready:%v", rep.Mode, rep.OK, rep.Ready)
		}
		c, _ := checkByName(rep, "gitconfig")
		if c.OK || !c.Fatal {
			t.Fatalf("gitconfig = %+v, want failed fatal", c)
		}
	})

	t.Run("bootstrap missing helper tools fails rc non-zero", func(t *testing.T) {
		rep := Doctor(doctorFor(urlOnly, nil, helperVals))
		if rep.Mode != DoctorModeBootstrap || rep.OK || rep.Ready {
			t.Fatalf("missing tools report = mode:%q ok:%v ready:%v", rep.Mode, rep.OK, rep.Ready)
		}
		c, _ := checkByName(rep, "helpers")
		if c.OK || !c.Fatal {
			t.Fatalf("helpers = %+v, want failed fatal", c)
		}
	})

	t.Run("full seven keys pass", func(t *testing.T) {
		env := fullEnv(time.Now())
		rep := Doctor(doctorFor(env, helpers, helperVals))
		if rep.Mode != DoctorModeFull || !rep.OK || !rep.Ready {
			t.Fatalf("full report = mode:%q ok:%v ready:%v checks:%+v", rep.Mode, rep.OK, rep.Ready, rep.Checks)
		}
		c, _ := checkByName(rep, "env")
		if !c.OK || c.Fatal || c.Skipped || !strings.Contains(c.Detail, "7/7 keys") {
			t.Fatalf("full env check = %+v", c)
		}
	})

	t.Run("partial capability always fails", func(t *testing.T) {
		oneCap := map[string]string{
			"BRIDGE_CRED_URL":   "https://cred.example/v1",
			"BRIDGE_CRED_TOKEN": "cbt_0123456789abcdef0123456789abcdef",
		}
		fiveCap := fullEnv(time.Now())
		delete(fiveCap, "BRIDGE_CRED_LEASE")
		noURL := fullEnv(time.Now())
		delete(noURL, "BRIDGE_CRED_URL")
		cases := []struct {
			name string
			env  map[string]string
		}{
			{"1-of-7", oneCap},
			{"6-of-7", fiveCap},
			{"six-capability-missing-url", noURL},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				for _, capOnly := range []bool{false, true} {
					opts := doctorFor(tc.env, helpers, helperVals)
					opts.CapabilityOnly = capOnly
					rep := Doctor(opts)
					if rep.Mode != DoctorModeFull || rep.OK || rep.Ready {
						t.Fatalf("capOnly=%v report = mode:%q ok:%v ready:%v", capOnly, rep.Mode, rep.OK, rep.Ready)
					}
					c, _ := checkByName(rep, "env")
					if c.OK || !c.Fatal || c.Skipped {
						t.Fatalf("capOnly=%v env = %+v, want failed fatal non-skipped", capOnly, c)
					}
				}
			})
		}
	})

	t.Run("require-capability disables bootstrap grading", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			strict bool
			reqCap bool
		}{
			{"require-capability", false, true},
			{"strict-implies-require", true, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				opts := doctorFor(urlOnly, helpers, helperVals)
				opts.RequireCapability = tc.reqCap
				opts.Strict = tc.strict
				rep := Doctor(opts)
				if rep.Mode != DoctorModeFull || rep.OK || rep.Ready {
					t.Fatalf("report = mode:%q ok:%v ready:%v", rep.Mode, rep.OK, rep.Ready)
				}
				c, _ := checkByName(rep, "env")
				if c.OK || !c.Fatal || c.Skipped {
					t.Fatalf("env = %+v, want failed fatal non-skipped", c)
				}
				if len(rep.MissingKeys) != 6 {
					t.Fatalf("missing keys = %v", rep.MissingKeys)
				}
			})
		}
		// The explicit capability contract still passes when all seven exist.
		opts := doctorFor(fullEnv(time.Now()), helpers, helperVals)
		opts.RequireCapability = true
		if rep := Doctor(opts); rep.Mode != DoctorModeFull || !rep.OK || !rep.Ready {
			t.Fatalf("require-capability full env = %+v", rep)
		}
	})
}

func doctorTestBuildBridge(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX env -i / shim regression")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "bridge")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-o", out, "./cmd/bridge")
	cmd.Dir = root
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build real bridge for subprocess test: %v\n%s", err, raw)
	}
	return out
}

type doctorTestLane struct {
	binPath    string
	binDir     string
	home       string
	gitconfig  string
	baseEnv    []string
	installOut string
}

func doctorTestNewLane(t *testing.T, builtBridge string) *doctorTestLane {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	binPath := filepath.Join(binDir, "bridge")
	raw, err := os.ReadFile(builtBridge)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binPath, raw, 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{
		"HOME=" + home,
		"PATH=" + binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"GIT_CONFIG_NOSYSTEM=1",
		"BRIDGE_CRED_URL=" + doctorBootstrapTestBroker,
	}
	cmd := exec.Command(binPath, "cred", "install", "-dir", binDir)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cred install failed: %v\n%s", err, out)
	}
	// baseEnv is the doctor form: clean HOME/PATH, no ambient BRIDGE_CRED_*.
	baseEnv := []string{
		"HOME=" + home,
		"PATH=" + binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"GIT_CONFIG_NOSYSTEM=1",
	}
	return &doctorTestLane{
		binPath: binPath, binDir: binDir, home: home,
		gitconfig: filepath.Join(home, ".gitconfig"), baseEnv: baseEnv,
		installOut: string(out),
	}
}

func (l *doctorTestLane) env(extra ...string) []string {
	out := make([]string, 0, len(l.baseEnv)+len(extra))
	out = append(out, l.baseEnv...)
	out = append(out, extra...)
	return out
}

func (l *doctorTestLane) doctor(t *testing.T, env []string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(l.binPath, append([]string{"cred", "doctor"}, args...)...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("run bridge cred doctor: %v", err)
		}
	}
	return code, stdout.String(), stderr.String()
}

// Real-binary regression for the live colab failure: clean HOME + env -i form
// with only BRIDGE_CRED_URL, binary in PATH, install then doctor.
func TestCredDoctorBootstrapSubprocess(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	built := doctorTestBuildBridge(t)
	urlEnv := "BRIDGE_CRED_URL=" + doctorBootstrapTestBroker
	fullEnv := []string{
		urlEnv,
		"BRIDGE_CRED_TOKEN=cbt_0123456789abcdef0123456789abcdef",
		"BRIDGE_CRED_EXPIRES=2099-01-01T00:00:00Z",
		"BRIDGE_CRED_MAX_EXPIRES=2099-01-02T00:00:00Z",
		"BRIDGE_CRED_ID=cap-bootstrap-subprocess",
		"BRIDGE_CRED_LANE=lane-bootstrap-subprocess",
		"BRIDGE_CRED_LEASE=lease-bootstrap-subprocess",
	}

	t.Run("bootstrap succeeds and reports skipped env", func(t *testing.T) {
		lane := doctorTestNewLane(t, built)
		code, out, errOut := lane.doctor(t, lane.env(urlEnv), "-capability-only", "-no-broker")
		if code != 0 {
			t.Fatalf("doctor exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
		}
		for _, want := range []string{"mode=bootstrap", "[skip] env", "bootstrap: no capability yet"} {
			if !strings.Contains(out, want) {
				t.Fatalf("doctor output missing %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "[FAIL] env") {
			t.Fatalf("bootstrap env must not FAIL:\n%s", out)
		}
		// JSON exposes the same form and skipped item.
		code, out, errOut = lane.doctor(t, lane.env(urlEnv), "-capability-only", "-no-broker", "-json")
		if code != 0 {
			t.Fatalf("json doctor exit = %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
		}
		for _, want := range []string{`"mode": "bootstrap"`, `"name": "env"`, `"skipped": true`} {
			if !strings.Contains(out, want) {
				t.Fatalf("json doctor output missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("bootstrap broken rewrite fails", func(t *testing.T) {
		lane := doctorTestNewLane(t, built)
		if err := os.WriteFile(lane.gitconfig, []byte("[credential]\n\thelper = !cred-git-helper\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// No -capability-only: an active URL-only bootstrap must still fail.
		code, out, _ := lane.doctor(t, lane.env(urlEnv), "-no-broker")
		if code == 0 {
			t.Fatalf("broken rewrite exited 0:\n%s", out)
		}
		if !strings.Contains(out, "mode=bootstrap") || !strings.Contains(out, "[FAIL] broker-remote") {
			t.Fatalf("broken rewrite not reported:\n%s", out)
		}
	})

	t.Run("bootstrap broken helper fails", func(t *testing.T) {
		lane := doctorTestNewLane(t, built)
		raw, err := os.ReadFile(lane.gitconfig)
		if err != nil {
			t.Fatal(err)
		}
		broken := strings.ReplaceAll(string(raw), "!cred-git-helper", "store")
		if broken == string(raw) {
			t.Fatalf("installed gitconfig lacks capability helper: %s", raw)
		}
		if err := os.WriteFile(lane.gitconfig, []byte(broken), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, _ := lane.doctor(t, lane.env(urlEnv), "-no-broker")
		if code == 0 {
			t.Fatalf("broken helper exited 0:\n%s", out)
		}
		if !strings.Contains(out, "[FAIL] gitconfig") {
			t.Fatalf("broken helper not reported:\n%s", out)
		}
	})

	t.Run("full seven keys pass", func(t *testing.T) {
		lane := doctorTestNewLane(t, built)
		code, out, errOut := lane.doctor(t, lane.env(fullEnv...), "-capability-only", "-no-broker")
		if code != 0 {
			t.Fatalf("full doctor exit = %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
		}
		for _, want := range []string{"mode=full", "[ok  ] env", "7/7 keys"} {
			if !strings.Contains(out, want) {
				t.Fatalf("full doctor output missing %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "[skip] env") {
			t.Fatalf("full mode unexpectedly skipped env:\n%s", out)
		}
	})

	t.Run("partial capability fails", func(t *testing.T) {
		lane := doctorTestNewLane(t, built)
		partial := []string{urlEnv, "BRIDGE_CRED_TOKEN=cbt_0123456789abcdef0123456789abcdef"}
		code, out, _ := lane.doctor(t, lane.env(partial...), "-no-broker")
		if code == 0 {
			t.Fatalf("partial capability exited 0:\n%s", out)
		}
		for _, want := range []string{"mode=full", "[FAIL] env", "2/7 keys", "(required)"} {
			if !strings.Contains(out, want) {
				t.Fatalf("partial output missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("require-capability rejects url-only", func(t *testing.T) {
		lane := doctorTestNewLane(t, built)
		code, out, _ := lane.doctor(t, lane.env(urlEnv), "-require-capability", "-no-broker")
		if code == 0 {
			t.Fatalf("require-capability url-only exited 0:\n%s", out)
		}
		for _, want := range []string{"mode=full", "[FAIL] env", "(required)"} {
			if !strings.Contains(out, want) {
				t.Fatalf("require-capability output missing %q:\n%s", want, out)
			}
		}
	})
}
