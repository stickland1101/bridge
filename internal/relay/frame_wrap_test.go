package relay

import "testing"

// decouple-5-smallfam: relayframe 小包并入 relay，行为不变。
func TestWrapUnwrapFrameRoundTrip(t *testing.T) {
	got, err := UnwrapFrame(WrapFrame([]byte("relay-payload")))
	if err != nil || string(got) != "relay-payload" {
		t.Fatalf("got %q err %v", got, err)
	}
	if _, err := UnwrapFrame([]byte("junk")); err == nil {
		t.Fatal("junk frame accepted")
	}
	empty, err := UnwrapFrame(WrapFrame(nil))
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty got %q err %v", empty, err)
	}
}
