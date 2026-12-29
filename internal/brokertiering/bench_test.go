package brokertiering

import "testing"

// Benchmarks only (blue step, change_kind=perf): no assertions, and the
// frozen brokertiering_test.go is untouched. Run by green-gate CI via
// `go test -run '^$' -bench .` on changed packages; numbers land in
// ci-envelope.json "benchmark". Local runs do not sign green.

var sinkResult Result
var sinkTier string

func BenchmarkAssess(b *testing.B) {
	baseline, current := int64(50_000_000), int64(500_000)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		sinkResult = Assess(&baseline, &current, true, true, "approved", true)
	}
}

func BenchmarkTier(b *testing.B) {
	current := int64(5_000_000)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		sinkTier = Tier(&current)
	}
}
