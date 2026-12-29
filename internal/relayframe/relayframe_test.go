package relayframe

import "testing"

func TestWrapUnwrapRoundTrip(t *testing.T) {
	got, err := Unwrap(Wrap([]byte("relay-payload")))
	if err != nil || string(got) != "relay-payload" {
		t.Fatalf("got %q err %v", got, err)
	}
	if _, err := Unwrap([]byte("junk")); err == nil {
		t.Fatal("junk frame accepted")
	}
}
