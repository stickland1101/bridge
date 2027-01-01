package sched

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func putAffinity(t *testing.T, m *Manager, a Affinity) {
	t.Helper()
	if a.UpdatedAt == 0 {
		a.UpdatedAt = time.Now().Unix()
	}
	if err := m.Affinity.Put(a); err != nil {
		t.Fatal(err)
	}
}

func remoteCands(names ...string) []Candidate {
	out := make([]Candidate, 0, len(names))
	for _, n := range names {
		out = append(out, testCandidate(n, 2600, 1800, 500))
	}
	return out
}

// codeg 重启后 shim 的 PID 已经死了，但执行端上的会话还在：新 shim 必须回到
// 同一个后端，而不是按默认排序拉回本地。
func TestAffinitySurvivesRestart(t *testing.T) {
	p := testPolicy()
	m, path := newTestManager(t, p, testUsage(800, 400, 0, 0))
	putAffinity(t, m, Affinity{Key: "sid:restart", Agent: "pi", Backend: "agent"})

	// 新的 Manager = 重启后的新 shim；affinity 必须从 leases 同目录派生并读到。
	m2 := NewManager(p, OpenStore(path))
	m2.Usage = func() LocalUsage { return testUsage(800, 400, 0, 0) }
	if got, want := filepath.Dir(m2.Affinity.Path()), filepath.Dir(path); got != want {
		t.Fatalf("affinity 应派生在 leases 同目录: got %s want %s", got, want)
	}
	d, err := m2.Decide(Request{
		Key: "sid:restart", Agent: "pi", RemoteCapable: true, Resume: true,
		Candidates:         remoteCands("agent"),
		ConfiguredBackends: []string{"agent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionRemote || d.Backend != "agent" || d.Reason != "affinity:remote" {
		t.Fatalf("mode=%s backend=%s reason=%s", d.Mode, d.Backend, d.Reason)
	}
	l, ok := readLeases(t, path).Leases["sid:restart"]
	if !ok || l.PID != os.Getpid() {
		t.Fatalf("affinity 必须写当前进程的租约: %+v", l)
	}
}

func TestAffinityExpiresAndIsForgotten(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	putAffinity(t, m, Affinity{
		Key: "sid:old", Agent: "claude", Backend: "agent",
		UpdatedAt: time.Now().Add(-169 * time.Hour).Unix(),
	})
	d, err := m.Decide(Request{
		Key: "sid:old", Agent: "claude", RemoteCapable: true,
		Candidates:         remoteCands("agent"),
		ConfiguredBackends: []string{"agent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionLocal {
		t.Fatalf("过期 affinity 不应生效: mode=%s reason=%s", d.Mode, d.Reason)
	}
	if _, ok, _ := m.Affinity.Get("sid:old"); ok {
		t.Fatal("过期记录应被清理")
	}
}

func TestPinLocalBeatsAffinityAndClearsIt(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	putAffinity(t, m, Affinity{Key: "sid:pinned", Agent: "claude", Backend: "agent"})
	d, err := m.Decide(Request{
		Key: "sid:pinned", Agent: "claude", Pin: "local", RemoteCapable: true,
		Candidates:         remoteCands("agent"),
		ConfiguredBackends: []string{"agent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionLocal || d.Reason != "pin:local" {
		t.Fatalf("显式 pin 应压过 affinity: mode=%s reason=%s", d.Mode, d.Reason)
	}
	if _, ok, _ := m.Affinity.Get("sid:pinned"); ok {
		t.Fatal("pin:local 应同时清除 affinity")
	}
}

func TestAffinityRetiredBackendFallsThrough(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	putAffinity(t, m, Affinity{Key: "sid:retired", Agent: "claude", Backend: "gone"})
	d, err := m.Decide(Request{
		Key: "sid:retired", Agent: "claude", RemoteCapable: true, Resume: true,
		Candidates:         remoteCands("other"),
		ConfiguredBackends: []string{"other"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionLocal {
		t.Fatalf("后端退役应回默认选路: mode=%s reason=%s", d.Mode, d.Reason)
	}
	if _, ok, _ := m.Affinity.Get("sid:retired"); ok {
		t.Fatal("退役后端的记录应被删除")
	}
}

func TestAffinityOfflineBackendQueues(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	putAffinity(t, m, Affinity{Key: "sid:off", Agent: "pi", Backend: "agent"})
	d, err := m.Decide(Request{
		Key: "sid:off", Agent: "pi", RemoteCapable: true, Resume: true,
		Candidates:         nil, // 配置着但当前没有候选 = 执行端离线
		ConfiguredBackends: []string{"agent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue || d.Reason != "affinity:backend offline" {
		t.Fatalf("mode=%s reason=%s", d.Mode, d.Reason)
	}
	if got := m.WaitFor(d); got != 15*time.Second {
		t.Fatalf("affinity 排队应使用较短的 wait_s，got %s", got)
	}
	if _, ok, _ := m.Affinity.Get("sid:off"); !ok {
		t.Fatal("暂时离线不应删除 affinity")
	}
}

func TestAffinityBusyBackendQueues(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	putAffinity(t, m, Affinity{Key: "sid:busy", Agent: "pi", Backend: "agent"})
	c := testCandidate("agent", 2600, 1800, 500)
	c.Healthy = false
	d, err := m.Decide(Request{
		Key: "sid:busy", Agent: "pi", RemoteCapable: true, Resume: true,
		Candidates: []Candidate{c}, ConfiguredBackends: []string{"agent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue || d.Reason != "affinity:backend busy" {
		t.Fatalf("mode=%s reason=%s", d.Mode, d.Reason)
	}
}

func TestAffinityCapabilityGoneFallsThrough(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	putAffinity(t, m, Affinity{Key: "sid:cap", Agent: "claude", Backend: "agent"})
	c := testCandidate("agent", 2600, 1800, 500)
	c.CanAgent = false
	d, err := m.Decide(Request{
		Key: "sid:cap", Agent: "claude", RemoteCapable: true, Resume: true,
		Candidates: []Candidate{c}, ConfiguredBackends: []string{"agent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode == DecisionQueue {
		t.Fatalf("能力永久缺失不应排队: reason=%s", d.Reason)
	}
	if _, ok, _ := m.Affinity.Get("sid:cap"); ok {
		t.Fatal("能力缺失后应忘掉记录")
	}
}

func TestAffinityKeptWhenRemoteNotCapable(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	putAffinity(t, m, Affinity{Key: "sid:local", Agent: "claude", Backend: "agent"})
	d, err := m.Decide(Request{
		Key: "sid:local", Agent: "claude", RemoteCapable: false,
		Candidates: remoteCands("agent"), ConfiguredBackends: []string{"agent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionLocal {
		t.Fatalf("不能远端时应本地: mode=%s reason=%s", d.Mode, d.Reason)
	}
	if _, ok, _ := m.Affinity.Get("sid:local"); !ok {
		t.Fatal("本次不能远端不代表记录失效，应保留供下次")
	}
}

func TestAffinityCwdKeyIgnored(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	putAffinity(t, m, Affinity{Key: "cwd:/work/x", Agent: "claude", Backend: "agent"})
	d, err := m.Decide(Request{
		Key: "cwd:/work/x", Agent: "claude", RemoteCapable: true,
		Candidates: remoteCands("agent"), ConfiguredBackends: []string{"agent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionLocal {
		t.Fatalf("cwd 键不应触发 affinity: mode=%s reason=%s", d.Mode, d.Reason)
	}
	if _, ok, _ := m.Affinity.Get("cwd:/work/x"); !ok {
		t.Fatal("cwd 记录不应被这次决策碰掉")
	}
}

func TestObserveWritesNoAffinity(t *testing.T) {
	p := testPolicy()
	p.Mode = ModeObserve
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	d, err := m.Decide(Request{
		Key: "sid:obs", Agent: "pi", RemoteCapable: true,
		Candidates: remoteCands("agent"), ConfiguredBackends: []string{"agent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionObserve || d.PredictedMode != DecisionRemote {
		t.Fatalf("mode=%s predicted=%s", d.Mode, d.PredictedMode)
	}
	if _, ok, _ := m.Affinity.Get("sid:obs"); ok {
		t.Fatal("observe 不应写 affinity")
	}
}

func TestSetBackendUpdatesAffinityAndClearRemovesBoth(t *testing.T) {
	p := testPolicy()
	m, path := newTestManager(t, p, testUsage(800, 400, 0, 0))
	putAffinity(t, m, Affinity{Key: "sid:fail", Agent: "pi", Backend: "agent"})
	if _, err := m.Decide(Request{
		Key: "sid:fail", Agent: "pi", RemoteCapable: true,
		Candidates: remoteCands("agent"), ConfiguredBackends: []string{"agent"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := m.SetBackend("sid:fail", "agent2", "remote"); err != nil {
		t.Fatal(err)
	}
	a, ok, _ := m.Affinity.Get("sid:fail")
	if !ok || a.Backend != "agent2" {
		t.Fatalf("故障转移后 affinity 应跟随: %+v ok=%v", a, ok)
	}
	if err := m.Clear("sid:fail"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := m.Affinity.Get("sid:fail"); ok {
		t.Fatal("clear 应删除 affinity")
	}
	if _, ok := readLeases(t, path).Leases["sid:fail"]; ok {
		t.Fatal("clear 应删除租约")
	}
}

func TestAffinityPruneTTLAndMax(t *testing.T) {
	m, _ := newTestManager(t, testPolicy(), testUsage(800, 400, 0, 0))
	now := time.Now()
	for i, age := range []time.Duration{3 * time.Hour, 2 * time.Hour, 1 * time.Hour} {
		key := "sid:t" + string(rune('a'+i))
		putAffinity(t, m, Affinity{Key: key, Backend: "agent", UpdatedAt: now.Add(-age).Unix()})
	}
	removed, err := m.Affinity.Prune(now, 90*time.Minute, 0, "")
	if err != nil || removed != 2 {
		t.Fatalf("removed=%d err=%v", removed, err)
	}
	list, _ := m.Affinity.List()
	if len(list) != 1 {
		t.Fatalf("应只剩 1 条: %+v", list)
	}

	for i, age := range []time.Duration{4 * time.Hour, 3 * time.Hour, 2 * time.Hour, time.Minute} {
		key := "sid:m" + string(rune('a'+i))
		putAffinity(t, m, Affinity{Key: key, Backend: "agent", UpdatedAt: now.Add(-age).Unix()})
	}
	if _, err := m.Affinity.Prune(now, 0, 2, ""); err != nil {
		t.Fatal(err)
	}
	list, _ = m.Affinity.List()
	if len(list) != 2 {
		t.Fatalf("max=2 应只剩 2 条: %+v", list)
	}
	for _, a := range list {
		if a.Key == "sid:ma" || a.Key == "sid:mb" {
			t.Fatalf("淘汰了不该保留的最旧记录: %+v", list)
		}
	}
}

func TestAffinityStorePermissionsAndCorruption(t *testing.T) {
	m, _ := newTestManager(t, testPolicy(), testUsage(800, 400, 0, 0))
	putAffinity(t, m, Affinity{Key: "sid:perm", Backend: "agent"})
	st, err := os.Stat(m.Affinity.Path())
	if err != nil {
		t.Fatal(err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("affinity 权限应为 0600，got %o", perm)
	}
	// 损坏文件不应 panic；下一次写重建。
	if err := os.WriteFile(m.Affinity.Path(), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := m.Affinity.Get("sid:perm"); err != nil || ok {
		t.Fatalf("损坏文件应视为空表: ok=%v err=%v", ok, err)
	}
	putAffinity(t, m, Affinity{Key: "sid:perm", Backend: "agent"})
	if _, ok, _ := m.Affinity.Get("sid:perm"); !ok {
		t.Fatal("下一次写应重建文件")
	}
}

func TestExpiredAffinityFallsThroughToRemoteIsRemembered(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	putAffinity(t, m, Affinity{
		Key: "sid:exp2", Agent: "pi", Backend: "old",
		UpdatedAt: time.Now().Add(-169 * time.Hour).Unix(),
	})
	d, err := m.Decide(Request{
		Key: "sid:exp2", Agent: "pi", RemoteCapable: true, Resume: true,
		Candidates:         remoteCands("agent"),
		ConfiguredBackends: []string{"agent", "old"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionRemote || d.Backend != "agent" {
		t.Fatalf("过期 affinity 应回默认远端: mode=%s backend=%s reason=%s", d.Mode, d.Backend, d.Reason)
	}
	a, ok, _ := m.Affinity.Get("sid:exp2")
	if !ok || a.Backend != "agent" {
		t.Fatalf("回落到另一个远端后必须记住新落点: %+v ok=%v", a, ok)
	}
}

func TestRetiredAffinityFallsThroughToRemoteIsRemembered(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	putAffinity(t, m, Affinity{Key: "sid:ret2", Agent: "pi", Backend: "gone"})
	d, err := m.Decide(Request{
		Key: "sid:ret2", Agent: "pi", RemoteCapable: true, Resume: true,
		Candidates:         remoteCands("agent"),
		ConfiguredBackends: []string{"agent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionRemote || d.Backend != "agent" {
		t.Fatalf("退役后应回默认远端: mode=%s backend=%s reason=%s", d.Mode, d.Backend, d.Reason)
	}
	a, ok, _ := m.Affinity.Get("sid:ret2")
	if !ok || a.Backend != "agent" {
		t.Fatalf("退役后落到新后端也必须记录: %+v ok=%v", a, ok)
	}
}

func TestAffinityPruneKeepsJustWrittenOnSameSecondTie(t *testing.T) {
	m, _ := newTestManager(t, testPolicy(), testUsage(800, 400, 0, 0))
	now := time.Now()
	putAffinity(t, m, Affinity{Key: "sid:z", Backend: "agent", UpdatedAt: now.Unix()})
	putAffinity(t, m, Affinity{Key: "sid:a", Backend: "agent", UpdatedAt: now.Unix()})
	// 同秒写入，按 key 排序 sid:a 在 sid:z 前面；keepKey 必须保住刚写的 sid:a。
	if _, err := m.Affinity.Prune(now, 0, 1, "sid:a"); err != nil {
		t.Fatal(err)
	}
	a, ok, _ := m.Affinity.Get("sid:a")
	if !ok || a.Key != "sid:a" {
		t.Fatal("刚写入的记录不能被同秒淘汰")
	}
	if _, ok, _ := m.Affinity.Get("sid:z"); ok {
		t.Fatal("超量时应淘汰最旧的记录")
	}
}

func TestDeleteStaleDoesNotRemoveRefreshedRecord(t *testing.T) {
	m, _ := newTestManager(t, testPolicy(), testUsage(800, 400, 0, 0))
	now := time.Now()
	putAffinity(t, m, Affinity{Key: "sid:race", Backend: "agent", UpdatedAt: now.Unix()})
	a, ok, _ := m.Affinity.Get("sid:race")
	if !ok {
		t.Fatal("seed 失败")
	}
	if err := m.Affinity.DeleteStale("sid:race", a.Revision+1); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := m.Affinity.Get("sid:race"); !ok {
		t.Fatal("版本不匹配时不能删除")
	}
	if err := m.Affinity.DeleteStale("sid:race", a.Revision); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := m.Affinity.Get("sid:race"); ok {
		t.Fatal("版本匹配时应删除")
	}
}

func TestUpsertCASKeepsNewerFailover(t *testing.T) {
	m, _ := newTestManager(t, testPolicy(), testUsage(800, 400, 0, 0))
	now := time.Now()
	putAffinity(t, m, Affinity{Key: "sid:cas", Backend: "old", UpdatedAt: now.Unix()})
	snap, ok, _ := m.Affinity.Get("sid:cas")
	if !ok {
		t.Fatal("seed 失败")
	}
	// 模拟 SetBackend 在决策之后把记录改到新后端。
	if err := m.Affinity.UpdateBackend("sid:cas", "new", now); err != nil {
		t.Fatal(err)
	}
	// 基于旧快照的写入必须让位。
	if err := m.Affinity.UpsertCAS(Affinity{
		Key: "sid:cas", Backend: "old", UpdatedAt: now.Unix(), Revision: snap.Revision,
	}); err != nil {
		t.Fatal(err)
	}
	got, _, _ := m.Affinity.Get("sid:cas")
	if got.Backend != "new" {
		t.Fatalf("旧快照覆盖了故障转移: %+v", got)
	}
}

func TestAffinityDerivesNextToExplicitLeasesPath(t *testing.T) {
	t.Setenv("BRIDGE_AFFINITY", "")
	dir := t.TempDir()
	m := NewManager(testPolicy(), OpenStore(filepath.Join(dir, "leases.json")))
	if got, want := m.Affinity.Path(), filepath.Join(dir, "affinity.json"); got != want {
		t.Fatalf("没有 BRIDGE_AFFINITY 时应派生在 leases 同目录: got %s want %s", got, want)
	}
}

func TestAffinityPathOverrideWins(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BRIDGE_AFFINITY", filepath.Join(dir, "custom-affinity.json"))
	m := NewManager(testPolicy(), OpenStore(filepath.Join(dir, "leases.json")))
	if got, want := m.Affinity.Path(), filepath.Join(dir, "custom-affinity.json"); got != want {
		t.Fatalf("BRIDGE_AFFINITY 应覆盖派生路径: got %s want %s", got, want)
	}
}

func TestAffinityConcurrentPuts(t *testing.T) {
	m, _ := newTestManager(t, testPolicy(), testUsage(800, 400, 0, 0))
	const n = 24
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			key := "sid:con" + string(rune('a'+i))
			if err := m.Affinity.Put(Affinity{Key: key, Backend: "agent"}); err != nil {
				t.Errorf("put %s: %v", key, err)
			}
		}(i)
	}
	wg.Wait()
	list, err := m.Affinity.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != n {
		t.Fatalf("并发写丢失: got %d want %d", len(list), n)
	}
}

func TestAffinityBackendRemovedVsOffline(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	putAffinity(t, m, Affinity{Key: "sid:gone", Agent: "pi", Backend: "gone"})
	// Backend removed from config and no candidate: forget, do not queue.
	d, err := m.Decide(Request{
		Key: "sid:gone", Agent: "pi", RemoteCapable: true, Resume: true,
		Candidates: remoteCands("agent"), ConfiguredBackends: []string{"agent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode == DecisionQueue {
		t.Fatalf("removed backend must not queue: mode=%s reason=%s", d.Mode, d.Reason)
	}
	if rec, ok, _ := m.Affinity.Get("sid:gone"); !ok || rec.Backend != "agent" {
		t.Fatalf("removed backend affinity must fall back to agent, got %+v ok=%v", rec, ok)
	}
	// Still configured but offline: queue waiting for reconnect.
	putAffinity(t, m, Affinity{Key: "sid:off", Agent: "pi", Backend: "off"})
	d, err = m.Decide(Request{
		Key: "sid:off", Agent: "pi", RemoteCapable: true, Resume: true,
		Candidates: remoteCands("agent"), ConfiguredBackends: []string{"agent", "off"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue || d.Backend != "off" {
		t.Fatalf("offline backend: mode=%s backend=%s reason=%s", d.Mode, d.Backend, d.Reason)
	}
	if rec, ok, _ := m.Affinity.Get("sid:off"); !ok || rec.Backend != "off" {
		t.Fatalf("offline backend affinity must be retained, got %+v ok=%v", rec, ok)
	}
}

func TestAffinityFoundCandidateNotInConfiguredList(t *testing.T) {
	p := testPolicy()
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	putAffinity(t, m, Affinity{Key: "sid:found", Agent: "pi", Backend: "agent"})
	d, err := m.Decide(Request{
		Key: "sid:found", Agent: "pi", RemoteCapable: true, Resume: true,
		Candidates: remoteCands("agent"), ConfiguredBackends: []string{"other"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionRemote || d.Backend != "agent" || d.Reason != "affinity:remote" {
		t.Fatalf("found candidate must win affinity: mode=%s backend=%s reason=%s", d.Mode, d.Backend, d.Reason)
	}
}
