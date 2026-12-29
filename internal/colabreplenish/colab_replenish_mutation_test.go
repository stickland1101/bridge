package replenish

import (
	"fmt"
	"testing"
)

// Mutation-hardening tests (plan-6a5cd1cf): exact reasons/fields and
// boundary values on both sides of every comparison in Plan, so gremlins
// boundary/negation/arithmetic mutants change an asserted value.

func mutReasons(t *testing.T, r Result, want ...string) {
	t.Helper()
	if len(r.Reasons) != len(want) {
		t.Fatalf("reasons %q want %q (result %+v)", r.Reasons, want, r)
	}
	for i := range want {
		if r.Reasons[i] != want[i] {
			t.Fatalf("reasons %q want %q", r.Reasons, want)
		}
	}
}

func mutFiltered(t *testing.T, r Result, wantSlug, wantReason string) {
	t.Helper()
	if len(r.Filtered) != 1 || r.Filtered[0].Reason != wantReason ||
		r.Filtered[0].Slug == nil || *r.Filtered[0].Slug != wantSlug {
		t.Fatalf("filtered %+v want [{%s %s}]", r.Filtered, wantSlug, wantReason)
	}
}

func mutPtr(t *testing.T, name string, p *int64, want int64) {
	t.Helper()
	if p == nil || *p != want {
		t.Fatalf("%s=%v want %d", name, p, want)
	}
}

func mutNoPtrs(t *testing.T, r Result) {
	t.Helper()
	if r.Slug != nil || r.PostAt != nil || r.PauseBy != nil || r.Starts != nil {
		t.Fatalf("want nil slug/post/pause/starts, got %+v", r)
	}
}

// far offsets that never form a <=1800s window with each other
func mutFar(n int, base int64) []int64 {
	offs := make([]int64, n)
	for i := range offs {
		offs[i] = base + int64(i)*3000
	}
	return offs
}

func TestMutConstants(t *testing.T) {
	if Budget != 20 || Threshold != 18 || PauseMax != 1800 || Guard != 60 || HoursFrac != 0.7 {
		t.Fatalf("constants %d %d %d %d %v", Budget, Threshold, PauseMax, Guard, HoursFrac)
	}
}

func TestMutExactPostOne(t *testing.T) {
	for _, starts := range []int{0, 1, 17, 18} {
		r := Plan(inp(acct("a", starts, nil)))
		if r.Action != "POST_ONE" || r.PostCount != 1 || r.Slug == nil || *r.Slug != "a" {
			t.Fatalf("starts=%d got %+v", starts, r)
		}
		mutPtr(t, "PostAt", r.PostAt, now)
		mutPtr(t, "PauseBy", r.PauseBy, now)
		if r.Starts == nil || *r.Starts != starts || r.NextExpiry != nil {
			t.Fatalf("starts=%d got %+v", starts, r)
		}
		if r.Filtered == nil || len(r.Filtered) != 0 {
			t.Fatalf("filtered %+v want empty non-nil", r.Filtered)
		}
		mutReasons(t, r, "exactly 1 POST, no retry/second slug; recheck starts<=18 immediately before")
	}
	// deficit > 1 still exactly one POST
	in := inp(acct("a", 18, nil))
	in.TargetPool, in.ActivePool = ip(5), ip(0)
	if r := Plan(in); r.Action != "POST_ONE" || r.PostCount != 1 {
		t.Fatalf("deficit5 got %+v", r)
	}
	in.TargetPool, in.ActivePool = ip(2), ip(1)
	if r := Plan(in); r.Action != "POST_ONE" || r.PostCount != 1 {
		t.Fatalf("deficit1 got %+v", r)
	}
}

func TestMutNoopBoundaries(t *testing.T) {
	for _, tc := range [][2]int64{{1, 1}, {2, 2}, {0, 0}, {1, 5}, {0, 3}} {
		in := inp(acct("a", 18, nil))
		in.TargetPool, in.ActivePool = ip(tc[0]), ip(tc[1])
		in.AdminAuthenticated = bp(false) // NOOP precedes gates
		r := Plan(in)
		if r.Action != "NOOP" || r.PostCount != 0 || r.NextExpiry != nil {
			t.Fatalf("target=%d active=%d got %+v", tc[0], tc[1], r)
		}
		mutNoPtrs(t, r)
		if r.Filtered == nil || len(r.Filtered) != 0 {
			t.Fatalf("filtered %+v", r.Filtered)
		}
		mutReasons(t, r, "deficit<=0")
	}
}

