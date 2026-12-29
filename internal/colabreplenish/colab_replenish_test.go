package replenish

import "testing"

const now = int64(1_800_000_000)

func sp(s string) *string   { return &s }
func bp(b bool) *bool       { return &b }
func ip(i int64) *int64     { return &i }
func fp(f float64) *float64 { return &f }

func acct(slug string, starts int, expOffsets []int64) Account {
	offs := expOffsets
	if offs == nil {
		for i := 0; i < starts; i++ {
			offs = append(offs, int64(600+i*60))
		}
	}
	ts := make([]int64, len(offs))
	for i, o := range offs {
		ts[i] = now + o - 86400
	}
	return Account{Slug: sp(slug), Enabled: bp(true), TokenPresent: bp(true),
		State: sp("none"), Hours24h: fp(1.0), HoursCap: fp(10.0),
		StartsTimestamps24h: &ts}
}

func inp(accounts ...Account) Input {
	return Input{Now: ip(now), TargetPool: ip(1), ActivePool: ip(0),
		AdminAuthenticated: bp(true), PinHealthy: bp(true), BuildEnabled: bp(false),
		RotationPausedVerified: bp(true), Accounts: &accounts}
}

func TestS1Noop(t *testing.T) {
	in := inp(acct("cozzy1141", 18, nil))
	in.ActivePool = ip(1)
	r := Plan(in)
	if r.Action != "NOOP" || r.PostCount != 0 {
		t.Fatalf("got %+v", r)
	}
}

func TestS2PostOne(t *testing.T) {
	r := Plan(inp(acct("cozzy1141", 18, nil)))
	if r.Action != "POST_ONE" || r.Slug == nil || *r.Slug != "cozzy1141" || r.PostCount != 1 {
		t.Fatalf("got %+v", r)
	}
}

func TestS3NotPaused(t *testing.T) {
	in := inp(acct("cozzy1141", 18, nil))
	in.RotationPausedVerified = bp(false)
	r := Plan(in)
	if r.Action != "PREPARE_PAUSE" || r.PostCount != 0 {
		t.Fatalf("got %+v", r)
	}
}

func TestS4Starts19(t *testing.T) {
	offs := []int64{900}
	for i := 0; i < 18; i++ {
		offs = append(offs, int64(7200+i*60))
	}
	in := inp(acct("cozzy1141", 19, offs))
	in.RotationPausedVerified = bp(false)
	r := Plan(in)
	if r.Action != "PREPARE_PAUSE" || r.PostAt == nil || *r.PostAt != now+900 {
		t.Fatalf("got %+v", r)
	}
}

func TestS5Starts20Pair(t *testing.T) {
	offs := []int64{3600, 4500}
	for i := 0; i < 18; i++ {
		offs = append(offs, int64(9000+i*60))
	}
	r := Plan(inp(acct("cozzy1141", 20, offs)))
	if r.Action != "WAIT_UNTIL" || r.PostAt == nil || *r.PostAt != now+4500 ||
		r.PauseBy == nil || *r.PauseBy > now+3600 {
		t.Fatalf("got %+v", r)
	}
}

func TestS5bSecondPair(t *testing.T) {
	offs := []int64{600, 6000, 6900}
	for i := 0; i < 17; i++ {
		offs = append(offs, int64(20000+i*60))
	}
	r := Plan(inp(acct("cozzy1141", 20, offs)))
	if r.PostAt == nil || *r.PostAt != now+6900 {
		t.Fatalf("got %+v", r)
	}
}

func TestS6NoPair(t *testing.T) {
	offs := []int64{600, 6000}
	for i := 0; i < 18; i++ {
		offs = append(offs, int64(20000+i*3600))
	}
	r := Plan(inp(acct("cozzy1141", 20, offs)))
	if r.Action != "WAIT" || r.PostCount != 0 {
		t.Fatalf("got %+v", r)
	}
}

func TestS7Filters(t *testing.T) {
	muts := []func(*Account){
		func(a *Account) { a.CooldownUntil = ip(now + 600) },
		func(a *Account) { a.Hours24h = fp(7.0) },
		func(a *Account) { a.TokenPresent = bp(false) },
		func(a *Account) { a.State = sp("active") },
		func(a *Account) { a.Enabled = bp(false) },
	}
	for i, m := range muts {
		a := acct("cozzy1141", 18, nil)
		m(&a)
		r := Plan(inp(a))
		if r.PostCount != 0 || len(r.Filtered) == 0 {
			t.Fatalf("case %d got %+v", i, r)
		}
	}
	r := Plan(inp(acct("primary", 18, nil)))
	if r.PostCount != 0 {
		t.Fatalf("primary got %+v", r)
	}
}

func TestS8Gates(t *testing.T) {
	muts := []func(*Input){
		func(in *Input) { in.AdminAuthenticated = bp(false) },
		func(in *Input) { in.PinHealthy = bp(false) },
		func(in *Input) { in.BuildEnabled = bp(true) },
	}
	for i, m := range muts {
		in := inp(acct("cozzy1141", 18, nil))
		m(&in)
		r := Plan(in)
		if r.Action != "BLOCKED" || r.PostCount != 0 {
			t.Fatalf("case %d got %+v", i, r)
		}
	}
}

func TestS9MissingUnknown(t *testing.T) {
	a := acct("cozzy1141", 18, nil)
	a.StartsTimestamps24h = nil
	r := Plan(inp(a))
	if r.Action != "BLOCKED" || len(r.Filtered) == 0 ||
		r.Filtered[0].Reason != "UNKNOWN: starts_timestamps_24h" {
		t.Fatalf("got %+v", r)
	}
	in := inp(acct("cozzy1141", 18, nil))
	in.AdminAuthenticated = nil
	if r := Plan(in); r.Action != "BLOCKED" {
		t.Fatalf("admin nil got %+v", r)
	}
	if r := Plan(Input{}); r.Action != "BLOCKED" {
		t.Fatalf("empty input got %+v", r)
	}
}

func TestS10EarliestOne(t *testing.T) {
	offs := []int64{1200}
	for i := 0; i < 18; i++ {
		offs = append(offs, int64(9000+i*60))
	}
	r := Plan(inp(acct("b", 19, offs), acct("a", 18, nil)))
	if r.Slug == nil || *r.Slug != "a" || r.PostCount != 1 {
		t.Fatalf("got %+v", r)
	}
}

func TestCooldownExpiredOK(t *testing.T) {
	a := acct("cozzy1141", 18, nil)
	a.CooldownUntil = ip(now - 1)
	if r := Plan(inp(a)); r.Action != "POST_ONE" {
		t.Fatalf("got %+v", r)
	}
}
