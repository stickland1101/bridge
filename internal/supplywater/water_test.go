package supplywater

import "testing"

func ip(v int) *int { return &v }
func codes(a []Alert) []string { var o []string; for _,x:=range a{o=append(o,x.Code+":"+x.Pool)}; return o }
func eq(t *testing.T, got, want []string){ t.Helper(); if len(got)!=len(want){t.Fatalf("got %v want %v",got,want)}; for i:=range got{if got[i]!=want[i]{t.Fatalf("got %v want %v",got,want)}} }

func TestEvaluate(t *testing.T){
 cfg:=Config{MinLive:2,MaxAgeSec:300,MinPools:2}
 // healthy: live exactly min, age exactly max
 eq(t,codes(Evaluate([]Sample{{Pool:"colab",Live:ip(2),Warm:ip(1),SampledAt:700},{Pool:"resident",Live:ip(3),Warm:ip(0),SampledAt:1000}},cfg,1000)),nil)
 // low + stale + unknown, sorted by pool then code
 eq(t,codes(Evaluate([]Sample{{Pool:"colab",Live:ip(1),Warm:nil,SampledAt:699},{Pool:"resident",Live:nil,Warm:ip(0),SampledAt:1000}},cfg,1000)),
  []string{"low_water:colab","stale:colab","unknown_warm:colab","unknown_live:resident"})
 // empty = missing + pool count
 eq(t,codes(Evaluate(nil,cfg,1000)),[]string{"missing_sample:","pool_count_low:"})
 // one pool only
 eq(t,codes(Evaluate([]Sample{{Pool:"colab",Live:ip(5),Warm:ip(1),SampledAt:1000}},cfg,1000)),[]string{"pool_count_low:"})
 // future sample stale? sampled after now => stale (clock skew)
 eq(t,codes(Evaluate([]Sample{{Pool:"a",Live:ip(9),Warm:ip(0),SampledAt:1001},{Pool:"b",Live:ip(9),Warm:ip(0),SampledAt:1000}},cfg,1000)),[]string{"stale:a"})
 // zero sampledAt missing timestamp => stale
 eq(t,codes(Evaluate([]Sample{{Pool:"a",Live:ip(9),Warm:ip(0),SampledAt:0},{Pool:"b",Live:ip(9),Warm:ip(0),SampledAt:1000}},cfg,1000)),[]string{"stale:a"})
 // duplicate pool counts once for MinPools and alerts dedup? second wins? expect duplicate alert
 eq(t,codes(Evaluate([]Sample{{Pool:"a",Live:ip(9),Warm:ip(0),SampledAt:1000},{Pool:"a",Live:ip(9),Warm:ip(0),SampledAt:1000}},cfg,1000)),[]string{"duplicate_pool:a","pool_count_low:"})
 // empty pool name
 eq(t,codes(Evaluate([]Sample{{Pool:"",Live:ip(9),Warm:ip(0),SampledAt:1000},{Pool:"b",Live:ip(9),Warm:ip(0),SampledAt:1000}},cfg,1000)),[]string{"missing_pool_name:","pool_count_low:"})
 // negative live is low (not unknown)
 eq(t,codes(Evaluate([]Sample{{Pool:"a",Live:ip(-1),Warm:ip(0),SampledAt:1000},{Pool:"b",Live:ip(9),Warm:ip(0),SampledAt:1000}},cfg,1000)),[]string{"low_water:a"})
 // warm negative unknown? treat invalid_warm
 eq(t,codes(Evaluate([]Sample{{Pool:"a",Live:ip(9),Warm:ip(-1),SampledAt:1000},{Pool:"b",Live:ip(9),Warm:ip(0),SampledAt:1000}},cfg,1000)),[]string{"invalid_warm:a"})
}
func TestSeverity(t *testing.T){
 if Severity("low_water")!="critical"||Severity("stale")!="warning"||Severity("unknown_live")!="critical"||Severity("missing_sample")!="critical"||Severity("pool_count_low")!="warning"||Severity("duplicate_pool")!="warning"||Severity("unknown_warm")!="warning"||Severity("invalid_warm")!="warning"||Severity("missing_pool_name")!="warning"||Severity("bogus")!="warning"{t.Fatal("severity")}
}
