package channelhealth

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeUpstream struct {
	server *httptest.Server
	mu     sync.Mutex
	mode   string

	requestFailures []string
	seenBearerOK    bool
	seenToolRequest bool
	seenUA          string
	seenSession     string
	requests        int
	secret          string
}

func newFakeUpstream(t *testing.T, secret string) *fakeUpstream {
	t.Helper()
	f := &fakeUpstream{mode: "ok", secret: secret}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeUpstream) setMode(mode string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode = mode
}

func (f *fakeUpstream) resetObserved() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requestFailures = nil
	f.seenBearerOK = false
	f.seenToolRequest = false
	f.seenUA = ""
	f.seenSession = ""
	f.requests = 0
}

func (f *fakeUpstream) baseURL(mode string) string { return f.server.URL + "/" + mode }

func (f *fakeUpstream) fail(msg string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requestFailures = append(f.requestFailures, strings.TrimSpace(msg))
}

func (f *fakeUpstream) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	mode := f.mode
	secret := f.secret
	f.requests++
	f.mu.Unlock()

	path := strings.TrimPrefix(r.URL.Path, "/")
	parts := strings.Split(path, "/")
	if len(parts) != 3 || parts[1] != "chat" || parts[2] != "completions" {
		http.Error(w, `{"error":{"code":"BAD_PATH"}}`, http.StatusNotFound)
		return
	}
	ua := r.Header.Get("User-Agent")
	session := r.Header.Get("x-opencode-session")
	f.mu.Lock()
	f.seenUA = ua
	f.seenSession = session
	if r.Header.Get("Authorization") == "Bearer "+secret {
		f.seenBearerOK = true
	} else {
		f.requestFailures = append(f.requestFailures, "missing bearer credential injection")
	}
	if ua != DefaultUserAgent {
		f.requestFailures = append(f.requestFailures, "unexpected user-agent "+ua)
	}
	if session != DefaultSessionID {
		f.requestFailures = append(f.requestFailures, "unexpected x-opencode-session")
	}
	f.mu.Unlock()

	body, _ := io.ReadAll(r.Body)
	var req map[string]any
	_ = json.Unmarshal(body, &req)
	if _, ok := req["model"].(string); !ok {
		f.fail("missing model")
	}
	tools, _ := req["tools"].([]any)
	isTool := len(tools) > 0
	if isTool {
		if _, ok := req["tool_choice"]; !ok {
			f.fail("tool probe missing tool_choice")
		}
		f.mu.Lock()
		f.seenToolRequest = true
		f.mu.Unlock()
	}

	w.Header().Set("Content-Type", "application/json")
	switch mode {
	case "ok":
		if isTool {
			io.WriteString(w, `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"bridge_health_probe","arguments":"{\"ping\":\"ok\"}"}}]}}]}`)
		} else {
			io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"OK"}}]}`)
		}
	case "auth":
		w.WriteHeader(http.StatusUnauthorized)
		// Echo the secret and a raw marker to prove response bodies are never
		// persisted or printed by the health layer.
		io.WriteString(w, `{"error":{"code":"API_KEY_DISABLED","message":"RAW_BODY_LEAK_MARKER `+secret+`"}}`)
	case "rate":
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"error":{"code":"RATE_LIMITED","message":"RAW_BODY_LEAK_MARKER"}}`)
	case "down":
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, `{"error":{"code":"UPSTREAM_UNAVAILABLE","message":"RAW_BODY_LEAK_MARKER"}}`)
	case "slow":
		time.Sleep(150 * time.Millisecond)
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"late"}}]}`)
	case "malformed_chat":
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":""}}]}`)
	case "malformed_tool":
		if isTool {
			io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"text only"}}]}`)
		} else {
			io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`)
		}
	default:
		f.fail("unknown mode " + mode)
		http.Error(w, `{"error":{"code":"UNKNOWN_MODE"}}`, http.StatusBadRequest)
	}
}

func testLookup(secret string) func(string) (string, bool) {
	env := map[string]string{
		"TEST_DS_KEY":         secret,
		"TEST_SUBQ_KEY":       secret,
		"TEST_TEMP_MODEL_KEY": secret,
	}
	return func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}
}

