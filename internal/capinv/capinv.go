package capinv

import (
	"fmt"
	"reflect"
	"regexp"
)

// Kind classifies why a finite cap is allowed to exist.
type Kind string

const (
	// KindExternal is a provider/deployment contract limit (not invented by bridge).
	KindExternal Kind = "external-contract"
	// KindMeasured is a limit derived from real runtime measurements.
	KindMeasured Kind = "measured"
	// KindStructural is an input/byte/time safety bound, not a concurrency guess.
	KindStructural Kind = "structural-safety"
	// KindRetry is a retry budget, not a concurrency/session cap.
	KindRetry Kind = "retry-budget"
	// KindExplicit is an operator-configured value that must be preserved.
	KindExplicit Kind = "explicit-operator"
)

// Entry is one registered finite cap. Value is part of the registration so a
// silent drift of the code constant fails the invariant test.
type Entry struct {
	Area   string
	Name   string
	Value  int
	Kind   Kind
	Source string
}

// Registry is the single source of truth for allowed finite caps. Keep it
// sorted by Area/Name and always cite where the limit comes from.
var Registry = []Entry{
	{Area: "bridgedb", Name: "defaultMaxAttempts", Value: 5, Kind: KindRetry,
		Source: "SQLite busy retry budget (internal/bridgedb/store.go); not a concurrency cap"},
	{Area: "dynconc", Name: "Policy.DS2Limit", Value: 2, Kind: KindExternal,
		Source: "DS2 deployment hard limit 2 (provider contract); reports/no-self-imposed-limits-20261219.md A"},
	{Area: "dynconc", Name: "Policy.SubqLimit", Value: 10, Kind: KindExternal,
		Source: "subq provider official concurrency limit 10; reports/no-self-imposed-limits-20261219.md A"},
	{Area: "lanequeue", Name: "DefaultMaxAttempts", Value: 5, Kind: KindRetry,
		Source: "per-ticket retry budget; explicit -max-attempts overrides; not a concurrency cap"},
}

// Lookup returns the registration for area/name.
func Lookup(area, name string) (Entry, bool) {
	for _, e := range Registry {
		if e.Area == area && e.Name == name {
			return e, true
		}
	}
	return Entry{}, false
}

// Check validates one default value. Zero is always unlimited and allowed;
// negative values are invalid; a positive value must match a registration.
func Check(area, name string, value int) error {
	if value == 0 {
		return nil
	}
	if value < 0 {
		return fmt.Errorf("capinv: %s.%s = %d is negative (0 = unlimited)", area, name, value)
	}
	e, ok := Lookup(area, name)
	if !ok {
		return fmt.Errorf("capinv: %s.%s = %d is an unregistered finite cap (0 = unlimited; register an explicit source if real)", area, name, value)
	}
	if e.Value != value {
		return fmt.Errorf("capinv: %s.%s = %d drifted from registered %d (%s)", area, name, value, e.Value, e.Source)
	}
	return nil
}

// Residue is one cap-like field with a positive default value.
type Residue struct {
	Area  string
	Path  string
	Value int
}

func (r Residue) String() string {
	return fmt.Sprintf("%s.%s=%d", r.Area, r.Path, r.Value)
}

var capName = regexp.MustCompile(`(?i)(max|cap|ceiling|limit|slots|concurrent|sessions|capacity|inflight)`)

// Residues walks a default value (structs/pointers, exported int fields only)
// and returns every positive cap-like field. Map/slice contents are skipped on
// purpose: the guard covers policy structs, not per-item data.
func Residues(area string, v any) []Residue {
	var out []Residue
	walk(area, reflect.ValueOf(v), "", &out)
	return out
}

func walk(area string, v reflect.Value, path string, out *[]Residue) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			walk(area, v.Elem(), path, out)
		}
	case reflect.Struct:
		t := v.Type()
		if path == "" {
			path = t.Name()
		}
		for i := 0; i < v.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			walk(area, v.Field(i), path+"."+f.Name, out)
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if v.Int() > 0 && capName.MatchString(path) {
			*out = append(*out, Residue{Area: area, Path: trimDot(path), Value: int(v.Int())})
		}
	}
}

func trimDot(s string) string {
	if len(s) > 0 && s[0] == '.' {
		return s[1:]
	}
	return s
}
