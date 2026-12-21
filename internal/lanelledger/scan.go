package lanelledger

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ScanOptions controls one realtime ledger pass.
type ScanOptions struct {
	Now             time.Time
	TranscriptRoot  string
	InboxRoot       string
	StallAfter      time.Duration
	VerifyRemote    bool
	AllowNoMarker   bool
	GitTimeout      time.Duration
	DisableInbox    bool
	DisableSettle   bool
	DisableEvaluate bool
}

// TranscriptScanResult summarizes heartbeat/liveness observations.
type TranscriptScanResult struct {
	Root      string   `json:"root"`
	Available bool     `json:"available"`
	Scanned   int      `json:"scanned"`
	Exists    int      `json:"exists"`
	Grown     int      `json:"grown"`
	Live      int      `json:"live"`
	Stalled   int      `json:"stalled"`
	Errors    int      `json:"errors"`
	LiveLanes []string `json:"live_lanes,omitempty"`
}

// ScanResult is the aggregate of inbox ingestion, heartbeat scan, settlement
// and evaluation. It is JSON-friendly for keeper/CLI.
type ScanResult struct {
	GeneratedAt int64                `json:"generated_at"`
	Inbox       InboxResult          `json:"inbox"`
	Transcripts TranscriptScanResult `json:"transcripts"`
	Settled     []SettleResult       `json:"settled,omitempty"`
	SettledN    int                  `json:"settled_count"`
	Evaluated   int                  `json:"evaluated_count"`
	Errors      []string             `json:"errors,omitempty"`
}

func DefaultTranscriptRoot() string {
	if v := strings.TrimSpace(os.Getenv("CODEG_ACP_TRANSCRIPTS")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "."
	}
	return filepath.Join(home, ".local", "share", "codeg", "acp-transcripts")
}

func (l *Ledger) laneTranscriptPath(root string, index map[string]string, lane Lane) string {
	if p, _ := resolveTranscript(lane.TranscriptPath); p != "" {
		return p
	}
	for _, key := range []string{lane.SessionID, lane.ExternalID, lane.DispatchID, lane.LaneID} {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if p, ok := index[key]; ok {
			return p
		}
	}
	if strings.TrimSpace(lane.TranscriptPath) != "" {
		if p := findTranscript(root, lane); p != "" {
			return p
		}
	}
	return ""
}

