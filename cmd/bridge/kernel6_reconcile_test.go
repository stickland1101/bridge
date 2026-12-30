package main

import "testing"

// bridge-tdd-5 C2 caller scenarios (frozen):
// R1 truth vs queue/ledger views drift counted, may_strangle=false <20 samples.
// R2 clean views + >=20 samples => no drift, may_strangle=true.
// R3 malformed JSON => error, never signs.
func TestKernel6ReconcileViews(t *testing.T) {
	in := []byte(`{"truth":[{"id":"a","state":"蓝","owner":"x"}],"views":{"push-queue":[{"id":"a","state":"ready","owner":"x"}],"ledger":[]},"claim_true_row_samples":3}`)
	got, err := kernel6ReconcileViews(in)
	if err != nil { t.Fatal(err) }
	if got.Total != 2 || got.MayStrangle || !got.HasDrift { t.Fatalf("R1 %+v", got) }
	clean := []byte(`{"truth":[{"id":"a","state":"蓝","owner":"x"}],"views":{"v":[{"id":"a","state":"蓝","owner":"x"}]},"claim_true_row_samples":20}`)
	got, err = kernel6ReconcileViews(clean)
	if err != nil || got.Total != 0 || !got.MayStrangle || got.HasDrift { t.Fatalf("R2 %+v %v", got, err) }
	if _, err := kernel6ReconcileViews([]byte(`{`)); err == nil { t.Fatal("R3 want error") }
	if !kernel6ArgsOK([]string{"reconcile-views"}) { t.Fatal("args") }
}
