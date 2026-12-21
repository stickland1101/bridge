package proto

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestHelloEnvRoundTripAndComparable(t *testing.T) {
	in := map[string]string{"FOO": "bar", "BAZ": "qux=1"}
	h := Hello{SessionID: "s1", Env: EncodeHelloEnv(in)}
	if h == (Hello{}) {
		t.Fatal("hello with env must differ from zero value")
	}
	// Hello 必须保持可比较（resume_test 用 !=）。
	_ = h != Hello{SessionID: "s1", Env: EncodeHelloEnv(in)}
	got := DecodeHelloEnv(h.Env)
	if len(got) != 2 || got["FOO"] != "bar" || got["BAZ"] != "qux=1" {
		t.Fatalf("decoded env = %+v", got)
	}
	if s := EncodeHelloEnv(nil); s != "" {
		t.Fatalf("nil env encoded = %q", s)
	}
	if DecodeHelloEnv("{bad") != nil {
		t.Fatal("bad JSON should decode to nil")
	}
	wire, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wire), `"env":"{`) {
		t.Fatalf("wire env should be JSON string field: %s", wire)
	}
}
