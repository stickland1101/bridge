package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
	"github.com/stickland1101/bridge/internal/sessionclient"
)

func migrateTargetFixture(name string, lease sched.ColabLease, url string) preflight.Target {
	lease.Backend = name
	if lease.ID == "" {
		lease.ID = "id-" + name
	}
	return preflight.Target{
		Backend: client.Backend{Name: name, URL: url},
		Lease:   lease,
		Reason:  "ready",
	}
}

// 快速失败的 HTTP 端点：prepareMigrationLease 第一步 ensureRemoteDir 就会
// 拿到 5xx，测试不必碰真实租约。
func failingBackend(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no lease here", http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// F2 核心：第一个候选是死租约（lost）时必须换到第二个健康租约。
func TestMigrationTargetSkipsDeadLease(t *testing.T) {
	r, _ := testRunner(t, nil)
	r.ctx = context.Background()
	dead := migrateTargetFixture("colab-a", sched.ColabLease{Status: "lost"}, "")
	alive := migrateTargetFixture("colab-b", sched.ColabLease{Status: "active"}, "http://127.0.0.1:1")
	r.admitFn = func(preflight.Options) []preflight.Target {
		return []preflight.Target{dead, alive}
	}
	got, ok := r.migrationTarget(time.Now().Add(2*time.Second), &migrationTried{}, 10*time.Millisecond)
	if !ok {
		t.Fatal("有健康候选时应换租约")
	}
	if got.Backend.Name != "colab-b" {
		t.Fatalf("应跳过 lost 的 colab-a，得到 %q", got.Backend.Name)
	}
}

// F2：全部候选都死/排空 -> 立即返回原因，不空转到 budget_exhausted。
func TestMigrationTargetAllDeadReportsReason(t *testing.T) {
	r, _ := testRunner(t, nil)
	r.ctx = context.Background()
	dead := migrateTargetFixture("colab-a", sched.ColabLease{Status: "lost"}, "")
	draining := migrateTargetFixture("colab-b", sched.ColabLease{Status: "active", Draining: true}, "")
	r.admitFn = func(preflight.Options) []preflight.Target {
		return []preflight.Target{dead, draining}
	}
	start := time.Now()
	_, ok, why := r.migrationTargetWithReason(time.Now().Add(30*time.Second), &migrationTried{}, 10*time.Millisecond)
	if ok {
		t.Fatal("全死/排空不应选出目标")
	}
	if !strings.Contains(why, "全部候选不可用") || !strings.Contains(why, "colab-a: lease lost") || !strings.Contains(why, "colab-b: lease draining") {
		t.Fatalf("应显式带出每一条不可用原因，得到 %q", why)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("全死候选不应空转到预算耗尽，耗时 %s", elapsed)
	}
}

// F2：同一条物理租约换名字回来（id 相同 / lease 名相同）仍要判重，
// 不能因为 Backend.Name 变了就重新选中被 kill 的死租约。
func TestMigrationTargetDedupesLeaseAliases(t *testing.T) {
	r, _ := testRunner(t, nil)
	r.ctx = context.Background()
	src := preflight.Target{
		Backend: client.Backend{Name: "colab"}, // 后端行名
		Lease:   sched.ColabLease{Backend: "colab-e", ID: "lease-42", Status: "lost"},
	}
	tried := &migrationTried{source: migrationLeaseGeneration(src)}
	// 预检把同一条租约以另一个 backend 行名返回（id 与 lease 名不变）。
	same := preflight.Target{
		Backend: client.Backend{Name: "colab-alt"},
		Lease:   sched.ColabLease{Backend: "colab-e", ID: "lease-42", Status: "active"},
	}
	other := migrateTargetFixture("colab-z", sched.ColabLease{Status: "active"}, "")
	r.admitFn = func(preflight.Options) []preflight.Target {
		return []preflight.Target{same, other}
	}
	got, ok := r.migrationTarget(time.Now().Add(2*time.Second), tried, 10*time.Millisecond)
	if !ok {
		t.Fatal("应选到第二条真正不同的租约")
	}
	if got.Backend.Name != "colab-z" {
		t.Fatalf("同一 id 的死租约换名后仍必须跳过，得到 %q", got.Backend.Name)
	}
}

func migrateResult() sessionclient.Result {
	return sessionclient.Result{Reason: "abnormal close (1006)", ErrorCode: "transport_abnormal_close", Migratable: true}
}

// F2 行为：首目标已被 kill -> 实际发生一次 phase=start 迁到第二目标
// （而不是一次 start 都没有就 exhausted）。
func TestMigrateSessionStartsOnSecondTargetWhenFirstDead(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "500ms")
	t.Setenv("BRIDGE_SESSION_NOALT_SUSPEND", "off")
	t.Setenv("BRIDGE_SESSION_MIGRATE_RECHECK", "10ms")
	r, tasksFile := testRunner(t, nil)
	r.cfg.localCwd = t.TempDir()
	r.ctx = context.Background()
	dead := migrateTargetFixture("colab-a", sched.ColabLease{Status: "lost"}, "")
	alive := migrateTargetFixture("colab-b", sched.ColabLease{Status: "active"}, failingBackend(t))
	r.admitFn = func(preflight.Options) []preflight.Target {
		return []preflight.Target{dead, alive}
	}
	_, _, _, fatal := r.migrateSession(nil, migrateResult(), []preflight.Target{dead}, 0)
	if fatal == nil {
		t.Fatal("prepare 全失败应 fatal")
	}
	recs := readTaskPhases(t, tasksFile)
	sawStart := false
	var exhausted map[string]any
	for _, rec := range recs {
		if rec["phase"] != "migrate" {
			continue
		}
		if strings.Contains(toStr(rec["reason"]), "phase=start") {
			if rec["backend"] == "colab-b" {
				sawStart = true
				if rec["fallback_from"] != "colab-a" {
					t.Fatalf("start 的 from 应为死租约 colab-a: %+v", rec)
				}
			}
			if rec["backend"] == "colab-a" {
				t.Fatalf("绝不能把死租约当迁移目标: %+v", rec)
			}
		}
		if strings.Contains(toStr(rec["error_code"]), "no_alternative_lease") {
			exhausted = rec
		}
	}
	if !sawStart {
		t.Fatalf("首目标死时应实际尝试第二目标（phase=start to=colab-b）: %+v", recs)
	}
	if exhausted == nil || !strings.Contains(toStr(exhausted["error"]), "no_alternative_lease") {
		t.Fatalf("无法再换时应显式登记原因，exhausted=%+v", exhausted)
	}
}

