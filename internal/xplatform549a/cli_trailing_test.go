package xplatform549a

// owner2348 delta test (plan-549a5946, change_kind=parser):
// the shared exactly-one-JSON-document reader must also guard the
// artifact-check entry point, not only validate-evidence (the fuzz
// seeds cover validate-evidence). Scenario: Given a manifest file
// that is a valid object plus trailing garbage / a second document,
// When artifact-check runs, Then rc=2 (unknown/unparseable), never
// judged on the first object alone. Boundary: trailing whitespace
// only is still one document and is judged on its content.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestArtifactCheckTrailingData(t *testing.T) {
	dir := t.TempDir()
	raw, _ := json.Marshal(manifestOf(goodArtifact()))
	cases := []struct {
		name string
		body string
		want int
	}{
		{"trailing-garbage", string(raw) + " garbage", 2},
		{"second-document", string(raw) + ` {"x":1}`, 2},
		{"trailing-whitespace", string(raw) + "  \n\t ", 0},
		{"clean", string(raw), 0},
	}
	for _, tc := range cases {
		p := filepath.Join(dir, tc.name+".json")
		if err := os.WriteFile(p, []byte(tc.body), 0o644); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if rc := RunCLI([]string{"artifact-check", p}, &buf); rc != tc.want {
			t.Errorf("%s: artifact-check rc=%d want %d out=%s",
				tc.name, rc, tc.want, buf.String())
		}
	}
}
