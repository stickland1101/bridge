package bridgedb

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func canaryFixture(runID string) DeployCanaryResult {
	checks := map[string]DeployCanaryCheck{}
	for _, name := range deployCanaryRequiredChecks {
		checks[name] = DeployCanaryCheck{OK: true, DurationMS: 12, Reason: name + " ok"}
	}
	return DeployCanaryResult{
		RunID:        runID,
		ObservedAtMS: 1_700_000_000_000,
		Tag:          "sha-1eeb091",
		SHA256:       strings.Repeat("a", 64),
		ImageBefore:  "bridge-control:prev",
		ImageAfter:   "bridge-control:sha-1eeb091",
		Checks:       checks,
		Overall:      DeployCanaryPass,
		Alarm:        DeployCanaryAlarm{Delivered: false},
	}
}

func TestRecordDeployCanaryResultIdempotentAndListed(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, t.TempDir(), "db-cli", SourceBridge)

	pass := canaryFixture("run-pass")
	first, err := s.RecordDeployCanaryResult(ctx, pass)
	if err != nil {
		t.Fatalf("record pass: %v", err)
	}
	if first.RunID != "run-pass" || first.Overall != DeployCanaryPass {
		t.Fatalf("recorded=%+v", first)
	}
	again, err := s.RecordDeployCanaryResult(ctx, pass)
	if err != nil || !sameDeployCanaryResult(first, again) {
		t.Fatalf("idempotent record: %+v, %v", again, err)
	}
	changed := pass
	changed.Tag = "sha-changed"
	if _, err := s.RecordDeployCanaryResult(ctx, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed run_id conflict: %v", err)
	}

	fail := canaryFixture("run-fail")
	fail.ObservedAtMS = 1_700_000_100_000
	fail.Overall = DeployCanaryFail
	fail.Checks["spawn"] = DeployCanaryCheck{OK: false, DurationMS: 20, Reason: "placeholder transcript did not grow"}
	fail.Rollback = DeployCanaryRollback{
		Attempted: true, OK: true, Command: "sync-acp-remote-rollback",
		Reason: "rollback ok", DurationMS: 44, Manifest: "/tmp/manifest.json",
	}
	fail.Alarm = DeployCanaryAlarm{Delivered: true, Channel: "command"}
	if _, err := s.RecordDeployCanaryResult(ctx, fail); err != nil {
		t.Fatalf("record fail: %v", err)
	}

	got, err := s.GetDeployCanaryResult(ctx, "run-fail")
	if err != nil || !sameDeployCanaryResult(got, fail) {
		t.Fatalf("get fail: %+v, %v", got, err)
	}
	if _, err := s.GetDeployCanaryResult(ctx, "missing-run"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing run: %v", err)
	}
	items, err := s.ListDeployCanaryResults(ctx, 0)
	if err != nil || len(items) != 2 {
		t.Fatalf("list default: len=%d, err=%v", len(items), err)
	}
	if items[0].RunID != "run-fail" || items[1].RunID != "run-pass" {
		t.Fatalf("list order: %q, %q", items[0].RunID, items[1].RunID)
	}
	one, err := s.ListDeployCanaryResults(ctx, 1)
	if err != nil || len(one) != 1 || one[0].RunID != "run-fail" {
		t.Fatalf("list limit: %+v, %v", one, err)
	}
	if _, err := s.ListDeployCanaryResults(ctx, 201); !errors.Is(err, ErrInvalid) {
		t.Fatalf("limit max: %v", err)
	}
}

