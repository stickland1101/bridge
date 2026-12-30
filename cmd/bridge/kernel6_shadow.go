package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/verify"
)

// kernel6ShadowSample is one append-only shadow ledger line. A sample
// is a real judged envelope; false_block means the shadow judge would
// have blocked an envelope claiming deliverable. Samples are keyed by
// envelope hash so repeats cannot inflate the count toward Ready.
type kernel6ShadowSample struct {
	TaskID     string `json:"task_id"`
	State      string `json:"state"`
	Claimed    string `json:"claimed"`
	Hash       string `json:"hash"`
	FalseBlock bool   `json:"false_block"`
	At         string `json:"at"`
}

type kernel6ShadowSummaryResult struct {
	Samples    int  `json:"samples"`
	FalseBlock int  `json:"false_block"`
	Ready      bool `json:"ready"`
}

func kernel6ReadShadowSamples(path string) ([]kernel6ShadowSample, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var out []kernel6ShadowSample
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	line := 0
	for sc.Scan() {
		line++
		text := strings.TrimSpace(sc.Text())
		if text == "" {
			continue
		}
		var s kernel6ShadowSample
		if err := json.Unmarshal([]byte(text), &s); err != nil {
			return nil, fmt.Errorf("shadow ledger line %d: %w", line, err)
		}
		if s.Hash == "" {
			return nil, fmt.Errorf("shadow ledger line %d: hash required", line)
		}
		out = append(out, s)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// kernel6RecordShadowSamples appends judged results not already in
// the ledger (by hash) and returns how many were appended.
func kernel6RecordShadowSamples(path string, results []kernel6JudgeResult, now time.Time) (int, error) {
	existing, err := kernel6ReadShadowSamples(path)
	if err != nil {
		return 0, err
	}
	seen := kernel6ShadowSeen(existing)
	var fresh []kernel6ShadowSample
	for _, r := range results {
		if r.Hash == "" || seen[r.Hash] {
			continue
		}
		seen[r.Hash] = true
		fresh = append(fresh, kernel6ShadowSample{
			TaskID: r.TaskID, State: r.State, Claimed: r.Claimed,
			Hash: r.Hash, FalseBlock: r.FalseBlock,
			At: now.UTC().Format(time.RFC3339),
		})
	}
	if len(fresh) == 0 {
		return 0, nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, err
	}
	enc := json.NewEncoder(f)
	enc.SetEscapeHTML(false)
	for _, s := range fresh {
		if err := enc.Encode(s); err != nil {
			_ = f.Close()
			return 0, err
		}
	}
	if err := f.Close(); err != nil {
		return 0, err
	}
	return len(fresh), nil
}

// kernel6ShadowSummary folds the ledger through verify.Shadow: Ready
// only at >=20 unique samples with zero false blocks.
func kernel6ShadowSummary(path string) (kernel6ShadowSummaryResult, error) {
	samples, err := kernel6ReadShadowSamples(path)
	if err != nil {
		return kernel6ShadowSummaryResult{}, err
	}
	var shadow verify.Shadow
	seen := map[string]bool{}
	for _, s := range samples {
		if !kernel6ShadowMark(seen, s.Hash) {
			continue
		}
		shadow.Record(s.FalseBlock)
	}
	return kernel6ShadowSummaryResult{
		Samples: shadow.Samples, FalseBlock: shadow.FalseBlock,
		Ready: shadow.Ready(),
	}, nil
}

func kernel6ShadowMark(seen map[string]bool, hash string) bool {
	if seen[hash] {
		return false
	}
	seen[hash] = true
	return true
}

func kernel6ShadowSeen(samples []kernel6ShadowSample) map[string]bool {
	seen := make(map[string]bool, len(samples))
	for _, s := range samples {
		seen[s.Hash] = true
	}
	return seen
}
