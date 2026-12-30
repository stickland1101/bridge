// Package policy is the zero-knob policy-table kernel
// (decouple-6): all env reads converge here; callers ask the
// table, never os.Getenv directly.
package policy

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Table struct {
	vals     map[string]string
	boolSets map[string]map[string]bool
}

func New(vals map[string]string) *Table {
	return &Table{vals: vals, boolSets: map[string]map[string]bool{}}
}

// String: unified TrimSpace semantics (SEM-envor-trim);
// blank/missing falls back to def.
func (t *Table) raw(name string) string { return strings.TrimSpace(t.vals[name]) }

func (t *Table) String(name, def string) string {
	if v := t.raw(name); v != "" {
		return v
	}
	return def
}

// FreezeBool pins the truthy set for one name (SEM-bool-truthy):
// existing spellings keep working, no global guess set.
func (t *Table) FreezeBool(name string, truthy []string) {
	s := map[string]bool{}
	for _, v := range truthy {
		s[v] = true
	}
	t.boolSets[name] = s
}

func (t *Table) Bool(name string, def bool) bool {
	set, ok := t.boolSets[name]
	if !ok {
		return def // unfrozen: never guess
	}
	return set[t.raw(name)]
}

// parse is the single typed-value path: blank falls back to def,
// bad values surface as errors (never silent zero).
func parse[T any](t *Table, name string, def T, fn func(string) (T, error)) (T, error) {
	raw := t.raw(name)
	if raw == "" {
		return def, nil
	}
	v, err := fn(raw)
	if err != nil {
		return def, fmt.Errorf("policy %s: %w", name, err)
	}
	return v, nil
}

func (t *Table) Int(name string, def int) (int, error) {
	return parse(t, name, def, strconv.Atoi)
}

func (t *Table) Duration(name string, def time.Duration) (time.Duration, error) {
	return parse(t, name, def, time.ParseDuration)
}

func (t *Table) Mode(name, def string, allowed []string) (string, error) {
	raw := t.raw(name)
	if raw == "" {
		return def, nil
	}
	if slices.Contains(allowed, raw) {
		return raw, nil
	}
	return def, fmt.Errorf("policy %s: mode %q not in %v", name, raw, allowed)
}

// EnvSnapshotFrom reads only the named knobs via lookup (least
// privilege: unrelated env, e.g. cred names, never enters the table).
// Missing names are omitted; present-but-blank values are kept.
func EnvSnapshotFrom(lookup func(string) (string, bool), names ...string) map[string]string {
	if lookup == nil {
		lookup = func(string) (string, bool) { return "", false }
	}
	out := make(map[string]string, len(names))
	for _, n := range names {
		if v, ok := lookup(n); ok {
			out[n] = v
		}
	}
	return out
}

// EnvSnapshot is EnvSnapshotFrom over the process environment: the
// single env read point callers use instead of os.Getenv/LookupEnv.
func EnvSnapshot(names ...string) map[string]string {
	return EnvSnapshotFrom(os.LookupEnv, names...)
}