// Scan performs one periodic ledger pass: inbox ingest, transcript heartbeat /
// liveness detection, settlement, and evaluation.
func (l *Ledger) Scan(ctx context.Context, opts ScanOptions) (ScanResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	now := opts.Now
	if now.IsZero() {
		now = l.statNow()
	}
	if opts.StallAfter <= 0 {
		opts.StallAfter = DefaultStallAfter
	}
	if opts.TranscriptRoot == "" {
		opts.TranscriptRoot = DefaultTranscriptRoot()
	}
	if opts.InboxRoot == "" {
		opts.InboxRoot = DefaultInboxRoot()
	}
	nowMS := now.UnixMilli()
	res := ScanResult{GeneratedAt: nowMS, Transcripts: TranscriptScanResult{Root: opts.TranscriptRoot}}

	if !opts.DisableInbox {
		in, err := l.IngestInbox(ctx, opts.InboxRoot, time.Time{})
		if err != nil {
			res.Errors = append(res.Errors, err.Error())
		}
		res.Inbox = in
	}

	index := indexTranscripts(opts.TranscriptRoot)
	if st, err := os.Stat(opts.TranscriptRoot); err == nil && st.IsDir() {
		res.Transcripts.Available = true
	}
	lanes, err := l.List(ctx, LaneFilter{Limit: 5000})
	if err != nil {
		return res, err
	}
	for _, lane := range lanes {
		path := l.laneTranscriptPath(opts.TranscriptRoot, index, lane)
		if path == "" {
			// No transcript: running lanes still stall on quiet period.
			if lane.State == StateRunning {
				base := lane.LastProgressAt
				if base == 0 {
					base = lane.DispatchedAt
				}
				if base == 0 {
					base = lane.CreatedAt
				}
				if base > 0 && nowMS-base >= opts.StallAfter.Milliseconds() {
					updated, err := l.touchLane(ctx, lane.LaneID, func(x *Lane) error {
						if x.State == StateRunning {
							x.State = StateStalled
							x.StateLabel = StateLabel(x.State)
							x.HeartbeatLive = false
							x.HeartbeatAt = nowMS
							x.UpdatedAt = maxInt64(x.UpdatedAt, nowMS)
						}
						return nil
					})
					if err != nil {
						res.Transcripts.Errors++
						res.Errors = append(res.Errors, err.Error())
					} else if updated.State == StateStalled {
						res.Transcripts.Stalled++
					}
				}
			}
			continue
		}
		res.Transcripts.Scanned++
		an, err := AnalyzeTranscript(path, lane.Marker)
		if err != nil {
			res.Transcripts.Errors++
			res.Errors = append(res.Errors, err.Error())
			continue
		}
		if !an.Exists {
			continue
		}
		res.Transcripts.Exists++
		bytesGrew := an.Bytes > lane.HeartbeatBytes
		if bytesGrew {
			res.Transcripts.Grown++
		}
		live := bytesGrew && !an.TailIsTurnEnd && !an.UsageOnly
		if live {
			res.Transcripts.Live++
			res.Transcripts.LiveLanes = append(res.Transcripts.LiveLanes, lane.LaneID)
		}
		// If a trailing usage-only record follows a completed turn, the lane
		// is not live but the turn is still complete for settlement.
		completed := an.CompletedTurn

		var updated Lane
		updated, err = l.touchLane(ctx, lane.LaneID, func(x *Lane) error {
			x.HeartbeatBytes = an.Bytes
			x.HeartbeatMtime = an.MtimeMS
			x.HeartbeatAt = nowMS
			x.HeartbeatLive = live
			if live || bytesGrew {
				x.LastProgressAt = nowMS
			}
			if an.ContextPeak > x.ContextPeak {
				x.ContextPeak = an.ContextPeak
			}
			if an.CheckpointHits > x.CheckpointCount {
				x.CheckpointCount = an.CheckpointHits
			}
			if x.TranscriptPath == "" {
				x.TranscriptPath = path
			}
			active := x.State == StateRunning || x.State == StateDispatching || x.State == StateStalled ||
				(x.State == StateQueued && (x.SessionID != "" || x.ExternalID != ""))
			if live && active && CanTransition(x.State, StateRunning) {
				if x.State == StateQueued && x.DispatchedAt == 0 {
					x.DispatchedAt = nowMS
				}
				x.State = StateRunning
				if x.LastProgressAt == 0 {
					x.LastProgressAt = nowMS
				}
			}
			if !completed && !live && active && x.State == StateRunning {
				base := x.LastProgressAt
				if base == 0 {
					base = x.DispatchedAt
				}
				if base == 0 {
					base = x.CreatedAt
				}
				if base > 0 && nowMS-base >= opts.StallAfter.Milliseconds() {
					x.State = StateStalled
					if x.LastProgressAt == 0 {
						x.LastProgressAt = base
					}
				}
			}
			x.StateLabel = StateLabel(x.State)
			x.UpdatedAt = maxInt64(x.UpdatedAt, nowMS)
			return nil
		})
		if err != nil {
			res.Transcripts.Errors++
			res.Errors = append(res.Errors, err.Error())
			continue
		}
		if completed && !opts.DisableSettle {
			sr, serr := l.SettleLane(ctx, updated.LaneID, SettleOptions{
				Now: now, TranscriptRoot: opts.TranscriptRoot, VerifyRemote: opts.VerifyRemote,
				AllowNoMarker: opts.AllowNoMarker, GitTimeout: opts.GitTimeout,
				SkipEvaluate: opts.DisableEvaluate,
			})
			if serr != nil {
				res.Errors = append(res.Errors, serr.Error())
			} else if sr.Settled {
				res.Settled = append(res.Settled, sr)
				res.SettledN++
				if sr.Evaluation != nil {
					res.Evaluated++
				}
			}
		}
	}
	if !opts.DisableEvaluate {
		o := EvalOptions{Now: now, TranscriptRoot: opts.TranscriptRoot}
		n, err := l.EvaluateSettled(ctx, o)
		if err != nil {
			res.Errors = append(res.Errors, err.Error())
		}
		// Evaluations performed during settlement above are already counted.
		if n > res.Evaluated {
			res.Evaluated = n
		}
	}
	return res, nil
}

// SetStalled / liveness helper for callers: compare two observations.
func IsLive(prev, cur TranscriptAnalysis) bool {
	return cur.Exists && cur.Bytes > prev.Bytes && !cur.TailIsTurnEnd && !cur.UsageOnly
}

var _ = fmt.Sprintf
