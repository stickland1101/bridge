package channelhealth

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func v2SingleConfig(baseURL string) *Config {
	cfg := DefaultConfig()
	cfg.LaneID = "channel-health-v2-test"
	cfg.FreshnessS = 300
	cfg.ShortCooldownS = 30
	cfg.MaxCooldownS = 240
	cfg.ProbeTimeoutS = 5
	cfg.Channels = []Channel{{
		ID: "subq", Provider: "subq",
		BaseURL: baseURL, Model: "v2-subq-model",
		APIKeyRef: "$TEST_SUBQ_KEY",
	}}
	cfg.Chains = map[string][]string{
		string(TaskP0):     {"subq"},
		string(TaskNormal): {"subq"},
		string(TaskVolume): {"subq"},
	}
	return &cfg
}

func v2FindChannel(t *testing.T, cfg *Config, id string) Channel {
	t.Helper()
	for _, ch := range cfg.Channels {
		if ch.ID == id {
			return ch
		}
	}
	t.Fatalf("default config missing channel %q; channels=%v", id, cfg.Channels)
	return Channel{}
}

func TestV2DefaultStableModelBindingChainAndUsageOrder(t *testing.T) {
	cfg := DefaultConfig()
	stable := v2FindChannel(t, &cfg, "STABLE_MODEL")
	if stable.Provider != "gptload" || stable.Model != "deepseek-v4.1-flash" {
		t.Fatalf("STABLE_MODEL binding = %s/%s, want gptload/deepseek-v4.1-flash", stable.Provider, stable.Model)
	}
	if stable.Paid != true {
		t.Fatalf("STABLE_MODEL should retain its paid stable fallback binding: %+v", stable)
	}
	wantChain := []string{"subq", "TEMP_MODEL", "openrouter/free", "gemini-lite", "hy", "claude", "minimax"}
	for _, class := range []TaskClass{TaskP0, TaskNormal, TaskVolume} {
		if got := cfg.Chains[string(class)]; !reflect.DeepEqual(got, wantChain) {
			t.Fatalf("%s chain = %v, want %v", class, got, wantChain)
		}
	}
	temp := v2FindChannel(t, &cfg, "TEMP_MODEL")
	if !temp.Placeholder {
		t.Fatalf("TEMP_MODEL must be a placeholder variable: %+v", temp)
	}
}

