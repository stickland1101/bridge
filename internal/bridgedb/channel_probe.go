package bridgedb

// Channel probe ticker persistence and the passive keeper read view.
//
// A tick is one ProbeAll pass from internal/channelhealth. The ticker writes
// one channel_probe_ticks row plus one channel_probe_results row per channel.
// Keeper consumes the newest tick read-only in shadow mode: this view never
// dispatches, never mutates breaker state and never rewrites a model binding.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// DefaultChannelProbeMaxAgeMS is the keeper freshness window for the
	// newest probe tick. Older ticks are explicit stale/UNKNOWN, never ok.
	DefaultChannelProbeMaxAgeMS int64 = 5 * 60 * 1000

	ChannelProbeStatusNoData = "no_data"
	ChannelProbeStatusOK     = "ok"
	ChannelProbeStatusStale  = "stale"
	ChannelProbeStatusError  = "error"

	channelProbeModeShadow   = "shadow"
	channelProbeMaxSummary   = 64 << 10
	channelProbeMaxViews     = 256
	channelProbeMaxDecisions = 8
)

// ChannelProbeResult is one channel outcome inside a probe tick. It carries
// only classifications and short diagnostic codes, never credentials or raw
// upstream bodies.
type ChannelProbeResult struct {
	TickID              string
	Channel             string
	State               string
	Classification      string
	HTTPStatus          int
	Code                string
	Stage               string
	DurationMS          int64
	Requests            int
	Skipped             bool
	ConsecutiveFailures int
	ObservedPass        bool
	Quota               int
	CooldownUntilMS     int64
	EventPath           string
	Error               string
}

// ChannelProbeDecision is one routing recommendation captured in the tick's
// decision log. It contains class/action/channel names and reasons only, never
// credentials or raw upstream bodies.
type ChannelProbeDecision struct {
	Class        string   `json:"class"`
	Action       string   `json:"action"`
	Channel      string   `json:"channel,omitempty"`
	ChannelState string   `json:"channel_state,omitempty"`
	Reason       string   `json:"reason"`
	Alert        bool     `json:"alert,omitempty"`
	Degraded     bool     `json:"degraded,omitempty"`
	Chain        []string `json:"chain,omitempty"`
	Rejected     []string `json:"rejected,omitempty"`
}

// ChannelProbeTick is one persisted probe pass. SummaryJSON is bounded and
// contains only counts/warnings/errors and the bounded decision log, never
// channel credentials.
type ChannelProbeTick struct {
	TickID       string
	StartedAtMS  int64
	FinishedAtMS int64
	IntervalMS   int64
	Mode         string
	StatePath    string
	ConfigHash   string
	SummaryJSON  string
	Results      []ChannelProbeResult
	Decisions    []ChannelProbeDecision
}

