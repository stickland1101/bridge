package sched

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRoutingPolicyDefaults(t *testing.T) {
	p := DefaultPolicy()
	if p.Routing.Mode != RoutingModePriority {
		t.Fatalf("默认 mode 应为 priority，得到 %q", p.Routing.Mode)
	}
	if p.Routing.BalanceMetric != BalanceMetricScore {
		t.Fatalf("默认 balance_metric 应为 score，得到 %q", p.Routing.BalanceMetric)
	}
	if p.Routing.IncludeLocalEnabled() {
		t.Fatal("默认 balance 不应包含 local")
	}
	if p.Routing.FailoverOnDropEnabled() {
		t.Fatal("默认 affinity 离线不应立即故障转移")
	}
	if p.Routing.Order != nil {
		t.Fatalf("默认 Order 应为 nil，得到 %v", p.Routing.Order)
	}
	if p.Routing.AffinityWaitS != 0 {
		t.Fatalf("默认 AffinityWaitS 应为 0，得到 %d", p.Routing.AffinityWaitS)
	}
}

func TestRoutingPolicyNormalizeFallsBack(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sched.json")
	raw := `{"mode":"enforce","routing":{"mode":"bogus","balance_metric":"nope",` +
		`"order":["agent","","agent","beta"],"affinity_wait_s":-5}}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := LoadPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	if p.Routing.Mode != RoutingModePriority {
		t.Fatalf("非法 mode 应回落 priority，得到 %q", p.Routing.Mode)
	}
	if p.Routing.BalanceMetric != BalanceMetricScore {
		t.Fatalf("非法 balance_metric 应回落 score，得到 %q", p.Routing.BalanceMetric)
	}
	if strings.Join(p.Routing.Order, ",") != "agent,beta" {
		t.Fatalf("order 应去重去空，得到 %v", p.Routing.Order)
	}
	if p.Routing.AffinityWaitS != 0 {
		t.Fatalf("负的 affinity_wait_s 应纠正为 0，得到 %d", p.Routing.AffinityWaitS)
	}
}

func TestSavePolicyRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sched.json")
	p := DefaultPolicy()
	p.Mode = ModeEnforce
	p.Routing.Mode = RoutingModeBalance
	p.Routing.BalanceMetric = BalanceMetricSessions
	p.Routing.Order = []string{"colab", "agent"}
	if err := SavePolicy(path, p); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("策略文件权限过宽：%v", fi.Mode().Perm())
	}
	got, err := LoadPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Routing.Mode != RoutingModeBalance || got.Routing.BalanceMetric != BalanceMetricSessions ||
		strings.Join(got.Routing.Order, ",") != "colab,agent" {
		t.Fatalf("回读 routing 不一致：%+v", got.Routing)
	}
}

// remotePiManager：pi 远端优先、本地已满，决策必然走远端候选排序。
func remotePiManager(t *testing.T, p Policy) *Manager {
	t.Helper()
	m, _ := newTestManager(t, p, testUsage(800, 400, 1, 1))
	return m
}

func TestRankCandidatesOrderBeatsScore(t *testing.T) {
	p := testPolicy()
	p.Routing.Order = []string{"beta", "agent"}
	m := remotePiManager(t, p)
	agent := testCandidate("agent", 2600, 1800, 500) // 余量大、打分高
	beta := testCandidate("beta", 2600, 900, 100)
	beta.Priority = 50
	d, err := m.Decide(Request{Key: "sid:o1", Agent: "pi", RemoteCapable: true,
		Candidates: []Candidate{agent, beta}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionRemote || d.Backend != "beta" {
		t.Fatalf("Order 应让 beta 优先：mode=%s backend=%s ordered=%v reason=%s",
			d.Mode, d.Backend, d.Ordered, d.Reason)
	}
	if strings.Join(d.Ordered, ",") != "beta,agent" {
		t.Fatalf("Ordered 应为 beta,agent，得到 %v", d.Ordered)
	}
}

func TestRankCandidatesNoOrderKeepsScore(t *testing.T) {
	p := testPolicy() // 无 Order：沿用打分
	m := remotePiManager(t, p)
	agent := testCandidate("agent", 2600, 1800, 500)
	beta := testCandidate("beta", 2600, 900, 100)
	beta.Priority = 50
	d, err := m.Decide(Request{Key: "sid:o2", Agent: "pi", RemoteCapable: true,
		Candidates: []Candidate{agent, beta}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Backend != "agent" {
		t.Fatalf("无 Order 时打分高的 agent 应优先，得到 %s ordered=%v", d.Backend, d.Ordered)
	}
}

// TestRankCandidatesOrderExcludesUnchecked：Order 非空时即为候选集全集，
// 未列出的远端后端不参与派发（不再是“排最后”）。
func TestRankCandidatesOrderExcludesUnchecked(t *testing.T) {
	p := testPolicy()
	p.Routing.Order = []string{"beta"}
	m := remotePiManager(t, p)
	agent := testCandidate("agent", 2600, 1800, 500) // 余量大、打分高
	beta := testCandidate("beta", 2600, 900, 100)
	beta.Priority = 50
	d, err := m.Decide(Request{Key: "sid:o3", Agent: "pi", RemoteCapable: true,
		Candidates: []Candidate{agent, beta}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Backend != "beta" {
		t.Fatalf("Order=[beta] 时应只选 beta，得到 %s ordered=%v", d.Backend, d.Ordered)
	}
	if strings.Join(d.Ordered, ",") != "beta" {
		t.Fatalf("Ordered 应只有 beta，得到 %v", d.Ordered)
	}
}

func TestRankCandidatesBalanceSessions(t *testing.T) {
	p := testPolicy()
	p.Routing.Mode = RoutingModeBalance
	p.Routing.BalanceMetric = BalanceMetricSessions
	m := remotePiManager(t, p)
	agent := testCandidate("agent", 2600, 1800, 500)
	agent.Sessions = 5 // 5/6 几乎满
	beta := testCandidate("beta", 2600, 1800, 500)
	beta.Sessions = 0
	d, err := m.Decide(Request{Key: "sid:b1", Agent: "pi", RemoteCapable: true,
		Candidates: []Candidate{agent, beta}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Backend != "beta" {
		t.Fatalf("sessions 口径应选最空的 beta，得到 %s ordered=%v", d.Backend, d.Ordered)
	}
}

func TestRankCandidatesBalanceLoad(t *testing.T) {
	p := testPolicy()
	p.Routing.Mode = RoutingModeBalance
	p.Routing.BalanceMetric = BalanceMetricLoad
	m := remotePiManager(t, p)
	agent := testCandidate("agent", 2600, 1800, 500)
	agent.Load1 = 1.8
	beta := testCandidate("beta", 2600, 1800, 500)
	beta.Load1 = 0.1
	d, err := m.Decide(Request{Key: "sid:b2", Agent: "pi", RemoteCapable: true,
		Candidates: []Candidate{agent, beta}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Backend != "beta" {
		t.Fatalf("load 口径应选最闲的 beta，得到 %s ordered=%v", d.Backend, d.Ordered)
	}
}

func TestRankCandidatesBalanceScore(t *testing.T) {
	p := testPolicy()
	p.Routing.Mode = RoutingModeBalance
	p.Routing.BalanceMetric = BalanceMetricScore
	m := remotePiManager(t, p)
	agent := testCandidate("agent", 2600, 1800, 500)
	beta := testCandidate("beta", 2600, 900, 100)
	d, err := m.Decide(Request{Key: "sid:b3", Agent: "pi", RemoteCapable: true,
		Candidates: []Candidate{agent, beta}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Backend != "agent" {
		t.Fatalf("score 口径应选余量大的 agent，得到 %s ordered=%v", d.Backend, d.Ordered)
	}
}

func seedAffinity(t *testing.T, m *Manager, key, backend string) {
	t.Helper()
	if err := m.Affinity.Put(Affinity{Key: key, Backend: backend, UpdatedAt: time.Now().Unix()}); err != nil {
		t.Fatal(err)
	}
}

func TestDecideAffinityFailoverOnDrop(t *testing.T) {
	p := testPolicy()
	p.Routing.FailoverOnDrop = boolPtr(true)
	m := remotePiManager(t, p)
	seedAffinity(t, m, "sid:fo", "agent")
	beta := testCandidate("beta", 2600, 1800, 500)
	d, err := m.Decide(Request{Key: "sid:fo", Agent: "pi", RemoteCapable: true,
		Candidates: []Candidate{beta}, ConfiguredBackends: []string{"agent", "beta"}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionRemote || d.Backend != "beta" {
		t.Fatalf("FailoverOnDrop=true 时离线 affinity 应换到 beta：mode=%s backend=%s reason=%s",
			d.Mode, d.Backend, d.Reason)
	}
	if !d.ForgetAffinity {
		t.Fatal("故障转移后应忘掉旧 affinity")
	}
}

func TestDecideAffinityFailoverOffQueues(t *testing.T) {
	p := testPolicy() // FailoverOnDrop 默认 false
	m := remotePiManager(t, p)
	seedAffinity(t, m, "sid:fo2", "agent")
	beta := testCandidate("beta", 2600, 1800, 500)
	d, err := m.Decide(Request{Key: "sid:fo2", Agent: "pi", RemoteCapable: true,
		Candidates: []Candidate{beta}, ConfiguredBackends: []string{"agent", "beta"}})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue || d.Backend != "agent" {
		t.Fatalf("FailoverOnDrop=false 时离线 affinity 应排队等它：mode=%s backend=%s reason=%s",
			d.Mode, d.Backend, d.Reason)
	}
}

func TestWaitForAffinityWaitS(t *testing.T) {
	p := testPolicy()
	p.Routing.AffinityWaitS = 60
	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	if got := m.WaitFor(Decision{Reason: "affinity:backend offline"}); got != 60*time.Second {
		t.Fatalf("AffinityWaitS=60 应覆盖等待上限，得到 %v", got)
	}
	p2 := testPolicy()
	m2, _ := newTestManager(t, p2, testUsage(800, 400, 0, 0))
	if got := m2.WaitFor(Decision{Reason: "affinity:backend offline"}); got != 15*time.Second {
		t.Fatalf("未配 AffinityWaitS 时应用 Affinity.WaitS 默认 15s，得到 %v", got)
	}
}