func TestV2TransferThresholds401_402_429_503AndReset(t *testing.T) {
	const secret = "V2_SECRET_THRESHOLD"
	lookup := testLookup(secret)
	now := time.Date(2026, 12, 19, 5, 0, 0, 0, time.UTC)

	// 401 API_KEY_DISABLED: one confirmation opens immediately with long cooldown.
	t.Run("401_one_confirmation", func(t *testing.T) {
		up := newFakeUpstream(t, secret)
		up.setMode("auth")
		cfg := v2SingleConfig(up.baseURL("auth"))
		dir := t.TempDir()
		statePath := filepath.Join(dir, "state.json")
		rep, err := ProbeAll(cfg, statePath, ProbeOptions{
			Now: func() time.Time { return now }, Lookup: lookup,
			Timeout: time.Second, InboxRoot: filepath.Join(dir, "inbox"), LaneID: cfg.LaneID,
		})
		if err != nil {
			t.Fatal(err)
		}
		r := rep.Results[0]
		if r.Classification != ClassAuthDisabled || r.State != CircuitOpen {
			t.Fatalf("401 must open on first confirmation: %+v", r)
		}
		if r.CooldownUntilMS-nowMS(now) < int64(6*time.Hour/time.Millisecond) {
			t.Fatalf("401 auth cooldown too short: %+v", r)
		}
	})

	// 402 Payment Required: one confirmation transfer, auth-like long cooldown.
	t.Run("402_one_confirmation", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = io.WriteString(w, `{"error":{"code":"PAYMENT_REQUIRED","message":"RAW_BODY_LEAK_MARKER"}}`)
		}))
		defer srv.Close()
		cfg := v2SingleConfig(srv.URL)
		dir := t.TempDir()
		statePath := filepath.Join(dir, "state.json")
		rep, err := ProbeAll(cfg, statePath, ProbeOptions{
			Now: func() time.Time { return now }, Lookup: lookup,
			Timeout: time.Second, InboxRoot: filepath.Join(dir, "inbox"), LaneID: cfg.LaneID,
		})
		if err != nil {
			t.Fatal(err)
		}
		r := rep.Results[0]
		if r.Classification != ClassAuthDisabled || r.State != CircuitOpen {
			t.Fatalf("402 must open/transfer on first confirmation: %+v", r)
		}
		if r.CooldownUntilMS-nowMS(now) < int64(6*time.Hour/time.Millisecond) {
			t.Fatalf("402 cooldown too short: %+v", r)
		}
	})

	for _, mode := range []string{"rate", "down"} {
		mode := mode
		t.Run(mode+"_two_consecutive_failures", func(t *testing.T) {
			up := newFakeUpstream(t, secret)
			up.setMode(mode)
			cfg := v2SingleConfig(up.baseURL(mode))
			dir := t.TempDir()
			statePath := filepath.Join(dir, "state.json")
			opts := ProbeOptions{
				Now: func() time.Time { return now }, Lookup: lookup,
				Timeout: time.Second, InboxRoot: filepath.Join(dir, "inbox"), LaneID: cfg.LaneID,
			}
			first, err := ProbeAll(cfg, statePath, opts)
			if err != nil {
				t.Fatal(err)
			}
			r1 := first.Results[0]
			if r1.State != CircuitClosed || r1.CooldownUntilMS != 0 {
				t.Fatalf("first %s must only count, not transfer/open: %+v", mode, r1)
			}
			st, err := LoadState(statePath)
			if err != nil {
				t.Fatal(err)
			}
			if st.Channels["subq"].ConsecutiveFailures != 1 {
				t.Fatalf("first %s failure count=%d want 1", mode, st.Channels["subq"].ConsecutiveFailures)
			}
			second, err := ProbeAll(cfg, statePath, opts)
			if err != nil {
				t.Fatal(err)
			}
			r2 := second.Results[0]
			if r2.State != CircuitOpen || r2.CooldownUntilMS <= nowMS(now) {
				t.Fatalf("second consecutive %s must open/transfer: %+v", mode, r2)
			}
			st, err = LoadState(statePath)
			if err != nil {
				t.Fatal(err)
			}
			if st.Channels["subq"].ConsecutiveFailures != 2 {
				t.Fatalf("second %s failure count=%d want 2", mode, st.Channels["subq"].ConsecutiveFailures)
			}
		})
	}

	t.Run("probe_success_resets_transient_count", func(t *testing.T) {
		up := newFakeUpstream(t, secret)
		up.setMode("down")
		cfg := v2SingleConfig(up.baseURL("down"))
		dir := t.TempDir()
		statePath := filepath.Join(dir, "state.json")
		opts := ProbeOptions{
			Now: func() time.Time { return now }, Lookup: lookup,
			Timeout: time.Second, InboxRoot: filepath.Join(dir, "inbox"), LaneID: cfg.LaneID,
		}
		if rep, err := ProbeAll(cfg, statePath, opts); err != nil || rep.Results[0].State != CircuitClosed {
			t.Fatalf("first transient should stay closed: rep=%+v err=%v", rep, err)
		}
		up.setMode("ok")
		if rep, err := ProbeAll(cfg, statePath, opts); err != nil || rep.Results[0].State != CircuitClosed {
			t.Fatalf("probe success should stay closed: rep=%+v err=%v", rep, err)
		}
		st, err := LoadState(statePath)
		if err != nil {
			t.Fatal(err)
		}
		if st.Channels["subq"].ConsecutiveFailures != 0 || st.Channels["subq"].Classification != ClassOK {
			t.Fatalf("probe success must clear failure count: %+v", st.Channels["subq"])
		}
		up.setMode("down")
		if rep, err := ProbeAll(cfg, statePath, opts); err != nil || rep.Results[0].State != CircuitClosed {
			t.Fatalf("after reset, one transient must count only and stay closed: rep=%+v err=%v", rep, err)
		}
		st, err = LoadState(statePath)
		if err != nil {
			t.Fatal(err)
		}
		if st.Channels["subq"].ConsecutiveFailures != 1 {
			t.Fatalf("after reset, failure count=%d want 1", st.Channels["subq"].ConsecutiveFailures)
		}
	})
}

