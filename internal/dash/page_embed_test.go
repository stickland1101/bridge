package dash

import (
	"os"
	"strings"
	"testing"
)

// S1 happy: Page embedded content intact
// S2 boundary: length > 100k
// S3 error: missing markers fail
// S4 wiring: Page const served (nonempty)
// S5 regression: page.go shrunk via embed (source < 100 lines)
func TestPageEmbedShrink(t *testing.T) {
	if len(Page) < 100000 {
		t.Fatalf("Page too small %d", len(Page))
	}
	for _, m := range []string{"<!doctype html>", "bridge", "</html>"} {
		if !strings.Contains(Page, m) {
			t.Fatalf("missing %q", m)
		}
	}
	b, err := os.ReadFile("page.go")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), "\n"); n > 100 {
		t.Fatalf("page.go still %d lines, want embed shrink", n)
	}
	if _, err := os.Stat("page.html"); err != nil {
		t.Fatalf("page.html missing: %v", err)
	}
}
