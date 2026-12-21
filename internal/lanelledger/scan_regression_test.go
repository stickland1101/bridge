package lanelledger

import (
	"context"
	"testing"
	"time"
)

func TestScanResolvesPlainTranscriptAndSettles(t *testing.T) {
	l, dir := testLedger(t)
	ctx := context.Background()
	tr := dir + "/lane-plain.jsonl"
	writeTranscript(t, tr,
		`{"k":"turn_start","ts":1}`,
		`{"k":"text","text":"PLAIN-DONE go test ./... ok no regression backtest pass"}`,
		`{"k":"turn_end","p":{"stopReason":"end_turn"}}`)
	now := time.Now().UnixMilli()
	l.opts.Now = func() time.Time { return time.UnixMilli(now) }
	if _, err := l.Register(ctx, RegisterInput{
		LaneID: "lane-plain", State: StateRunning, Marker: "PLAIN-DONE",
		TranscriptPath: tr, Branch: "feat/plain", Model: "m", TaskClass: "post", Head: "abcdef0123456789abcdef0123456789abcdef01",
	}); err != nil {
		t.Fatal(err)
	}
	res, err := l.Scan(ctx, ScanOptions{
		Now: time.UnixMilli(now), TranscriptRoot: dir,
		InboxRoot: dir + "/no-inbox", DisableInbox: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Transcripts.Scanned != 1 || res.Transcripts.Exists != 1 || res.SettledN != 1 || res.Evaluated != 1 {
		t.Fatalf("scan result = %+v", res)
	}
	lane, err := l.Get(ctx, "lane-plain")
	if err != nil {
		t.Fatal(err)
	}
	if lane.State != StateSettled {
		t.Fatalf("lane state = %s, want settled", lane.State)
	}
}