func TestV2ForbiddenFamiliesNeverEnterChainOrProbe(t *testing.T) {
	for _, forbidden := range []string{
		ForbiddenModel, "gptload/" + ForbiddenModel,
		"gpt", "openai/gpt-4o", "provider/gpt-5",
		"apimoor", "apimoor/some-model",
	} {
		if !IsForbiddenModel(forbidden) {
			t.Fatalf("IsForbiddenModel(%q) = false, want true", forbidden)
		}
	}
	for _, allowed := range []string{
		"deepseek-v4.1-flash", "gptload/deepseek-v4.1-flash",
		"openrouter/free", "gemini-lite", "hy", "claude", "minimax",
	} {
		if IsForbiddenModel(allowed) {
			t.Fatalf("IsForbiddenModel(%q) = true, want false", allowed)
		}
	}

	const secret = "V2_SECRET_FORBIDDEN"
	lookup := testLookup(secret)
	up := newFakeUpstream(t, secret)
	up.setMode("ok")
	now := time.Date(2026, 12, 19, 5, 30, 0, 0, time.UTC)
	cfgVal := DefaultConfig()
	cfg := &cfgVal
	cfg.LaneID = "channel-health-v2-forbidden"
	cfg.Channels = []Channel{
		{ID: "gpt", Provider: "gpt", BaseURL: up.baseURL("ok"), Model: "gpt", APIKeyRef: "$TEST_SUBQ_KEY"},
		{ID: "apimoor", Provider: "apimoor", BaseURL: up.baseURL("ok"), Model: "apimoor", APIKeyRef: "$TEST_SUBQ_KEY"},
		{ID: "bad1214", Provider: "gptload", BaseURL: up.baseURL("ok"), Model: "gptload/" + ForbiddenModel, APIKeyRef: "$TEST_SUBQ_KEY"},
		{ID: "subq", Provider: "subq", BaseURL: up.baseURL("ok"), Model: "v2-subq-model", APIKeyRef: "$TEST_SUBQ_KEY"},
	}
	cfg.Chains = map[string][]string{
		string(TaskP0):     {"gpt", "apimoor", "bad1214", "subq"},
		string(TaskNormal): {"gpt", "apimoor", "bad1214", "subq"},
		string(TaskVolume): {"subq"},
	}
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	rep, err := ProbeAll(cfg, statePath, ProbeOptions{
		Now: func() time.Time { return now }, Lookup: lookup,
		Timeout: time.Second, InboxRoot: filepath.Join(dir, "inbox"), LaneID: cfg.LaneID,
	})
	if err != nil {
		t.Fatal(err)
	}
	up.mu.Lock()
	reqs := up.requests
	up.mu.Unlock()
	if reqs != 2 {
		t.Fatalf("forbidden channels must not be probed; upstream requests=%d want 2 (subq chat+tool only)", reqs)
	}
	for _, r := range rep.Results {
		if r.Channel != "subq" && r.Requests != 0 {
			t.Fatalf("forbidden channel %s issued %d probe requests", r.Channel, r.Requests)
		}
	}

	st := newStateForConfig(cfg, t, now, lookup)
	dec := Decide(cfg, st, TaskP0, now, lookup)
	if dec.Action != "dispatch" || dec.Channel != "subq" {
		t.Fatalf("forbidden entries must be skipped and subq chosen: %+v", dec)
	}
	if !dec.Alert {
		t.Fatalf("forbidden entries in chain must alert: %+v", dec)
	}
	rej := strings.Join(dec.Rejected, ",")
	for _, want := range []string{"forbidden_model"} {
		if !strings.Contains(rej, want) {
			t.Fatalf("rejected missing %s: %+v", want, dec)
		}
	}
}