func TestRecordDeployCanaryResultRejectsLyingVerdicts(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, t.TempDir(), "db-cli", SourceBridge)
	base := canaryFixture("run-bad")
	with := func(mut func(*DeployCanaryResult)) DeployCanaryResult {
		x := base
		x.Checks = map[string]DeployCanaryCheck{}
		for k, v := range base.Checks {
			x.Checks[k] = v
		}
		mut(&x)
		return x
	}
	cases := []struct {
		name string
		in   DeployCanaryResult
	}{
		{"missing check", with(func(x *DeployCanaryResult) { delete(x.Checks, "spawn") })},
		{"pass with failure", with(func(x *DeployCanaryResult) {
			x.Checks["spawn"] = DeployCanaryCheck{OK: false, Reason: "bad"}
		})},
		{"pass with rollback", with(func(x *DeployCanaryResult) { x.Rollback.Attempted = true })},
		{"fail without rollback", with(func(x *DeployCanaryResult) {
			x.Overall = DeployCanaryFail
			x.Checks["spawn"] = DeployCanaryCheck{OK: false, Reason: "bad"}
		})},
		{"fail all pass", with(func(x *DeployCanaryResult) {
			x.Overall = DeployCanaryFail
			x.Rollback.Attempted = true
		})},
		{"no run id", with(func(x *DeployCanaryResult) { x.RunID = " " })},
		{"no tag", with(func(x *DeployCanaryResult) { x.Tag = "" })},
		{"no sha256", with(func(x *DeployCanaryResult) { x.SHA256 = "" })},
		{"wrong sha256", with(func(x *DeployCanaryResult) { x.SHA256 = strings.Repeat("A", 64) })},
		{"bad overall", with(func(x *DeployCanaryResult) { x.Overall = "maybe" })},
		{"oversized reason", with(func(x *DeployCanaryResult) {
			x.Checks["spawn"] = DeployCanaryCheck{OK: true, Reason: strings.Repeat("x", 1025)}
		})},
		{"negative duration", with(func(x *DeployCanaryResult) {
			x.Checks["spawn"] = DeployCanaryCheck{OK: true, DurationMS: -1}
		})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.RecordDeployCanaryResult(ctx, tc.in); !errors.Is(err, ErrInvalid) {
				t.Fatalf("want ErrInvalid, got %v", err)
			}
		})
	}
	items, err := s.ListDeployCanaryResults(ctx, 200)
	if err != nil || len(items) != 0 {
		t.Fatalf("rejected records persisted: %+v, %v", items, err)
	}
}

func TestRecordDeployCanaryResultUnknownStopsWithoutRollback(t *testing.T) {
	ctx := context.Background()
	s := openTest(t, t.TempDir(), "db-cli", SourceBridge)
	base := canaryFixture("run-unknown")
	with := func(mut func(*DeployCanaryResult)) DeployCanaryResult {
		x := base
		x.Checks = map[string]DeployCanaryCheck{}
		for k, v := range base.Checks {
			x.Checks[k] = v
		}
		mut(&x)
		return x
	}
	unknown := with(func(x *DeployCanaryResult) {
		x.Overall = DeployCanaryUnknown
		x.Checks["four_repo_read"] = DeployCanaryCheck{OK: false, Unknown: true, Reason: "UNKNOWN: relay unavailable"}
	})
	got, err := s.RecordDeployCanaryResult(ctx, unknown)
	if err != nil || got.Overall != DeployCanaryUnknown || got.Rollback.Attempted {
		t.Fatalf("record unknown: %+v, %v", got, err)
	}
	items, err := s.GetDeployCanaryResult(ctx, "run-unknown")
	if err != nil || items.Overall != DeployCanaryUnknown {
		t.Fatalf("get unknown: %+v, %v", items, err)
	}
	badCases := []struct {
		name string
		in   DeployCanaryResult
	}{
		{"unknown with rollback", with(func(x *DeployCanaryResult) {
			x.Overall = DeployCanaryUnknown
			x.Checks["four_repo_read"] = DeployCanaryCheck{OK: false, Unknown: true, Reason: "unknown"}
			x.Rollback.Attempted = true
		})},
		{"unknown all pass", with(func(x *DeployCanaryResult) { x.Overall = DeployCanaryUnknown })},
		{"unknown with definite failure", with(func(x *DeployCanaryResult) {
			x.Overall = DeployCanaryUnknown
			x.Checks["four_repo_read"] = DeployCanaryCheck{OK: false, Unknown: true, Reason: "unknown"}
			x.Checks["spawn"] = DeployCanaryCheck{OK: false, Reason: "bad"}
		})},
		{"unknown check claims ok", with(func(x *DeployCanaryResult) {
			x.Overall = DeployCanaryUnknown
			x.Checks["four_repo_read"] = DeployCanaryCheck{OK: true, Unknown: true, Reason: "bad"}
		})},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			tc.in.RunID = "run-bad-" + strings.ReplaceAll(tc.name, " ", "-")
			if _, err := s.RecordDeployCanaryResult(ctx, tc.in); !errors.Is(err, ErrInvalid) {
				t.Fatalf("want ErrInvalid, got %v", err)
			}
		})
	}
}
