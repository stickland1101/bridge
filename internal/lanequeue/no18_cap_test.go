package lanequeue

import (
	"context"
	"path/filepath"
	"testing"
)

// P0 no-18-cap acceptance (fail-first): the slot guardrail no longer has a
// default 18 ceiling and the 8 watermark does not floor the effective limit.
func TestNo18CapDefaultUnlimitedAndWatermarkNotFloor(t *testing.T) {
	def := DefaultSlotPolicy()
	if def.HardMax != 0 {
		t.Fatalf("default hard_max=%d, want 0 (unlimited)", def.HardMax)
	}
	if got := (SlotPolicy{Desired: 25}).Normalize().Effective(); got != 25 {
		t.Fatalf("desired 25 effective=%d, want 25 (no 18 cap)", got)
	}
	if got := (SlotPolicy{Desired: 1}).Normalize().Effective(); got != 1 {
		t.Fatalf("desired 1 effective=%d, want 1 (8 is a watermark, not a floor)", got)
	}
}

// The old schema seeded slot_hard_max=18 without an audit event. Reopening
// clears only that untouched legacy default; an explicit operator set (which
// writes slot_policy_changed) survives.
func TestNo18CapLegacyHardMaxMigratesOnlyWithoutAudit(t *testing.T) {
	ctx := context.Background()
	s, _ := testStore(t, 0)
	if _, err := s.db.ExecContext(ctx, `UPDATE meta SET value='18' WHERE key=?`, metaSlotHardMax); err != nil {
		t.Fatal(err)
	}
	path := s.path
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopen := func() *Store {
		t.Helper()
		s2, err := Open(Options{Path: path, MaxDepth: 0,
			LedgerPath: filepath.Join(filepath.Dir(path), "dispatches.jsonl")})
		if err != nil {
			t.Fatalf("reopen: %v", err)
		}
		t.Cleanup(func() { _ = s2.Close() })
		return s2
	}
	s2 := reopen()
	pol, err := s2.SlotPolicy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pol.HardMax != 0 {
		t.Fatalf("legacy hard_max=%d after reopen, want 0", pol.HardMax)
	}

	if _, err := s2.SetSlotPolicy(ctx, SlotPolicy{HardMax: 18, Desired: 13}); err != nil {
		t.Fatal(err)
	}
	if err := s2.Close(); err != nil {
		t.Fatal(err)
	}
	s3 := reopen()
	pol, err = s3.SlotPolicy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pol.HardMax != 18 {
		t.Fatalf("explicit hard_max=%d after reopen, want 18 preserved", pol.HardMax)
	}
}