func TestV2DecisionSubqPrimaryAndTempPlaceholderFallback(t *testing.T) {
	const secret = "V2_SECRET_DECIDE"
	lookup := testLookup(secret)
	now := time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC)
	upSubq := newFakeUpstream(t, secret)
	upTemp := newFakeUpstream(t, secret)
	cfgVal := DefaultConfig()
	cfg := &cfgVal
	cfg.LaneID = "channel-health-v2-decide"
	cfg.Channels = []Channel{
		{ID: "STABLE_MODEL", Provider: "gptload", BaseURL: upSubq.baseURL("ok"), Model: "deepseek-v4.1-flash", APIKeyRef: "$TEST_DS_KEY", Paid: true},
		{ID: "subq", Provider: "subq", BaseURL: upSubq.baseURL("ok"), Model: "v2-subq-model", APIKeyRef: "$TEST_SUBQ_KEY"},
		{ID: "TEMP_MODEL", Provider: "temp", BaseURL: upTemp.baseURL("ok"), Model: "v2-temp-model", APIKeyRef: "$TEST_TEMP_MODEL_KEY", Placeholder: true},
	}
	cfg.Chains = map[string][]string{
		string(TaskP0):     {"subq", "TEMP_MODEL"},
		string(TaskNormal): {"subq", "TEMP_MODEL"},
		string(TaskVolume): {"subq", "TEMP_MODEL"},
	}
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	opts := ProbeOptions{
		Now: func() time.Time { return now }, Lookup: lookup,
		Timeout: time.Second, InboxRoot: filepath.Join(dir, "inbox"), LaneID: cfg.LaneID,
	}
	if _, err := ProbeAll(cfg, statePath, opts); err != nil {
		t.Fatal(err)
	}
	st, err := LoadState(statePath)
	if err != nil {
		t.Fatal(err)
	}

	for _, class := range []TaskClass{TaskP0, TaskNormal, TaskVolume} {
		dec := Decide(cfg, st, class, now, lookup)
		if dec.Action != "dispatch" || dec.Channel != "subq" {
			t.Fatalf("%s healthy must use subq as main, got %+v", class, dec)
		}
	}

	// subq unavailable, TEMP_MODEL observed PASS => TEMP_MODEL can enter chain.
	st.Channels["subq"].State = CircuitOpen
	st.Channels["subq"].Classification = ClassUpstreamDown
	dec := Decide(cfg, st, TaskNormal, now, lookup)
	if dec.Action != "dispatch" || dec.Channel != "TEMP_MODEL" {
		t.Fatalf("TEMP_MODEL after observed PASS should be eligible when subq is down: %+v", dec)
	}

	// TEMP_MODEL failure resets its observation/quota and normal switches back to subq.
	upTemp.setMode("down")
	now2 := now.Add(time.Second)
	opts.Now = func() time.Time { return now2 }
	// Make subq healthy again for the fallback check while TEMP fails.
	if _, err := ProbeAll(cfg, statePath, opts); err != nil {
		t.Fatal(err)
	}
	// ProbeAll used upSubq ok and upTemp down; restore subq state if needed.
	st, _ = LoadState(statePath)
	st.Channels["subq"].State = CircuitClosed
	st.Channels["subq"].Classification = ClassOK
	st.Channels["subq"].ConsecutiveFailures = 0
	st.Channels["subq"].LastProbeAtMS = nowMS(now2)
	dec = Decide(cfg, st, TaskNormal, now2, lookup)
	if dec.Action != "dispatch" || dec.Channel != "subq" {
		t.Fatalf("TEMP_MODEL failure must switch back to subq: %+v", dec)
	}
}

