package credbroker

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// The lane ref_allow set used to be spelled out as independent literals in
// DefaultGrants, normalizePolicy's git entry default, the deletable-source
// prefixes and the production lease declaration shape. They drifted: the
// persisted production entry ceiling (fix/feat/beta/main/crawl/*) never
// gained investigate/*, so mint refused investigate lanes with 403 while
// the code defaults claimed to allow them.
//
// DefaultLaneRefAllow is now the single source every one of those derives
// from, BridgeLeaseRefAllow is its declaration-side extension, and
// KeyStore.ValidateLaneRefSync fails a broker startup whose referenced git
// entry ceilings no longer cover the lane set. These tests pin all three
// layers plus the boundaries the sync must not move: main is never in an
// allow set or a merge grant, and delete stays limited to the lane
// namespaces (never crawl/* or integration refs).

func TestLaneRefAllowSingleSource(t *testing.T) {
	wantLane := []string{"refs/heads/fix/*", "refs/heads/feat/*", "refs/heads/investigate/*"}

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
	// fix/feat/investigate are candidates (ancestry is still proven
	// separately), crawl/* and integration refs never become deletable by
	// being added to a lease declaration.
	for _, ref := range []string{
		"refs/heads/fix/x", "refs/heads/feat/x", "refs/heads/investigate/x",
	} {
		if !deletableSourceRef(ref) {
			t.Fatalf("%q must be a deletable source candidate", ref)
		}
	}
	for _, ref := range []string{
		"refs/heads/crawl/x", "refs/heads/crawl/full-20261126",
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
		"refs/heads/fix/*", "refs/heads/feat/*", "refs/heads/investigate/*",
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

// TestValidateLaneRefSyncFailsLoudOnStaleCeiling is the acceptance core:
// the live-shaped entry ceiling (fix/feat/beta/main/crawl/*, no
// investigate/*) must be reported by name with the missing pattern, both
// when named explicitly (the cred-broker startup path) and when every git
// entry is checked. Widening the ceiling with investigate/* — and only
// that — must clear it, with main still refused as a push and as a merge
// target by the independent gates.
func TestValidateLaneRefSyncFailsLoudOnStaleCeiling(t *testing.T) {
	f := newKeyFixture(t)
	f.put(KeyInput{Name: "git/github-legacy", Kind: KindGit, Secret: "ghs_sync_legacy_fake_0123456789ab",
		Policy: KeyPolicy{Ops: []string{OpFetch, OpPush}, Refs: liveEntryRefs()}})

	err := f.ks.ValidateLaneRefSync("git/github-legacy")
	if err == nil {
		t.Fatal("stale entry ceiling without investigate/* must fail the sync check")
	}
	for _, want := range []string{"git/github-legacy", "refs/heads/investigate/*", "ref policy sync"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("sync error %q must mention %q", err, want)
		}
	}
	if err := f.ks.ValidateLaneRefSync(); err == nil ||
		!strings.Contains(err.Error(), "refs/heads/investigate/*") {
		t.Fatalf("all-entries sync check must fail on the missing pattern, got %v", err)
	}

	// Control: a fix/*-only declaration shape still mints against the stale
	// ceiling (CheckGrant), proving the sync failure is the investigate gap
	// and not a broken store; investigate still mints-refused there.
	fixGrant := Grant{Entry: "git/github-legacy", Ops: []string{OpFetch, OpPush},
		RefAllow: []string{"refs/heads/fix/*"}}
	if err := f.ks.CheckGrant("git/github-legacy", KindGit, "stickland1101/bridge.git", fixGrant); err != nil {
		t.Fatalf("fix grant against stale ceiling must still pass CheckGrant: %v", err)
	}
	invGrant := Grant{Entry: "git/github-legacy", Ops: []string{OpFetch, OpPush},
		RefAllow: []string{"refs/heads/investigate/*"}}
	if err := f.ks.CheckGrant("git/github-legacy", KindGit, "stickland1101/bridge.git", invGrant); err == nil {
		t.Fatal("investigate grant against stale ceiling must stay scope-exceeded at mint")
	}

	// Repair: add investigate/* to the stored ceiling, keeping the rest.
	// cred-key update is the operator tool for this; Put(replace) exercises
	// the same normalizePolicy path without silently widening anything else.
	widened := append(liveEntryRefs(), "refs/heads/investigate/*")
	if _, err := f.ks.Put("admin", KeyInput{
		Name: "git/github-legacy", Kind: KindGit, Secret: "ghs_sync_legacy_fake_0123456789ab",
		Policy: KeyPolicy{Ops: []string{OpFetch, OpPush}, Refs: widened},
	}, true); err != nil {
		t.Fatalf("widen entry: %v", err)
	}
	if err := f.ks.ValidateLaneRefSync("git/github-legacy"); err != nil {
		t.Fatalf("widened ceiling must pass the sync check: %v", err)
	}
	if err := f.ks.ValidateLaneRefSync(); err != nil {
		t.Fatalf("all-entries sync check must pass after widening: %v", err)
	}
	if err := f.ks.CheckGrant("git/github-legacy", KindGit, "stickland1101/bridge.git", invGrant); err != nil {
		t.Fatalf("investigate grant against widened ceiling must pass: %v", err)
	}

	// The widening must not move the main boundaries. CheckGrant is a
	// coverage-only ceiling check (a main pattern it covers is still not a
	// grant): the protected-ref and closed-merge-set gates sit in grant
	// validation and push authorization, and they still refuse main here.
	// (End-to-end push-time refusal is pinned in
	// refallow_investigate_mint_test.go.)
	if !protectedPush("refs/heads/main") || allowedMergeRef("refs/heads/main") {
		t.Fatal("main must stay a protected, non-mergeable ref")
	}
	mainMerge := Grant{Entry: "git/github-legacy", Ops: []string{OpFetch, OpPush},
		RefAllow: []string{"refs/heads/investigate/*"}, MergeRef: "refs/heads/main"}
	if _, _, err := mergeGrantTarget(mainMerge); err == nil {
		t.Fatal("a main merge binding must be refused even after the widening")
	}
	if err := validateGrant(KindGit, mainMerge); err == nil {
		t.Fatal("validateGrant must refuse a main merge binding")
	}
	if err := f.ks.CheckGrant("git/github-legacy", KindGit, "stickland1101/bridge.git", mainMerge); err == nil {
		t.Fatal("CheckGrant must refuse a main merge binding")
	}
}

// TestValidateLaneRefSyncScope pins what the startup check deliberately
// does not require: a lane-only git entry (the CNB shape: fix/feat/
// investigate, no beta/crawl) passes, non-git entries are skipped even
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
