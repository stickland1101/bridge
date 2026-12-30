package dashcollect

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/bridgedb"
	sessionlog "github.com/stickland1101/bridge/internal/session"
)

func TestEventInputsBoundsOversizedPayload(t *testing.T) {
	ev := sessionlog.Event{
		TS: 1700000000, ID: "sess-big", Kind: sessionlog.KindEnd, Backend: "local",
		Trace: "trace-big", LaneID: "lane-big", ExternalID: "ext-big", DispatchID: "disp-big",
		Reason: strings.Repeat("x", 60000), Cwd: strings.Repeat("/long", 5000),
	}
	inputs := EventInputs([]sessionlog.Event{ev}, 1700000000000)
	if len(inputs) != 1 {
		t.Fatalf("inputs=%d", len(inputs))
	}
	in := inputs[0]
	if len(in.PayloadJSON) > eventPayloadLimit {
		t.Fatalf("payload len=%d > limit=%d", len(in.PayloadJSON), eventPayloadLimit)
	}
	if !json.Valid([]byte(in.PayloadJSON)) {
		t.Fatalf("payload is not valid JSON")
	}
	for _, want := range []string{"sess-big", "trace-big", "lane-big"} {
		if !strings.Contains(in.PayloadJSON, want) {
			t.Fatalf("payload lost identity %q", want)
		}
	}
	ctx := context.Background()
	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: filepath.Join(t.TempDir(), "bridge.db"), Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.SyncDashEvents(ctx, inputs, 1700000000000); err != nil {
		t.Fatalf("bounded event rejected by bridgedb: %v", err)
	}
}