// F2：一条健康候选都没有 -> 不写 to=<死租约>，exhausted 带明确原因。
func TestMigrateSessionAllDeadExhaustedWithReason(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "250ms")
	t.Setenv("BRIDGE_SESSION_NOALT_SUSPEND", "off")
	t.Setenv("BRIDGE_SESSION_MIGRATE_RECHECK", "10ms")
	r, tasksFile := testRunner(t, nil)
	r.cfg.localCwd = t.TempDir()
	r.ctx = context.Background()
	dead := migrateTargetFixture("colab-a", sched.ColabLease{Status: "lost"}, "")
	r.admitFn = func(preflight.Options) []preflight.Target {
		return []preflight.Target{dead}
	}
	start := time.Now()
	_, _, _, fatal := r.migrateSession(nil, migrateResult(), []preflight.Target{dead}, 0)
	if fatal == nil {
		t.Fatal("无可换租约应 fatal")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("全死候选应在有界预算内给出原因，耗时 %s", elapsed)
	}
	recs := readTaskPhases(t, tasksFile)
	var exhausted map[string]any
	for _, rec := range recs {
		if rec["phase"] != "migrate" {
			continue
		}
		if rec["backend"] == "colab-a" {
			t.Fatalf("任何迁移记录都不得把死租约写成 to=: %+v", rec)
		}
		if rec["error_code"] != nil && strings.Contains(toStr(rec["error_code"]), "no_alternative_lease") {
			exhausted = rec
		}
	}
	if exhausted == nil {
		t.Fatalf("应有 exhausted 记录且 result 带 no_alternative_lease: %+v", recs)
	}
	if exhausted["backend"] != "-" {
		t.Fatalf("没有实际尝试目标时 to= 应为 -，得到 %v", exhausted["backend"])
	}
	detail := toStr(exhausted["error"])
	if !strings.Contains(detail, "colab-a: lease lost") {
		t.Fatalf("exhausted 原因应写清为什么没有目标，得到 %q", detail)
	}
}