// RecordChannelProbeTick persists one tick and all of its channel results in a
// single transaction. Counts are derived from Results so callers cannot
// persist a summary that disagrees with the rows.
func (s *Store) RecordChannelProbeTick(ctx context.Context, in ChannelProbeTick) error {
	if ctx == nil {
		ctx = context.Background()
	}
	in.TickID = strings.TrimSpace(in.TickID)
	if in.TickID == "" || len(in.TickID) > 128 {
		return fmt.Errorf("%w: channel probe tick id", ErrInvalid)
	}
	if in.Mode == "" {
		in.Mode = channelProbeModeShadow
	}
	if in.Mode != channelProbeModeShadow {
		return fmt.Errorf("%w: channel probe mode %q (only shadow is implemented)", ErrInvalid, in.Mode)
	}
	if in.StartedAtMS <= 0 {
		in.StartedAtMS = s.nowMS()
	}
	if in.FinishedAtMS < in.StartedAtMS {
		in.FinishedAtMS = in.StartedAtMS
	}
	if len(in.SummaryJSON) > channelProbeMaxSummary {
		return fmt.Errorf("%w: channel probe summary too large", ErrInvalid)
	}
	if strings.TrimSpace(in.SummaryJSON) == "" {
		in.SummaryJSON = "{}"
	}
	var okCount, openCount, halfOpenCount, noDataCount, errCount int
	for _, r := range in.Results {
		switch {
		case r.Classification == "ok":
			okCount++
		}
		switch r.State {
		case "open":
			openCount++
		case "half_open":
			halfOpenCount++
		}
		if r.Classification == "no_data" {
			noDataCount++
		}
		if r.Error != "" {
			errCount++
		}
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO channel_probe_ticks
			(tick_id,started_at_ms,finished_at_ms,interval_ms,mode,state_path,config_hash,
			 results_total,ok_count,open_count,half_open_count,no_data_count,error_count,
			 summary_json,created_at_ms)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			in.TickID, in.StartedAtMS, in.FinishedAtMS, in.IntervalMS, in.Mode, in.StatePath, in.ConfigHash,
			len(in.Results), okCount, openCount, halfOpenCount, noDataCount, errCount,
			in.SummaryJSON, s.nowMS()); err != nil {
			return fmt.Errorf("record channel probe tick: %w", err)
		}
		for _, r := range in.Results {
			if _, err := tx.ExecContext(ctx, `INSERT INTO channel_probe_results
				(tick_id,channel_id,state,classification,http_status,code,stage,duration_ms,
				 requests,skipped,consecutive_failures,observed_pass,quota,cooldown_until_ms,
				 event_path,error)
				VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				in.TickID, r.Channel, r.State, r.Classification, r.HTTPStatus, r.Code, r.Stage, r.DurationMS,
				r.Requests, boolInt(r.Skipped), r.ConsecutiveFailures, boolInt(r.ObservedPass), r.Quota,
				r.CooldownUntilMS, r.EventPath, r.Error); err != nil {
				return fmt.Errorf("record channel probe result %s: %w", r.Channel, err)
			}
		}
		return nil
	})
}

// ChannelProbeChannelView is one channel's latest-tick breaker view.
type ChannelProbeChannelView struct {
	Channel             string `json:"channel"`
	State               string `json:"state"`
	Classification      string `json:"classification"`
	ConsecutiveFailures int    `json:"consecutive_failures"`
	ObservedPass        bool   `json:"observed_pass"`
	Quota               int    `json:"quota"`
	CooldownUntilMS     int64  `json:"cooldown_until_ms,omitempty"`
}

// ChannelProbeSummary is the keeper shadow view of the newest probe tick.
// Counts, channel rows and the decision log are present only when Status is
// ok/fresh; stale or missing data is explicit UNKNOWN rather than synthesized
// zeros.
type ChannelProbeSummary struct {
	Status       string                    `json:"status"`
	TickID       string                    `json:"tick_id,omitempty"`
	Mode         string                    `json:"mode,omitempty"`
	ObservedAtMS *int64                    `json:"observed_at_ms,omitempty"`
	AgeS         *int64                    `json:"age_s,omitempty"`
	ResultsTotal int                       `json:"results_total,omitempty"`
	OK           int                       `json:"ok,omitempty"`
	Open         int                       `json:"open,omitempty"`
	HalfOpen     int                       `json:"half_open,omitempty"`
	NoData       int                       `json:"no_data,omitempty"`
	Errors       int                       `json:"errors,omitempty"`
	Channels     []ChannelProbeChannelView `json:"channels,omitempty"`
	Decisions    []ChannelProbeDecision    `json:"decisions,omitempty"`
}

// ReadChannelProbeLatest reads the newest probe tick passively (read-only,
// immutable). Missing DB/table/rows is no_data; a stale tick is stale with no
// counts or channel rows. It never writes or advances anything.
func ReadChannelProbeLatest(ctx context.Context, dbPath string, nowMS, maxAgeMS int64) (ChannelProbeSummary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if maxAgeMS <= 0 {
		maxAgeMS = DefaultChannelProbeMaxAgeMS
	}
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	out := ChannelProbeSummary{Status: ChannelProbeStatusNoData}
	db, found, err := openChannelProbePassive(dbPath)
	if err != nil {
		return ChannelProbeSummary{Status: ChannelProbeStatusError}, err
	}
	if !found {
		return out, nil
	}
	defer db.Close()
	var hasTable int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='channel_probe_ticks'`).Scan(&hasTable); err != nil {
		return ChannelProbeSummary{Status: ChannelProbeStatusError}, fmt.Errorf("channel probe sqlite_master: %w", err)
	}
	if hasTable == 0 {
		return out, nil
	}
	var finished int64
	var summaryJSON string
	err = db.QueryRowContext(ctx, `SELECT tick_id,finished_at_ms,mode,results_total,ok_count,open_count,half_open_count,no_data_count,error_count,summary_json
		FROM channel_probe_ticks ORDER BY finished_at_ms DESC, tick_id DESC LIMIT 1`).
		Scan(&out.TickID, &finished, &out.Mode, &out.ResultsTotal, &out.OK, &out.Open, &out.HalfOpen, &out.NoData, &out.Errors, &summaryJSON)
	if err == sql.ErrNoRows {
		return ChannelProbeSummary{Status: ChannelProbeStatusNoData}, nil
	}
	if err != nil {
		return ChannelProbeSummary{Status: ChannelProbeStatusError}, fmt.Errorf("channel probe latest tick: %w", err)
	}
	ageMS := nowMS - finished
	if ageMS < 0 {
		ageMS = 0
	}
	ageS := ageMS / 1000
	observed := finished
	out.ObservedAtMS = &observed
	out.AgeS = &ageS
	if ageMS > maxAgeMS {
		return ChannelProbeSummary{
			Status:       ChannelProbeStatusStale,
			TickID:       out.TickID,
			ObservedAtMS: &observed,
			AgeS:         &ageS,
		}, nil
	}
	out.Status = ChannelProbeStatusOK
	out.Decisions = decodeChannelProbeDecisions(summaryJSON)
	rows, err := db.QueryContext(ctx, `SELECT channel_id,state,classification,consecutive_failures,observed_pass,quota,cooldown_until_ms
		FROM channel_probe_results WHERE tick_id=? ORDER BY channel_id LIMIT ?`, out.TickID, channelProbeMaxViews)
	if err != nil {
		return ChannelProbeSummary{Status: ChannelProbeStatusError}, fmt.Errorf("channel probe results: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var v ChannelProbeChannelView
		var observed int
		if err := rows.Scan(&v.Channel, &v.State, &v.Classification, &v.ConsecutiveFailures, &observed, &v.Quota, &v.CooldownUntilMS); err != nil {
			return ChannelProbeSummary{Status: ChannelProbeStatusError}, fmt.Errorf("channel probe scan: %w", err)
		}
		v.ObservedPass = observed != 0
		out.Channels = append(out.Channels, v)
	}
	if err := rows.Err(); err != nil {
		return ChannelProbeSummary{Status: ChannelProbeStatusError}, fmt.Errorf("channel probe rows: %w", err)
	}
	return out, nil
}

func openChannelProbePassive(dbPath string) (*sql.DB, bool, error) {
	dbPath = strings.TrimSpace(dbPath)
	if dbPath == "" {
		return nil, false, nil
	}
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, false, fmt.Errorf("channel probe resolve db path: %w", err)
	}
	fi, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("channel probe stat db: %w", err)
	}
	if fi.IsDir() || fi.Size() == 0 {
		return nil, false, nil
	}
	u := url.URL{Scheme: "file", Path: abs}
	q := u.Query()
	q.Set("mode", "ro")
	q.Set("immutable", "1")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, false, fmt.Errorf("channel probe open db: %w", err)
	}
	db.SetMaxOpenConns(1)
	return db, true, nil
}

