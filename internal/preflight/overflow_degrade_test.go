package preflight

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/router"
	"github.com/stickland1101/bridge/internal/sched"
)

// targetOverflowField reads PLAN §5 fields via reflection so the tests compile
// against the pre-fix baseline and fail behaviorally there.
func targetOverflowField(tgt Target, name string) any {
	v := reflect.ValueOf(tgt).FieldByName(name)
	if !v.IsValid() {
		return nil
	}
	return v.Interface()
}

func overflowHealthServer(t *testing.T, kills *atomic.Uint64) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/health" {
			http.NotFound(w, r)
			return
		}
		h := client.Health{
			OK: true, Name: "res-a", Session: true, Active: 0, MaxJobs: 4,
			Sessions: 0, MaxSessions: 4, MemTotalMB: 8000, MemAvailMB: 6000,
			Load1: 0.1, CPU: 4, RuntimeKind: "resident", RuntimeID: "res-a-1",
			MemOOMKills: kills.Load(),
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(h)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func overflowBackends(t *testing.T, aURL, bURL string) string {
	rows := []map[string]any{
		{"name": "res-a", "url": aURL, "kind": "resident", "priority": 100,
			"session": true, "exec": true, "max_concurrent": 4},
	}
	if bURL != "" {
		rows = append(rows, map[string]any{"name": "res-b", "url": bURL, "kind": "resident",
			"priority": 50, "session": true, "exec": true, "max_concurrent": 4})
	}
	return backends(t, rows)
}

func chooseOverflow(t *testing.T, rt *router.Router, mgr *sched.Manager, backendNames ...string) (Plan, error) {
	t.Helper()
	for _, name := range backendNames {
		rt.Invalidate(name)
	}
	return Choose(context.Background(), rt, mgr, Options{
		Want: "auto", NeedSession: true, Agent: "pi", EstMB: 80, ExecutorsDir: t.TempDir(),
	})
}

// FAIL_TO_PASS: a healthy candidate must stay selected and report an empty
// overflow state with default evidence fields on the decision line.
func TestNormalCandidateNotFalselyDegraded(t *testing.T) {
	var kills atomic.Uint64
	aSrv := overflowHealthServer(t, &kills)
	rt := loadRouter(t, overflowBackends(t, aSrv.URL, ""))
	mgr := testManager(t, nil, "", "")
	for i := 0; i < 4; i++ {
		plan, err := chooseOverflow(t, rt, mgr, "res-a")
		if err != nil {
			t.Fatalf("choose %d: %v", i, err)
		}
		if !plan.OK() || plan.Target.Backend.Name != "res-a" {
			t.Fatalf("healthy candidate must not be degraded on call %d: rejected=%s", i, plan.RejectedTextWithCodes())
		}
		if got := fmt.Sprint(targetOverflowField(plan.Target, "OverflowState")); got != "none" && got != "" {
			t.Fatalf("healthy target overflow_state=%q, want none (rejected=%s)", got, plan.RejectedTextWithCodes())
		}
		if got := fmt.Sprint(targetOverflowField(plan.Target, "OverflowFailures")); got != "0" && got != "<nil>" {
			t.Fatalf("healthy target overflow_failures=%s, want 0", got)
		}
		line := plan.DecisionLine("trace-normal")
		for _, want := range []string{"decision=selected", "overflow_state=none", "overflow_failures=0/2", "overflow_evidence=-"} {
			if !strings.Contains(line, want) {
				t.Fatalf("decision line missing %q: %s", want, line)
			}
		}
	}
}

// FAIL_TO_PASS: two consecutive overflow observations fall back to the next
// same-tier candidate and the one-line decision log carries state/evidence.
func TestContinuousResidentOverflowDegradesToAlternate(t *testing.T) {
	var kills atomic.Uint64
	aSrv := overflowHealthServer(t, &kills)
	bSrv := healthServer(t, client.Health{OK: true, Name: "res-b", Session: true,
		Active: 0, MaxJobs: 4, Sessions: 0, MaxSessions: 4,
		MemTotalMB: 8000, MemAvailMB: 6000, Load1: 0.1, CPU: 4,
		RuntimeKind: "resident", RuntimeID: "res-b-1"})
	rt := loadRouter(t, overflowBackends(t, aSrv.URL, bSrv.URL))
	mgr := testManager(t, nil, "", "")

	kills.Store(1)
	plan1, err := chooseOverflow(t, rt, mgr, "res-a", "res-b")
	if err != nil || !plan1.OK() || plan1.Target.Backend.Name != "res-a" {
		t.Fatalf("first observation (1/2) should stay on res-a: err=%v plan=%+v rejected=%s",
			err, plan1.Target.Backend, plan1.RejectedTextWithCodes())
	}

	kills.Store(2)
	plan2, err := chooseOverflow(t, rt, mgr, "res-a", "res-b")
	if err != nil {
		t.Fatalf("second choose: %v", err)
	}
	if !plan2.OK() || plan2.Target.Backend.Name != "res-b" {
		t.Fatalf("continuous overflow must degrade to res-b, got ok=%v backend=%q rejected=%s",
			plan2.OK(), plan2.Target.Backend.Name, plan2.RejectedTextWithCodes())
	}
	if !strings.Contains(plan2.RejectedTextWithCodes(), "memory_overflow") ||
		!strings.Contains(plan2.Rejected["res-a"], "overflow") {
		t.Fatalf("degraded candidate must carry structured overflow reason: %q / %q",
			plan2.Rejected["res-a"], plan2.RejectedTextWithCodes())
	}
	line := plan2.DecisionLine("trace-overflow")
	for _, want := range []string{
		"decision=selected", "backend=res-b", "overflow_state=open",
		"overflow_failures=2/2", "oom_kills=2", "reason=health_poll",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("decision line missing %q: %s", want, line)
		}
	}
}

