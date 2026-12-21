package executor

// Regression: `~` in a policy token_file must follow the container's HOME
// mount, not a passwd entry that may not exist for the runtime uid. The
// 2026-12-14 relay deploy ran as uid 1000 with HOME=/home/bridge and failed
// with `token_file /.config/bridge/ecs.token` before the policy could start.

import (
	"os"
	"path/filepath"
	"testing"
)

// stubPasswdHome replaces the passwd fallback and records whether it was
// consulted. The cleanup restores the production resolver.
func stubPasswdHome(t *testing.T, home string, called *bool) {
	t.Helper()
	old := passwdHome
	passwdHome = func() string {
		if called != nil {
			*called = true
		}
		return home
	}
	t.Cleanup(func() { passwdHome = old })
}

func TestExpandHomePrefersHomeEnvOverPasswd(t *testing.T) {
	t.Setenv("HOME", "/home/bridge")
	passwdCalled := false
	stubPasswdHome(t, "/wrong-passwd-home", &passwdCalled)

	cases := map[string]string{
		"~":                            "/home/bridge",
		"~/":                           "/home/bridge",
		"~/.config/bridge/ecs.token":   "/home/bridge/.config/bridge/ecs.token",
		"/abs/token":                   "/abs/token",
		"relative/token":               "relative/token",
		"~other/.config/bridge/token":  "~other/.config/bridge/token",
		"  ~/.config/bridge/ecs.token": "/home/bridge/.config/bridge/ecs.token",
	}
	for in, want := range cases {
		if got := expandHome(in); got != want {
			t.Errorf("expandHome(%q) = %q, want %q", in, got, want)
		}
	}
	if passwdCalled {
		t.Fatal("passwd lookup must not run while HOME is set")
	}
}

func TestExpandHomeFallsBackToPasswdWhenHomeMissing(t *testing.T) {
	t.Setenv("HOME", "")
	passwdCalled := false
	stubPasswdHome(t, "/home/bridge", &passwdCalled)

	if got, want := expandHome("~/.config/bridge/ecs.token"), "/home/bridge/.config/bridge/ecs.token"; got != want {
		t.Fatalf("expandHome = %q, want %q", got, want)
	}
	if !passwdCalled {
		t.Fatal("passwd fallback must be consulted when HOME is missing")
	}
}

func TestExpandHomeLeavesTildeWhenNoHomeResolves(t *testing.T) {
	t.Setenv("HOME", "")
	stubPasswdHome(t, "", nil)

	if got, want := expandHome("~/.config/bridge/ecs.token"), "~/.config/bridge/ecs.token"; got != want {
		t.Fatalf("expandHome = %q, want unchanged %q", got, want)
	}
}

// TestLoadAgentPolicyUsesHomeForTokenFile covers the production agent.json
// shape: legacy kind (empty), token_file in ~ form, uid absent from passwd
// (modeled by a wrong passwd fallback), HOME=/home/bridge-equivalent tmpdir.
func TestLoadAgentPolicyUsesHomeForTokenFile(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "bridge")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	tokenPath := filepath.Join(cfgDir, "ecs.token")
	fakeToken := "fake-ecs-token-for-regression-test-0123456789"
	if err := os.WriteFile(tokenPath, []byte(fakeToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	policyPath := filepath.Join(home, "agent.json")
	policy := []byte(`{"name":"agent","token_file":"~/.config/bridge/ecs.token"}`)
	if err := os.WriteFile(policyPath, policy, 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", home)
	passwdCalled := false
	stubPasswdHome(t, "/no/such/passwd/home", &passwdCalled)

	p, err := Load(policyPath)
	if err != nil {
		t.Fatalf("Load(agent.json): %v", err)
	}
	if passwdCalled {
		t.Fatal("agent.json load must use HOME, not the absent passwd entry")
	}
	if p.TokenFile != tokenPath {
		t.Fatalf("TokenFile = %q, want %q", p.TokenFile, tokenPath)
	}
	if got := p.SecretLen(); got != len(fakeToken) {
		t.Fatalf("SecretLen = %d, want %d (fake token must be readable)", got, len(fakeToken))
	}
}
