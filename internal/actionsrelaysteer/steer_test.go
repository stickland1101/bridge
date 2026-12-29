package actionsrelaysteer

import (
	"reflect"
	"testing"
)

func goodConfig() Config {
	return Config{
		CanaryEnabled: true, DeferEvidence: true,
		RelayURL: "wss://relay.example/ws", RunnerID: "runner-1",
		SessionID: "session-1", TokenRef: "cred://relay/runner",
		ReportIntervalSec: 10,
	}
}

func TestDecideConnect(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Config)
		want   []string
	}{
		{"good", func(c *Config) {}, nil},
		{"interval_min", func(c *Config) { c.ReportIntervalSec = 1 }, nil},
		{"interval_max", func(c *Config) { c.ReportIntervalSec = 60 }, nil},
		{"canary_off", func(c *Config) { c.CanaryEnabled = false }, []string{"canary_disabled"}},
		{"no_defer_evidence", func(c *Config) { c.DeferEvidence = false }, []string{"defer_evidence_missing"}},
		{"http_url", func(c *Config) { c.RelayURL = "https://relay.example/ws" }, []string{"relay_url_not_wss"}},
		{"ws_url", func(c *Config) { c.RelayURL = "ws://relay.example/ws" }, []string{"relay_url_not_wss"}},
		{"empty_host", func(c *Config) { c.RelayURL = "wss://" }, []string{"relay_url_not_wss"}},
		{"empty_url", func(c *Config) { c.RelayURL = "" }, []string{"relay_url_not_wss"}},
		{"no_runner", func(c *Config) { c.RunnerID = "" }, []string{"runner_id_missing"}},
		{"no_session", func(c *Config) { c.SessionID = "" }, []string{"session_id_missing"}},
		{"plaintext_token", func(c *Config) { c.TokenRef = "secret-value" }, []string{"token_ref_not_cred"}},
		{"empty_cred_ref", func(c *Config) { c.TokenRef = "cred://" }, []string{"token_ref_not_cred"}},
		{"interval_zero", func(c *Config) { c.ReportIntervalSec = 0 }, []string{"report_interval_out_of_range"}},
		{"interval_negative", func(c *Config) { c.ReportIntervalSec = -5 }, []string{"report_interval_out_of_range"}},
		{"interval_over", func(c *Config) { c.ReportIntervalSec = 61 }, []string{"report_interval_out_of_range"}},
		{"all_bad_ordered", func(c *Config) { *c = Config{} }, []string{
			"canary_disabled", "defer_evidence_missing", "relay_url_not_wss",
			"runner_id_missing", "session_id_missing", "token_ref_not_cred",
			"report_interval_out_of_range",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := goodConfig()
			tc.mutate(&c)
			got := DecideConnect(c)
			if got.Allowed != (tc.want == nil) {
				t.Fatalf("Allowed=%v want %v reasons=%v", got.Allowed, tc.want == nil, got.Reasons)
			}
			if !reflect.DeepEqual(got.Reasons, tc.want) {
				t.Fatalf("Reasons=%v want %v", got.Reasons, tc.want)
			}
		})
	}
}

func TestJudgeReport(t *testing.T) {
	const now = int64(1_700_000_000)
	cases := []struct {
		name string
		prev int64
		r    Report
		now  int64
		want []string
	}{
		{"heartbeat", 1, Report{2, "heartbeat", now}, now, nil},
		{"progress", 0, Report{1, "progress", now}, now, nil},
		{"steer_ack", 5, Report{6, "steer_ack", now}, now, nil},
		{"future_boundary", 1, Report{2, "heartbeat", now + 30}, now, nil},
		{"stale_boundary", 1, Report{2, "heartbeat", now - 120}, now, nil},
		{"seq_zero", 0, Report{0, "heartbeat", now}, now, []string{"seq_not_positive"}},
		{"seq_negative", 0, Report{-1, "heartbeat", now}, now, []string{"seq_not_positive"}},
		{"seq_equal", 3, Report{3, "heartbeat", now}, now, []string{"seq_not_monotonic"}},
		{"seq_behind", 3, Report{2, "heartbeat", now}, now, []string{"seq_not_monotonic"}},
		{"kind_bad", 1, Report{2, "log", now}, now, []string{"kind_invalid"}},
		{"kind_empty", 1, Report{2, "", now}, now, []string{"kind_invalid"}},
		{"now_missing", 1, Report{2, "heartbeat", now}, 0, []string{"now_missing"}},
		{"now_negative", 1, Report{2, "heartbeat", now}, -1, []string{"now_missing"}},
		{"ts_missing", 1, Report{2, "heartbeat", 0}, now, []string{"timestamp_missing"}},
		{"ts_negative", 1, Report{2, "heartbeat", -1}, now, []string{"timestamp_missing"}},
		{"ts_future", 1, Report{2, "heartbeat", now + 31}, now, []string{"timestamp_future"}},
		{"ts_stale", 1, Report{2, "heartbeat", now - 121}, now, []string{"timestamp_stale"}},
		{"multi_ordered", 3, Report{3, "log", now + 31}, now,
			[]string{"seq_not_monotonic", "kind_invalid", "timestamp_future"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := JudgeReport(tc.prev, tc.r, tc.now)
			if got.Allowed != (tc.want == nil) {
				t.Fatalf("Allowed=%v reasons=%v", got.Allowed, got.Reasons)
			}
			if !reflect.DeepEqual(got.Reasons, tc.want) {
				t.Fatalf("Reasons=%v want %v", got.Reasons, tc.want)
			}
		})
	}
}

