package accesskey

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestScenarios(t *testing.T) {
	seen := map[string]bool{}
	urlSafe := regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	for i := 0; i < 200; i++ {
		k, err := GenerateKey("sk-test-")
		if err != nil || seen[k] || !strings.HasPrefix(k, "sk-test-") {
			t.Fatalf("generate dup/err %v", err)
		}
		seen[k] = true
		body := strings.TrimPrefix(k, "sk-test-")
		if len(body) < 32 || !urlSafe.MatchString(body) {
			t.Fatalf("body too short/not url-safe len=%d", len(body))
		}
	}
	fake, _ := GenerateKey("sk-test-")
	for _, u := range []string{"https://example.invalid/v1?key=" + fake,
		"https://example.invalid/access/" + fake + "/callback"} {
		out := MaskLink(u)
		if strings.Contains(out, fake) || strings.Contains(out, fake[8:24]) ||
			!strings.Contains(out, "example.invalid") || !strings.Contains(out, "***") {
			t.Fatalf("mask leaked or lost structure: %s", out)
		}
	}
	pool := NewKeyPool(2, "sk-", 0, false)
	existing, ok := pool.Acquire(0)
	if !ok {
		t.Fatal("initial acquire failed")
	}
	pool.Drain()
	if _, ok := pool.Acquire(0); ok {
		t.Fatal("drain still issues")
	}
	if !pool.Release(existing) {
		t.Fatal("existing release after drain failed")
	}
	for _, c := range []struct {
		a, w, l int
		want    bool
	}{{1, 1, 2, false}, {0, 2, 2, false}, {2, 0, 2, false}, {1, 0, 2, true}, {0, 0, 1, true}} {
		if CheckLimit(c.a, c.w, c.l) != c.want {
			t.Fatalf("CheckLimit(%d,%d,%d) != %v", c.a, c.w, c.l, c.want)
		}
	}
	pool = NewKeyPool(2, "sk-", 0, false)
	if _, ok := pool.Acquire(0); !ok {
		t.Fatal("first acquire failed")
	}
	if _, ok := pool.Acquire(1); ok {
		t.Fatal("waiting not counted")
	}
	pool = NewKeyPool(1, "sk-", 0, false)
	k1, _ := pool.Acquire(0)
	if _, ok := pool.Acquire(0); ok {
		t.Fatal("over limit accepted")
	}
	pool.Release(k1)
	k2, ok := pool.Acquire(0)
	if !ok || k2 == "" {
		t.Fatal("slot not reclaimed")
	}
	pool.Release(k1) // double release must not inflate
	if _, ok := pool.Acquire(0); ok {
		t.Fatal("double release inflated quota")
	}
	pool = NewKeyPool(4, "sk-", 0, false)
	fresh, _ := pool.Acquire(0)
	if !pool.Validate(fresh) {
		t.Fatal("fresh key rejected")
	}
	expired, ok := pool.AcquireTTL(0, -time.Second)
	if !ok || pool.Validate(expired) {
		t.Fatal("expired key accepted")
	}
}

func TestWiringSmoke(t *testing.T) {
	if err := Smoke(); err != nil {
		t.Fatal(err)
	}
}

// Contract: masked link keeps host/structure and *** marker, never the
// full key nor its middle; limit contract counts waiting.
func TestContractMaskAndLimit(t *testing.T) {
	k, err := GenerateKey("sk-test-")
	if err != nil {
		t.Fatal(err)
	}
	out := MaskLink("https://example.invalid/v1?key=" + k)
	if strings.Contains(out, k) || strings.Contains(out, k[8:24]) ||
		!strings.Contains(out, "example.invalid") || !strings.Contains(out, "***") {
		t.Fatalf("contract mask violated: %s", out)
	}
	if CheckLimit(1, 1, 2) || !CheckLimit(1, 0, 2) {
		t.Fatal("contract limit incl waiting violated")
	}
}

// Integration: generate -> acquire -> drain -> release -> validate flow.
func TestIntegrationPoolDrainLimit(t *testing.T) {
	pool := NewKeyPool(2, "sk-", 0, false)
	k1, ok := pool.Acquire(0)
	if !ok || !pool.Validate(k1) {
		t.Fatal("acquire/validate failed")
	}
	if _, ok := pool.Acquire(1); ok {
		t.Fatal("waiting not counted in integration flow")
	}
	pool.Drain()
	if _, ok := pool.Acquire(0); ok {
		t.Fatal("drain still issues")
	}
	if !pool.Release(k1) {
		t.Fatal("release after drain failed")
	}
}

// Regression: double release must not inflate quota; expired rejected.
func TestRegressionDoubleReleaseAndExpiry(t *testing.T) {
	pool := NewKeyPool(1, "sk-", 0, false)
	k1, _ := pool.Acquire(0)
	pool.Release(k1)
	k2, ok := pool.Acquire(0)
	if !ok || k2 == "" {
		t.Fatal("slot not reclaimed")
	}
	pool.Release(k1)
	if _, ok := pool.Acquire(0); ok {
		t.Fatal("double release inflated quota")
	}
	pool2 := NewKeyPool(2, "sk-", 0, false)
	exp, ok := pool2.AcquireTTL(0, -time.Second)
	if !ok || pool2.Validate(exp) {
		t.Fatal("expired key accepted")
	}
}