// FAIL_TO_PASS: explicit exit-137/oom failures reach the threshold, become a
// structured no-candidate reason, and expose exit_code/failures evidence.
func TestOverflowOpenEmitsStructuredNoCandidateReason(t *testing.T) {
	var kills atomic.Uint64
	aSrv := overflowHealthServer(t, &kills)
	rt := loadRouter(t, overflowBackends(t, aSrv.URL, ""))
	mgr := testManager(t, nil, "", "")
	for i := 0; i < 2; i++ {
		mgr.NoteRemoteFailureFor("res-a", "res-a-1", "exit_code=137 memory_overflow: oom_killed")
	}
	plan, err := chooseOverflow(t, rt, mgr, "res-a")
	if err != nil {
		t.Fatalf("choose: %v", err)
	}
	if plan.OK() {
		t.Fatalf("open overflow candidate must not be selected: %+v", plan.Target)
	}
	for _, want := range []string{"memory_overflow", "overflow", "exit_code=137", "failures=2/2"} {
		if !strings.Contains(plan.Rejected["res-a"], want) {
			t.Fatalf("rejected reason missing %q: %q", want, plan.Rejected["res-a"])
		}
	}
	if !strings.Contains(plan.RejectedTextWithCodes(), "memory_overflow") {
		t.Fatalf("plan must expose memory_overflow code: %q", plan.RejectedTextWithCodes())
	}
	line := plan.DecisionLine("trace-none")
	for _, want := range []string{
		"decision=no_candidate", "backend=-", "tier=-", "overflow_state=open",
		"overflow_failures=2/2", "overflow_evidence=", "exit_code=137",
		"reason=", "rejected=",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("no-candidate decision line missing %q: %s", want, line)
		}
	}
}

func rewriteOverflowHealth(t *testing.T, path, backend string, mutate func(map[string]any)) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read health: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	backends, _ := doc["backends"].(map[string]any)
	row, _ := backends[backend].(map[string]any)
	if row == nil {
		row = map[string]any{}
		backends[backend] = row
	}
	mutate(row)
	out, _ := json.Marshal(doc)
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatalf("write health: %v", err)
	}
}

