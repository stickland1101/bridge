package dispatch

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// S3 dispatch<->lanes double-record reconciliation (bridge-tdd-5).
// S1 happy: identical id sets -> no drift either side.
// S2 boundary: empty/duplicate/blank ids collapse, never counted.
// S3 error: missing ledger file -> error, not empty-set PASS.
// S4 wiring: ListDispatchIDs reads a real JSONL ledger file.
// S5 regression: ids present on one side only are named, not dropped.

func TestCompareDispatchIDsHappy(t *testing.T) {
	onlyLedger, onlyLanes := CompareDispatchIDs(
		[]string{"dsp-b", "dsp-a"}, []string{"dsp-a", "dsp-b"})
	if len(onlyLedger) != 0 || len(onlyLanes) != 0 {
		t.Fatalf("drift ledger=%v lanes=%v", onlyLedger, onlyLanes)
	}
}

func TestCompareDispatchIDsBoundary(t *testing.T) {
	onlyLedger, onlyLanes := CompareDispatchIDs(
		[]string{"", "dsp-a", "dsp-a", " "}, []string{"dsp-a", ""})
	if len(onlyLedger) != 0 || len(onlyLanes) != 0 {
		t.Fatalf("boundary drift ledger=%v lanes=%v", onlyLedger, onlyLanes)
	}
	onlyLedger, onlyLanes = CompareDispatchIDs(nil, nil)
	if len(onlyLedger) != 0 || len(onlyLanes) != 0 {
		t.Fatalf("nil drift ledger=%v lanes=%v", onlyLedger, onlyLanes)
	}
}

func TestCompareDispatchIDsNamesMissing(t *testing.T) {
	onlyLedger, onlyLanes := CompareDispatchIDs(
		[]string{"dsp-1", "dsp-2", "dsp-3"}, []string{"dsp-2", "dsp-9"})
	if !reflect.DeepEqual(onlyLedger, []string{"dsp-1", "dsp-3"}) {
		t.Fatalf("onlyLedger=%v", onlyLedger)
	}
	if !reflect.DeepEqual(onlyLanes, []string{"dsp-9"}) {
		t.Fatalf("onlyLanes=%v", onlyLanes)
	}
}

func TestListDispatchIDsReadsLedger(t *testing.T) {
	p := filepath.Join(t.TempDir(), "dispatches.jsonl")
	body := "{\"dispatch_id\":\"dsp-2\",\"kind\":\"started\"}\n" +
		"{\"dispatch_id\":\"dsp-1\",\"kind\":\"started\"}\n" +
		"{\"dispatch_id\":\"dsp-2\",\"kind\":\"receipt\"}\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	ids, err := ListDispatchIDs(p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ids, []string{"dsp-1", "dsp-2"}) {
		t.Fatalf("ids=%v", ids)
	}
}

func TestListDispatchIDsMissingFileErrors(t *testing.T) {
	if _, err := ListDispatchIDs(filepath.Join(t.TempDir(), "nope.jsonl")); err == nil {
		t.Fatal("missing ledger must error, not empty PASS")
	}
}