func TestMutMissingTopFields(t *testing.T) {
	muts := []func(*Input){
		func(in *Input) { in.Now = nil },
		func(in *Input) { in.TargetPool = nil },
		func(in *Input) { in.ActivePool = nil },
		func(in *Input) { in.Now, in.TargetPool, in.ActivePool = nil, nil, nil },
	}
	for i, m := range muts {
		in := inp(acct("a", 18, nil))
		m(&in)
		r := Plan(in)
		if r.Action != "BLOCKED" || r.PostCount != 0 || r.NextExpiry != nil {
			t.Fatalf("case %d got %+v", i, r)
		}
		mutNoPtrs(t, r)
		if r.Filtered == nil || len(r.Filtered) != 0 {
			t.Fatalf("case %d filtered %+v", i, r.Filtered)
		}
		mutReasons(t, r, "UNKNOWN: now/target_pool/active_pool missing")
	}
}

func TestMutGatesExact(t *testing.T) {
	cases := []struct {
		mut  func(*Input)
		want []string
	}{
		{func(in *Input) { in.AdminAuthenticated = bp(false) }, []string{"admin_not_authenticated"}},
		{func(in *Input) { in.AdminAuthenticated = nil }, []string{"UNKNOWN: admin_authenticated"}},
		{func(in *Input) { in.PinHealthy = bp(false) }, []string{"pin_not_healthy"}},
		{func(in *Input) { in.PinHealthy = nil }, []string{"UNKNOWN: pin_healthy"}},
		{func(in *Input) { in.BuildEnabled = bp(true) }, []string{"build_enabled"}},
		{func(in *Input) { in.BuildEnabled = nil }, []string{"UNKNOWN: build_enabled"}},
		{func(in *Input) {
			in.AdminAuthenticated, in.PinHealthy, in.BuildEnabled = nil, bp(false), bp(true)
		}, []string{"UNKNOWN: admin_authenticated", "pin_not_healthy", "build_enabled"}},
		{func(in *Input) {
			in.AdminAuthenticated, in.PinHealthy, in.BuildEnabled = bp(false), nil, nil
		}, []string{"admin_not_authenticated", "UNKNOWN: pin_healthy", "UNKNOWN: build_enabled"}},
		{func(in *Input) { in.PinHealthy, in.BuildEnabled = bp(false), bp(true) },
			[]string{"pin_not_healthy", "build_enabled"}},
	}
	for i, tc := range cases {
		in := inp(acct("a", 18, nil))
		tc.mut(&in)
		r := Plan(in)
		if r.Action != "BLOCKED" || r.PostCount != 0 {
			t.Fatalf("case %d got %+v", i, r)
		}
		mutNoPtrs(t, r)
		if r.Filtered == nil || len(r.Filtered) != 0 {
			t.Fatalf("case %d filtered %+v", i, r.Filtered)
		}
		mutReasons(t, r, tc.want...)
	}
	// gates precede accounts-missing
	in := inp(acct("a", 18, nil))
	in.AdminAuthenticated, in.Accounts = bp(false), nil
	mutReasons(t, Plan(in), "admin_not_authenticated")
}

func TestMutAccountsNilVsEmpty(t *testing.T) {
	in := inp(acct("a", 18, nil))
	in.Accounts = nil
	r := Plan(in)
	if r.Action != "BLOCKED" || r.PostCount != 0 {
		t.Fatalf("nil accounts %+v", r)
	}
	mutReasons(t, r, "UNKNOWN: accounts")
	if r.Filtered == nil || len(r.Filtered) != 0 {
		t.Fatalf("filtered %+v", r.Filtered)
	}
	empty := []Account{}
	in.Accounts = &empty
	r = Plan(in)
	if r.Action != "BLOCKED" || r.PostCount != 0 {
		t.Fatalf("empty accounts %+v", r)
	}
	mutReasons(t, r, "no eligible account")
	mutNoPtrs(t, r)
	if r.Filtered == nil || len(r.Filtered) != 0 {
		t.Fatalf("filtered %+v", r.Filtered)
	}
}