// Mutation killers (reuse-5, score 76.47 -> >=90): exact boundary values
// for the surviving mutants -- mask threshold len==12 vs 13, CheckLimit
// limit==0 boundary, and NewKeyPool empty-prefix default -- plus exact
// release/validate/TTL return values. Smoke's INVERT_LOGICAL is equivalent
// on the success path; killing the other three lived mutants gives 16/17.
func TestMutationMaskBoundaryExact(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"https://example.invalid/v1?key=12345678901", "https://example.invalid/v1?key=12345678901"},
		{"https://example.invalid/v1?key=123456789012", "https://example.invalid/v1?key=123456789012"},
		{"https://example.invalid/v1?key=1234567890123", "https://example.invalid/v1?key=1234***0123"},
		{"https://example.invalid/v1?key=12345678901234", "https://example.invalid/v1?key=1234***1234"},
		{"https://example.invalid/123456789012/1234567890123", "https://example.invalid/123456789012/1234***0123"},
		{"https://example.invalid/v1?key=1234567890123&a=xy", "https://example.invalid/v1?a=xy&key=1234***0123"},
		{"https://example.invalid/v1?key=1234567890123&key=short", "https://example.invalid/v1?key=1234***0123&key=short"},
		{"%zz", "***"},
		{"", ""},
	} {
		if got := MaskLink(c.in); got != c.want {
			t.Fatalf("MaskLink(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestMutationCheckLimitBoundary(t *testing.T) {
	for _, c := range []struct {
		a, w, l int
		want    bool
	}{
		{0, 0, 1, true}, {1, 0, 2, true}, {2, -1, 2, true},
		{1, 0, 1, false}, {0, 1, 1, false}, {1, 1, 2, false},
		{2, 0, 2, false}, {0, 2, 2, false},
		{0, 0, 0, false}, {-1, 0, 0, false}, {0, -1, 0, false},
		{-1, -1, 0, false}, {0, 0, -1, false}, {-2, 0, -1, false},
	} {
		if got := CheckLimit(c.a, c.w, c.l); got != c.want {
			t.Fatalf("CheckLimit(%d,%d,%d) = %v, want %v", c.a, c.w, c.l, got, c.want)
		}
	}
	for _, limit := range []int{0, -1} {
		if _, ok := NewKeyPool(limit, "sk-", 0, false).Acquire(0); ok {
			t.Fatalf("limit %d pool issued a key", limit)
		}
	}
}

func TestMutationPoolPrefixAndDefaults(t *testing.T) {
	custom := NewKeyPool(2, "custom-", 0, false)
	if custom.prefix != "custom-" {
		t.Fatalf("custom prefix overwritten: %q", custom.prefix)
	}
	k, ok := custom.Acquire(0)
	if !ok || !strings.HasPrefix(k, "custom-") || len(k) != len("custom-")+43 {
		t.Fatalf("custom-prefix key wrong: %q ok=%v", k, ok)
	}
	def := NewKeyPool(2, "", 0, false)
	if def.prefix != "sk-" {
		t.Fatalf("empty prefix not defaulted: %q", def.prefix)
	}
	k, ok = def.Acquire(0)
	if !ok || !strings.HasPrefix(k, "sk-") || len(k) != len("sk-")+43 {
		t.Fatalf("default-prefix key wrong: %q ok=%v", k, ok)
	}
	bare, err := GenerateKey("")
	if err != nil || len(bare) != 43 {
		t.Fatalf("GenerateKey(empty) len=%d err=%v, want 43", len(bare), err)
	}
}

func TestMutationValidateReleaseExact(t *testing.T) {
	pool := NewKeyPool(3, "sk-", 0, false)
	if pool.Validate("unknown") || pool.Release("unknown") {
		t.Fatal("unknown key validated/released")
	}
	k, ok := pool.Acquire(0)
	if !ok || !pool.Validate(k) {
		t.Fatal("fresh key rejected")
	}
	pool.Drain()
	if !pool.Validate(k) {
		t.Fatal("existing key invalid while draining")
	}
	if _, ok := pool.Acquire(0); ok {
		t.Fatal("drain still issues")
	}
	if !pool.Release(k) || pool.Release(k) || pool.Validate(k) {
		t.Fatal("release exactness violated")
	}
	ttl := NewKeyPool(4, "sk-", time.Hour, true)
	live, ok := ttl.Acquire(0)
	if !ok || !ttl.Validate(live) {
		t.Fatal("TTL pool fresh key rejected")
	}
	zero := NewKeyPool(2, "sk-", 0, true)
	dead, ok := zero.Acquire(0)
	if !ok || zero.Validate(dead) {
		t.Fatal("zero-TTL key accepted")
	}
	pool2 := NewKeyPool(4, "sk-", 0, false)
	hour, ok := pool2.AcquireTTL(0, time.Hour)
	if !ok || !pool2.Validate(hour) {
		t.Fatal("AcquireTTL(hour) rejected")
	}
	instant, ok := pool2.AcquireTTL(0, 0)
	if !ok || pool2.Validate(instant) {
		t.Fatal("AcquireTTL(0) accepted")
	}
}
