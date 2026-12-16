package lanequeue

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/laneinbox"
)

func writeInboxEvent(t *testing.T, root, lane string, seq int, kind string) {
	t.Helper()
	dir := filepath.Join(root, lane)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, strconv.Itoa(seq)+"-"+kind+"-20261216T010203Z.json")
	if err := os.WriteFile(name, []byte(`{"summary":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Fail-open at the engine seam: a missing inbox directory must not stop a
// queued ticket from dispatching on Tick.
func TestEngineInboxWakeMissingDirStillDispatches(t *testing.T) {
	s, _ := testStore(t, 10)
	ctx := context.Background()
	enqueueTest(t, s, "d-wake-missing", 1)

	missingRoot := filepath.Join(t.TempDir(), "no-such-inbox")
	watcher := laneinbox.New(laneinbox.Config{
		Root:          missingRoot,
		WatermarkPath: filepath.Join(t.TempDir(), "wm.json"),
	})
	eng := &Engine{
		Store:      s,
		Dispatcher: &fakeDispatcher{res: Result{ExternalID: "ext-1"}},
		Capacity:   &fakeCapacity{slots: []Slot{{Backend: "colab", Free: 1}}},
		InboxWake:  watcher,
		MaxBatch:   10,
	}
	res, err := eng.Tick(ctx)
	if err != nil {
		t.Fatalf("Tick with missing inbox: %v", err)
	}
	if len(res.Dispatched) != 1 || res.Dispatched[0].DispatchID != "d-wake-missing" {
		t.Fatalf("dispatch blocked by missing inbox: %+v", res)
	}
	if res.InboxWakeEvents != 0 {
		t.Fatalf("missing inbox produced wake events: %+v", res)
	}
	if !strings.Contains(strings.Join(res.Errors, "\n"), "inbox-wake:") {
		t.Fatalf("missing inbox error not surfaced once in TickResult: %v", res.Errors)
	}
	enqueueTest(t, s, "d-wake-missing-2", 1)
	res, err = eng.Tick(ctx)
	if err != nil {
		t.Fatalf("second Tick: %v", err)
	}
	if len(res.Dispatched) != 1 {
		t.Fatalf("second dispatch = %+v", res)
	}
	for _, msg := range res.Errors {
		if strings.Contains(msg, "inbox-wake:") {
			t.Fatalf("watcher error repeated on every tick: %v", res.Errors)
		}
	}
}

// A done inbox event discovered by a Refill pass marks the refill trigger
// and dispatches the waiting backlog in the same pass.
func TestEngineInboxWakeRefillDispatches(t *testing.T) {
	s, nowPtr := testStore(t, 10)
	ctx := context.Background()
	enqueueTest(t, s, "d-wake-refill", 1)

	inboxRoot := filepath.Join(t.TempDir(), "lane-inbox")
	if err := os.MkdirAll(inboxRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	watcher := laneinbox.New(laneinbox.Config{
		Root:          inboxRoot,
		WatermarkPath: filepath.Join(filepath.Dir(inboxRoot), "lane-inbox-wake.json"),
		Debounce:      60 * time.Second,
		Now:           func() time.Time { return *nowPtr },
	})
	eng := &Engine{
		Store:      s,
		Dispatcher: &fakeDispatcher{res: Result{ExternalID: "ext-1"}},
		Capacity:   &fakeCapacity{slots: []Slot{{Backend: "colab", Free: 1}}},
		InboxWake:  watcher,
		MaxBatch:   10,
		Now:        func() time.Time { return *nowPtr },
	}

	res, err := eng.Refill(ctx)
	if err != nil {
		t.Fatalf("baseline Refill: %v", err)
	}
	if res.RefillTriggered || len(res.Dispatched) != 0 {
		t.Fatalf("baseline refill dispatched without wake: %+v", res)
	}

	writeInboxEvent(t, inboxRoot, "lane-a", 1, "done")
	res, err = eng.Refill(ctx)
	if err != nil {
		t.Fatalf("Refill(in debounce): %v", err)
	}
	if res.InboxWakeEvents != 0 || len(res.Dispatched) != 0 {
		t.Fatalf("woke inside debounce: %+v", res)
	}

	*nowPtr = nowPtr.Add(61 * time.Second)
	res, err = eng.Refill(ctx)
	if err != nil {
		t.Fatalf("Refill(after debounce): %v", err)
	}
	if res.InboxWakeEvents != 1 || len(res.InboxWakeLanes) != 1 || res.InboxWakeLanes[0] != "lane-a" {
		t.Fatalf("wake not reported on TickResult: %+v", res)
	}
	if !res.RefillTriggered {
		t.Fatalf("inbox wake did not trigger refill: %+v", res)
	}
	if len(res.Dispatched) != 1 || res.Dispatched[0].DispatchID != "d-wake-refill" {
		t.Fatalf("wake refill did not dispatch backlog: %+v", res)
	}

	levelEvents, err := s.Events(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range levelEvents {
		if ev.Kind == eventInboxWakeRefill {
			found = true
		}
	}
	if !found {
		t.Fatalf("no %s audit event in store events: %+v", eventInboxWakeRefill, levelEvents)
	}
}

func TestStoreRequestRefill(t *testing.T) {
	s, nowPtr := testStore(t, 10)
	ctx := context.Background()
	if err := s.RequestRefill(ctx, "lane-inbox wake events=1 lanes=lane-a [lane-a:done#1]"); err != nil {
		t.Fatalf("RequestRefill: %v", err)
	}
	dec, err := s.ClaimRefillTrigger(ctx, *nowPtr, DefaultRefillRate)
	if err != nil {
		t.Fatal(err)
	}
	if !dec.Triggered || dec.Pending {
		t.Fatalf("decision after RequestRefill = %+v, want triggered+consumed", dec)
	}
	dec, err = s.ClaimRefillTrigger(ctx, *nowPtr, DefaultRefillRate)
	if err != nil {
		t.Fatal(err)
	}
	if dec.Triggered || dec.Pending {
		t.Fatalf("consumed refill re-triggered: %+v", dec)
	}
}
