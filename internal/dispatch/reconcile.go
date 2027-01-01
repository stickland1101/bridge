package dispatch

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

// ListDispatchIDs returns the sorted unique dispatch_id set recorded in
// the dispatch ledger (main file + .1 rotation). A missing ledger file
// is an error: reconciliation must never read "no file" as "no drift"
// (bridge-tdd-5 S3; dispatch ledger is the idempotency truth,
// lanes.dispatch_id is the index projection).
func ListDispatchIDs(ledgerPath string) ([]string, error) {
	if ledgerPath == "" {
		ledgerPath = DefaultLedgerPath()
	}
	if _, err := os.Stat(ledgerPath); err != nil {
		return nil, fmt.Errorf("dispatch ledger: %w", err)
	}
	events, err := readAllEvents(ledgerPath)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, e := range events {
		if id := strings.TrimSpace(e.DispatchID); id != "" {
			set[id] = true
		}
	}
	return sortedKeys(set), nil
}

// CompareDispatchIDs diffs the ledger id set against the lanes
// projection id set. Blank/duplicate ids collapse. Returned slices are
// sorted and name every id present on one side only.
func CompareDispatchIDs(ledger, lanes []string) (onlyLedger, onlyLanes []string) {
	lset, pset := idSet(ledger), idSet(lanes)
	for id := range lset {
		if !pset[id] {
			onlyLedger = append(onlyLedger, id)
		}
	}
	for id := range pset {
		if !lset[id] {
			onlyLanes = append(onlyLanes, id)
		}
	}
	sort.Strings(onlyLedger)
	sort.Strings(onlyLanes)
	return onlyLedger, onlyLanes
}

func idSet(ids []string) map[string]bool {
	set := map[string]bool{}
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			set[id] = true
		}
	}
	return set
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}
