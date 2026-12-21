package lanequeue

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func TestUnifiedShadowMirrorPromptFreeAndFallback(t *testing.T) {
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "lane-queue.db")
	unifiedPath := filepath.Join(dir, "bridge.db")
	now := time.Unix(1700000000, 0)
	s, err := Open(Options{
		Path: legacyPath, MaxDepth: 4, UnifiedPath: unifiedPath,
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()

	const secretPrompt = "PROMPT-ONLY-SECRET-do-not-copy-into-unified-db"
	res, err := s.Enqueue(ctx, EnqueueRequest{
		DispatchID: "disp-unified-1", TicketID: "ticket-unified-1",
		AgentType: "pi", WorkingDir: "/work/x", PromptRef: "prompt://ref/1",
		Prompt: secretPrompt, Model: "m1", Priority: 5, TTL: time.Hour,
	})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	if res.Ticket.Prompt != secretPrompt {
		t.Fatalf("legacy ticket prompt = %q, want authoritative prompt retained", res.Ticket.Prompt)
	}
	if err := s.MirrorError(); err != nil {
		t.Fatalf("MirrorError after enqueue: %v", err)
	}
	claim, err := s.ClaimTicket(ctx, res.Ticket.TicketID)
	if err != nil || claim == nil {
		t.Fatalf("ClaimTicket: %+v err=%v", claim, err)
	}
	// A backend failure can echo the prompt in free-form detail. Keep it
	// only in the authority; the mirror and export must both omit it.
	echo, err := s.RequeueFenced(ctx, claim.TicketID, claim.Epoch, "backend echoed: "+secretPrompt, 0, false)
	if err != nil || !strings.Contains(echo.LastError, secretPrompt) {
		t.Fatalf("legacy requeue: %+v err=%v", echo, err)
	}
	if got := UnifiedLaneTicketForExport(echo); got.LastError != "" || strings.Contains(got.PayloadJSON, secretPrompt) {
		t.Fatalf("exported backend detail: %+v", got)
	}
	if row, err := s.unified.GetLaneTicket(ctx, claim.TicketID); err != nil || row.LastError != "" || row.State != StateQueued {
		t.Fatalf("mirrored backend detail or wrong state: %+v err=%v", row, err)
	}
	claim, err = s.ClaimTicket(ctx, res.Ticket.TicketID)
	if err != nil || claim == nil {
		t.Fatalf("ClaimTicket retry: %+v err=%v", claim, err)
	}
	// Same wall-clock millisecond, then a clock regression. Snapshot order
	// must still advance on each same-epoch transition.
	marked, err := s.MarkDispatched(ctx, res.Ticket.TicketID, "http", "ext-1", "shadow detail")
	if err != nil {
		t.Fatalf("MarkDispatched: %v", err)
	}
	now = now.Add(-time.Second)
	done, err := s.Complete(ctx, res.Ticket.TicketID, "done")
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if !(res.Ticket.UpdatedAtMS < claim.UpdatedAtMS && claim.UpdatedAtMS < marked.UpdatedAtMS && marked.UpdatedAtMS < done.UpdatedAtMS) {
		t.Fatalf("snapshot ordering: enqueue=%d claim=%d mark=%d done=%d", res.Ticket.UpdatedAtMS, claim.UpdatedAtMS, marked.UpdatedAtMS, done.UpdatedAtMS)
	}
	// A mirror delivered out of order cannot change that result.
	s.mirrorTicket(ctx, marked)
	if err := s.MirrorError(); err != nil {
		t.Fatalf("MirrorError after complete: %v", err)
	}

	view, err := ReadUnifiedView(ctx, unifiedPath, 10, 0)
	if err != nil {
		t.Fatalf("ReadUnifiedView: %v", err)
	}
	if view.Stats.Total != 1 || view.Stats.Completed != 1 || len(view.Tickets) != 1 {
		t.Fatalf("unified view stats=%+v tickets=%+v", view.Stats, view.Tickets)
	}
	ut := view.Tickets[0]
	if ut.TicketID != "ticket-unified-1" || ut.State != StateCompleted {
		t.Fatalf("unified ticket = %+v", ut)
	}
	// Fencing epoch must survive the lanequeue -> unified mirror round trip.
	if ut.Epoch != 2 {
		t.Fatalf("unified ticket epoch=%d want 2", ut.Epoch)
	}
	if ut.Prompt != "" || ut.PromptRef != "prompt://ref/1" {
		t.Fatalf("unified ticket prompt/ref = %q/%q", ut.Prompt, ut.PromptRef)
	}

	ro, err := bridgedb.Open(ctx, bridgedb.Options{
		Path: unifiedPath, Role: "test", ReadOnly: true, NoRegister: true,
	})
	if err != nil {
		t.Fatalf("open unified read-only: %v", err)
	}
	row, err := ro.GetLaneTicket(ctx, res.Ticket.TicketID)
	if err != nil {
		_ = ro.Close()
		t.Fatalf("GetLaneTicket: %v", err)
	}
	_ = ro.Close()
	if row.Authority != bridgedb.LaneAuthorityLegacyMirror || row.UpdatedAt != done.UpdatedAtMS {
		t.Fatalf("mirror authority=%q updated=%d want legacy_mirror/%d", row.Authority, row.UpdatedAt, done.UpdatedAtMS)
	}
	if strings.Contains(row.PayloadJSON, secretPrompt) {
		t.Fatalf("unified payload copied raw prompt: %s", row.PayloadJSON)
	}
	if strings.Contains(row.PayloadJSON, "shadow detail") {
		t.Fatalf("unified payload copied free-form detail: %s", row.PayloadJSON)
	}
	if !strings.Contains(row.PayloadJSON, `"prompt_sha256"`) {
		t.Fatalf("unified payload missing one-way prompt hash: %s", row.PayloadJSON)
	}

	exp, err := ExportSnapshot(ctx, legacyPath)
	if err != nil {
		t.Fatalf("ExportSnapshot: %v", err)
	}
	if len(exp.Tickets) != 1 || len(exp.Events) == 0 {
		t.Fatalf("export tickets=%d events=%d", len(exp.Tickets), len(exp.Events))
	}
	exported := UnifiedLaneTicketForExport(exp.Tickets[0])
	if exported.Epoch != 2 {
		t.Fatalf("exported epoch=%d want 2", exported.Epoch)
	}
	if strings.Contains(exported.PayloadJSON, secretPrompt) ||
		!strings.Contains(exported.PayloadJSON, `"prompt_sha256"`) {
		t.Fatalf("export mapping not prompt-free: %s", exported.PayloadJSON)
	}

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Simulate a newer-schema binary having upgraded the unified DB: phase-1
	// readers must report degraded and callers must retain the legacy fallback.
	db, err := sql.Open("sqlite", sqliteDSN(unifiedPath, false))
	if err != nil {
		t.Fatalf("open unified raw: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO schema_migrations(version,name,checksum,applied_at,applied_by)
		VALUES(999,'future_migration','deadbeef',1,'test')`); err != nil {
		_ = db.Close()
		t.Fatalf("mark newer schema: %v", err)
	}
	_ = db.Close()

	if _, err := ReadUnifiedView(ctx, unifiedPath, 10, 0); err == nil ||
		!strings.Contains(err.Error(), "degraded") {
		t.Fatalf("ReadUnifiedView on newer schema err=%v, want degraded error", err)
	}
	legacyView, err := ReadView(legacyPath, 10)
	if err != nil {
		t.Fatalf("legacy fallback ReadView: %v", err)
	}
	if legacyView.Stats.Total != 1 || len(legacyView.Tickets) != 1 ||
		legacyView.Tickets[0].DispatchID != "disp-unified-1" {
		t.Fatalf("legacy fallback = %+v", legacyView)
	}

	// The prompt must never have entered any unified DB file (main/WAL/SHM).
	matches, _ := filepath.Glob(unifiedPath + "*")
	for _, p := range matches {
		raw, rerr := os.ReadFile(p)
		if rerr != nil {
			t.Fatalf("read %s: %v", p, rerr)
		}
		if strings.Contains(string(raw), secretPrompt) {
			t.Fatalf("raw prompt leaked into unified DB file %s", p)
		}
	}
}

func TestReadPreferredViewFallsBackForMixedAuthority(t *testing.T) {
	ctx := context.Background()
	legacy := filepath.Join(t.TempDir(), "legacy.db")
	s, err := Open(Options{Path: legacy})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Enqueue(ctx, EnqueueRequest{TicketID: "legacy-ticket", DispatchID: "current-legacy", AgentType: "pi", WorkingDir: "/work", Prompt: "task"}); err != nil {
		t.Fatal(err)
	}

	for _, authority := range []string{bridgedb.LaneAuthorityUnclassified, bridgedb.LaneAuthorityNative} {
		t.Run(authority, func(t *testing.T) {
			unified := filepath.Join(t.TempDir(), "bridge.db")
			db, err := bridgedb.Open(ctx, bridgedb.Options{Path: unified, NoRegister: true})
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			mirror := bridgedb.LaneTicket{TicketID: "mirror-ticket", DispatchID: "shadow-copy", State: StateQueued, Priority: 100}
			if _, err := db.UpsertLaneTicket(ctx, mirror); err != nil {
				t.Fatal(err)
			}
			if v, err := ReadPreferredView(ctx, legacy, unified, 1, 0); err != nil || v.Path != unified ||
				len(v.Tickets) != 1 || v.Tickets[0].DispatchID != mirror.DispatchID {
				t.Fatalf("mirror-only view not preferred: %+v err=%v", v, err)
			}

			// Lower priority, so this non-mirror row is not in the first page.
			if _, err := db.SQL().Exec(`INSERT INTO lane_queue(ticket_id,dispatch_id,enqueued_at,updated_at,authority)
				VALUES('other','other',1,1,?)`, authority); err != nil {
				t.Fatal(err)
			}
			if v, err := ReadUnifiedView(ctx, unified, 1, 0); err != nil || v.Stats.Total != 2 || v.Stats.Queued != 2 ||
				len(v.Tickets) != 1 || v.Tickets[0].DispatchID != mirror.DispatchID {
				t.Fatalf("explicit inspection should see mixed totals: %+v err=%v", v, err)
			}
			if v, err := ReadPreferredView(ctx, legacy, unified, 1, 0); err != nil || v.Path != legacy ||
				len(v.Tickets) != 1 || v.Tickets[0].DispatchID != "current-legacy" {
				t.Fatalf("mixed view did not fall back to legacy: %+v err=%v", v, err)
			}
			if v, err := ReadPreferredView(ctx, "", unified, 1, 0); err != nil || !v.Missing {
				t.Fatalf("mixed view with no legacy path should be unknown: %+v err=%v", v, err)
			}
		})
	}
}

func TestReadPreferredViewMissingSourcesReturnsCanonicalEmpty(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	legacy := filepath.Join(dir, "legacy", "lane-queue.db")
	unified := filepath.Join(dir, "unified", "bridge.db")
	for _, tc := range []struct {
		name, legacy, unified, wantPath string
	}{
		{"both", legacy, unified, legacy},
		{"unified only", "", unified, unified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view, err := ReadPreferredView(ctx, tc.legacy, tc.unified, 10, 0)
			if err != nil {
				t.Fatalf("ReadPreferredView(missing): %v", err)
			}
			if view == nil || !view.Missing || view.Path != tc.wantPath {
				t.Fatalf("view = %+v, want missing path %s", view, tc.wantPath)
			}
			if view.Tickets == nil || view.GeneratedMS == 0 || view.Stats.MaxDepth != DefaultMaxDepth {
				t.Fatalf("missing view is not canonical empty state: %+v", view)
			}
			for _, p := range []string{legacy, unified} {
				if _, err := os.Stat(p); !os.IsNotExist(err) {
					t.Fatalf("ReadPreferredView must not create %s: stat err=%v", p, err)
				}
			}
		})
	}
}