func testConfig(baseURL string) *Config {
	cfg := DefaultConfig()
	cfg.LaneID = "channel-health-test"
	cfg.FreshnessS = 300
	cfg.ShortCooldownS = 30
	cfg.MaxCooldownS = 240
	cfg.ProbeTimeoutS = 5
	for i := range cfg.Channels {
		ch := &cfg.Channels[i]
		ch.BaseURL = baseURL
		ch.Model = "health-model-" + strings.ToLower(ch.ID)
		ch.Placeholder = ch.ID == TempModelID
		switch ch.ID {
		case StableModelID:
			ch.APIKeyRef = "$TEST_DS_KEY"
			ch.Paid = true
		case TempModelID:
			ch.APIKeyRef = "$TEST_TEMP_MODEL_KEY"
			ch.Paid = false
		default:
			ch.APIKeyRef = "$TEST_SUBQ_KEY"
			ch.Paid = false
		}
	}
	return &cfg
}

func readAllFiles(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		b.Write(raw)
		b.WriteByte('\n')
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return b.String()
}

func TestForbiddenModelRejectedInConfigAndNeverSelected(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "cfg.json")
	raw := `{
		"channels": [
			{"id":"DS","provider":"gptload","base_url":"http://127.0.0.1:1/v1","model":"gptload/deepseek-v4.1-flash-1214","api_key_ref":"$TEST_DS_KEY","paid":true}
		],
		"chains": {"p0":["DS"],"normal":["DS"],"volume":["DS"]}
	}`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	_, warnings, err := LoadConfig(cfgPath)
	if err == nil || !strings.Contains(err.Error(), ForbiddenModel) || !strings.Contains(err.Error(), "FORBIDDEN") {
		t.Fatalf("expected forbidden model config error, got err=%v warnings=%v", err, warnings)
	}
	if len(warnings) == 0 || !strings.Contains(strings.Join(warnings, "\n"), ForbiddenModel) {
		t.Fatalf("expected forbidden model warning, got %v", warnings)
	}

	// Manually injected forbidden model (bypassing LoadConfig validation) must
	// still be refused by Decide.
	cfg := testConfig("http://127.0.0.1:1")
	cfg.Channels[0].Model = "gptload/" + ForbiddenModel
	cfg.Chains[string(TaskP0)] = []string{StableModelID}
	st := newStateForConfig(cfg, t, time.Now().UTC(), testLookup("secret-forbidden-test"))
	dec := Decide(cfg, st, TaskP0, time.Now().UTC(), testLookup("secret-forbidden-test"))
	if dec.Action != "no_dispatch" || dec.Channel != "" {
		t.Fatalf("forbidden 1214 selected: %+v", dec)
	}
	if !dec.Alert || !strings.Contains(strings.Join(dec.Rejected, ","), "forbidden_model") {
		t.Fatalf("forbidden rejection must alert and record rejected reason: %+v", dec)
	}
	if dec.ChannelModel != "" {
		t.Fatalf("forbidden model leaked into decision channel_model: %q", dec.ChannelModel)
	}
	// Even if a second healthy channel follows the forbidden one, it is
	// selected only with an alert for the rejected forbidden entry.
	cfg2 := testConfig("http://127.0.0.1:1")
	cfg2.Channels[0].Model = "gptload/" + ForbiddenModel
	cfg2.Chains[string(TaskP0)] = []string{StableModelID, "subq"}
	dec2 := Decide(cfg2, st, TaskP0, time.Now().UTC(), testLookup("secret-forbidden-test"))
	if dec2.Action != "dispatch" || dec2.Channel != "subq" || !dec2.Alert {
		t.Fatalf("expected degradation around forbidden entry with alert, got %+v", dec2)
	}

	// Chain entries themselves also reject the forbidden token.
	cfg3 := testConfig("http://127.0.0.1:1")
	cfg3.Chains[string(TaskP0)] = []string{ForbiddenModel, "subq"}
	dec3 := Decide(cfg3, st, TaskP0, time.Now().UTC(), testLookup("secret-forbidden-test"))
	if dec3.Action != "dispatch" || dec3.Channel != "subq" || !dec3.Alert ||
		!strings.Contains(strings.Join(dec3.Rejected, ","), "forbidden_model") {
		t.Fatalf("forbidden chain entry not rejected with alert: %+v", dec3)
	}
}

func TestAuthCooldownMinimumSixHours(t *testing.T) {
	cfg := testConfig("http://127.0.0.1:1")
	cfg.AuthCooldownS = 3600
	if _, err := validateAndNormalize(cfg); err == nil {
		t.Fatalf("expected auth_cooldown_s below 6h to be rejected")
	}
}

