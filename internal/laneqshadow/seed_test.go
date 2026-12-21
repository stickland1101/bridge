package laneqshadow

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/envsep"
	"github.com/stickland1101/bridge/internal/lanequeue"
)

func writeSeedInputs(t *testing.T, dir string) (string, string) {
	t.Helper()
	plan := filepath.Join(dir, "PLAN.md")
	planBody := strings.Join([]string{
		"# PLAN",
		"- [ ] shadow owner wiring",
		"- [ ] ready ticket seed",
		"- [ ] healthz loopback",
		"- [ ] restart self-heal",
		"- [x] already done item",
		"- [ ] shadow evidence",
		"- [ ] cutover preflight",
		"- [ ] single project canary",
		"- [ ] full rollout spec",
	}, "\n") + "\n"
	if err := os.WriteFile(plan, []byte(planBody), 0o600); err != nil {
		t.Fatal(err)
	}
	ledger := filepath.Join(dir, "candidates.jsonl")
	ledgerBody := strings.Join([]string{
		`{"dispatch_id":"ledger-cand-1","title":"ledger candidate one"}`,
		`{"ticket_id":"ledger-cand-2","prompt_ref":"reports/candidate-two"}`,
		`{"dispatch_id":"ledger-cand-1","title":"duplicate candidate"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(ledger, []byte(ledgerBody), 0o600); err != nil {
		t.Fatal(err)
	}
	return plan, ledger
}

func TestSeedEnqueuesReadyTicketsWithoutDispatch(t *testing.T) {
	root := t.TempDir()
	plan, ledger := writeSeedInputs(t, root)
	ctx := context.Background()
	res, err := Seed(ctx, SeedOptions{
		Root: root, PlanPath: plan, CandidateLedgerPath: ledger,
		Min: 6, Max: 6, WorkDir: root,
	})
	if err != nil {
		t.Fatalf("Seed: %v", err)
	}
	wantState := filepath.Join(root, "state", "laneq-shadow")
	if res.StateDir != wantState || res.QueuePath != filepath.Join(wantState, "lane-queue.db") {
		t.Fatalf("unexpected seed paths: %+v", res)
	}
	if res.Candidates < 6 || res.Enqueued != 6 || res.Ready < 6 || len(res.TicketIDs) != 6 {
		t.Fatalf("unexpected seed counts: %+v", res)
	}

	store, err := lanequeue.Open(lanequeue.Options{
		Path: res.QueuePath, LedgerPath: res.DispatchLedgerPath, EnvPolicy: envsep.DefaultPolicy(),
	})
	if err != nil {
		t.Fatalf("open seeded queue: %v", err)
	}
	tickets, err := store.List(ctx, "", 0)
	if err != nil {
		t.Fatalf("list seeded queue: %v", err)
	}
	_ = store.Close()
	if len(tickets) != 6 {
		t.Fatalf("seeded tickets=%d want 6", len(tickets))
	}
	for _, ticket := range tickets {
		if ticket.State != lanequeue.StateQueued {
			t.Fatalf("seed dispatched or mutated ticket %s state=%s; seed must only enqueue", ticket.DispatchID, ticket.State)
		}
	}
	if data, err := os.ReadFile(res.DispatchLedgerPath); err == nil && strings.Contains(string(data), `"kind":"started"`) {
		t.Fatalf("seed wrote dispatch started events: %s", data)
	} else if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read dispatch ledger: %v", err)
	}

	again, err := Seed(ctx, SeedOptions{
		Root: root, PlanPath: plan, CandidateLedgerPath: ledger,
		Min: 6, Max: 6, WorkDir: root,
	})
	if err != nil {
		t.Fatalf("Seed rerun: %v", err)
	}
	if again.Enqueued != 0 || again.Deduped != 6 || again.Ready < 6 {
		t.Fatalf("rerun not idempotent: %+v", again)
	}
}

func TestSeedFailsClosedOnTooFewCandidates(t *testing.T) {
	root := t.TempDir()
	plan := filepath.Join(root, "PLAN.md")
	if err := os.WriteFile(plan, []byte("- [ ] only one\n- [x] done\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Seed(context.Background(), SeedOptions{Root: root, PlanPath: plan, Min: 6})
	if err == nil || !strings.Contains(err.Error(), "need >= 6") {
		t.Fatalf("Seed error = %v, want candidate shortage", err)
	}
}

func TestSeedRefusesProductionRoot(t *testing.T) {
	prod := filepath.Join(string(filepath.Separator), "tmp", "bridge-state", "laneq-shadow-seed-refused")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := Seed(ctx, SeedOptions{Root: prod, PlanPath: "unused", Min: 1})
	if err == nil || !strings.Contains(err.Error(), "refusing production/shared") {
		t.Fatalf("Seed error = %v, want production refusal", err)
	}
	if _, statErr := os.Stat(prod); !os.IsNotExist(statErr) {
		t.Fatalf("production-prefix root was touched: %v", statErr)
	}
}
