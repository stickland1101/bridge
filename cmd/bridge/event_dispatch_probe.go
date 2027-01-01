package main

import (
	"encoding/json"
	"fmt"

	"github.com/stickland1101/bridge/internal/eventdispatch"
	"github.com/stickland1101/bridge/internal/flagaudit"
)

// eventDispatchProbeReport is the production caller for eventdispatch
// (super-2): it feeds the real seedKnobs registry through the two-level
// dispatcher -- delete-candidate knobs are P0 direct, every knob also
// batches -- and prints the true-row log line. Replaces the root-level
// Python prototype, which had no production caller and was not shipped
// in the bridge image.
func eventDispatchProbeReport() string {
	reg := seedKnobs()
	var delivered []int
	sink := func(evs []eventdispatch.Event) {
		for _, e := range evs {
			delivered = append(delivered, e.ID)
		}
	}
	d := eventdispatch.New(len(reg.Knobs)) // batch all, direct P0 first
	d.Subscribe("task.", func(e eventdispatch.Event) bool { return e.Prio == "P0" }, sink, true)
	d.Subscribe("task.", nil, sink, false)
	for i, k := range reg.Knobs {
		prio := "P2"
		if k.Verdict == flagaudit.DeleteCandidate {
			prio = "P0"
		}
		d.Publish(eventdispatch.Event{ID: i + 1, Topic: "task.knob", Prio: prio})
	}
	d.Flush()
	ids, _ := json.Marshal(delivered)
	return fmt.Sprintf("event_dispatch delivered=%s", ids)
}