func TestProbeClassificationsCooldownAndNoSecretLeak(t *testing.T) {
	const secret = "TOP_SECRET_CHANNEL_HEALTH_VALUE"
	up := newFakeUpstream(t, secret)
	baseNow := time.Date(2026, 12, 19, 0, 30, 0, 0, time.UTC)

	cases := []struct {
		mode       string
		wantClass  Classification
		wantCode   string
		wantReqs   int
		wantStage  string
		transient  bool
		wantEvents int
	}{
		{"ok", ClassOK, "", 2, "tool", false, 0},
		{"auth", ClassAuthDisabled, "API_KEY_DISABLED", 1, "chat", false, 1},
		{"rate", ClassRateLimited, "RATE_LIMITED", 1, "chat", true, 1},
		{"down", ClassUpstreamDown, "UPSTREAM_UNAVAILABLE", 1, "chat", true, 1},
		{"slow", ClassTimeout, "timeout", 1, "chat", true, 1},
		{"malformed_chat", ClassMalformed, "missing_message_content", 1, "chat", true, 1},
		{"malformed_tool", ClassMalformed, "missing_tool_calls", 2, "tool", true, 1},
	}
	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			up.setMode(tc.mode)
			up.resetObserved()
			dir := t.TempDir()
			cfg := testConfig(up.baseURL(tc.mode))
			cfg.StatePath = filepath.Join(dir, "state", "channel-health.json")
			cfg.InboxRoot = filepath.Join(dir, "inbox")
			now := baseNow
			opts := ProbeOptions{
				Now:       func() time.Time { return now },
				Lookup:    testLookup(secret),
				Timeout:   40 * time.Millisecond,
				InboxRoot: cfg.InboxRoot,
				LaneID:    cfg.LaneID,
				Branch:    "fix/channel-health-failover-20261219",
				Commit:    "testcommit",
			}
			passes := 1
			if tc.transient {
				passes = 2
			}
			for pass := 1; pass <= passes; pass++ {
				up.resetObserved()
				rep, err := ProbeAll(cfg, cfg.StatePath, opts)
				if err != nil {
					t.Fatalf("ProbeAll pass %d: %v", pass, err)
				}
				if len(rep.Errors) != 0 {
					t.Fatalf("unexpected report errors: %v", rep.Errors)
				}
				if len(rep.Results) != len(cfg.Channels) {
					t.Fatalf("want %d results, got %d", len(cfg.Channels), len(rep.Results))
				}
				openNow := tc.mode == "auth" || (tc.transient && pass == 2)
				for _, r := range rep.Results {
					if r.Classification != tc.wantClass {
						t.Fatalf("%s classification=%s want %s (code=%s)", r.Channel, r.Classification, tc.wantClass, r.Code)
					}
					if tc.wantCode != "" && r.Code != tc.wantCode {
						t.Fatalf("%s code=%s want %s", r.Channel, r.Code, tc.wantCode)
					}
					if r.Requests != tc.wantReqs {
						t.Fatalf("%s requests=%d want %d", r.Channel, r.Requests, tc.wantReqs)
					}
					if r.Stage != tc.wantStage {
						t.Fatalf("%s stage=%s want %s", r.Channel, r.Stage, tc.wantStage)
					}
					if tc.wantClass == ClassOK {
						if r.State != CircuitClosed || r.CooldownUntilMS != 0 || !r.ObservedPass || r.Quota != 1 {
							t.Fatalf("%s ok result wrong state/cooldown/observation: %+v", r.Channel, r)
						}
					} else if openNow {
						wantFailures := 2
						if tc.mode == "auth" {
							wantFailures = 1
						}
						if r.State != CircuitOpen || r.ConsecutiveFailures != wantFailures || r.ObservedPass || r.Quota != 0 {
							t.Fatalf("%s expected open/failures=%d/observation reset, got %+v", r.Channel, wantFailures, r)
						}
						wantCooldown := 60 * time.Second
						if tc.mode == "auth" {
							wantCooldown = DefaultAuthCooldown
						}
						wantUntil := nowMS(now) + wantCooldown.Milliseconds()
						if r.CooldownUntilMS != wantUntil {
							t.Fatalf("%s cooldown_until_ms=%d want %d", r.Channel, r.CooldownUntilMS, wantUntil)
						}
					} else {
						if r.State != CircuitClosed || r.CooldownUntilMS != 0 || r.ConsecutiveFailures != 1 || r.ObservedPass || r.Quota != 0 {
							t.Fatalf("%s single transient must only count and reset observation: %+v", r.Channel, r)
						}
					}
				}
				up.mu.Lock()
				failures := append([]string(nil), up.requestFailures...)
				bearerOK := up.seenBearerOK
				toolSeen := up.seenToolRequest
				ua := up.seenUA
				session := up.seenSession
				up.mu.Unlock()
				if len(failures) != 0 {
					t.Fatalf("fake upstream request assertion failures: %v", failures)
				}
				if !bearerOK || ua != DefaultUserAgent || session != DefaultSessionID {
					t.Fatalf("gateway headers/credential injection wrong: bearer=%v ua=%q session=%q", bearerOK, ua, session)
				}
				if tc.wantStage == "tool" && !toolSeen {
					t.Fatalf("tool probe request with tools definition was not observed")
				}

				// State, events, report must never contain the secret or raw body.
				stateRaw, err := os.ReadFile(cfg.StatePath)
				if err != nil {
					t.Fatal(err)
				}
				reportRaw, _ := json.Marshal(rep)
				eventsRaw := readAllFiles(t, cfg.InboxRoot)
				combined := string(stateRaw) + string(reportRaw) + eventsRaw
				if strings.Contains(combined, secret) || strings.Contains(combined, "RAW_BODY_LEAK_MARKER") {
					t.Fatalf("secret or raw upstream body leaked into persisted/report output")
				}
				if _, err := os.Stat(cfg.StatePath); err != nil {
					t.Fatalf("state file missing: %v", err)
				}
			}
			if tc.wantEvents > 0 {
				evFiles, _ := filepath.Glob(filepath.Join(cfg.InboxRoot, cfg.LaneID, "*-milestone-*.json"))
				if len(evFiles) != len(cfg.Channels) {
					t.Fatalf("want %d transition events, got %d", len(cfg.Channels), len(evFiles))
				}
				raw, _ := os.ReadFile(evFiles[0])
				var ev TransitionEvent
				if err := json.Unmarshal(raw, &ev); err != nil {
					t.Fatal(err)
				}
				if ev.Kind != "milestone" || ev.Channel == "" || ev.Classification == "" ||
					ev.ToState != string(CircuitOpen) || ev.CooldownUntilMS == 0 || ev.CooldownUntil == "" {
					t.Fatalf("transition event missing channel/classification/cooldown: %+v", ev)
				}
				if ev.LaneID != cfg.LaneID || ev.Branch == "" || ev.Commit == "" {
					t.Fatalf("transition event missing lane/context: %+v", ev)
				}
			}
		})
	}
}

