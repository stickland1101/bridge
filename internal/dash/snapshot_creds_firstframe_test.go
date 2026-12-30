package dash

import (
	"encoding/json"
	"strings"
	"testing"
)

// 五项真行验收字段：snapshot 必须显式带 creds_on 与 first_frame，
// 缺失不得靠 omitempty 消失（缺失≠0/false 的反面：字段在场、值诚实）。
func TestSnapshotCredsOnFirstFrameFields(t *testing.T) {
	c := &Collector{cfg: Config{CredsBrokerSocket: "/tmp/creds.sock"}}
	snap := c.Snapshot()
	if !snap.CredsOn {
		t.Fatalf("creds_on=false want true when broker socket configured")
	}
	if snap.FirstFrame == nil || snap.FirstFrame.Status != "no_data" {
		t.Fatalf("first_frame=%+v want status no_data without relay", snap.FirstFrame)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"creds_on":true`, `"first_frame":`} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("snapshot JSON missing %s", key)
		}
	}

	off := &Collector{cfg: Config{}}
	if off.Snapshot().CredsOn {
		t.Fatalf("creds_on=true want false when unconfigured")
	}
}

func TestFirstFrameStateObservedAndStale(t *testing.T) {
	obs := firstFrameState(&RelayState{Observed: true, Updated: 123, Groups: []RelayGroup{{Agents: 2}, {Agents: 3}}})
	if obs.Status != "observed" || obs.Agents != 5 || obs.Updated != 123 {
		t.Fatalf("observed first_frame=%+v", obs)
	}
	stale := firstFrameState(&RelayState{Observed: true, Stale: true, Updated: 123})
	if stale.Status != "no_data" {
		t.Fatalf("stale first_frame=%+v want no_data", stale)
	}
	if got := firstFrameState(nil); got.Status != "no_data" {
		t.Fatalf("nil relay first_frame=%+v want no_data", got)
	}
}