func TestMigrateExhaustionSurfacesACPFrames(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "150ms")
	t.Setenv("BRIDGE_SESSION_NOALT_SUSPEND", "off")
	t.Setenv("BRIDGE_SESSION_MIGRATE_RECHECK", "10ms")
	r, _ := testRunner(t, nil)
	r.ctx = context.Background()
	var out bytes.Buffer
	r.rawOutWriter = &out
	r.notePromptRequest([]byte(`{"jsonrpc":"2.0","id":"prompt-7","method":"session/prompt","params":{"sessionId":"sess-7"}}`))
	dead := migrateTargetFixture("colab-e", sched.ColabLease{Status: "lost"}, "")
	r.admitFn = func(preflight.Options) []preflight.Target { return []preflight.Target{dead} }
	_, _, _, fatal := r.migrateSession(nil, migrateResult(), []preflight.Target{dead}, 0)
	if fatal == nil {
		t.Fatal("expected migration exhaustion")
	}
	frames := bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n"))
	if len(frames) != 2 {
		t.Fatalf("expected notification then error, got %s", &out)
	}
	for i, frame := range frames {
		if !json.Valid(frame) || !bytes.Contains(frame, []byte("error_code=no_alternative_lease backend=colab-e trace=")) {
			t.Fatalf("invalid fatal frame %d: %s", i, frame)
		}
	}
	if !bytes.Contains(frames[0], []byte(`"sessionId":"sess-7"`)) || !bytes.Contains(frames[0], []byte(`"sessionUpdate":"agent_message_chunk"`)) ||
		!bytes.Contains(frames[1], []byte(`"id":"prompt-7"`)) || !bytes.Contains(frames[1], []byte(`"error":`)) {
		t.Fatalf("unexpected frames: %s", &out)
	}
}

func TestMigrationTriedRefreshConv2947(t *testing.T) {
	for _, change := range []string{"membership", "health", "generation"} {
		t.Run(change, func(t *testing.T) {
			r, _ := testRunner(t, nil)
			r.ctx = context.Background()
			source := migrateTargetFixture("colab-e", sched.ColabLease{Status: "lost"}, "")
			candidate := migrateTargetFixture("colab-b", sched.ColabLease{Status: "active", Started: 1}, "")
			alias := candidate
			alias.Backend.Name = "colab-b-alias"
			tried := &migrationTried{source: migrationLeaseGeneration(source)}
			calls := 0
			r.admitFn = func(preflight.Options) []preflight.Target {
				calls++
				switch calls {
				case 1, 2:
					return []preflight.Target{source, candidate, alias}
				case 3:
					switch change {
					case "membership":
						return []preflight.Target{candidate, alias}
					case "health":
						dead := candidate
						dead.Lease.Degraded = true
						return []preflight.Target{source, dead}
					case "generation":
						candidate.Lease.Started++
					}
				}
				return []preflight.Target{source, candidate}
			}
			deadline := time.Now().Add(time.Second)
			first, ok := r.migrationTarget(deadline, tried, time.Millisecond)
			if !ok || first.Backend.Name != "colab-b" {
				t.Fatalf("expected colab-b, got %+v", first)
			}
			tried.mark(first)
			got, ok, reason := r.migrationTargetWithReason(deadline, tried, time.Millisecond)
			wantCalls := 3
			if change == "health" {
				wantCalls++
			}
			if !ok || got.Backend.Name != "colab-b" || calls != wantCalls {
				t.Fatalf("expected colab-b after %s change on call %d, got %+v calls=%d reason=%s", change, wantCalls, got, calls, reason)
			}
		})
	}
}
