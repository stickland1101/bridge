package preflight

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

func overflowPressureHealthServer(t *testing.T, pressure *atomic.Int64, avail *atomic.Int64) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/health" {
			http.NotFound(w, r)
			return
		}
		h := client.Health{
			OK: true, Name: "res-a", Session: true, Active: 0, MaxJobs: 4,
			Sessions: 0, MaxSessions: 4, MemTotalMB: 8000, MemAvailMB: avail.Load(),
			Load1: 0.1, CPU: 4, RuntimeKind: "resident", RuntimeID: "res-a-1",
			PressureFull10: float64(pressure.Load()),
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(h)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// FAIL_TO_PASS live-shape fixture: a sole live resident backend has an
// expired overflow cooldown from two real OOM failures, but its health poll
// still reports tight memory pressure (no new OOM kill). Before the fix the
// synthetic preflight health poll treated half-open pressure as a new failure,
// renewed overflow/cooldown, and rejected the only live backend with state
// open. The expired cooldown must instead remain half-open, not be renewed by
// the idle poll, allow the probe, renew on a real probe failure, and clear on
// success.
func TestOverflowHalfOpenIdlePollKeepsSoleLiveBackendAdmissible(t *testing.T) {
	var pressure, avail atomic.Int64
	pressure.Store(95)
	avail.Store(400)
	aSrv := overflowPressureHealthServer(t, &pressure, &avail)
	rt := loadRouter(t, overflowBackends(t, aSrv.URL, ""))
	mgr := testManager(t, nil, "", "")
	mgr.NoteRemoteFailureFor("res-a", "res-a-1", "exit_code=137 memory_overflow: oom_killed")
	mgr.NoteRemoteFailureFor("res-a", "res-a-1", "exit_code=137 memory_overflow: oom_killed")
	expired := time.Now().Add(-5 * time.Second).Unix()
	rewriteOverflowHealth(t, mgr.Colab.HealthPath, "res-a", func(row map[string]any) {
		row["cooldown_until"] = expired
		row["overflow_cooldown_until"] = expired
	})

	// Idle preflight poll: expired cooldown -> half-open probe allowed, and
	// the idle poll itself must not renew the cooldown.
	plan, err := chooseOverflow(t, rt, mgr, "res-a")
	if err != nil {
		t.Fatalf("half-open choose: %v", err)
	}
	if !plan.OK() || plan.Target.Backend.Name != "res-a" {
		t.Fatalf("expired cooldown with idle pressure poll must keep sole live backend admissible: ok=%v target=%q rejected=%s",
			plan.OK(), plan.Target.Backend.Name, plan.RejectedTextWithCodes())
	}
	line := plan.DecisionLine("trace-live-halfopen")
	for _, want := range []string{
		"decision=selected", "backend=res-a", "overflow_state=half-open",
		"overflow_failures=2/2", "reason=health_poll",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("half-open decision line missing %q: %s", want, line)
		}
	}
	row := rawOverflowHealthRow(t, mgr.Colab.HealthPath, "res-a")
	if got := int64(row["overflow_cooldown_until"].(float64)); got != expired {
		t.Fatalf("idle health poll renewed overflow cooldown: got=%d want expired=%d", got, expired)
	}
	if got := int64(row["cooldown_until"].(float64)); got != expired {
		t.Fatalf("idle health poll renewed cooldown: got=%d want expired=%d", got, expired)
	}
	if got := int(row["overflow_failures"].(float64)); got != 2 {
		t.Fatalf("idle health poll changed overflow failures: got=%d want 2", got)
	}

	// A second idle preflight poll before any real dispatch result must still
	// see half-open and leave the cooldown untouched (no self-renew loop).
	plan, err = chooseOverflow(t, rt, mgr, "res-a")
	if err != nil || !plan.OK() || plan.Target.Backend.Name != "res-a" {
		t.Fatalf("second half-open choose: err=%v ok=%v target=%q rejected=%s",
			err, plan.OK(), plan.Target.Backend.Name, plan.RejectedTextWithCodes())
	}
	row = rawOverflowHealthRow(t, mgr.Colab.HealthPath, "res-a")
	if got := int64(row["overflow_cooldown_until"].(float64)); got != expired {
		t.Fatalf("second idle poll renewed overflow cooldown: got=%d want expired=%d", got, expired)
	}

	// Real half-open probe failure renews cooldown (bounded) and blocks again.
	mgr.NoteRemoteFailureFor("res-a", "res-a-1", "exit_code=137 memory_overflow: oom_killed")
	row = rawOverflowHealthRow(t, mgr.Colab.HealthPath, "res-a")
	renewed := int64(row["overflow_cooldown_until"].(float64))
	if renewed <= time.Now().Unix() {
		t.Fatalf("real half-open probe failure must renew cooldown: until=%d", renewed)
	}
	if span := renewed - time.Now().Unix(); span > 3600 {
		t.Fatalf("renewed cooldown must be capped at 3600s: span=%d", span)
	}
	plan, err = chooseOverflow(t, rt, mgr, "res-a")
	if err != nil {
		t.Fatalf("open choose: %v", err)
	}
	if plan.OK() || !strings.Contains(plan.RejectedTextWithCodes(), "memory_overflow") {
		t.Fatalf("renewed cooldown must block candidate: ok=%v rejected=%s", plan.OK(), plan.RejectedTextWithCodes())
	}

	// Probe success clears overflow/cooldown and restores the sole backend.
	pressure.Store(0)
	avail.Store(6000)
	mgr.NoteRemoteSuccessFor("res-a", "res-a-1")
	plan, err = chooseOverflow(t, rt, mgr, "res-a")
	if err != nil || !plan.OK() || plan.Target.Backend.Name != "res-a" {
		t.Fatalf("post-success choose: err=%v ok=%v target=%q rejected=%s",
			err, plan.OK(), plan.Target.Backend.Name, plan.RejectedTextWithCodes())
	}
	if got := fmt.Sprint(targetOverflowField(plan.Target, "OverflowState")); got != "none" {
		t.Fatalf("post-success overflow_state=%q want none", got)
	}
	if got := fmt.Sprint(targetOverflowField(plan.Target, "OverflowFailures")); got != "0" {
		t.Fatalf("post-success overflow_failures=%s want 0", got)
	}
}

func rawOverflowHealthRow(t *testing.T, path, backend string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	backends, _ := raw["backends"].(map[string]any)
	row, _ := backends[backend].(map[string]any)
	if row == nil {
		t.Fatalf("missing health row %q in %s", backend, path)
	}
	return row
}
