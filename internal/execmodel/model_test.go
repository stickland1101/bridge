package execmodel

import "testing"

// InstaBox is a leased provider: its TTL/draining fields must stay in the
// lease-scoring path instead of being treated as a resident machine. A resident
// backend name still wins over the runtime kind.
func TestInstaBoxSourceIsLeased(t *testing.T) {
	if got := SourceFromRuntime("leased", "instabox"); got != SourceInstaBox {
		t.Fatalf("SourceFromRuntime(leased, instabox) = %q, want %q", got, SourceInstaBox)
	}
	if !IsLeasedSource(SourceInstaBox) {
		t.Fatal("instabox must be a leased source")
	}
	if IsLeasedSource(SourceResident) {
		t.Fatal("resident must not be leased")
	}
	d := Descriptor{Name: "instabox-free", Source: SourceInstaBox, Lease: Lease{
		Kind: "instabox", ID: "lease-1", ExpiresAtMS: 2_000,
	}}.Normalize()
	if d.Source != SourceInstaBox || !IsLeasedSource(d.Source) {
		t.Fatalf("normalized descriptor source = %q, want leased instabox", d.Source)
	}
	if got := d.Lease.RemainingS(1_000); got != 1 {
		t.Fatalf("RemainingS = %d, want 1", got)
	}
	if d.LeaseExpired(2_000) != true || d.LeaseExpired(1_999) != false {
		t.Fatal("lease expiry boundary is wrong")
	}
}
