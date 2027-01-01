package lanequeue

import (
	"fmt"
	"sort"
	"strings"
)

// ProbeLine is the bridge-tdd-5 S5 audit probe. Read-path audit
// (main 912e4920): dash sqlite_observer and cmd/bridge laneq list
// already read unified-first via ReadPreferredView (gated by
// BRIDGE_DB_READ=lane_queue, fallback legacy); lanelledger
// materialize still reads legacy via ReadView; ReadUnifiedView has
// no production caller. Legacy SQLite remains write-authoritative
// (unified is a best-effort shadow mirror, unified.go). This probe
// exposes the mirror drift that must stay zero over >=20 distinct
// samples before read-primary flips fully and legacy reads retire.
// An empty legacy set has no coverage watermark: read_primary stays
// legacy, mirroring ReadPreferredView empty-shadow semantics.
func ProbeLine(legacy, unified []Ticket) string {
	byID := make(map[string]string, len(unified))
	for _, t := range unified {
		byID[t.TicketID] = t.State
	}
	seen := make(map[string]bool, len(legacy))
	missing, stateDrift := 0, 0
	var driftIDs []string
	for _, t := range legacy {
		seen[t.TicketID] = true
		state, ok := byID[t.TicketID]
		if !ok {
			missing++
			driftIDs = append(driftIDs, t.TicketID)
		} else if state != t.State {
			stateDrift++
			driftIDs = append(driftIDs, t.TicketID)
		}
	}
	extra := 0
	for _, t := range unified {
		if !seen[t.TicketID] {
			extra++
			driftIDs = append(driftIDs, t.TicketID)
		}
	}
	sort.Strings(driftIDs)
	driftOK := missing == 0 && extra == 0 && stateDrift == 0
	primary := "legacy"
	if driftOK && len(legacy) > 0 {
		primary = "unified_preferred"
	}
	return fmt.Sprintf(
		"lanequeue-probe tickets=%d unified_mirror=%d missing_in_unified=%d extra_in_unified=%d state_drift=%d drift_ids=%s read_primary=%s drift_ok=%v",
		len(legacy), len(unified), missing, extra, stateDrift,
		capProbeIDs(driftIDs), primary, driftOK)
}

func capProbeIDs(ids []string) string {
	if len(ids) == 0 {
		return "-"
	}
	if len(ids) > 10 {
		return strings.Join(ids[:10], ",") + fmt.Sprintf(",+%d", len(ids)-10)
	}
	return strings.Join(ids, ",")
}
