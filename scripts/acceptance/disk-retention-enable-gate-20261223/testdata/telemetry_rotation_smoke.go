// Real-call smoke for the executor telemetry JSONL rotation path.
//
// This is not a unit test: it drives the exported rotator the way a writer
// would (append until rotation, force a final rotation) and then drives the
// exported consumer (ReadAllRecords).  The corruption case is fail-first: a
// damaged retained file must be reported, never silently dropped.
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/stickland1101/bridge/internal/telemetry"
)

func fail(format string, args ...any) {
	fmt.Printf("TELEMETRY_SMOKE_FAIL "+format+"\n", args...)
	os.Exit(1)
}

func main() {
	dir, err := os.MkdirTemp("", "telemetry-rotation-smoke.")
	if err != nil {
		fail("tmpdir err=%v", err)
	}
	defer os.RemoveAll(dir)

	rot := telemetry.NewJSONLRotator(dir, "", 1, 0)
	const want = 4
	for i := 0; i < want; i++ {
		rec := telemetry.Record{
			Backend:      fmt.Sprintf("backend-%d", i),
			ObservedAtMS: int64(i + 1),
			Source:       telemetry.SourceMeasured,
		}
		if err := rot.Append(rec); err != nil {
			fail("append i=%d err=%v", i, err)
		}
	}
	if err := rot.Rotate(); err != nil {
		fail("forced rotate err=%v", err)
	}

	records, err := telemetry.ReadAllRecords(dir)
	if err != nil {
		fail("read-all err=%v", err)
	}
	if len(records) != want {
		fail("record-loss got=%d want=%d", len(records), want)
	}
	for i, rec := range records {
		if rec.Backend != fmt.Sprintf("backend-%d", i) {
			fail("order-loss idx=%d got=%q want=%q", i, rec.Backend,
				fmt.Sprintf("backend-%d", i))
		}
	}

	files, err := filepath.Glob(filepath.Join(dir, "executor-telemetry.*.jsonl"))
	if err != nil || len(files) == 0 {
		fail("no-rotated-files err=%v", err)
	}
	if err := os.WriteFile(files[0], []byte("{not-json\n"), 0o644); err != nil {
		fail("corrupt-write err=%v", err)
	}
	partial, err := telemetry.ReadAllRecords(dir)
	if err == nil {
		fail("corruption-not-detected records=%d", len(partial))
	}

	fmt.Printf("TELEMETRY_SMOKE_OK records=%d rotated=%d corruption=detected err=%v\n",
		len(records), len(files), err)
}