func TestApplySteerTransitions(t *testing.T) {
	const now = int64(1_700_000_000)
	good := Steer{ID: "cmd-1", Seq: 2, ExpiresUnix: now + 60}
	cases := []struct {
		state  State
		action Action
		want   State
		reason string
	}{
		{StateRunning, ActionPause, StatePaused, ""},
		{StateRunning, ActionResume, StateRunning, "transition_invalid"},
		{StateRunning, ActionCancel, StateCancelled, ""},
		{StatePaused, ActionPause, StatePaused, "transition_invalid"},
		{StatePaused, ActionResume, StateRunning, ""},
		{StatePaused, ActionCancel, StateCancelled, ""},
		{StateCancelled, ActionPause, StateCancelled, "transition_invalid"},
		{StateCancelled, ActionResume, StateCancelled, "transition_invalid"},
		{StateCancelled, ActionCancel, StateCancelled, "transition_invalid"},
		{StateCompleted, ActionPause, StateCompleted, "transition_invalid"},
		{StateCompleted, ActionResume, StateCompleted, "transition_invalid"},
		{StateCompleted, ActionCancel, StateCompleted, "transition_invalid"},
	}
	for _, tc := range cases {
		s := good
		s.Action = tc.action
		next, got := ApplySteer(tc.state, 1, s, now)
		if next != tc.want {
			t.Fatalf("%s+%s next=%s want %s", tc.state, tc.action, next, tc.want)
		}
		var want []string
		if tc.reason != "" {
			want = []string{tc.reason}
		}
		if got.Allowed != (tc.reason == "") || !reflect.DeepEqual(got.Reasons, want) {
			t.Fatalf("%s+%s decision=%+v want reasons %v", tc.state, tc.action, got, want)
		}
	}
}

func TestApplySteerRejections(t *testing.T) {
	const now = int64(1_700_000_000)
	base := Steer{ID: "cmd-1", Seq: 2, Action: ActionPause, ExpiresUnix: now + 60}
	cases := []struct {
		name   string
		mutate func(*Steer)
		last   int64
		want   []string
	}{
		{"no_id", func(s *Steer) { s.ID = "" }, 1, []string{"steer_id_missing"}},
		{"seq_zero", func(s *Steer) { s.Seq = 0 }, 0, []string{"seq_not_positive"}},
		{"seq_equal", func(s *Steer) {}, 2, []string{"seq_not_monotonic"}},
		{"seq_behind", func(s *Steer) {}, 3, []string{"seq_not_monotonic"}},
		{"expires_now", func(s *Steer) { s.ExpiresUnix = now }, 1, []string{"steer_expired"}},
		{"expired", func(s *Steer) { s.ExpiresUnix = now - 1 }, 1, []string{"steer_expired"}},
		{"expiry_missing", func(s *Steer) { s.ExpiresUnix = 0 }, 1, []string{"steer_expired"}},
		{"action_bad", func(s *Steer) { s.Action = "kill" }, 1, []string{"action_invalid"}},
		{"action_empty", func(s *Steer) { s.Action = "" }, 1, []string{"action_invalid"}},
		{"multi_ordered", func(s *Steer) { *s = Steer{Action: "kill"} }, 1,
			[]string{"steer_id_missing", "seq_not_positive", "steer_expired", "action_invalid"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := base
			tc.mutate(&s)
			next, got := ApplySteer(StateRunning, tc.last, s, now)
			if next != StateRunning || got.Allowed {
				t.Fatalf("next=%s decision=%+v", next, got)
			}
			if !reflect.DeepEqual(got.Reasons, tc.want) {
				t.Fatalf("Reasons=%v want %v", got.Reasons, tc.want)
			}
		})
	}
	// Expiry one second ahead is still valid.
	s := base
	s.ExpiresUnix = now + 1
	next, got := ApplySteer(StateRunning, 1, s, now)
	if next != StatePaused || !got.Allowed || got.Reasons != nil {
		t.Fatalf("boundary next=%s decision=%+v", next, got)
	}
}
