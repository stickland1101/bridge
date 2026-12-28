// Package candidate is the Go candidate port of the blue-1903 pure-logic
// baseline: plan-549a5946 cross-platform abstraction (xplatform.py
// e2ef2b16) plus plan-441dc359 windows cmd / artifact check.
//
// Pure logic only: it does not enable unicom (disabled), contact any
// host, or prove a true session. A local pass is never green for the
// row. Terminology: session.
package windows441d

import (
	"encoding/json"
	"fmt"
	"sort"
)

// Shared strict-int predicate: only true integer types (and integral
// json.Number from UseNumber decoding) count. bool / float64 / string
// are rejected even when == 0 or == 1, mirroring the Python blue step
// (type(v) is int). This is the single definition used by exit-code,
// artifact-size and true_session_rows checks.
func strictInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int8:
		return int64(n), true
	case int16:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case uint:
		return int64(n), true
	case uint32:
		return int64(n), true
	case uint64:
		if n > 1<<62 {
			return 0, false
		}
		return int64(n), true
	case json.Number:
		// Fail-closed on non-canonical zero spelling: fuzz found
		// "-0" classifying as exit ok (owner2348); only "0" is 0.
		if n.String() == "-0" {
			return 0, false
		}
		i, err := n.Int64()
		return i, err == nil
	default:
		return 0, false
	}
}

// pyRepr renders a value the way Python repr() would in baseline error
// strings, so differential error text matches the Python modules.
func pyRepr(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case bool:
		if t {
			return "True"
		}
		return "False"
	case string:
		return "'" + t + "'"
	case json.Number:
		return t.String()
	default:
		return fmt.Sprintf("%v", v)
	}
}

func pyTypeName(v any) string {
	switch v.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case string:
		return "str"
	case []any:
		return "list"
	case map[string]any:
		return "dict"
	case float64:
		return "float"
	default:
		if _, ok := strictInt(v); ok {
			return "int"
		}
		return fmt.Sprintf("%T", v)
	}
}

func notAnObject(kind string, v any) string {
	return fmt.Sprintf("%s: not an object (%s)", kind, pyTypeName(v))
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	default:
		if n, ok := strictInt(v); ok {
			return n != 0
		}
		return true
	}
}