// FAIL_TO_PASS: an expired overflow cooldown permits exactly a half-open probe
// (allowed, visible in Target/log), and a success restores the normal state.
func TestOverflowHalfOpenProbeAndSuccessRestores(t *testing.T) {
	var kills atomic.Uint64
	aSrv := overflowHealthServer(t, &kills)
	rt := loadRouter(t, overflowBackends(t, aSrv.URL, ""))
	mgr := testManager(t, nil, "", "")
	for i := 0; i < 2; i++ {
		mgr.NoteRemoteFailureFor("res-a", "res-a-1", "exit_code=137 memory_overflow: oom_killed")
	}
	rewriteOverflowHealth(t, mgr.Colab.HealthPath, "res-a", func(row map[string]any) {
		row["cooldown_until"] = time.Now().Add(-5 * time.Second).Unix()
		row["overflow_cooldown_until"] = time.Now().Add(-5 * time.Second).Unix()
	})
	plan, err := chooseOverflow(t, rt, mgr, "res-a")
	if err != nil {
		t.Fatalf("half-open choose: %v", err)
	}
	if !plan.OK() || plan.Target.Backend.Name != "res-a" {
		t.Fatalf("expired overflow cooldown must allow half-open probe, got ok=%v target=%q rejected=%s",
			plan.OK(), plan.Target.Backend.Name, plan.RejectedTextWithCodes())
	}
	if got := fmt.Sprint(targetOverflowField(plan.Target, "OverflowState")); got != "half-open" {
		t.Fatalf("half-open target state=%q, want half-open (line=%s)", got, plan.DecisionLine("trace-half"))
	}
	line := plan.DecisionLine("trace-half")
	for _, want := range []string{"decision=selected", "overflow_state=half-open", "overflow_failures=2/2", "exit_code=137"} {
		if !strings.Contains(line, want) {
			t.Fatalf("half-open line missing %q: %s", want, line)
		}
	}
	mgr.NoteRemoteSuccessFor("res-a", "res-a-1")
	plan2, err := chooseOverflow(t, rt, mgr, "res-a")
	if err != nil {
		t.Fatalf("post-success choose: %v", err)
	}
	if !plan2.OK() || plan2.Target.Backend.Name != "res-a" {
		t.Fatalf("success should restore candidate: ok=%v rejected=%s", plan2.OK(), plan2.RejectedTextWithCodes())
	}
	if got := fmt.Sprint(targetOverflowField(plan2.Target, "OverflowState")); got != "none" {
		t.Fatalf("post-success overflow_state=%q, want none", got)
	}
	if got := fmt.Sprint(targetOverflowField(plan2.Target, "OverflowFailures")); got != "0" {
		t.Fatalf("post-success overflow_failures=%s, want 0", got)
	}
	if line := plan2.DecisionLine("trace-restored"); !strings.Contains(line, "overflow_state=none") ||
		!strings.Contains(line, "overflow_failures=0/2") {
		t.Fatalf("restored decision line missing reset fields: %s", line)
	}
}

// FAIL_TO_PASS: historical OOM kills already cleared by success stay as a
// watermark and are not double-counted into a false degradation.
func TestOverflowHealthKillsWatermarkDoesNotFalseDegrade(t *testing.T) {
	var kills atomic.Uint64
	aSrv := overflowHealthServer(t, &kills)
	rt := loadRouter(t, overflowBackends(t, aSrv.URL, ""))
	mgr := testManager(t, nil, "", "")
	kills.Store(1)
	if plan, err := chooseOverflow(t, rt, mgr, "res-a"); err != nil || !plan.OK() {
		t.Fatalf("initial observing candidate should remain selected: err=%v rejected=%s", err, plan.RejectedTextWithCodes())
	}
	// A normal completion records success and clears consecutive failures.
	mgr.NoteRemoteSuccessFor("res-a", "res-a-1")
	for i := 0; i < 4; i++ {
		plan, err := chooseOverflow(t, rt, mgr, "res-a")
		if err != nil || !plan.OK() {
			t.Fatalf("same historical kill must not re-degrade on call %d: err=%v rejected=%s", i, err, plan.RejectedTextWithCodes())
		}
		if got := fmt.Sprint(targetOverflowField(plan.Target, "OverflowState")); got != "none" {
			t.Fatalf("stale watermark falsely degraded on call %d: state=%q line=%s", i, got, plan.DecisionLine("trace-watermark"))
		}
	}
}
