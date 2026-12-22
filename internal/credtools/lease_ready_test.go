package credtools

import (
	"strings"
	"testing"
	"time"
)

func TestLeaseReadyTimeout(t *testing.T) {
	env := func(kv map[string]string) func(string) string {
		return func(k string) string { return kv[k] }
	}
	cases := []struct {
		name string
		raw  string
		want time.Duration
		bad  bool
	}{
		{"default", "", defaultLeaseReadyTimeout, false},
		{"off", "off", 0, false},
		{"zero seconds", "0", 0, false},
		{"duration", "1500ms", 1500 * time.Millisecond, false},
		{"plain seconds", "7", 7 * time.Second, false},
		{"negative", "-1", 0, true},
		{"garbage", "soon", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := leaseReadyTimeout(env(map[string]string{EnvLeaseReadyTimeout: tc.raw}))
			if tc.bad {
				if err == nil {
					t.Fatalf("raw %q accepted as %s", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("raw %q: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("raw %q = %s, want %s", tc.raw, got, tc.want)
			}
		})
	}
}

func TestLeaseReadyTimeoutErrorNamesEnv(t *testing.T) {
	_, err := leaseReadyTimeout(func(string) string { return "soon" })
	if err == nil || !strings.Contains(err.Error(), EnvLeaseReadyTimeout) {
		t.Fatalf("err = %v, want it to name %s", err, EnvLeaseReadyTimeout)
	}
}