func TestMutExcludePrimary(t *testing.T) {
	in := inp(acct("primary", 18, nil))
	in.ExcludePrimary = bp(false)
	if r := Plan(in); r.Action != "POST_ONE" || r.Slug == nil || *r.Slug != "primary" {
		t.Fatalf("exclude=false %+v", r)
	}
	for _, ex := range []*bool{bp(true), nil} {
		in.ExcludePrimary = ex
		r := Plan(in)
		if r.Action != "BLOCKED" || r.PostCount != 0 {
			t.Fatalf("exclude=%v %+v", ex, r)
		}
		mutFiltered(t, r, "primary", "primary_excluded")
		mutReasons(t, r, "no eligible account")
	}
	in2 := inp(acct("other", 18, nil))
	in2.ExcludePrimary = bp(true)
	if r := Plan(in2); r.Action != "POST_ONE" {
		t.Fatalf("other %+v", r)
	}
}

func TestMutSlugNilAndEmpty(t *testing.T) {
	a := acct("a", 18, nil)
	a.Slug = nil
	r := Plan(inp(a))
	if r.Action != "BLOCKED" || len(r.Filtered) != 1 ||
		r.Filtered[0].Slug != nil || r.Filtered[0].Reason != "UNKNOWN: slug" {
		t.Fatalf("slug nil %+v", r)
	}
	mutReasons(t, r, "no eligible account")
	r = Plan(inp(acct("", 18, nil)))
	if r.Action != "POST_ONE" || r.Slug == nil || *r.Slug != "" {
		t.Fatalf("slug empty %+v", r)
	}
}

func TestMutFilterReasonsExact(t *testing.T) {
	cases := []struct {
		mut    func(*Account)
		reason string // "" means POST_ONE
	}{
		{func(a *Account) { a.Enabled = bp(false) }, "disabled_or_UNKNOWN"},
		{func(a *Account) { a.Enabled = nil }, "disabled_or_UNKNOWN"},
		{func(a *Account) { a.TokenPresent = bp(false) }, "token_missing_or_UNKNOWN"},
		{func(a *Account) { a.TokenPresent = nil }, "token_missing_or_UNKNOWN"},
		{func(a *Account) { a.State = sp("active") }, "state_active"},
		{func(a *Account) { a.State = sp("cooling") }, "state_cooling"},
		{func(a *Account) { a.State = nil }, "state_None"},
		{func(a *Account) { a.State = sp("") }, "state_"},
		{func(a *Account) { a.State = sp("idle") }, ""},
		{func(a *Account) { a.State = sp("none") }, ""},
		{func(a *Account) { a.CooldownUntil = ip(now + 1) }, fmt.Sprintf("cooldown_until_%d", now+1)},
		{func(a *Account) { a.CooldownUntil = ip(now) }, ""},
		{func(a *Account) { a.CooldownUntil = ip(0) }, ""},
		{func(a *Account) { a.CooldownUntil = ip(-100) }, ""},
		{func(a *Account) { a.Hours24h = nil }, "UNKNOWN: hours"},
		{func(a *Account) { a.HoursCap = nil }, "UNKNOWN: hours"},
		{func(a *Account) { a.Hours24h, a.HoursCap = nil, nil }, "UNKNOWN: hours"},
		{func(a *Account) { a.Hours24h = fp(6.99) }, ""},
		{func(a *Account) { a.Hours24h = fp(7.0) }, "hours_24h>=0.7cap"},
		{func(a *Account) { a.Hours24h = fp(7.01) }, "hours_24h>=0.7cap"},
		{func(a *Account) { a.Hours24h, a.HoursCap = fp(3.49), fp(5) }, ""},
		{func(a *Account) { a.Hours24h, a.HoursCap = fp(3.5), fp(5) }, "hours_24h>=0.7cap"},
		{func(a *Account) { a.Hours24h, a.HoursCap = fp(100), fp(0) }, ""},
		{func(a *Account) { a.Hours24h, a.HoursCap = fp(0), fp(0) }, ""},
		{func(a *Account) { a.Hours24h = fp(-5) }, ""},
		{func(a *Account) { a.StartsTimestamps24h = nil }, "UNKNOWN: starts_timestamps_24h"},
	}
	for i, tc := range cases {
		a := acct("a", 18, nil)
		tc.mut(&a)
		r := Plan(inp(a))
		if tc.reason == "" {
			if r.Action != "POST_ONE" || r.PostCount != 1 || len(r.Filtered) != 0 {
				t.Fatalf("case %d want POST_ONE got %+v", i, r)
			}
			continue
		}
		if r.Action != "BLOCKED" || r.PostCount != 0 {
			t.Fatalf("case %d want BLOCKED got %+v", i, r)
		}
		mutFiltered(t, r, "a", tc.reason)
		mutReasons(t, r, "no eligible account")
	}
}

