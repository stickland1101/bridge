package workflowtpl

import (
	"math/rand"
	"testing"
)

// FuzzParseWorkflowTemplate: parser change_kind fuzz evidence. Malformed
// input must error or validate-fail, never panic (seed corpus runs under
// plain go test; -fuzz explores beyond it).
func FuzzParseWorkflowTemplate(f *testing.F) {
	f.Add([]byte(validYAML))
	f.Add([]byte(""))
	f.Add([]byte("format: 1\nunknown_field: x\n"))
	f.Add([]byte("\t- [\x00\xff binary garbage"))
	f.Add([]byte("format: 99\nmax_rounds: 99\nsteps: []\noutcomes: [done]\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		d, err := Parse(b)
		if err != nil {
			return
		}
		_ = ValidateGraph(d)
		_ = Pick(d, "blue")
		_, _ = SignColor(d, "red", "done")
	})
}

// TestPropertyParseMalformedNeverPanics is the deterministic counterpart
// picked up by green-gate's property command: seeded random mutations of
// the valid template plus raw garbage, Parse+ValidateGraph never panic.
func TestPropertyParseMalformedNeverPanics(t *testing.T) {
	rng := rand.New(rand.NewSource(20261229))
	for i := 0; i < 500; i++ {
		var b []byte
		if i%2 == 0 {
			b = []byte(validYAML)
			for j := 0; j < rng.Intn(8)+1; j++ {
				b[rng.Intn(len(b))] = byte(rng.Intn(256))
			}
		} else {
			b = make([]byte, rng.Intn(512))
			_, _ = rng.Read(b)
		}
		d, err := Parse(b)
		if err != nil {
			continue
		}
		_ = ValidateGraph(d)
		_ = Pick(d, "red")
	}
}
