package credbroker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The CNB write credential must be a broker keystore reference (key_ref), not
// an env/file reference or a literal. The example config is the deployment
// template; this test keeps the CNB entry from regressing to a static secret.
func TestExampleConfigHasCNBKeystoreEntry(t *testing.T) {
	path := filepath.Join("..", "..", "deploy", "cred-broker.example.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read example config: %v", err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("parse example config: %v", err)
	}
	var found *Entry
	for i := range cfg.Entries {
		if cfg.Entries[i].Name == "git/cnb" {
			found = &cfg.Entries[i]
			break
		}
	}
	if found == nil {
		t.Fatal("example config has no git/cnb entry")
	}
	if found.KindOrDefault() != KindGit || found.Upstream != "https://cnb.cool" {
		t.Fatalf("git/cnb entry = %+v", *found)
	}
	if found.KeyRef != "git/cnb" {
		t.Fatalf("git/cnb key_ref = %q, want git/cnb", found.KeyRef)
	}
	if found.TokenEnv != "" || found.TokenFile != "" {
		t.Fatalf("git/cnb must not reference env/file: %+v", *found)
	}
	if found.Username == "" {
		t.Fatal("git/cnb needs an upstream username")
	}
}

// The deploy lease template is the in-repo declaration copy. Every shipped
// git grant must keep the lane-prefix allow set from DefaultGrants and the
// keystore default: fix/*, feat/*, investigate/*. Integration refs (beta,
// crawl/*) are allowed only with explicit allow_integration; protected
// main/master refs must never appear in this template.
func TestExampleLeaseGrantsKeepRefAllowSync(t *testing.T) {
	path := filepath.Join("..", "..", "deploy", "cred-lease.spec.example.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read lease example: %v", err)
	}
	var spec struct {
		Grants []struct {
			Entry    string   `json:"entry"`
			RefAllow []string `json:"ref_allow"`
		} `json:"grants"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("parse lease example: %v", err)
	}
	if len(spec.Grants) == 0 {
		t.Fatal("lease example has no grants")
	}
	// The example declaration is pinned to the single-source bridge set
	// exactly (lane prefixes + beta + crawl/* under allow_integration), so
	// editing the JSON template or the code set without the other fails here.
	want := BridgeLeaseRefAllow()
	for _, g := range spec.Grants {
		have := make(map[string]bool, len(g.RefAllow))
		for _, ref := range g.RefAllow {
			have[ref] = true
		}
		for _, ref := range want {
			if !have[ref] {
				t.Errorf("lease example grant %q RefAllow = %v, missing BridgeLeaseRefAllow prefix %q", g.Entry, g.RefAllow, ref)
			}
		}
		if len(have) != len(want) {
			t.Errorf("lease example grant %q RefAllow = %v, want exactly %v (single-source bridge set)", g.Entry, g.RefAllow, want)
		}
		for _, protected := range []string{"refs/heads/main", "refs/heads/master"} {
			if have[protected] {
				t.Errorf("lease example grant %q RefAllow = %v, must not include protected ref %q", g.Entry, g.RefAllow, protected)
			}
		}
	}
}

func TestExampleLeaseGrantNamesCNBEntry(t *testing.T) {
	path := filepath.Join("..", "..", "deploy", "cred-lease.spec.example.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read lease example: %v", err)
	}
	var spec struct {
		Grants []struct {
			Entry    string   `json:"entry"`
			Ops      []string `json:"ops"`
			RefAllow []string `json:"ref_allow"`
		} `json:"grants"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("parse lease example: %v", err)
	}
	for _, g := range spec.Grants {
		if g.Entry == "git/cnb" {
			if len(g.Ops) == 0 || len(g.RefAllow) == 0 {
				t.Fatalf("git/cnb grant is unbounded: %+v", g)
			}
			return
		}
	}
	t.Fatal("lease example has no git/cnb grant")
}