func TestMutFilterPrecedenceFirstHit(t *testing.T) {
	cases := []struct {
		slug   string
		mut    func(*Account)
		reason string
	}{
		{"primary", func(a *Account) { a.Enabled, a.TokenPresent = bp(false), bp(false) }, "primary_excluded"},
		{"a", func(a *Account) {
			a.Enabled, a.TokenPresent, a.State = bp(false), bp(false), sp("active")
		}, "disabled_or_UNKNOWN"},
		{"a", func(a *Account) {
			a.TokenPresent, a.State, a.CooldownUntil = bp(false), sp("active"), ip(now+9)
		}, "token_missing_or_UNKNOWN"},
		{"a", func(a *Account) {
			a.State, a.CooldownUntil, a.Hours24h = sp("active"), ip(now+9), nil
		}, "state_active"},
		{"a", func(a *Account) {
			a.CooldownUntil, a.Hours24h = ip(now+9), nil
		}, fmt.Sprintf("cooldown_until_%d", now+9)},
		{"a", func(a *Account) {
			a.Hours24h, a.StartsTimestamps24h = nil, nil
		}, "UNKNOWN: hours"},
		{"a", func(a *Account) {
			a.Hours24h, a.StartsTimestamps24h = fp(9), nil
		}, "hours_24h>=0.7cap"},
		{"a", func(a *Account) {
			a.Enabled, a.StartsTimestamps24h = bp(false), nil
		}, "disabled_or_UNKNOWN"},
	}
	for i, tc := range cases {
		a := acct(tc.slug, 18, nil)
		tc.mut(&a)
		r := Plan(inp(a))
		if r.Action != "BLOCKED" {
			t.Fatalf("case %d %+v", i, r)
		}
		mutFiltered(t, r, tc.slug, tc.reason)
	}
	// filtered order preserved, viable still chosen
	bad1 := acct("b", 18, nil)
	bad1.Enabled = bp(false)
	bad2 := acct("c", 18, nil)
	bad2.TokenPresent = bp(false)
	r := Plan(inp(bad1, bad2, acct("a", 18, nil)))
	if r.Action != "POST_ONE" || r.Slug == nil || *r.Slug != "a" || len(r.Filtered) != 2 ||
		*r.Filtered[0].Slug != "b" || r.Filtered[0].Reason != "disabled_or_UNKNOWN" ||
		*r.Filtered[1].Slug != "c" || r.Filtered[1].Reason != "token_missing_or_UNKNOWN" {
		t.Fatalf("mixed %+v", r)
	}
}

func mutAcctTS(slug string, ts []int64) Account {
	a := acct(slug, 0, []int64{})
	a.StartsTimestamps24h = &ts
	return a
}