// MarshalChannelProbeSummaryJSON returns a bounded summary document for the
// tick row. Warnings/errors are truncated; no channel credential is included.
func MarshalChannelProbeSummaryJSON(warnings, errors []string) string {
	return MarshalChannelProbeSummary(warnings, errors, nil)
}

// MarshalChannelProbeSummary is MarshalChannelProbeSummaryJSON plus the bounded
// decision log. Every text field is clipped and the whole document stays under
// channelProbeMaxSummary; an oversized document degrades to the plain summary.
func MarshalChannelProbeSummary(warnings, errors []string, decisions []ChannelProbeDecision) string {
	const maxList = 16
	const maxText = 256
	const maxChain = 16
	truncate := func(in []string) []string {
		out := make([]string, 0, maxList)
		for i, s := range in {
			if i >= maxList {
				break
			}
			s = strings.TrimSpace(s)
			if len(s) > maxText {
				s = s[:maxText]
			}
			out = append(out, s)
		}
		return out
	}
	clip := func(s string, n int) string {
		s = strings.TrimSpace(s)
		if len(s) > n {
			s = s[:n]
		}
		return s
	}
	decOut := make([]ChannelProbeDecision, 0, len(decisions))
	for i, d := range decisions {
		if i >= channelProbeMaxDecisions {
			break
		}
		d.Class = clip(d.Class, 32)
		d.Action = clip(d.Action, 32)
		d.Channel = clip(d.Channel, 128)
		d.ChannelState = clip(d.ChannelState, 32)
		d.Reason = clip(d.Reason, maxText)
		if len(d.Chain) > maxChain {
			d.Chain = d.Chain[:maxChain]
		}
		if len(d.Rejected) > maxChain {
			d.Rejected = d.Rejected[:maxChain]
		}
		decOut = append(decOut, d)
	}
	doc := struct {
		Warnings  []string               `json:"warnings,omitempty"`
		Errors    []string               `json:"errors,omitempty"`
		Decisions []ChannelProbeDecision `json:"decisions,omitempty"`
	}{Warnings: truncate(warnings), Errors: truncate(errors), Decisions: decOut}
	raw, err := json.Marshal(doc)
	if err != nil || len(raw) > channelProbeMaxSummary {
		return "{}"
	}
	return string(raw)
}

func decodeChannelProbeDecisions(summaryJSON string) []ChannelProbeDecision {
	var doc struct {
		Decisions []ChannelProbeDecision `json:"decisions"`
	}
	if err := json.Unmarshal([]byte(summaryJSON), &doc); err != nil {
		return nil
	}
	if len(doc.Decisions) > channelProbeMaxDecisions {
		doc.Decisions = doc.Decisions[:channelProbeMaxDecisions]
	}
	return doc.Decisions
}
