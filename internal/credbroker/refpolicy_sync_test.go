package credbroker

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestLaneRefAllowSingleSource(t *testing.T) {
	wantLane := []string{"refs/heads/fix/*", "refs/heads/feat/*"}

	if got := DefaultLaneRefAllow(); !reflect.DeepEqual(got, wantLane) {
		t.Fatalf("DefaultLaneRefAllow = %v, want %v", got, wantLane)
	}

	// DefaultGrants derives from the same source.
	g := DefaultGrants("git/test")[0]
	if !reflect.DeepEqual(g.RefAllow, wantLane) {
		t.Fatalf("DefaultGrants RefAllow = %v, want %v", g.RefAllow, wantLane)
	}

	// The keystore git entry default (empty explicit policy) derives too.
	pol, err := normalizePolicy(KindGit, "git/test", KeyPolicy{})
	if err != nil {
		t.Fatalf("normalizePolicy default: %v", err)
	}
	if !reflect.DeepEqual(pol.Refs, wantLane) {
		t.Fatalf("normalizePolicy default Refs = %v, want %v", pol.Refs, wantLane)
	}

	// The deletable-source namespace is derived from the lane set exactly:
	// Only fix/feat are candidates. Grant and ancestry are checked separately.
	for _, ref := range []string{
		"refs/heads/fix/x", "refs/heads/feat/x",
	} {
		if !deletableSourceRef(ref) {
			t.Fatalf("%q must be a deletable source candidate", ref)
		}
	}
	for _, ref := range []string{
		"refs/heads/investigate/x", "refs/heads/crawl/x", MergeRefOKXCrawlFull,
		"refs/heads/beta", "refs/heads/main", "refs/heads/master",
	} {
		if deletableSourceRef(ref) {
			t.Fatalf("%q must never be a deletable source candidate", ref)
		}
	}

	// Returned slices are copies: mutating one must not corrupt the source.
	mut := DefaultLaneRefAllow()
	mut[0] = "refs/heads/main"
	if got := DefaultLaneRefAllow(); !reflect.DeepEqual(got, wantLane) {
		t.Fatalf("DefaultLaneRefAllow after caller mutation = %v, want %v", got, wantLane)
	}
	if got := DefaultGrants("git/test")[0].RefAllow; !reflect.DeepEqual(got, wantLane) {
		t.Fatalf("DefaultGrants after caller mutation = %v, want %v", got, wantLane)
	}
}

func TestBridgeLeaseRefAllowIsLanePlusIntegrationOnly(t *testing.T) {
	want := []string{
		"refs/heads/fix/*", "refs/heads/feat/*",
		"refs/heads/beta", "refs/heads/crawl/*",
	}
	if got := BridgeLeaseRefAllow(); !reflect.DeepEqual(got, want) {
		t.Fatalf("BridgeLeaseRefAllow = %v, want %v", got, want)
	}
	// The declaration-side union must never smuggle a protected ref in as a
	// plain allow, and the default grant (no merge binding) must stay
	// lane-only: beta/crawl/* there would widen the default pre-auth.
	for _, set := range [][]string{BridgeLeaseRefAllow(), DefaultLaneRefAllow()} {
		for _, ref := range set {
			if ref == "refs/heads/main" || ref == "refs/heads/master" {
				t.Fatalf("allow set %v must never contain %q", set, ref)
			}
		}
	}
	for _, ref := range DefaultGrants("git/test")[0].RefAllow {
		if ref == "refs/heads/beta" || ref == "refs/heads/crawl/*" {
			t.Fatalf("default grant must stay lane-only, got integration ref %q", ref)
		}
	}
}