func TestMutStartsTimestampBoundaries(t *testing.T) {
	rep := func(v int64, n int) []int64 {
		ts := make([]int64, n)
		for i := range ts {
			ts[i] = v
		}
		return ts
	}
	cases := []struct {
		ts     []int64
		starts int
	}{
		{rep(now, 18), 18},          // t == now included
		{rep(now-86399, 18), 18},    // expiry now+1 included
		{rep(now-86400, 18), 0},     // t == now-86400 excluded
		{rep(now-86401, 18), 0},     // older excluded
		{rep(now+1, 18), 0},         // future excluded
		{append(rep(now-3600, 17), now-86400, now+100), 17},
		{append(rep(now-3600, 18), now-86400), 18}, // boundary one must not make 19
		{append(rep(now-3600, 18), now+1), 18},
		{[]int64{}, 0},
	}
	for i, tc := range cases {
		r := Plan(inp(mutAcctTS("a", tc.ts)))
		if r.Action != "POST_ONE" || r.Starts == nil || *r.Starts != tc.starts {
			t.Fatalf("case %d starts want %d got %+v", i, tc.starts, r)
		}
		mutPtr(t, "PostAt", r.PostAt, now)
	}
	// unsorted expiries: earliest expiry drives post_at
	offs := []int64{900}
	for i := 0; i < 18; i++ {
		offs = append(offs, int64(9000+i*60))
	}
	rev := make([]int64, len(offs))
	for i, o := range offs {
		rev[len(offs)-1-i] = o
	}
	r := Plan(inp(acct("a", 19, rev)))
	if r.Action != "PREPARE_PAUSE" || r.Starts == nil || *r.Starts != 19 {
		t.Fatalf("unsorted %+v", r)
	}
	mutPtr(t, "PostAt", r.PostAt, now+900)
	mutPtr(t, "PauseBy", r.PauseBy, now)
	// duplicate expiries, need=2 both at same instant
	offs = append([]int64{1000, 1000}, mutFar(18, 20000)...)
	r = Plan(inp(acct("a", 20, offs)))
	if r.Action != "PREPARE_PAUSE" {
		t.Fatalf("dup %+v", r)
	}
	mutPtr(t, "PostAt", r.PostAt, now+1000)
	mutPtr(t, "PauseBy", r.PauseBy, now)
}

