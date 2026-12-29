package policy

import (
	"testing"
	"time"
)

// S1: envOr unified TrimSpace (SEM-envor-trim), default when blank.
func TestStringTrimAndDefault(t *testing.T) {
	tbl := New(map[string]string{"A": "  x  ", "B": "   "})
	if tbl.String("A", "d") != "x" || tbl.String("B", "d") != "d" || tbl.String("C", "d") != "d" {
		t.Fatal("trim/default")
	}
}

// S2: bool truthy set frozen per name (SEM-bool-truthy), unknown value = default.
func TestBoolFrozenSet(t *testing.T) {
	tbl := New(map[string]string{"F": "on", "G": "yes"})
	tbl.FreezeBool("F", []string{"1", "true", "on"})
	if !tbl.Bool("F", false) {
		t.Fatal("on in frozen set")
	}
	if tbl.Bool("G", false) {
		t.Fatal("unfrozen name must not guess truthy")
	}
}

// S3: typed int/duration/mode with validation, bad value = default+error surfaced.
func TestTyped(t *testing.T) {
	tbl := New(map[string]string{"N": "42", "D": "5s", "M": "shadow", "BAD": "zz"})
	if v, err := tbl.Int("N", 0); v != 42 || err != nil {
		t.Fatal(v, err)
	}
	if v, err := tbl.Duration("D", 0); v != 5*time.Second || err != nil {
		t.Fatal(v, err)
	}
	if v, err := tbl.Mode("M", "off", []string{"off", "shadow", "on"}); v != "shadow" || err != nil {
		t.Fatal(v, err)
	}
	if _, err := tbl.Int("BAD", 0); err == nil {
		t.Fatal("bad int must error, not silently zero")
	}
}

// S4 (mutation hardening, green-gate 87.5%<90%): invalid mode and
// missing/bad typed values surface errors/defaults, never silent.
func TestTypedInvalidAndMissing(t *testing.T) {
	tbl := New(map[string]string{"M": "bogus", "D": "zz", "F": "off"})
	if v, err := tbl.Mode("M", "off", []string{"off", "shadow", "on"}); err == nil || v != "off" {
		t.Fatal("invalid mode must error with default", v, err)
	}
	if v, err := tbl.Mode("MISSING", "shadow", []string{"off", "shadow"}); err != nil || v != "shadow" {
		t.Fatal("missing mode default", v, err)
	}
	if v, err := tbl.Int("MISSING", 7); err != nil || v != 7 {
		t.Fatal("missing int default", v, err)
	}
	if v, err := tbl.Duration("MISSING", 3*time.Second); err != nil || v != 3*time.Second {
		t.Fatal("missing duration default", v, err)
	}
	if _, err := tbl.Duration("D", 0); err == nil {
		t.Fatal("bad duration must error")
	}
	tbl.FreezeBool("F", []string{"1", "true", "on"})
	if tbl.Bool("F", true) {
		t.Fatal("frozen non-truthy must be false even when default true")
	}
	if !tbl.Bool("UNFROZEN", true) {
		t.Fatal("unfrozen bool returns default true, never guesses")
	}
}
