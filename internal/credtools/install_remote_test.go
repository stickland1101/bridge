package credtools

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Regression coverage for `bridge cred install` on a clean HOME. The install
// command must install the credential helper and broker insteadOf rewrite both
// with BRIDGE_CRED_URL and with it unset (canonical broker default), durable
// enough for capability-only doctor to pass across every pre-existing shape.
const installTestBroker = "https://code.stickland.top/v1/cred"

func installTestSaveEnv(t *testing.T, key string) {
	t.Helper()
	old, ok := os.LookupEnv(key)
	t.Cleanup(func() {
		if ok {
			_ = os.Setenv(key, old)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

func installTestUnsetEnv(t *testing.T, key string) {
	t.Helper()
	installTestSaveEnv(t, key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("unset %s: %v", key, err)
	}
}

func installTestSetEnv(t *testing.T, key, value string) {
	t.Helper()
	installTestSaveEnv(t, key)
	if err := os.Setenv(key, value); err != nil {
		t.Fatalf("set %s: %v", key, err)
	}
}

// cleanInstallTestEnv gives install/doctor a clean HOME and removes ambient
// Git config selectors that would make the test depend on the host.
func cleanInstallTestEnv(t *testing.T, home, path string) {
	t.Helper()
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "GIT_CONFIG_") || k == "GIT_DIR" || k == "GIT_WORK_TREE" {
			installTestUnsetEnv(t, k)
		}
	}
	installTestSetEnv(t, "HOME", home)
	installTestSetEnv(t, "USERPROFILE", home)
	installTestSetEnv(t, "XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	installTestSetEnv(t, "GIT_CONFIG_NOSYSTEM", "1")
	installTestSetEnv(t, "PATH", path)
	for _, k := range CredKeys() {
		installTestUnsetEnv(t, k)
	}
}

func setInstallTestCredEnv(t *testing.T) {
	t.Helper()
	installTestSetEnv(t, "BRIDGE_CRED_URL", installTestBroker)
	installTestSetEnv(t, "BRIDGE_CRED_TOKEN", "cbt_fakecapability000000000000")
	installTestSetEnv(t, "BRIDGE_CRED_EXPIRES", "2099-01-01T00:00:00Z")
	installTestSetEnv(t, "BRIDGE_CRED_MAX_EXPIRES", "2099-01-02T00:00:00Z")
	installTestSetEnv(t, "BRIDGE_CRED_ID", "cap-install-test")
	installTestSetEnv(t, "BRIDGE_CRED_LANE", "lane-install-test")
	installTestSetEnv(t, "BRIDGE_CRED_LEASE", "lease-install-test")
}

func installTestBridge(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "bridge")
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func runInstallForTest(t *testing.T, bridgePath, dir string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := RunInstall([]string{"-bridge", bridgePath, "-dir", dir}, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestRunInstallWithBrokerURLDoctorAllGitConfigStates(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	broker := installTestBroker
	ghPrefix := broker + "/v1/git/git/github/"
	cnbPrefix := broker + "/v1/git/git/cnb/"
	const ghKey = "url." + "https://code.stickland.top/v1/cred/v1/git/git/github/" + ".insteadOf"
	const cnbKey = "url." + "https://code.stickland.top/v1/cred/v1/git/git/cnb/" + ".insteadOf"
	cases := []struct {
		name  string
		setup func(t *testing.T, path string)
	}{
		{"absent", func(t *testing.T, path string) {}},
		{"empty", func(t *testing.T, path string) {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"helper-only", func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("[credential]\n\thelper = !cred-git-helper\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"wrong-target", func(t *testing.T, path string) {
			raw := "[credential]\n\thelper = !cred-git-helper\n[url \"" + ghPrefix + "\"]\n\tinsteadOf = https://wrong.example/\n"
			if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, "home")
			if err := os.MkdirAll(home, 0o700); err != nil {
				t.Fatal(err)
			}
			binDir := filepath.Join(root, "bin")
			bridge := installTestBridge(t)
			path := filepath.Join(home, ".gitconfig")
			tc.setup(t, path)

			// Keep the real git binary reachable, but put the freshly installed
			// shims first so doctor observes this lane's install.
			cleanInstallTestEnv(t, home, binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			setInstallTestCredEnv(t)

			code, stdout, stderr := runInstallForTest(t, bridge, binDir)
			if code != 0 || stderr != "" || !strings.Contains(stdout, "CRED-INSTALL-OK") {
				t.Fatalf("cred install = code %d stdout=%q stderr=%q", code, stdout, stderr)
			}
			first, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read installed gitconfig: %v", err)
			}
			if strings.Contains(string(first), "cbt_") || strings.Contains(string(first), "wrong.example") {
				t.Fatalf("gitconfig retained secret/stale content: %s", first)
			}
			if runtime.GOOS != "windows" {
				fi, err := os.Stat(path)
				if err != nil || fi.Mode().Perm() != 0o600 {
					t.Fatalf("installed gitconfig mode = %v err=%v, want 0600", fi, err)
				}
			}

			// Re-running install must be content-idempotent as well as exit 0.
			code, stdout, stderr = runInstallForTest(t, bridge, binDir)
			if code != 0 || stderr != "" || !strings.Contains(stdout, "CRED-INSTALL-OK") {
				t.Fatalf("second cred install = code %d stdout=%q stderr=%q", code, stdout, stderr)
			}
			second, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(second) != string(first) {
				t.Fatalf("second install changed gitconfig:\nfirst:  %s\nsecond: %s", first, second)
			}

			for _, key := range []string{ghKey, cnbKey} {
				out, err := exec.Command("git", "config", "--file", path, "--get-all", key).Output()
				if err != nil {
					t.Fatalf("git config get-all %s: %v", key, err)
				}
				got := strings.Fields(string(out))
				if len(got) != 2 {
					t.Fatalf("%s values = %v, want exactly 2", key, got)
				}
				want := map[string]bool{"https://github.com/": true, "git@github.com:": true}
				if strings.Contains(key, "/cnb/") {
					want = map[string]bool{"https://cnb.cool/": true, "git@cnb.cool:": true}
				}
				for _, v := range got {
					if !want[v] {
						t.Fatalf("%s unexpected value %q in %v", key, v, got)
					}
				}
			}

			var doctorOut, doctorErr bytes.Buffer
			doctorCode := RunDoctor([]string{"-capability-only", "-no-broker"}, "install-test", os.Getenv, &doctorOut, &doctorErr)
			if doctorCode != 0 || doctorErr.Len() != 0 {
				t.Fatalf("cred doctor = code %d stdout=%s stderr=%s", doctorCode, doctorOut.String(), doctorErr.String())
			}

			// A fresh Git process must expand GitHub HTTPS/SSH and CNB HTTPS/SSH
			// through the persisted install, not through test-injected config.
			env := []string{
				"HOME=" + home,
				"USERPROFILE=" + home,
				"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
				"GIT_CONFIG_NOSYSTEM=1",
				"GIT_DIR=" + os.DevNull,
			}
			for _, v := range os.Environ() {
				k, _, _ := strings.Cut(strings.ToUpper(v), "=")
				if k == "PATH" || k == "SYSTEMROOT" {
					env = append(env, v)
				}
			}
			const suffix = "org/repo.git"
			for remote, want := range map[string]string{
				"https://github.com/" + suffix: ghPrefix + suffix,
				"git@github.com:" + suffix:     ghPrefix + suffix,
				"https://cnb.cool/" + suffix:   cnbPrefix + suffix,
				"git@cnb.cool:" + suffix:       cnbPrefix + suffix,
			} {
				cmd := exec.Command("git", "ls-remote", "--get-url", remote)
				cmd.Dir, cmd.Env = root, env
				out, err := cmd.Output()
				if err != nil || strings.TrimSpace(string(out)) != want {
					t.Fatalf("fresh git expansion for %s = %q err=%v, want %q", remote, strings.TrimSpace(string(out)), err, want)
				}
			}
		})
	}
}

func TestRunInstallWithoutBrokerURLInstallsDefaultRewrite(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires git")
	}
	ghPrefix := DefaultBrokerURL + "/v1/git/git/github/"
	const ghKey = "url." + "https://code.stickland.top/v1/cred/v1/git/git/github/" + ".insteadOf"
	const cnbKey = "url." + "https://code.stickland.top/v1/cred/v1/git/git/cnb/" + ".insteadOf"
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"absent", nil},
		{"existing-store", []byte("[credential]\n\thelper = store\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, "home")
			if err := os.MkdirAll(home, 0o700); err != nil {
				t.Fatal(err)
			}
			binDir := filepath.Join(root, "bin")
			bridge := installTestBridge(t)
			path := filepath.Join(home, ".gitconfig")
			if tc.raw != nil {
				if err := os.WriteFile(path, tc.raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cleanInstallTestEnv(t, home, binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			installTestSetEnv(t, "BRIDGE_CRED_URL", "")

			code, stdout, stderr := runInstallForTest(t, bridge, binDir)
			if code != 0 || stderr != "" || !strings.Contains(stdout, "CRED-INSTALL-OK") {
				t.Fatalf("cred install without broker URL = code %d stdout=%q stderr=%q", code, stdout, stderr)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("gitconfig not created without BRIDGE_CRED_URL: %v", err)
			}
			if !strings.Contains(string(raw), "!cred-git-helper") || strings.Contains(string(raw), "helper = store") {
				t.Fatalf("credential helper was not replaced/installed: %s", raw)
			}
			if strings.Contains(string(raw), "cbt_") {
				t.Fatalf("gitconfig contains credential material: %s", raw)
			}
			if runtime.GOOS != "windows" {
				fi, err := os.Stat(path)
				if err != nil || fi.Mode().Perm() != 0o600 {
					t.Fatalf("installed gitconfig mode = %v err=%v, want 0600", fi, err)
				}
			}
			for _, key := range []string{ghKey, cnbKey} {
				out, err := exec.Command("git", "config", "--file", path, "--get-all", key).Output()
				if err != nil {
					t.Fatalf("git config get-all %s: %v", key, err)
				}
				got := strings.Fields(string(out))
				if len(got) != 2 {
					t.Fatalf("%s values = %v, want exactly 2", key, got)
				}
				want := map[string]bool{"https://github.com/": true, "git@github.com:": true}
				if strings.Contains(key, "/cnb/") {
					want = map[string]bool{"https://cnb.cool/": true, "git@cnb.cool:": true}
				}
				for _, v := range got {
					if !want[v] {
						t.Fatalf("%s unexpected value %q in %v", key, v, got)
					}
				}
			}
			env := []string{
				"HOME=" + home,
				"USERPROFILE=" + home,
				"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
				"GIT_CONFIG_NOSYSTEM=1",
				"GIT_DIR=" + os.DevNull,
			}
			for _, v := range os.Environ() {
				k, _, _ := strings.Cut(strings.ToUpper(v), "=")
				if k == "PATH" || k == "SYSTEMROOT" {
					env = append(env, v)
				}
			}
			cmd := exec.Command("git", "ls-remote", "--get-url", "https://github.com/stickland1101/bridge.git")
			cmd.Dir, cmd.Env = root, env
			out, err := cmd.Output()
			if err != nil || strings.TrimSpace(string(out)) != ghPrefix+"stickland1101/bridge.git" {
				t.Fatalf("fresh git expansion without BRIDGE_CRED_URL = %q err=%v", strings.TrimSpace(string(out)), err)
			}
		})
	}
}

func TestRunInstallInvalidBrokerURLFailsBeforeWriting(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(root, "bin")
	bridge := installTestBridge(t)
	cleanInstallTestEnv(t, home, binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	installTestSetEnv(t, "BRIDGE_CRED_URL", "https://user:secret@broker.example/cred")

	code, stdout, stderr := runInstallForTest(t, bridge, binDir)
	if code == 0 {
		t.Fatalf("invalid BRIDGE_CRED_URL accepted: stdout=%q", stdout)
	}
	if strings.Contains(stderr, "secret") {
		t.Fatalf("error leaked broker URL credential: %q", stderr)
	}
	if _, err := os.Stat(filepath.Join(home, ".gitconfig")); !os.IsNotExist(err) {
		t.Fatalf("invalid broker URL wrote gitconfig: %v", err)
	}
	if _, err := os.Stat(filepath.Join(binDir, HelperName)); !os.IsNotExist(err) {
		t.Fatalf("invalid broker URL wrote shims: %v", err)
	}
}
