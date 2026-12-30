package a2aacp

import (
	"encoding/json"
	"testing"
)

// S4 wiring: tool_call label precedence via kit.FirstNonEmpty
// (Title > Kind > Name > "tool"), each fallback asserted.
func TestParseUpdateToolLabelPrecedenceMutation(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"title wins", `{"update":{"sessionUpdate":"tool_call","title":"T","kind":"K","name":"N"}}`, "T"},
		{"kind fallback", `{"update":{"sessionUpdate":"tool_call","kind":"K","name":"N"}}`, "K"},
		{"name fallback", `{"update":{"sessionUpdate":"tool_call","name":"N"}}`, "N"},
		{"default tool", `{"update":{"sessionUpdate":"tool_call"}}`, "tool"},
		{"empty strings fall through", `{"update":{"sessionUpdate":"tool_call_update","title":"","kind":"","name":"N2"}}`, "N2"},
		{"update variant default", `{"update":{"sessionUpdate":"tool_call_update"}}`, "tool"},
	}
	for _, c := range cases {
		got := parseUpdate(json.RawMessage(c.raw))
		if len(got) != 1 || got[0].ToolCall != c.want {
			t.Errorf("%s: got %+v want ToolCall=%q", c.name, got, c.want)
		}
	}
}
