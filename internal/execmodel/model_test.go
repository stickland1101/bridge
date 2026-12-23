package execmodel

import "testing"

func TestInstaBoxIsLeasedSource(t *testing.T) {
	for _, in := range []string{"instabox", "InstaBox", " instabox "} {
		got := SourceFromRuntime("leased", in)
		if got != SourceInstaBox {
			t.Errorf("SourceFromRuntime(leased, %q) = %q, want %q", in, got, SourceInstaBox)
		}
		if !IsLeasedSource(got) {
			t.Errorf("IsLeasedSource(%q) = false, want true", got)
		}
	}
	// 常驻执行端即使 provider 叫 instabox 也不能被误判成租约。
	if got := SourceFromRuntime("resident", "instabox"); got != SourceResident {
		t.Fatalf("resident must win over runtime kind: %q", got)
	}
	if IsLeasedSource(SourceResident) {
		t.Fatal("resident must not be leased")
	}
}
