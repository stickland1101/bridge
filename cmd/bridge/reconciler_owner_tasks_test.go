package main

import (
	"context"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func TestReconcilerOwnerMaterializesTasksDefaultOnAndEscape(t *testing.T) {
	bin, _, dbPath, args := setupOwnerPipelineFixture(t)
	countTasks := func() (tasks, events int, rec bridgedb.TaskReconcileResult) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		db, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, ReadOnly: true, NoRegister: true})
		if err != nil {
			t.Fatalf("open db: %v", err)
		}
		defer db.Close()
		if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE task_id IS NOT NULL AND task_id <> ''`).Scan(&tasks); err != nil {
			t.Fatalf("count tasks: %v", err)
		}
		if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM task_events`).Scan(&events); err != nil {
			t.Fatalf("count task_events: %v", err)
		}
		rec, err = db.ReconcileTasks(ctx)
		if err != nil {
			t.Fatalf("reconcile tasks: %v", err)
		}
		return
	}
	for round := 1; round <= 2; round++ {
		out, err := runBridge(t, bin, args...)
		if err != nil {
			t.Fatalf("owner round %d failed: %v\n%s", round, err, out)
		}
		tasks, events, rec := countTasks()
		if tasks != 1 || events < 1 {
			t.Fatalf("round %d tasks=%d task_events=%d want 1/>=1", round, tasks, events)
		}
		if !rec.OK {
			t.Fatalf("round %d task reconcile not OK: %+v", round, rec)
		}
		if round == 2 && events != 1 {
			t.Fatalf("round 2 duplicated task events: %d", events)
		}
	}
	// Escape hatch leaves task tables empty while owner baseline still runs.
	bin2, _, db2, args2 := setupOwnerPipelineFixture(t)
	t.Setenv("BRIDGE_OWNER_TASKS", "0")
	if out, err := runBridge(t, bin2, args2...); err != nil {
		t.Fatalf("owner escape switch failed: %v\n%s", err, out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	db, err := bridgedb.Open(ctx, bridgedb.Options{Path: db2, ReadOnly: true, NoRegister: true})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var tasks, events int
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE task_id IS NOT NULL AND task_id <> ''`).Scan(&tasks); err != nil {
		t.Fatal(err)
	}
	if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM task_events`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if tasks != 0 || events != 0 {
		t.Fatalf("BRIDGE_OWNER_TASKS=0 still materialized tasks=%d events=%d", tasks, events)
	}
}
