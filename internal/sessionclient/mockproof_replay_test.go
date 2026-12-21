package sessionclient

// SCRATCH replay harness (mockproof lane): replays a real lease-local ACP
// session capture through the production TurnRetryWriter/TurnRetrier stack.
// Not part of the deliverable test suite; run explicitly by -run.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

type replayRec struct {
	N   int             `json:"n"`
	TS  string          `json:"ts"`
	Dir string          `json:"dir"`
	Msg json.RawMessage `json:"msg"`
}

func TestMockProofReplay(t *testing.T) {
	path := os.Getenv("MOCKPROOF_REPLAY")
	if path == "" {
		t.Log("MOCKPROOF_REPLAY unset; replay harness idle")
		return
	}
	h := newGraceHarness(t, 180*time.Second, 30*time.Minute)
	if v := os.Getenv("MOCKPROOF_L4_ATTEMPTS"); v != "" {
		var n int
		fmt.Sscanf(v, "%d", &n)
		h.tr.cfg.Attempts = n
		fmt.Printf("REPLAY-L4-ATTEMPTS=%d\n", n)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var replayed int
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 128*1024), 1024*1024)
	for sc.Scan() {
		var r replayRec
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			continue
		}
		line := append(append([]byte(nil), r.Msg...), '\n')
		switch r.Dir {
		case "send":
			if fwd := h.tr.ObserveClientLine(line); fwd != nil {
				h.out.Write(fwd)
				fmt.Printf("REPLAY-UPSTREAM-FWD n=%d %s\n", r.N, fwd)
			}
		case "recv":
			if os.Getenv("MOCKPROOF_L4_EXHAUST_AT_ERROR") != "" &&
				strings.Contains(string(line), `"code": -32603`) {
				h.tr.mu.Lock()
				h.tr.attempts = h.tr.cfg.Attempts
				h.tr.mu.Unlock()
				fmt.Println("REPLAY-L4-EXHAUSTED-AT-ERROR")
			}
			if _, err := h.w.Write(line); err != nil {
				t.Fatal(err)
			}
			replayed++
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("REPLAY-BEFORE-FLUSH settlements-so-far=%d\n", strings.Count(h.outString(), `"code": -32603`)+strings.Count(h.outString(), `"stopReason": "end_turn"`))
	if flushed := h.tr.Flush(); flushed != nil {
		h.out.Write(flushed)
	}
	out := h.outString()
	var settlements []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		var o struct {
			ID     any `json:"id"`
			Result *struct {
				StopReason string `json:"stopReason"`
			} `json:"result"`
			Error *struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(l), &o) != nil {
			continue
		}
		if o.Result != nil || (o.Error != nil && o.Error.Code != 0) {
			settlements = append(settlements, fmt.Sprintf("id=%v stop=%v code=%v", o.ID, o.Result, o.Error))
		}
	}
	fmt.Printf("REPLAY lines=%d settlements=%d %v\n", replayed, len(settlements), settlements)
	fmt.Printf("REPLAY-SHORT out-tail=%q\n", out[max(0, len(out)-900):])
	for _, l := range h.logs {
		fmt.Printf("REPLAY-LOG %s\n", l)
	}
}