func TestV2HalfOpenRequiresDouble200Recovery(t *testing.T) {
	const secret = "V2_SECRET_HALFOPEN"
	lookup := testLookup(secret)
	up := newFakeUpstream(t, secret)
	up.setMode("down")
	now := time.Date(2026, 12, 19, 7, 0, 0, 0, time.UTC)
	cfg := v2SingleConfig(up.baseURL("down"))
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	opts := ProbeOptions{
		Now: func() time.Time { return now }, Lookup: lookup,
		Timeout: time.Second, InboxRoot: filepath.Join(dir, "inbox"), LaneID: cfg.LaneID,
	}
	if _, err := ProbeAll(cfg, statePath, opts); err != nil {
		t.Fatal(err)
	}
	rep, err := ProbeAll(cfg, statePath, opts)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Results[0].State != CircuitOpen {
		t.Fatalf("second consecutive 503 should open: %+v", rep.Results[0])
	}
	openUntil := rep.Results[0].CooldownUntilMS
	now = msToTime(openUntil).Add(time.Millisecond)
	up.setMode("ok")
	rep, err = ProbeAll(cfg, statePath, opts)
	if err != nil {
		t.Fatal(err)
	}
	r := rep.Results[0]
	if r.Classification != ClassOK || r.State != CircuitClosed || r.Requests != 2 || r.CooldownUntilMS != 0 {
		t.Fatalf("half-open double-200 probe must switch back closed: %+v", r)
	}
	st, err := LoadState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if cs := st.Channels["subq"]; cs.State != CircuitClosed || cs.ConsecutiveFailures != 0 || cs.Classification != ClassOK {
		t.Fatalf("half-open double-200 state wrong: %+v", cs)
	}
	events := readAllFiles(t, filepath.Join(dir, "inbox"))
	for _, want := range []string{`"to_state":"half_open"`, `"to_state":"closed"`, `"reason":"probe_ok"`} {
		if !strings.Contains(events, want) {
			t.Fatalf("missing half-open recovery event fragment %s in %s", want, events)
		}
	}
}