func TestOpenCooldownSkipHalfOpenExponentialRecovery(t *testing.T) {
	const secret = "TOP_SECRET_CHANNEL_HEALTH_HALFOPEN"
	up := newFakeUpstream(t, secret)
	up.setMode("down")
	dir := t.TempDir()
	cfg := testConfig(up.baseURL("down"))
	cfg.StatePath = filepath.Join(dir, "state.json")
	cfg.InboxRoot = filepath.Join(dir, "inbox")
	now := time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC)
	opts := ProbeOptions{
		Now:       func() time.Time { return now },
		Lookup:    testLookup(secret),
		Timeout:   time.Second,
		InboxRoot: cfg.InboxRoot,
		LaneID:    cfg.LaneID,
	}

	// First 503 only counts: still closed, no cooldown, quota/observation reset.
	rep, err := ProbeAll(cfg, cfg.StatePath, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rep.Results {
		if r.Classification != ClassUpstreamDown || r.State != CircuitClosed ||
			r.ConsecutiveFailures != 1 || r.CooldownUntilMS != 0 || r.ObservedPass || r.Quota != 0 {
			t.Fatalf("first failure must only count: %+v", r)
		}
	}

	// Second consecutive 503 opens with exponential cooldown 60s (30s*2).
	rep, err = ProbeAll(cfg, cfg.StatePath, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rep.Results {
		if r.Classification != ClassUpstreamDown || r.State != CircuitOpen ||
			r.ConsecutiveFailures != 2 || r.CooldownUntilMS != nowMS(now)+60_000 {
			t.Fatalf("second consecutive failure wrong: %+v", r)
		}
	}

	// Inside cooldown: skipped, zero requests, still open.
	up.resetObserved()
	now = now.Add(10 * time.Second)
	rep, err = ProbeAll(cfg, cfg.StatePath, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rep.Results {
		if !r.Skipped || r.State != CircuitOpen || r.Requests != 0 || r.Code != "cooldown_active" {
			t.Fatalf("cooldown should skip probe: %+v", r)
		}
	}
	up.mu.Lock()
	reqs := up.requests
	up.mu.Unlock()
	if reqs != 0 {
		t.Fatalf("upstream received %d requests during cooldown", reqs)
	}

	// After cooldown expires and upstream still fails: half_open single probe
	// happens, then exponential backoff doubles to 120s and failures=3.
	now = now.Add(51 * time.Second)
	rep, err = ProbeAll(cfg, cfg.StatePath, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rep.Results {
		if r.Classification != ClassUpstreamDown || r.State != CircuitOpen || r.Requests != 1 {
			t.Fatalf("half-open failure probe wrong: %+v", r)
		}
		if r.CooldownUntilMS != nowMS(now)+120_000 || r.ConsecutiveFailures != 3 {
			t.Fatalf("expected 120s cooldown/failures=3, got %+v", r)
		}
	}

	// Next half-open probe succeeds => closed, failures reset; recovery requires
	// the chat+tool double-200 probe (2 requests).
	now = now.Add(121 * time.Second)
	up.setMode("ok")
	up.resetObserved()
	rep, err = ProbeAll(cfg, cfg.StatePath, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rep.Results {
		if r.Classification != ClassOK || r.State != CircuitClosed || r.Requests != 2 ||
			r.CooldownUntilMS != 0 || !r.ObservedPass || r.Quota != 1 {
			t.Fatalf("recovery probe wrong: %+v", r)
		}
	}
	st, _ := LoadState(cfg.StatePath)
	for _, ch := range cfg.Channels {
		cs := st.Channels[ch.ID]
		if cs.State != CircuitClosed || cs.Classification != ClassOK || cs.ConsecutiveFailures != 0 ||
			!cs.ObservedPass || cs.Quota != 1 {
			t.Fatalf("%s not recovered: %+v", ch.ID, cs)
		}
	}
	events := readAllFiles(t, cfg.InboxRoot)
	for _, want := range []string{`"from_state":"open"`, `"to_state":"half_open"`, `"to_state":"closed"`, `"reason":"cooldown_elapsed"`} {
		if !strings.Contains(events, want) {
			t.Fatalf("missing transition event fragment %s in events:\n%s", want, events)
		}
	}
}

func TestAuthDisabledLongCooldownAndConfigChangeReset(t *testing.T) {
	const secret = "TOP_SECRET_CHANNEL_HEALTH_AUTH"
	up := newFakeUpstream(t, secret)
	up.setMode("auth")
	dir := t.TempDir()
	cfg := testConfig(up.baseURL("auth"))
	cfg.StatePath = filepath.Join(dir, "state.json")
	cfg.InboxRoot = filepath.Join(dir, "inbox")
	now := time.Date(2026, 12, 19, 2, 0, 0, 0, time.UTC)
	opts := ProbeOptions{
		Now:       func() time.Time { return now },
		Lookup:    testLookup(secret),
		Timeout:   time.Second,
		InboxRoot: cfg.InboxRoot,
		LaneID:    cfg.LaneID,
	}
	rep, err := ProbeAll(cfg, cfg.StatePath, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rep.Results {
		if r.Classification != ClassAuthDisabled || r.State != CircuitOpen || r.CooldownUntilMS != nowMS(now)+6*3600*1000 {
			t.Fatalf("auth_disabled cooldown wrong: %+v", r)
		}
	}
	// 5h later still skipped (long auth cooldown).
	now = now.Add(5 * time.Hour)
	up.resetObserved()
	rep, err = ProbeAll(cfg, cfg.StatePath, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rep.Results {
		if !r.Skipped || r.Classification != ClassAuthDisabled || r.Requests != 0 {
			t.Fatalf("auth cooldown should still skip after 5h: %+v", r)
		}
	}
	// Config change to a different model resets auth_disabled immediately.
	up.setMode("ok")
	up.resetObserved()
	now = now.Add(1 * time.Minute)
	cfg2 := *cfg
	cfg2.Channels = append([]Channel(nil), cfg.Channels...)
	for i := range cfg2.Channels {
		cfg2.Channels[i].Model = cfg2.Channels[i].Model + "-v2"
	}
	rep, err = ProbeAll(&cfg2, cfg2.StatePath, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rep.Results {
		if r.Classification != ClassOK || r.State != CircuitClosed || r.Requests != 2 {
			t.Fatalf("config change should reset auth_disabled and probe: %+v", r)
		}
	}
	events := readAllFiles(t, cfg.InboxRoot)
	for _, want := range []string{`"reason":"config_changed"`, `"from_state":"open"`, `"to_state":"half_open"`} {
		if !strings.Contains(events, want) {
			t.Fatalf("missing config-change event %s", want)
		}
	}
}

func newStateForConfig(cfg *Config, t *testing.T, now time.Time, lookup func(string) (string, bool)) *StateFile {
	t.Helper()
	st := newState()
	for _, ch := range cfg.Channels {
		st.Channels[ch.ID] = &ChannelState{
			ID:             ch.ID,
			State:          CircuitClosed,
			Classification: ClassOK,
			LastProbeAtMS:  nowMS(now),
			LastOKAtMS:     nowMS(now),
			ConfigHash:     ChannelConfigHash(ch, lookup),
			ObservedPass:   true,
			Quota:          1,
		}
	}
	st.UpdatedAt = nowMS(now)
	return st
}

func TestStatusMissingIsNoDataNotHealthyAndStaleness(t *testing.T) {
	const secret = "TOP_SECRET_CHANNEL_HEALTH_STATUS"
	lookup := testLookup(secret)
	dir := t.TempDir()
	cfg := testConfig("http://127.0.0.1:1")
	cfg.StatePath = filepath.Join(dir, "missing-state.json")

	missingStatus, err := BuildStatus(cfg, cfg.StatePath, StatusOptions{Lookup: lookup})
	if err != nil {
		t.Fatalf("missing state must be empty state, not error: %v", err)
	}
	if !missingStatus.StateMissing || missingStatus.Summary.NoData != len(cfg.Channels) || missingStatus.Summary.Healthy != 0 {
		t.Fatalf("missing state summary wrong: %+v", missingStatus.Summary)
	}
	for _, ch := range missingStatus.Channels {
		if ch.Healthy || ch.State != CircuitNoData || ch.Classification != ClassNoData || ch.Fresh {
			t.Fatalf("missing entry must be no_data/not healthy: %+v", ch)
		}
	}
	if len(missingStatus.NoDataChannels) != len(cfg.Channels) {
		t.Fatalf("missing no_data_channels: %v", missingStatus.NoDataChannels)
	}

	// After a real successful probe against local fake upstream, status is
	// healthy and fresh; after TTL it becomes stale and not healthy.
	const secret2 = "TOP_SECRET_CHANNEL_HEALTH_STATUS2"
	up := newFakeUpstream(t, secret2)
	weird := testConfig(up.baseURL("ok"))
	weird.StatePath = filepath.Join(dir, "state.json")
	weird.InboxRoot = filepath.Join(dir, "inbox")
	now := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	lookup2 := testLookup(secret2)
	_, err = ProbeAll(weird, weird.StatePath, ProbeOptions{
		Now: func() time.Time { return now }, Lookup: lookup2,
		Timeout: time.Second, InboxRoot: weird.InboxRoot, LaneID: weird.LaneID,
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := BuildStatus(weird, weird.StatePath, StatusOptions{Now: func() time.Time { return now }, Lookup: lookup2})
	if err != nil {
		t.Fatal(err)
	}
	if st.Summary.Healthy != len(weird.Channels) || st.StateMissing {
		t.Fatalf("health status should be 3 healthy, got %+v", st.Summary)
	}
	for _, ch := range st.Channels {
		if !ch.Healthy || !ch.Fresh || ch.Stale || ch.LastProbeAtMS == 0 || ch.AgeS != 0 {
			t.Fatalf("fresh healthy entry wrong: %+v", ch)
		}
	}
	later := now.Add(301 * time.Second)
	st, err = BuildStatus(weird, weird.StatePath, StatusOptions{Now: func() time.Time { return later }, Lookup: lookup2})
	if err != nil {
		t.Fatal(err)
	}
	if st.Summary.Healthy != 0 || st.Summary.Unhealthy != len(weird.Channels) {
		t.Fatalf("stale status should be unhealthy: %+v", st.Summary)
	}
	for _, ch := range st.Channels {
		if ch.Healthy || ch.Fresh || !ch.Stale || ch.AgeS != 301 {
			t.Fatalf("stale entry wrong: %+v", ch)
		}
	}
	raw, _ := json.Marshal(st)
	if strings.Contains(string(raw), secret2) {
		t.Fatalf("secret leaked into status JSON")
	}
}

func TestDecideP0NormalVolumeRules(t *testing.T) {
	const secret = "TOP_SECRET_CHANNEL_HEALTH_DECIDE"
	lookup := testLookup(secret)
	now := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	cfg := testConfig("http://127.0.0.1:1")

	// All healthy: subq is primary for every task class under finalized usage.
	st := newStateForConfig(cfg, t, now, lookup)
	for _, class := range []TaskClass{TaskP0, TaskNormal, TaskVolume} {
		dec := Decide(cfg, st, class, now, lookup)
		wantReason := string(class) + "_primary_ok"
		if class == TaskVolume {
			wantReason = "volume_primary_ok"
		}
		if dec.Action != "dispatch" || dec.Channel != "subq" || dec.Reason != wantReason || dec.Degraded || dec.Alert {
			t.Fatalf("%s healthy should use subq primary: %+v", class, dec)
		}
		if dec.StableModelBinding != "gptload/health-model-stable_model" || dec.UsagePolicy.Primary != "subq" ||
			dec.UsagePolicy.StableModelInFlightMin != 0 || dec.UsagePolicy.StableModelInFlightMax != 0 ||
			dec.UsagePolicy.StableModelHardCap != 0 {
			t.Fatalf("%s usage policy wrong: %+v", class, dec)
		}
	}

	// TEMP_MODEL failure resets observation/quota and normal reports fallback to subq.
	stTEMPFail := newStateForConfig(cfg, t, now, lookup)
	stTEMPFail.Channels[TempModelID].State = CircuitClosed
	stTEMPFail.Channels[TempModelID].Classification = ClassRateLimited
	stTEMPFail.Channels[TempModelID].ConsecutiveFailures = 1
	stTEMPFail.Channels[TempModelID].ObservedPass = false
	stTEMPFail.Channels[TempModelID].Quota = 0
	dec := Decide(cfg, stTEMPFail, TaskNormal, now, lookup)
	if dec.Action != "dispatch" || dec.Channel != "subq" || dec.Reason != "temp_model_failed_fallback_subq" || !dec.Degraded {
		t.Fatalf("TEMP_MODEL failure must fall back to subq: %+v", dec)
	}

	// subq unavailable with TEMP_MODEL observed PASS => TEMP_MODEL is next.
	stSubqOpen := newStateForConfig(cfg, t, now, lookup)
	stSubqOpen.Channels["subq"].State = CircuitOpen
	stSubqOpen.Channels["subq"].Classification = ClassUpstreamDown
	stSubqOpen.Channels["subq"].ObservedPass = false
	stSubqOpen.Channels["subq"].Quota = 0
	dec = Decide(cfg, stSubqOpen, TaskP0, now, lookup)
	if dec.Action != "dispatch" || dec.Channel != TempModelID || !dec.Degraded || !dec.Alert ||
		dec.Reason != "p0_primary_unhealthy_degraded_to_TEMP_MODEL" {
		t.Fatalf("P0 subq failure should degrade to observed TEMP_MODEL with alert: %+v", dec)
	}
	dec = Decide(cfg, stSubqOpen, TaskNormal, now, lookup)
	if dec.Action != "dispatch" || dec.Channel != TempModelID || dec.Reason != "normal_fallback_TEMP_MODEL" || !dec.Degraded {
		t.Fatalf("normal should fall back to observed TEMP_MODEL when subq is open: %+v", dec)
	}

	// Unobserved TEMP_MODEL (quota 0) never enters the chain.
	stTempUnobserved := newStateForConfig(cfg, t, now, lookup)
	stSubqUnobs := *stTempUnobserved
	stSubqUnobs.Channels = map[string]*ChannelState{}
	for id, cs := range stTempUnobserved.Channels {
		cp := *cs
		stSubqUnobs.Channels[id] = &cp
	}
	stSubqUnobs.Channels["subq"].State = CircuitOpen
	stSubqUnobs.Channels["subq"].Classification = ClassRateLimited
	stSubqUnobs.Channels[TempModelID].ObservedPass = false
	stSubqUnobs.Channels[TempModelID].Quota = 0
	dec = Decide(cfg, &stSubqUnobs, TaskNormal, now, lookup)
	if dec.Action != "dispatch" || dec.Channel == TempModelID ||
		!strings.Contains(strings.Join(dec.Rejected, ","), TempModelID+":placeholder_not_observed_quota_zero") {
		t.Fatalf("unobserved TEMP_MODEL must not enter chain: %+v", dec)
	}

	// All transfer chain channels dead, STABLE_MODEL healthy => P0/normal use
	// stable fallback without rewriting the binding; volume never paid-falls-back.
	stStableOnly := newStateForConfig(cfg, t, now, lookup)
	for _, ch := range cfg.Channels {
		if ch.ID == StableModelID {
			continue
		}
		stStableOnly.Channels[ch.ID].State = CircuitOpen
		stStableOnly.Channels[ch.ID].Classification = ClassUpstreamDown
		stStableOnly.Channels[ch.ID].ObservedPass = false
		stStableOnly.Channels[ch.ID].Quota = 0
	}
	beforeBinding := stStableOnly.Channels[StableModelID].ConfigHash
	dec = Decide(cfg, stStableOnly, TaskP0, now, lookup)
	if dec.Action != "dispatch" || dec.Channel != StableModelID || dec.Reason != "stable_model_fallback" ||
		!dec.Degraded || !dec.Alert || dec.StableModelBinding != "gptload/health-model-stable_model" {
		t.Fatalf("P0 should use STABLE_MODEL stable fallback with alert: %+v", dec)
	}
	dec = Decide(cfg, stStableOnly, TaskNormal, now, lookup)
	if dec.Action != "dispatch" || dec.Channel != StableModelID || dec.Reason != "stable_model_fallback" || !dec.Degraded {
		t.Fatalf("normal should use STABLE_MODEL stable fallback: %+v", dec)
	}
	if stStableOnly.Channels[StableModelID].ConfigHash != beforeBinding {
		t.Fatalf("failover must not rewrite STABLE_MODEL binding/state")
	}
	dec = Decide(cfg, stStableOnly, TaskVolume, now, lookup)
	if dec.Action != "no_dispatch" || dec.Channel != "" || !dec.Alert ||
		!strings.Contains(strings.Join(dec.Rejected, ","), StableModelID+":paid_fallback_suppressed") ||
		dec.Reason != "volume_no_healthy_free_channel_paid_suppressed" {
		t.Fatalf("volume must not fall back to paid STABLE_MODEL: %+v", dec)
	}

	// All dead including STABLE_MODEL => no_dispatch; P0 alerts.
	stAllDead := newStateForConfig(cfg, t, now, lookup)
	for _, ch := range cfg.Channels {
		stAllDead.Channels[ch.ID].State = CircuitOpen
		stAllDead.Channels[ch.ID].Classification = ClassUpstreamDown
		stAllDead.Channels[ch.ID].ObservedPass = false
		stAllDead.Channels[ch.ID].Quota = 0
	}
	dec = Decide(cfg, stAllDead, TaskP0, now, lookup)
	if dec.Action != "no_dispatch" || dec.Channel != "" || !dec.Alert || dec.Reason != "p0_no_healthy_channel" {
		t.Fatalf("P0 with no healthy should no_dispatch+alert: %+v", dec)
	}

	// Stale entries are not eligible (including stable fallback).
	later := now.Add(301 * time.Second)
	dec = Decide(cfg, newStateForConfig(cfg, t, now, lookup), TaskP0, later, lookup)
	if dec.Action != "no_dispatch" || !dec.Alert {
		t.Fatalf("stale P0 should no_dispatch with alert: %+v", dec)
	}
}

func TestDecideVolumeSuppressedTagExactlyOnce(t *testing.T) {
	lookup := testLookup("x")
	now := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	cfg := testConfig("http://127.0.0.1:1")
	st := newStateForConfig(cfg, t, now, lookup)
	for _, ch := range cfg.Channels {
		if ch.ID == StableModelID {
			continue
		}
		st.Channels[ch.ID].State = CircuitOpen
		st.Channels[ch.ID].Classification = ClassUpstreamDown
		st.Channels[ch.ID].ObservedPass = false
		st.Channels[ch.ID].Quota = 0
	}
	dec := Decide(cfg, st, TaskVolume, now, lookup)
	tag := StableModelID + ":paid_fallback_suppressed"
	n := 0
	for _, r := range dec.Rejected {
		if r == tag {
			n++
		}
	}
	if dec.Action != "no_dispatch" || n != 1 {
		t.Fatalf("volume suppressed tag count=%d dec=%+v", n, dec)
	}
	dec = Decide(cfg, st, TaskNormal, now, lookup)
	if dec.Channel != StableModelID || dec.Reason != "stable_model_fallback" {
		t.Fatalf("normal stable fallback dec=%+v", dec)
	}
	for _, r := range dec.Rejected {
		if strings.HasPrefix(r, StableModelID+":") {
			t.Fatalf("stable fallback must not be rejected: %v", dec.Rejected)
		}
	}
}