func TestMutWindowBoundaries(t *testing.T) {
	// need=2, span exactly 1800 incl guard: last-(first-60)==1800 passes
	offs := append([]int64{3600, 5340}, mutFar(18, 20000)...)
	r := Plan(inp(acct("a", 20, offs)))
	if r.Action != "WAIT_UNTIL" || r.PostCount != 0 || r.Starts == nil || *r.Starts != 20 {
		t.Fatalf("span1800 %+v", r)
	}
	mutPtr(t, "PostAt", r.PostAt, now+5340)
	mutPtr(t, "PauseBy", r.PauseBy, now+3540)
	mutReasons(t, r, "pause at pause_by, POST at post_at")
	// span 1801 fails, no other pair -> WAIT with exact next expiry/reason
	offs = append([]int64{3600, 5341}, mutFar(18, 20000)...)
	r = Plan(inp(acct("a", 20, offs)))
	if r.Action != "WAIT" || r.PostCount != 0 {
		t.Fatalf("span1801 %+v", r)
	}
	mutNoPtrs(t, r)
	mutPtr(t, "NextExpiry", r.NextExpiry, now+3600)
	mutFiltered(t, r, "a", fmt.Sprintf("no_pause_window<=1800s next_expiry_%d", now+3600))
	mutReasons(t, r, "no candidate within pause window")
	// last-now == 1800: pause collapses to now -> PREPARE_PAUSE
	offs = append([]int64{60, 1800}, mutFar(18, 20000)...)
	r = Plan(inp(acct("a", 20, offs)))
	if r.Action != "PREPARE_PAUSE" {
		t.Fatalf("last1800 %+v", r)
	}
	mutPtr(t, "PostAt", r.PostAt, now+1800)
	mutPtr(t, "PauseBy", r.PauseBy, now)
	mutReasons(t, r, "pause now, POST at post_at after starts<=18 recheck")
	// last-now == 1801, span exactly 1800: pause = first-60 = now+1 -> WAIT_UNTIL
	offs = append([]int64{61, 1801}, mutFar(18, 20000)...)
	r = Plan(inp(acct("a", 20, offs)))
	if r.Action != "WAIT_UNTIL" {
		t.Fatalf("last1801 %+v", r)
	}
	mutPtr(t, "PostAt", r.PostAt, now+1801)
	mutPtr(t, "PauseBy", r.PauseBy, now+1)
	// need=1 boundaries
	for _, tc := range []struct {
		off        int64
		action     string
		pauseDelta int64
	}{
		{1, "PREPARE_PAUSE", 0},
		{60, "PREPARE_PAUSE", 0},
		{1800, "PREPARE_PAUSE", 0},
		{1801, "WAIT_UNTIL", 1741},
		{3600, "WAIT_UNTIL", 3540},
	} {
		offs = append([]int64{tc.off}, mutFar(18, 20000)...)
		r = Plan(inp(acct("a", 19, offs)))
		if r.Action != tc.action || r.Starts == nil || *r.Starts != 19 {
			t.Fatalf("need1 off=%d %+v", tc.off, r)
		}
		mutPtr(t, "PostAt", r.PostAt, now+tc.off)
		mutPtr(t, "PauseBy", r.PauseBy, now+tc.pauseDelta)
	}
	// need=3 exact span, and fallthrough to second triple
	offs = append([]int64{3600, 4500, 5340}, mutFar(18, 30000)...)
	r = Plan(inp(acct("a", 21, offs)))
	if r.Action != "WAIT_UNTIL" || r.Starts == nil || *r.Starts != 21 {
		t.Fatalf("need3 %+v", r)
	}
	mutPtr(t, "PostAt", r.PostAt, now+5340)
	mutPtr(t, "PauseBy", r.PauseBy, now+3540)
	offs = append([]int64{3600, 4500, 5341, 6000}, mutFar(17, 30000)...)
	r = Plan(inp(acct("a", 21, offs)))
	if r.Action != "WAIT_UNTIL" {
		t.Fatalf("need3 second %+v", r)
	}
	mutPtr(t, "PostAt", r.PostAt, now+6000)
	mutPtr(t, "PauseBy", r.PauseBy, now+4440)
	// second pair (exact pause), window at very end of expiries
	offs = append([]int64{600, 6000, 6900}, mutFar(17, 30000)...)
	r = Plan(inp(acct("a", 20, offs)))
	if r.Action != "WAIT_UNTIL" {
		t.Fatalf("second pair %+v", r)
	}
	mutPtr(t, "PostAt", r.PostAt, now+6900)
	mutPtr(t, "PauseBy", r.PauseBy, now+5940)
	offs = append(mutFar(18, 1000), 80000, 81740)
	r = Plan(inp(acct("a", 20, offs)))
	if r.Action != "WAIT_UNTIL" {
		t.Fatalf("end window %+v", r)
	}
	mutPtr(t, "PostAt", r.PostAt, now+81740)
	mutPtr(t, "PauseBy", r.PauseBy, now+79940)
}

func TestMutWaitMinNextExpiry(t *testing.T) {
	mk := func(slug string, first int64) Account {
		return acct(slug, 20, append([]int64{first, first + 5000}, mutFar(18, 20000)...))
	}
	for _, accts := range [][]Account{
		{mk("a", 6000), mk("b", 3000)},
		{mk("b", 3000), mk("a", 6000)},
		{mk("a", 3000), mk("b", 3000)},
	} {
		r := Plan(inp(accts...))
		if r.Action != "WAIT" || r.PostCount != 0 || len(r.Filtered) != 2 {
			t.Fatalf("wait %+v", r)
		}
		mutPtr(t, "NextExpiry", r.NextExpiry, now+3000)
		mutReasons(t, r, "no candidate within pause window")
	}
	// filtered-only + no-window candidate -> WAIT, both filtered entries kept
	bad := acct("bad", 18, nil)
	bad.Enabled = bp(false)
	r := Plan(inp(bad, mk("a", 6000)))
	if r.Action != "WAIT" || len(r.Filtered) != 2 ||
		r.Filtered[0].Reason != "disabled_or_UNKNOWN" ||
		r.Filtered[1].Reason != fmt.Sprintf("no_pause_window<=1800s next_expiry_%d", now+6000) {
		t.Fatalf("wait mixed %+v", r)
	}
	mutPtr(t, "NextExpiry", r.NextExpiry, now+6000)
	// viable + no-window -> viable wins, no-window stays in filtered
	r = Plan(inp(mk("a", 6000), acct("z", 18, nil)))
	if r.Action != "POST_ONE" || r.Slug == nil || *r.Slug != "z" || len(r.Filtered) != 1 {
		t.Fatalf("viable+nowindow %+v", r)
	}
}