func TestV2PlaceholderObservationLifecycleUsageCapAndStableBinding(t *testing.T) {
	defCfg := DefaultConfig()
	if _, err := validateAndNormalize(&defCfg); err != nil {
		t.Fatalf("default config must validate: %v", err)
	}
	if defCfg.StableModelInFlightMin != 0 || defCfg.StableModelInFlightMax != 0 || defCfg.StableModelHardCap != 0 {
		t.Fatalf("default usage envelope should be uncapped (0/0/0): min=%d max=%d cap=%d",
			defCfg.StableModelInFlightMin, defCfg.StableModelInFlightMax, defCfg.StableModelHardCap)
	}
	if !defCfg.AllowStableModelStart(0) || !defCfg.AllowStableModelStart(2) || !defCfg.AllowStableModelStart(100) {
		t.Fatalf("STABLE_MODEL should not be capped by default; no invented N+1 rejection")
	}
	// Explicit user configuration still works above the old invented cap 2.
	wide := DefaultConfig()
	wide.StableModelInFlightMin = 1
	wide.StableModelInFlightMax = 3
	wide.StableModelHardCap = 3
	if _, err := validateAndNormalize(&wide); err != nil {
		t.Fatalf("explicit envelope 1/3/3 must be accepted: %v", err)
	}
	if !wide.AllowStableModelStart(2) || wide.AllowStableModelStart(3) {
		t.Fatalf("explicit cap 3 should allow in-flight 2 and reject 3")
	}
	for _, mutate := range []func(*Config){
		func(c *Config) { c.StableModelInFlightMin = -1 },
		func(c *Config) { c.StableModelInFlightMax = -1; c.StableModelHardCap = -1 },
	} {
		bad := DefaultConfig()
		mutate(&bad)
		if _, err := validateAndNormalize(&bad); err == nil {
			t.Fatalf("negative usage envelope must be rejected: %+v", bad)
		}
	}
	// Forbidden gpt/apimoor config validation, not only runtime skip.
	for _, model := range []string{"gpt-5", "apimoor/free"} {
		bad := DefaultConfig()
		bad.Channels[0].Model = model
		if _, err := validateAndNormalize(&bad); err == nil || !strings.Contains(err.Error(), "FORBIDDEN") {
			t.Fatalf("forbidden model %q must be rejected in config validation, got %v", model, err)
		}
	}

	const secret = "V2_SECRET_PLACEHOLDER"
	lookup := testLookup(secret)
	now := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	upSubq := newFakeUpstream(t, secret)
	upTemp := newFakeUpstream(t, secret)
	cfgVal := DefaultConfig()
	cfg := &cfgVal
	cfg.LaneID = "channel-health-v2-placeholder"
	cfg.Channels = []Channel{
		{ID: StableModelID, Provider: "gptload", BaseURL: upSubq.baseURL("ok"), Model: "deepseek-v4.1-flash", APIKeyRef: "$TEST_DS_KEY", Paid: true},
		{ID: "subq", Provider: "subq", BaseURL: upSubq.baseURL("ok"), Model: "v2-subq-model", APIKeyRef: "$TEST_SUBQ_KEY"},
		{ID: TempModelID, Provider: "temp", BaseURL: upTemp.baseURL("ok"), Model: "v2-temp-model", APIKeyRef: "$TEST_TEMP_MODEL_KEY", Placeholder: true},
	}
	cfg.Chains = map[string][]string{
		string(TaskP0):     {"subq", TempModelID},
		string(TaskNormal): {"subq", TempModelID},
		string(TaskVolume): {"subq", TempModelID},
	}
	stableBefore := cfg.Channels[0]
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	opts := ProbeOptions{
		Now: func() time.Time { return now }, Lookup: lookup,
		Timeout: time.Second, InboxRoot: filepath.Join(dir, "inbox"), LaneID: cfg.LaneID,
	}
	rep, err := ProbeAll(cfg, statePath, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rep.Results {
		if !r.ObservedPass || r.Quota != 1 {
			t.Fatalf("successful observation must set PASS/quota1: %+v", r)
		}
	}
	if cfg.Channels[0] != stableBefore {
		t.Fatalf("probe/failover must never rewrite STABLE_MODEL binding: before=%+v after=%+v", stableBefore, cfg.Channels[0])
	}

	// TEMP fails (single 503): observation/quota reset to 0 immediately; normal
	// switches back to subq and the TEMP rejection is observable in state.
	upTemp.setMode("down")
	opts.Now = func() time.Time { return now.Add(time.Second) }
	rep, err = ProbeAll(cfg, statePath, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rep.Results {
		if r.Channel == TempModelID {
			if r.State != CircuitClosed || r.ObservedPass || r.Quota != 0 || r.ConsecutiveFailures != 1 {
				t.Fatalf("TEMP failure must reset observation/quota while counting: %+v", r)
			}
		}
	}
	st, err := LoadState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	dec := Decide(cfg, st, TaskNormal, now.Add(2*time.Second), lookup)
	if dec.Action != "dispatch" || dec.Channel != "subq" || dec.Reason != "temp_model_failed_fallback_subq" {
		t.Fatalf("TEMP failure must switch back to subq: %+v", dec)
	}

	// Unobserved placeholder (quota 0) must not enter chain even if subq open;
	// STABLE_MODEL stable fallback is used and its binding remains unchanged.
	st.Channels["subq"].State = CircuitOpen
	st.Channels["subq"].Classification = ClassUpstreamDown
	st.Channels["subq"].ObservedPass = false
	st.Channels["subq"].Quota = 0
	dec = Decide(cfg, st, TaskNormal, now.Add(2*time.Second), lookup)
	if dec.Action != "dispatch" || dec.Channel != StableModelID || dec.Reason != "stable_model_fallback" {
		t.Fatalf("unobserved TEMP must skip to STABLE_MODEL fallback: %+v", dec)
	}
	if dec.StableModelBinding != "gptload/deepseek-v4.1-flash" {
		t.Fatalf("STABLE_MODEL binding changed during failover: %+v", dec)
	}
	if cfg.Channels[0] != stableBefore {
		t.Fatalf("failover mutated STABLE_MODEL config binding")
	}
}

func TestV2FamilyChainOrderAndForbiddenExclusion(t *testing.T) {
	const secret = "V2_SECRET_FAMILIES"
	lookup := testLookup(secret)
	now := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	baseURL := "http://127.0.0.1:1"
	cfgVal := DefaultConfig()
	cfg := &cfgVal
	cfg.LaneID = "channel-health-v2-families"
	cfg.Channels = []Channel{
		{ID: "minimax", Provider: "minimax", BaseURL: baseURL, Model: "minimax-m2", APIKeyRef: "$TEST_SUBQ_KEY"},
		{ID: "claude-sonnet", Provider: "claude", BaseURL: baseURL, Model: "claude-sonnet", APIKeyRef: "$TEST_SUBQ_KEY"},
		{ID: "hy-x", Provider: "hy", BaseURL: baseURL, Model: "hy-x", APIKeyRef: "$TEST_SUBQ_KEY"},
		{ID: "gemini-lite-b", Provider: "gemini-lite", BaseURL: baseURL, Model: "gemini-lite-b", APIKeyRef: "$TEST_SUBQ_KEY"},
		{ID: "gemini-lite-a", Provider: "gemini-lite", BaseURL: baseURL, Model: "gemini-lite-a", APIKeyRef: "$TEST_SUBQ_KEY"},
		{ID: "subq", Provider: "subq", BaseURL: baseURL, Model: "v2-subq-model", APIKeyRef: "$TEST_SUBQ_KEY"},
		{ID: TempModelID, Provider: "temp", BaseURL: baseURL, Model: "v2-temp-model", APIKeyRef: "$TEST_TEMP_MODEL_KEY", Placeholder: true},
		{ID: "gpt", Provider: "gpt", BaseURL: baseURL, Model: "gpt-5", APIKeyRef: "$TEST_SUBQ_KEY"},
		{ID: "apimoor", Provider: "apimoor", BaseURL: baseURL, Model: "apimoor-x", APIKeyRef: "$TEST_SUBQ_KEY"},
	}
	cfg.Chains = map[string][]string{
		string(TaskNormal): {"subq", TempModelID, "openrouter/free", "gemini-lite", "hy", "claude", "minimax"},
	}
	st := newStateForConfig(cfg, t, now, lookup)
	st.Channels["subq"].State = CircuitOpen
	st.Channels["subq"].Classification = ClassUpstreamDown
	st.Channels[TempModelID].ObservedPass = false
	st.Channels[TempModelID].Quota = 0
	// TEMP quota 0 => skipped; unknown openrouter/free => unknown; gemini family
	// expands in config order (b then a); then hy -> claude -> minimax.
	wantOrder := []string{"gemini-lite-b", "gemini-lite-a", "hy-x", "claude-sonnet", "minimax"}
	for _, want := range wantOrder {
		dec := Decide(cfg, st, TaskNormal, now, lookup)
		if dec.Action != "dispatch" || dec.Channel != want {
			t.Fatalf("family chain order: want %s, got %+v", want, dec)
		}
		st.Channels[want].State = CircuitOpen
		st.Channels[want].Classification = ClassUpstreamDown
	}
	dec := Decide(cfg, st, TaskNormal, now, lookup)
	if dec.Action != "no_dispatch" || dec.Alert {
		// No STABLE_MODEL in this config, all chain entries unavailable.
		if dec.Action != "no_dispatch" {
			t.Fatalf("all family chain dead should no_dispatch: %+v", dec)
		}
	}
	rej := strings.Join(dec.Rejected, ",")
	if strings.Contains(dec.Channel, "gpt") || strings.Contains(dec.Channel, "apimoor") {
		t.Fatalf("forbidden family selected: %+v", dec)
	}
	if !strings.Contains(rej, TempModelID+":placeholder_not_observed_quota_zero") {
		t.Fatalf("placeholder gate missing from rejected: %+v", dec)
	}
	// Forbidden channels present in config but absent from chain are never selected.
	if dec.Channel == "gpt" || dec.Channel == "apimoor" {
		t.Fatalf("forbidden channel selected: %+v", dec)
	}
}
