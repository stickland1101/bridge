package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/sessionclient"
	sessionlog "github.com/stickland1101/bridge/internal/session"
)

// END 事件恰好一次：正常退出（0/非0）、传输死亡、coldstart 过期、
// 本地回退各恰好一条；换端/迁移不写 END，重复终局不重复写。

func endTestRunner(t *testing.T, f *acpFlags) (*acpRunner, string) {
	t.Helper()
	r, _ := testRunner(t, f)
	path := filepath.Join(t.TempDir(), "sessions.jsonl")
	r.sesslog = sessionlog.NewWriter(path, "test-end-session", t.TempDir())
	return r, path
}

func readEnds(t *testing.T, path string) []sessionlog.Event {
	t.Helper()
	var out []sessionlog.Event
	for _, e := range sessionlog.ReadTail(path, 200) {
		if e.Kind == sessionlog.KindEnd {
			out = append(out, e)
		}
	}
	return out
}

func TestEndEventNormalExitZeroExactlyOnce(t *testing.T) {
	r, path := endTestRunner(t, nil)
	s := r.handleSessionResult(nil, sessionclient.Result{Exited: true, Code: 0}, 0, twoTargets())
	if s.action != stepExit || s.code != 0 {
		t.Fatalf("action/code = %v/%d, want stepExit/0", s.action, s.code)
	}
	ends := readEnds(t, path)
	if len(ends) != 1 {
		t.Fatalf("END 条数 = %d, want 1: %+v", len(ends), ends)
	}
	if ends[0].Code != 0 || ends[0].Fail {
		t.Fatalf("END code/fail = %d/%v, want 0/false", ends[0].Code, ends[0].Fail)
	}
	// 再次终局不得重复写。
	_ = r.handleSessionResult(nil, sessionclient.Result{Exited: true, Code: 5}, 0, twoTargets())
	if ends2 := readEnds(t, path); len(ends2) != 1 {
		t.Fatalf("重复终局后 END 条数 = %d, want 1", len(ends2))
	}
}

func TestEndEventAbnormalExit(t *testing.T) {
	r, path := endTestRunner(t, nil)
	s := r.handleSessionResult(nil, sessionclient.Result{Exited: true, Code: 3}, 0, twoTargets())
	if s.action != stepExit || s.code != 3 {
		t.Fatalf("action/code = %v/%d, want stepExit/3", s.action, s.code)
	}
	ends := readEnds(t, path)
	if len(ends) != 1 || ends[0].Code != 3 || !ends[0].Fail {
		t.Fatalf("END = %+v, want 恰好一条 code=3 fail=true", ends)
	}
}

func TestEndEventTransportDeath(t *testing.T) {
	r, path := endTestRunner(t, nil)
	// 未退出、不可回退、非迁移：传输死亡走 stepFatal，END 写 code=1。
	s := r.handleSessionResult(nil, sessionclient.Result{
		Code: 255, Reason: "abnormal closure", ErrorCode: "transport_closed",
	}, 0, twoTargets())
	if s.action != stepFatal {
		t.Fatalf("action = %v, want stepFatal", s.action)
	}
	ends := readEnds(t, path)
	if len(ends) != 1 || ends[0].Code != 1 || !ends[0].Fail {
		t.Fatalf("END = %+v, want 恰好一条 code=1 fail=true", ends)
	}
	if !strings.Contains(ends[0].Reason, "abnormal closure") {
		t.Fatalf("END reason = %q", ends[0].Reason)
	}
}

func TestEndEventNotOnNextOrMigrate(t *testing.T) {
	// 换端：不写 END；随后在新后端正常退出：恰好一条。
	r, path := endTestRunner(t, nil)
	s := r.handleSessionResult(nil, sessionclient.Result{
		Code: 1, Reason: "dial fail", ErrorCode: "dial",
		NeverConnected: true, Fallback: true,
	}, 0, twoTargets())
	if s.action != stepNext {
		t.Fatalf("action = %v, want stepNext", s.action)
	}
	if ends := readEnds(t, path); len(ends) != 0 {
		t.Fatalf("换端不应写 END, 得 %+v", ends)
	}
	s = r.handleSessionResult(nil, sessionclient.Result{Exited: true, Code: 0}, 1, twoTargets())
	if s.action != stepExit {
		t.Fatalf("action = %v, want stepExit", s.action)
	}
	if ends := readEnds(t, path); len(ends) != 1 || ends[0].Code != 0 || ends[0].Fail {
		t.Fatalf("END = %+v, want 恰好一条 code=0 fail=false", ends)
	}

	// 迁移：不写 END。
	r2, path2 := endTestRunner(t, nil)
	s = r2.handleSessionResult(nil, sessionclient.Result{
		Code: 255, Reason: "transport dead", ErrorCode: "stdin_offset_gap",
		Migratable: true,
	}, 0, twoTargets())
	if s.action != stepMigrate {
		t.Fatalf("action = %v, want stepMigrate", s.action)
	}
	if ends := readEnds(t, path2); len(ends) != 0 {
		t.Fatalf("迁移续跑不应写 END, 得 %+v", ends)
	}
}

func TestEndEventLocalFallback(t *testing.T) {
	script := fakeLocalAdapter(t, 7)
	f := &acpFlags{adapter: "/work/x", syncMode: "none", localAdapter: script}
	r, path := endTestRunner(t, f)
	s := r.handleSessionResult(nil, sessionclient.Result{
		Reason: "dial fail", ErrorCode: "dial", NeverConnected: true, Fallback: true,
	}, 0, twoTargets()[:1])
	if s.action != stepExit || s.code != 7 {
		t.Fatalf("action/code = %v/%d, want stepExit/7", s.action, s.code)
	}
	ends := readEnds(t, path)
	if len(ends) != 1 || ends[0].Code != 7 || !ends[0].Fail || ends[0].Backend != "local" {
		t.Fatalf("END = %+v, want 恰好一条 backend=local code=7 fail=true", ends)
	}
}

func TestEndEventColdStartExpiredExactlyOnce(t *testing.T) {
	out := &streamSink{}
	lg := &logRecorder{}
	r := &acpRunner{cfg: &acpConfig{trace: "t-end-cold", agent: "qoder"}, rawOutWriter: out}
	r.logf = lg.logf
	path := filepath.Join(t.TempDir(), "sessions.jsonl")
	r.sesslog = sessionlog.NewWriter(path, "test-end-cold", t.TempDir())
	cs := newColdStart(r, coldStartConfig{initBudget: 10 * time.Millisecond, readyBudget: time.Minute})
	cs.observeClientLine([]byte(`{"jsonrpc":"2.0","id":2,"method":"session/new"}`))
	cs.mu.Lock()
	cs.expireMsg = "冷启动预算耗尽（测试）"
	cs.mu.Unlock()
	cs.teardown()
	ends := readEnds(t, path)
	if len(ends) != 1 || ends[0].Code != 1 || !ends[0].Fail {
		t.Fatalf("END = %+v, want 恰好一条 code=1 fail=true", ends)
	}
	if !strings.Contains(ends[0].Reason, "coldstart expired") {
		t.Fatalf("END reason = %q", ends[0].Reason)
	}
	// teardown 二次调用（守卫）不得再写。
	cs.teardown()
	if ends2 := readEnds(t, path); len(ends2) != 1 {
		t.Fatalf("二次 teardown 后 END 条数 = %d, want 1", len(ends2))
	}
}
