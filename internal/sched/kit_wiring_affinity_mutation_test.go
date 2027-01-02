package sched

import "testing"

// Mutation hardening for kit.ContainsString in affinity():
// retired backend (not configured) forgets affinity; configured but
// offline backend queues and keeps it. Negation mutant swaps these.
func TestAffinityKitWiringMutation(t *testing.T) {
	p := testPolicy()

	m, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	putAffinity(t, m, Affinity{Key: "sid:kit-retired", Agent: "claude", Backend: "gone"})
	d, err := m.Decide(Request{
		Key: "sid:kit-retired", Agent: "claude", RemoteCapable: true, Resume: true,
		Candidates:         remoteCands("other"),
		ConfiguredBackends: []string{"other"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode == DecisionQueue || d.Backend == "gone" {
		t.Fatalf("retired backend must fall through, got mode=%s backend=%s reason=%s", d.Mode, d.Backend, d.Reason)
	}
	if _, ok, _ := m.Affinity.Get("sid:kit-retired"); ok {
		t.Fatal("retired backend affinity must be forgotten")
	}

	m2, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	putAffinity(t, m2, Affinity{Key: "sid:kit-offline", Agent: "pi", Backend: "agent"})
	d, err = m2.Decide(Request{
		Key: "sid:kit-offline", Agent: "pi", RemoteCapable: true, Resume: true,
		Candidates:         nil,
		ConfiguredBackends: []string{"agent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode != DecisionQueue || d.Backend != "agent" || d.Reason != "affinity:backend offline" {
		t.Fatalf("configured offline backend must queue: mode=%s backend=%s reason=%s", d.Mode, d.Backend, d.Reason)
	}
	if _, ok, _ := m2.Affinity.Get("sid:kit-offline"); !ok {
		t.Fatal("configured offline backend affinity must be kept")
	}

	// Empty configured list (non-nil): no remote backends at all, retired.
	m3, _ := newTestManager(t, p, testUsage(800, 400, 0, 0))
	putAffinity(t, m3, Affinity{Key: "sid:kit-empty", Agent: "claude", Backend: "gone"})
	d, err = m3.Decide(Request{
		Key: "sid:kit-empty", Agent: "claude", RemoteCapable: true, Resume: true,
		Candidates:         remoteCands("other"),
		ConfiguredBackends: []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Mode == DecisionQueue {
		t.Fatalf("empty configured list must forget affinity, got queue reason=%s", d.Reason)
	}
	if _, ok, _ := m3.Affinity.Get("sid:kit-empty"); ok {
		t.Fatal("empty configured list affinity must be forgotten")
	}
}
