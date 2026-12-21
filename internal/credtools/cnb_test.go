package credtools

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const fakeCNBPrefix = "https://code.stickland.top/v1/cred/v1/git/git/cnb/"

func TestBrokerCNBRemoteForms(t *testing.T) {
	cases := []struct{ name, remote, want string }{
		{"https", "https://cnb.cool/acme/demo.git", fakeCNBPrefix + "acme/demo.git"},
		{"https no .git", "https://cnb.cool/acme/demo", fakeCNBPrefix + "acme/demo.git"},
		{"scp ssh", "git@cnb.cool:acme/demo.git", fakeCNBPrefix + "acme/demo.git"},
		{"ssh url", "ssh://git@cnb.cool/acme/demo.git", fakeCNBPrefix + "acme/demo.git"},
		{"bare host", "cnb.cool/acme/demo.git", fakeCNBPrefix + "acme/demo.git"},
		{"already broker", fakeCNBPrefix + "acme/demo.git", fakeCNBPrefix + "acme/demo.git"},
		{"reject lookalike", "https://cnb.cool.evil.example/acme/demo.git", ""},
		{"reject embedded creds", "https://user:pass@cnb.cool/acme/demo.git", ""},
		{"reject extra segment", "https://cnb.cool/acme/demo/issues", ""},
		{"reject query", "https://cnb.cool/acme/demo.git?x=1", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := BrokerCNBRemote(fakeBroker, tc.remote)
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
	if got, ok := BrokerCNBRemotePrefix(fakeBroker); !ok || got != fakeCNBPrefix {
		t.Fatalf("prefix = %q,%v", got, ok)
	}
}

func TestInstallBrokerRemoteRewriteIncludesCNB(t *testing.T) {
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
	key := "url." + fakeCNBPrefix + ".insteadOf"
	out, err := exec.Command("git", "config", "--file", path, "--get-all", key).Output()
	if err != nil {
		t.Fatalf("CNB rewrite missing: %v", err)
	}
	vals := strings.Fields(string(out))
	if len(vals) != 2 || vals[0] != "https://cnb.cool/" || vals[1] != "git@cnb.cool:" {
		t.Fatalf("CNB insteadOf = %v", vals)
	}
	if err := InstallBrokerRemoteRewrite(path, fakeBroker); err != nil {
		t.Fatal(err)
	}
	out, _ = exec.Command("git", "config", "--file", path, "--get-all", key).Output()
	if vals := strings.Fields(string(out)); len(vals) != 2 {
		t.Fatalf("CNB rewrite not idempotent: %v", vals)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "cbt_") {
		t.Fatal("gitconfig contains a capability token")
	}
}