func TestMutViableSort(t *testing.T) {
	// tie on post_at -> slug order, either input order
	for _, accts := range [][]Account{
		{acct("b", 18, nil), acct("a", 18, nil)},
		{acct("a", 18, nil), acct("b", 18, nil)},
	} {
		r := Plan(inp(accts...))
		if r.Action != "POST_ONE" || r.Slug == nil || *r.Slug != "a" {
			t.Fatalf("tie %+v", r)
		}
	}
	// tie in future
	future := func(slug string) Account {
		return acct(slug, 19, append([]int64{900}, mutFar(18, 20000)...))
	}
	r := Plan(inp(future("b"), future("a")))
	if r.Action != "PREPARE_PAUSE" || r.Slug == nil || *r.Slug != "a" {
		t.Fatalf("future tie %+v", r)
	}
	mutPtr(t, "PostAt", r.PostAt, now+900)
	// earlier post_at beats smaller slug
	early := acct("z", 19, append([]int64{600}, mutFar(18, 20000)...))
	late := acct("a", 19, append([]int64{1200}, mutFar(18, 20000)...))
	r = Plan(inp(late, early))
	if r.Slug == nil || *r.Slug != "z" {
		t.Fatalf("earlier %+v", r)
	}
	mutPtr(t, "PostAt", r.PostAt, now+600)
	r = Plan(inp(early, late))
	if r.Slug == nil || *r.Slug != "z" {
		t.Fatalf("earlier swapped %+v", r)
	}
	// immediate beats future regardless of slug
	r = Plan(inp(acct("a", 19, append([]int64{1200}, mutFar(18, 20000)...)), acct("z", 18, nil)))
	if r.Action != "POST_ONE" || r.Slug == nil || *r.Slug != "z" || r.Starts == nil || *r.Starts != 18 {
		t.Fatalf("immediate %+v", r)
	}
}

func TestMutRotationVerified(t *testing.T) {
	for _, rot := range []*bool{bp(false), nil} {
		in := inp(acct("a", 18, nil))
		in.RotationPausedVerified = rot
		r := Plan(in)
		if r.Action != "PREPARE_PAUSE" || r.PostCount != 0 || r.Slug == nil || *r.Slug != "a" {
			t.Fatalf("rot=%v %+v", rot, r)
		}
		mutPtr(t, "PostAt", r.PostAt, now)
		mutPtr(t, "PauseBy", r.PauseBy, now)
		if r.Starts == nil || *r.Starts != 18 {
			t.Fatalf("rot=%v %+v", rot, r)
		}
		mutReasons(t, r, "rotation pause not verified (config/state/no-CreateLease)")
	}
	// future post + pause later: WAIT_UNTIL even if rotation unverified
	in := inp(acct("a", 19, append([]int64{3600}, mutFar(18, 20000)...)))
	in.RotationPausedVerified = bp(false)
	r := Plan(in)
	if r.Action != "WAIT_UNTIL" {
		t.Fatalf("future unverified %+v", r)
	}
	mutReasons(t, r, "pause at pause_by, POST at post_at")
	// future post + pause now: pause-now reason, not rotation reason
	in = inp(acct("a", 19, append([]int64{900}, mutFar(18, 20000)...)))
	in.RotationPausedVerified = nil
	r = Plan(in)
	if r.Action != "PREPARE_PAUSE" {
		t.Fatalf("pause-now unverified %+v", r)
	}
	mutReasons(t, r, "pause now, POST at post_at after starts<=18 recheck")
}