func TestValidateLaneRefSyncFailsLoudOnStaleCeiling(t *testing.T) {
	f := newKeyFixture(t)
	entry := KeyInput{Name: "git/github-legacy", Kind: KindGit, Secret: "ghs_sync_legacy_fake_0123456789ab",
		Policy: KeyPolicy{Refs: []string{"refs/heads/fix/*", MergeRefBeta, "refs/heads/main"}}}
	f.put(entry)
	for _, names := range [][]string{nil, {entry.Name}} {
		err := f.ks.ValidateLaneRefSync(names...)
		for _, want := range []string{entry.Name, "refs/heads/feat/*", "ref policy sync"} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("sync error %v must mention %q", err, want)
			}
		}
	}
	entry.Policy.Refs = append(entry.Policy.Refs, "refs/heads/feat/*")
	if _, err := f.ks.Put("admin", entry, true); err != nil {
		t.Fatal(err)
	}
	if err := f.ks.ValidateLaneRefSync(entry.Name); err != nil {
		t.Fatalf("explicitly repaired ceiling must pass: %v", err)
	}
}

// TestValidateLaneRefSyncScope pins what the startup check deliberately
// does not require: a lane-only git entry (fix/feat, no beta/crawl)
// passes, non-git entries are skipped even
// when named, and an unknown entry name is an error rather than a silent
// pass (a typo'd key_ref must not disable the check).
func TestValidateLaneRefSyncScope(t *testing.T) {
	f := newKeyFixture(t)

	// Lane-only git entry from the code default: no beta, no crawl/*.
	f.put(KeyInput{Name: "git/cnb", Kind: KindGit, Secret: "cnb_sync_fake_0123456789abcdef"})
	if err := f.ks.ValidateLaneRefSync("git/cnb"); err != nil {
		t.Fatalf("lane-only git entry must pass sync (beta/crawl are not required): %v", err)
	}

	// Explicit bridge-union ceiling also passes (coverage, not equality).
	f.put(KeyInput{Name: "git/github", Kind: KindGit, Secret: "ghs_sync_fake_0123456789abcdef",
		Policy: KeyPolicy{Ops: []string{OpFetch, OpPush}, Refs: BridgeLeaseRefAllow()}})
	if err := f.ks.ValidateLaneRefSync("git/github"); err != nil {
		t.Fatalf("bridge-union ceiling must pass sync: %v", err)
	}

	// Non-git entries carry no ref ceiling and are skipped when named.
	f.put(KeyInput{Name: "ai/openai", Kind: KindAI, Upstream: "https://api.openai.com",
		Policy: KeyPolicy{Models: []string{"gpt-*"}}, Secret: "sk-sync-fake-0123456789abcdef"})
	if err := f.ks.ValidateLaneRefSync("ai/openai"); err != nil {
		t.Fatalf("non-git entry must be skipped by the sync check: %v", err)
	}
	if err := f.ks.ValidateLaneRefSync(); err != nil {
		t.Fatalf("all-entries sync must pass with only covered entries: %v", err)
	}

	// Unknown names fail loudly instead of being skipped.
	err := f.ks.ValidateLaneRefSync("git/does-not-exist")
	if err == nil || !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("unknown entry must be ErrKeyNotFound, got %v", err)
	}
}

// TestConfigKeyRefsForSync pins the startup-check input: entry and header
// key_refs are collected in first-seen order, trimmed, deduplicated and with
// empty refs dropped. An empty result means "no keystore entries referenced",
// which must skip the check rather than run it store-wide.
func TestConfigKeyRefsForSync(t *testing.T) {
	cfg := Config{Entries: []Entry{
		{Name: "git/github", KeyRef: " git/github "},
		{Name: "api/openai", KeyRef: "ai/openai", Headers: []HeaderSpec{
			{Name: "Authorization", KeyRef: "ai/openai"},
			{Name: "X-Extra", KeyRef: "api/extra"},
			{Name: "X-Empty", KeyRef: "  "},
		}},
		{Name: "no-ref"},
	}}
	got := cfg.KeyRefs()
	want := []string{"git/github", "ai/openai", "api/extra"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Config.KeyRefs = %v, want %v", got, want)
	}

	// Callers get a fresh slice; mutating it cannot affect a later call.
	got[0] = "git/main"
	if again := cfg.KeyRefs(); again[0] != "git/github" {
		t.Fatalf("Config.KeyRefs is not a fresh slice: %v", again)
	}

	if refs := (Config{}).KeyRefs(); len(refs) != 0 {
		t.Fatalf("empty config KeyRefs = %v, want none", refs)
	}
}
