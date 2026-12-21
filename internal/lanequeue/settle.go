package lanequeue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Settlement defaults. The queue settles a dispatched ticket only from
// evidence, never from a codeg status flag: a done inbox event plus a normal
// transcript turn_end, or a normal turn_end that has been quiet long enough.
// Unknown and failed are deliberately distinct: unknown is terminal but is
// never retried automatically.
const (
	// DefaultSettleAfter is how long a normal transcript turn_end without a
	// matching inbox done event must stay quiet before the queue closes the
	// ticket as completed (no-inbox evidence). The queue only reclaims the
	// slot; the keeper ledger still verifies the branch head.
	DefaultSettleAfter = 10 * time.Minute
	// DefaultSettleZombieAfter is deliberately generous: a migrated or
	// suspended lane can stop writing its transcript for a long time without
	// being dead (6154). At this age a bound ticket becomes unknown, never
	// failed, and is never re-dispatched.
	DefaultSettleZombieAfter = 90 * time.Minute
	// DefaultSettleSpawnAfter is the empty-shell grace: dispatched without an
	// external id, transcript or inbox activity for this long means the spawn
	// never produced a conversation.
	DefaultSettleSpawnAfter = 15 * time.Minute
	// DefaultSettleBlockedGrace gives an operator time to intervene and
	// resume a blocked lane before the queue closes the ticket as unknown.
	DefaultSettleBlockedGrace = 60 * time.Minute
	// DefaultSettleTailBytes bounds transcript reads; settlement only needs
	// the tail of one turn.
	DefaultSettleTailBytes = 256 * 1024
	// DefaultSettleMaxTickets: 0 = unlimited per-tick settlement work.
	DefaultSettleMaxTickets = 0
	// settleTranscriptIndexTTL bounds how often the recursive transcript
	// index is rebuilt.
	settleTranscriptIndexTTL = 30 * time.Second
	// settleTranscriptMissRefresh bounds full rebuilds triggered by a lookup
	// miss. A dispatch can create a new transcript right after the index was
	// built; without a miss refresh it would stay invisible until the TTL.
	settleTranscriptMissRefresh = 5 * time.Second
	// DefaultSettleContinueLimit bounds how many times the settlement gate may
	// re-dispatch a silent/empty end_turn before it becomes terminal. Two
	// continues is enough to recover a washed stopReason without burning a
	// lane indefinitely.
	DefaultSettleContinueLimit = 2
	// DefaultSettleContinueBackoff keeps a continue from hot-looping.
	DefaultSettleContinueBackoff = 30 * time.Second
	// settleShortTextThreshold is the "no substantive answer" bound: below
	// 100 chars a turn is empty/short unless it carries an explicit marker.
	// 100-500 is the observed normal short-settlement band and must never be
	// auto-continued.
	settleShortTextThreshold = 100
)

// SettleConfig controls the dispatched-ticket settlement detector. Zero
// durations take the defaults above. Now nil uses the Store clock.
type SettleConfig struct {
	TranscriptsDir string
	InboxRoot      string
	SettleAfter    time.Duration
	ZombieAfter    time.Duration
	SpawnAfter     time.Duration
	BlockedGrace   time.Duration
	TailBytes      int64
	MaxTickets     int
	// AutoContinue turns a silent/empty end_turn into another dispatch with a
	// checkpoint/unpushed reminder instead of an immediate terminal. Off by
	// default so unit fixtures keep the old terminal semantics; serve enables
	// it explicitly.
	AutoContinue    bool
	ContinueLimit   int
	ContinueBackoff time.Duration
	Now             func() time.Time
}

// SettleDecision is one auditable settlement judgement (terminal or not).
type SettleDecision struct {
	TicketID   string `json:"ticket_id"`
	DispatchID string `json:"dispatch_id"`
	LaneID     string `json:"lane_id,omitempty"`
	ExternalID string `json:"external_id,omitempty"`
	Outcome    string `json:"outcome"` // completed|failed|unknown|observe|baseline|live
	Kind       string `json:"kind,omitempty"`
	Detail     string `json:"detail,omitempty"`
	Tail       string `json:"tail,omitempty"`
	Bytes      int64  `json:"bytes,omitempty"`
}

// SettleResult summarizes one settlement pass.
type SettleResult struct {
	Scanned   int              `json:"scanned"`
	Completed int              `json:"completed,omitempty"`
	Failed    int              `json:"failed,omitempty"`
	Unknown   int              `json:"unknown,omitempty"`
	Annotated int              `json:"annotated,omitempty"`
	Baseline  int              `json:"baseline,omitempty"`
	Live      int              `json:"live,omitempty"`
	Continued int              `json:"continued,omitempty"`
	Shadowed  int              `json:"shadowed,omitempty"`
	Details   []SettleDecision `json:"details,omitempty"`
	Errors    []string         `json:"errors,omitempty"`
}

// Settler is the stateful settlement detector. Snapshots are in memory: after
// a restart the first observation of every transcript is only a baseline, so
// a lost snapshot can never kill an in-flight ticket.
type Settler struct {
	store   *Store
	cfg     SettleConfig
	snaps   map[string]transcriptSnapshot
	index   map[string]transcriptIndexEntry
	indexAt time.Time
	missAt  time.Time
}

type transcriptSnapshot struct {
	Size       int64
	MTimeMS    int64
	Tail       string
	Epoch      int64
	ExternalID string
	SeenAtMS   int64
}

type transcriptIndexEntry struct {
	Path  string
	MTime time.Time
	Size  int64
}

// NewSettler builds a detector over one store.
func NewSettler(store *Store, cfg SettleConfig) *Settler {
	return &Settler{store: store, cfg: cfg, snaps: map[string]transcriptSnapshot{}}
}

func (st *Settler) now() time.Time {
	if st.cfg.Now != nil {
		return st.cfg.Now()
	}
	if st.store != nil {
		return st.store.opts.Now()
	}
	return time.Now()
}

func settleDuration(v, def time.Duration) time.Duration {
	if v > 0 {
		return v
	}
	return def
}

func (st *Settler) settleAfter() time.Duration {
	return settleDuration(st.cfg.SettleAfter, DefaultSettleAfter)
}
func (st *Settler) zombieAfter() time.Duration {
	return settleDuration(st.cfg.ZombieAfter, DefaultSettleZombieAfter)
}
func (st *Settler) spawnAfter() time.Duration {
	return settleDuration(st.cfg.SpawnAfter, DefaultSettleSpawnAfter)
}
func (st *Settler) blockedGrace() time.Duration {
	return settleDuration(st.cfg.BlockedGrace, DefaultSettleBlockedGrace)
}
func (st *Settler) tailBytes() int64 {
	if st.cfg.TailBytes > 0 {
		return st.cfg.TailBytes
	}
	return DefaultSettleTailBytes
}

// Run scans dispatched tickets only and applies the settlement rules.
func (st *Settler) Run(ctx context.Context) (SettleResult, error) {
	if st.store == nil {
		return SettleResult{}, nil
	}
	limit := st.cfg.MaxTickets
	if limit <= 0 {
		limit = DefaultSettleMaxTickets
	}
	// limit <= 0 asks Store.List for all dispatched tickets.
	tickets, err := st.store.List(ctx, StateDispatched, limit)
	if err != nil {
		return SettleResult{}, err
	}
	res := SettleResult{Scanned: len(tickets)}
	for _, tk := range tickets {
		dec, err := st.settleTicket(ctx, tk)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("settle %s: %v", tk.TicketID, err))
			continue
		}
		if dec == nil {
			continue
		}
		res.Details = append(res.Details, *dec)
		switch dec.Outcome {
		case "completed":
			res.Completed++
		case "failed":
			res.Failed++
			if dec.Kind == "silent_continue_exhausted" {
				res.Shadowed++
			}
		case "unknown":
			res.Unknown++
		case "baseline":
			res.Baseline++
		case "live":
			res.Live++
		case "continue":
			res.Continued++
		case "shadow":
			res.Shadowed++
		}
		if strings.HasPrefix(dec.Kind, "binding_") {
			res.Annotated++
		}
	}
	return res, nil
}

func (st *Settler) settleTicket(ctx context.Context, tk Ticket) (*SettleDecision, error) {
	now := st.now()
	laneID := strings.TrimSpace(tk.LaneID)
	ticketExternal := strings.TrimSpace(tk.ExternalID)
	dispatchedAt := time.UnixMilli(tk.DispatchedAtMS)
	if tk.DispatchedAtMS == 0 {
		dispatchedAt = time.UnixMilli(tk.EnqueuedAtMS)
	}
	inb := st.readInbox(laneID)
	if inb.Found && inb.MTime.Before(dispatchedAt) {
		// A done/blocked event from the previous task on this lane is not
		// evidence for this dispatch. Ignore it instead of guessing.
		inb = inboxEvidence{}
	}

	externalID := ticketExternal
	externalSource := "ticket"
	if externalID == "" && inb.Found && strings.TrimSpace(inb.ExternalID) != "" {
		externalID = strings.TrimSpace(inb.ExternalID)
		externalSource = "inbox"
	}
	if inb.Found && ticketExternal != "" && inb.ExternalID != "" && !strings.EqualFold(inb.ExternalID, ticketExternal) {
		// The lane's newest event names another dispatch: do not use it as
		// done/blocked evidence for this ticket.
		inb = inboxEvidence{}
	}
	if laneID == "" || ticketExternal == "" {
		annotated, err := st.noteBindingMissing(ctx, tk, laneID != "", ticketExternal != "", externalSource)
		if err != nil {
			return nil, err
		}
		if annotated {
			return &SettleDecision{
				TicketID: tk.TicketID, DispatchID: tk.DispatchID, LaneID: laneID, ExternalID: externalID,
				Outcome: "observe", Kind: "binding_missing",
				Detail: fmt.Sprintf("lane_id=%t external_id=%t external_source=%s; no guess, no terminal before grace",
					laneID != "", ticketExternal != "", externalSource),
			}, nil
		}
	}

	path := st.transcriptPath(externalID)
	var (
		hasTranscript bool
		size          int64
		mtime         time.Time
		tail          transcriptTail
	)
	if path != "" {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			hasTranscript = true
			size = info.Size()
			mtime = info.ModTime()
			if parsed, perr := readTranscriptTail(path, st.tailBytes()); perr == nil {
				tail = parsed
			}
		}
	}

	if hasTranscript {
		prev, seen := st.snaps[tk.TicketID]
		st.snaps[tk.TicketID] = transcriptSnapshot{
			Size: size, MTimeMS: mtime.UnixMilli(), Tail: tail.Kind,
			Epoch: tk.Epoch, ExternalID: externalID, SeenAtMS: now.UnixMilli(),
		}
		if !seen || prev.Size > size || prev.Epoch != tk.Epoch || prev.ExternalID != externalID {
			// First observation (or a replaced/truncated transcript) is only a
			// baseline, exactly like laneinbox's first watermark poll.
			return &SettleDecision{
				TicketID: tk.TicketID, DispatchID: tk.DispatchID, LaneID: laneID, ExternalID: externalID,
				Outcome: "baseline", Kind: "first_observation", Tail: tail.Kind, Bytes: size,
				Detail: fmt.Sprintf("baseline only (prev_seen=%t prev_size=%d size=%d)", seen, prev.Size, size),
			}, nil
		}
		if size > prev.Size && tail.Kind != "" && tail.Kind != "turn_end" && tail.Kind != "usage_update" {
			return &SettleDecision{
				TicketID: tk.TicketID, DispatchID: tk.DispatchID, LaneID: laneID, ExternalID: externalID,
				Outcome: "live", Kind: "growing_transcript", Tail: tail.Kind, Bytes: size,
				Detail: fmt.Sprintf("bytes %d->%d tail=%s; never terminal", prev.Size, size, tail.Kind),
			}, nil
		}
	}

	dispAge := now.Sub(dispatchedAt)
	if dispAge < 0 {
		dispAge = 0
	}
	stopped := dispAge
	if hasTranscript {
		stopped = now.Sub(mtime)
		if stopped < 0 {
			stopped = 0
		}
	}
	inboxDone := inb.Found && inb.Kind == "done"
	inboxBlocked := inb.Found && inb.Kind == "blocked"

	if hasTranscript && tail.HasTurnEnd && !tail.TurnStale && st.cfg.AutoContinue {
		if dec, err := st.continueSilent(ctx, tk, inb, tail, size, stopped, inboxDone); dec != nil || err != nil {
			return dec, err
		}
	}
	if hasTranscript && tail.HasTurnEnd && tail.Turn.Silent {
		if inboxDone || stopped >= st.settleAfter() {
			source := "transcript"
			if inboxDone {
				source = "inbox+transcript"
			}
			return st.terminate(ctx, tk,
				"failed", "silent_length",
				fmt.Sprintf("source=%s silent_length tail=turn_end stop=%q bytes=%d stopped=%s tool=%t text_after_tool=%d",
					source, tail.Turn.StopReason, size, stopped.Round(time.Second),
					tail.Turn.HasTool, tail.Turn.TextAfterTool),
				tail.Kind, size)
		}
		return nil, nil
	}
	if hasTranscript && tail.HasTurnEnd && tail.Turn.Normal {
		if inboxDone {
			return st.terminate(ctx, tk,
				"completed", "inbox+transcript",
				fmt.Sprintf("source=inbox+transcript seq=%d tail=turn_end stop=%q bytes=%d",
					inb.Seq, tail.Turn.StopReason, size),
				tail.Kind, size)
		}
		if stopped >= st.settleAfter() {
			return st.terminate(ctx, tk,
				"completed", "transcript_no_inbox",
				fmt.Sprintf("source=transcript-no-inbox tail=turn_end stop=%q bytes=%d stopped=%s; keeper ledger still verifies branch head",
					tail.Turn.StopReason, size, stopped.Round(time.Second)),
				tail.Kind, size)
		}
		return nil, nil
	}
	if inboxBlocked {
		blockedFor := now.Sub(inb.MTime)
		if blockedFor < 0 {
			blockedFor = 0
		}
		if blockedFor < st.blockedGrace() {
			return &SettleDecision{
				TicketID: tk.TicketID, DispatchID: tk.DispatchID, LaneID: laneID, ExternalID: externalID,
				Outcome: "observe", Kind: "blocked_grace", Tail: tail.Kind, Bytes: size,
				Detail: fmt.Sprintf("blocked seq=%d for=%s < grace=%s; lane may be resumed, no terminal",
					inb.Seq, blockedFor.Round(time.Second), st.blockedGrace()),
			}, nil
		}
		return st.terminate(ctx, tk,
			"unknown", "blocked_grace_exceeded",
			fmt.Sprintf("unknown blocked seq=%d for=%s >= grace=%s tail=%s bytes=%d; verify before retry",
				inb.Seq, blockedFor.Round(time.Second), st.blockedGrace(), tail.Kind, size),
			tail.Kind, size)
	}
	if !hasTranscript {
		if externalID == "" && dispAge >= st.spawnAfter() && !inb.Found {
			return st.terminate(ctx, tk,
				"failed", "spawn",
				fmt.Sprintf("source=empty_shell no external_id no transcript no inbox age=%s >= spawn_grace=%s",
					dispAge.Round(time.Second), st.spawnAfter()),
				"", 0)
		}
		if dispAge >= st.zombieAfter() {
			return st.terminate(ctx, tk,
				"unknown", "zombie_no_transcript",
				fmt.Sprintf("unknown external=%q transcript=missing inbox=%s age=%s >= zombie=%s; verify before retry",
					externalID, inb.Kind, dispAge.Round(time.Second), st.zombieAfter()),
				"", 0)
		}
		return nil, nil
	}
	if stopped >= st.zombieAfter() && dispAge >= st.zombieAfter() {
		return st.terminate(ctx, tk,
			"unknown", "zombie",
			fmt.Sprintf("unknown no turn_end tail=%s bytes=%d stopped=%s age=%s >= zombie=%s; migration/suspend tolerated, never retried",
				tail.Kind, size, stopped.Round(time.Second), dispAge.Round(time.Second), st.zombieAfter()),
			tail.Kind, size)
	}
	return nil, nil
}

// terminate funnels every settlement through the existing Complete/terminal
// interfaces. Requeue is always permanent: unknown never re-dispatches.
func (st *Settler) terminate(ctx context.Context, tk Ticket, outcome, kind, detail, tail string, size int64) (*SettleDecision, error) {
	detail = clip(detail, 1200)
	var err error
	switch outcome {
	case "completed":
		_, err = st.store.CompleteFenced(ctx, tk.TicketID, tk.Epoch, "settle: "+detail)
	case "failed", "unknown":
		reason := "settle: " + detail
		if outcome == "unknown" && !strings.Contains(strings.ToLower(reason), "unknown") {
			reason = "unknown: " + reason
		}
		_, err = st.store.RequeueFenced(ctx, tk.TicketID, tk.Epoch, reason, 0, true)
		if err == nil {
			if rerr := st.store.RequestRefill(ctx, "settle terminal: "+tk.TicketID+" "+kind); rerr != nil {
				detail += " refill_error=" + rerr.Error()
			}
		}
	default:
		return nil, fmt.Errorf("lanequeue: settle invalid outcome %q", outcome)
	}
	if err != nil {
		return nil, err
	}
	return &SettleDecision{
		TicketID: tk.TicketID, DispatchID: tk.DispatchID, LaneID: tk.LaneID, ExternalID: tk.ExternalID,
		Outcome: outcome, Kind: kind, Detail: detail, Tail: tail, Bytes: size,
	}, nil
}

// noteBindingMissing appends one stable UNKNOWN observation event per distinct
// binding shape. It never terminalizes: the ticket may still be found through
// the other identifier, and the 45m dispatched backstop stays in place.
func (st *Settler) noteBindingMissing(ctx context.Context, tk Ticket, lanePresent, ticketExternalPresent bool, externalSource string) (bool, error) {
	detail := fmt.Sprintf("lane_id=%t ticket_external_id=%t external_source=%s; no guess, no terminal before grace",
		lanePresent, ticketExternalPresent, externalSource)
	return st.store.noteSettlementEvent(ctx, tk, "settle_binding_missing", detail)
}

// noteSettlementEvent inserts an audit event only when the same ticket/kind/
// detail is not already recorded, so repeated ticks stay quiet.
func (s *Store) noteSettlementEvent(ctx context.Context, tk Ticket, kind, detail string) (bool, error) {
	detail = clip(detail, maxErrorDetailBytes)
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM events WHERE ticket_id=? AND kind=? AND detail=?`,
		tk.TicketID, kind, detail).Scan(&n); err != nil {
		return false, fmt.Errorf("lanequeue: settle event lookup: %w", err)
	}
	if n > 0 {
		return false, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("lanequeue: begin settle event: %w", err)
	}
	defer tx.Rollback()
	if err := insertEventTx(ctx, tx, tk.TicketID, tk.DispatchID, kind, s.nowMS(), detail); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("lanequeue: commit settle event: %w", err)
	}
	return true, nil
}

// --- inbox evidence (read-only; never advances laneinbox's watermark) ------

type inboxEvidence struct {
	Found      bool
	Kind       string
	Seq        int
	MTime      time.Time
	ExternalID string
	Branch     string
	Marker     string
	Path       string
}

var settleInboxFileRe = regexp.MustCompile(`^(\d+)-([a-z]+)-(\d{8}T\d{6}Z)\.json$`)

func (st *Settler) readInbox(laneID string) inboxEvidence {
	laneID = strings.TrimSpace(laneID)
	root := strings.TrimSpace(st.cfg.InboxRoot)
	if laneID == "" || root == "" {
		return inboxEvidence{}
	}
	dir := filepath.Join(root, laneID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return inboxEvidence{}
	}
	var best inboxEvidence
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		m := settleInboxFileRe.FindStringSubmatch(ent.Name())
		if m == nil {
			continue
		}
		seq := 0
		_, _ = fmt.Sscanf(m[1], "%d", &seq)
		if best.Found && seq <= best.Seq {
			continue
		}
		info, ierr := ent.Info()
		if ierr != nil {
			continue
		}
		path := filepath.Join(dir, ent.Name())
		external, branch, marker := "", "", ""
		if payload, rerr := os.ReadFile(path); rerr == nil {
			var ev struct {
				ExternalID string `json:"external_id"`
				Branch     string `json:"branch"`
				Marker     string `json:"marker"`
			}
			if json.Unmarshal(payload, &ev) == nil {
				external = strings.TrimSpace(ev.ExternalID)
				branch = strings.TrimSpace(ev.Branch)
				marker = strings.TrimSpace(ev.Marker)
			}
		}
		best = inboxEvidence{
			Found: true, Kind: m[2], Seq: seq, MTime: info.ModTime(),
			ExternalID: external, Branch: branch, Marker: marker, Path: path,
		}
	}
	return best
}

// --- bounded transcript tail ----------------------------------------------

type transcriptRecord struct {
	K             string `json:"k"`
	Kind          string `json:"kind"`
	Type          string `json:"type"`
	SessionUpdate string `json:"sessionUpdate"`
	StopReason    string `json:"stopReason"`
	Update        struct {
		SessionUpdate string `json:"sessionUpdate"`
	} `json:"update"`
	Params struct {
		Update struct {
			SessionUpdate string `json:"sessionUpdate"`
			ToolName      string `json:"toolName"`
			Content       struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"update"`
	} `json:"params"`
	P struct {
		SessionUpdate string `json:"sessionUpdate"`
		StopReason    string `json:"stopReason"`
		ToolName      string `json:"toolName"`
		Content       struct {
			Text string `json:"text"`
		} `json:"content"`
	} `json:"p"`
}

type turnEvidence struct {
	StopReason    string
	HasTool       bool
	TextAfterTool int
	Text          int
	HasMarker     bool
	Repeated      bool
	Silent        bool
	Normal        bool

	// private accumulation for marker/repetition detection (bounded).
	seenText   string
	lastChunk  string
	sameChunks int
	lastTool   string
	sameTools  int
}

type transcriptTail struct {
	Kind       string
	HasTurnEnd bool
	// TurnStale is set when a new turn started after the last turn_end (agent
	// text/tool activity). Trailing usage/metadata does not make it stale: the
	// criterion is "last turn_end", not "turn_end is the last event".
	TurnStale bool
	Turn      turnEvidence
}

func (r transcriptRecord) normalizedKind() string {
	k := strings.TrimSpace(r.K)
	if k == "" {
		k = strings.TrimSpace(r.Kind)
	}
	if k == "" {
		k = strings.TrimSpace(r.SessionUpdate)
	}
	if k == "" {
		k = strings.TrimSpace(r.Update.SessionUpdate)
	}
	if k == "" {
		k = strings.TrimSpace(r.Params.Update.SessionUpdate)
	}
	if k == "" {
		k = strings.TrimSpace(r.Type)
	}
	if k == "" {
		k = strings.TrimSpace(r.P.SessionUpdate)
	}
	if k == "" {
		k = strings.TrimSpace(r.P.StopReason)
	}
	if k == "" && strings.TrimSpace(r.StopReason) != "" {
		k = "turn_end"
	}
	// pi writes updates as {"k":"update","p":{"sessionUpdate":...}};
	// the payload discriminates tool_call/agent_message_chunk/usage_update.
	if (k == "update" || k == "session/update") && strings.TrimSpace(r.P.SessionUpdate) != "" {
		k = strings.TrimSpace(r.P.SessionUpdate)
	}
	return k
}

func (r transcriptRecord) agentText() string {
	if v := r.P.Content.Text; v != "" {
		return v
	}
	return r.Params.Update.Content.Text
}

func (r transcriptRecord) toolName() string {
	if v := strings.TrimSpace(r.P.ToolName); v != "" {
		return v
	}
	return strings.TrimSpace(r.Params.Update.ToolName)
}

// settleMarkerRe matches the project's completion markers (e.g.
// SILENT-AUTORETRY-REDACTION-DONE). A lowercase "done" is not a marker: the
// gate stays conservative and may continue once more rather than close early.
var settleMarkerRe = regexp.MustCompile(`(?i)\b[A-Z][A-Z0-9]*(?:-[A-Z0-9]+){1,}-DONE\b`)

func (r transcriptRecord) stopReason() string {
	if v := strings.TrimSpace(r.P.StopReason); v != "" {
		return v
	}
	return strings.TrimSpace(r.StopReason)
}

func isUsageOnly(kind string, r transcriptRecord) bool {
	return kind == "usage_update" || (kind == "update" && strings.TrimSpace(r.P.SessionUpdate) == "usage_update")
}

func isToolCall(kind string) bool {
	return kind == "tool_call" || kind == "tool_call_update"
}

func isAgentText(kind string) bool {
	return kind == "agent_message_chunk"
}

func (t turnEvidence) silentLength() bool {
	sr := strings.ToLower(strings.TrimSpace(t.StopReason))
	if sr == "length" || sr == "max_tokens" {
		return true
	}
	if sr != "end_turn" {
		return false
	}
	return t.HasTool && t.TextAfterTool == 0
}

func (t turnEvidence) normalEnd() bool {
	sr := strings.ToLower(strings.TrimSpace(t.StopReason))
	return sr == "end_turn" && !t.silentLength()
}

// emptyEndTurn is the 6015 gap: end_turn with no substantive answer (<100
// chars) and no completion marker. stopReason=length is handled separately.
func (t turnEvidence) emptyEndTurn() bool {
	sr := strings.ToLower(strings.TrimSpace(t.StopReason))
	return sr == "end_turn" && t.Text < settleShortTextThreshold && !t.HasMarker
}

func (t *turnEvidence) addText(s string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return
	}
	n := len(s)
	t.Text += n
	if len(t.seenText) < 4096 {
		t.seenText += s
		if len(t.seenText) > 4096 {
			t.seenText = t.seenText[:4096]
		}
	}
	if t.HasTool {
		t.TextAfterTool += n
	}
	if s == t.lastChunk {
		t.sameChunks++
	} else {
		t.lastChunk, t.sameChunks = s, 1
	}
	if t.sameChunks >= 3 {
		t.Repeated = true
	}
}

// continueLimit resolves the configured cap. A non-positive value keeps the
// safe default instead of "unlimited": a silent lane must not spin forever.
func (st *Settler) continueLimit() int {
	if st.cfg.ContinueLimit > 0 {
		return st.cfg.ContinueLimit
	}
	return DefaultSettleContinueLimit
}

func (st *Settler) continueBackoff() time.Duration {
	if st.cfg.ContinueBackoff > 0 {
		return st.cfg.ContinueBackoff
	}
	return DefaultSettleContinueBackoff
}

func (st *Settler) continueCount(ctx context.Context, ticketID string) int {
	events, err := st.store.Events(ctx, ticketID)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range events {
		if e.Kind == "settle_continue" {
			n++
		}
	}
	return n
}

func settleContinuePrompt(t turnEvidence) string {
	if t.Repeated {
		return "检测到重复循环：连续多轮输出了相同内容或反复调用同一个工具。\n" +
			"请立即停止重复，换一种方法；不要重头再来。\n" +
			"1. 先 checkpoint：git status 检查当前分支，已完成的改动先提交并 push（未推送的分支不要丢）；\n" +
			"2. 用 rg 定位、只读小片段，禁止整文件读取；\n" +
			"3. 把剩余工作拆成小块，每完成一块就 checkpoint 并说明下一步。"
	}
	return "上一个 turn 在没有完成标记的情况下提前 end_turn（实质文本 <100 字）。请继续，不要从头重做。\n" +
		"1. 先 checkpoint：git status 检查当前分支，已完成的改动先提交并 push（未推送的分支不要丢）；\n" +
		"2. 用 rg 定位、只读小片段，禁止整文件读取；\n" +
		"3. 把剩余工作拆成小块，每完成一块就 checkpoint，并在最后给出明确的完成 marker。"
}

// continueSilent is the active-retry arm of the settlement gate. It only acts
// when the last turn_end is empty/short (or a repeated loop) and the lane has
// not reported a pushed branch. After the cap it records a shadow resplit
// proposal and terminates as silent; it never re-dispatches a full-size ticket
// again.
func (st *Settler) continueSilent(ctx context.Context, tk Ticket, inb inboxEvidence, tail transcriptTail, size int64, stopped time.Duration, inboxDone bool) (*SettleDecision, error) {
	turn := tail.Turn
	if !turn.emptyEndTurn() && !turn.Repeated {
		return nil, nil
	}
	if inboxDone && strings.TrimSpace(inb.Branch) != "" {
		return st.terminate(ctx, tk,
			"completed", "inbox+transcript",
			fmt.Sprintf("source=inbox+transcript seq=%d branch=%s marker=%s silent_turn text=%d; pushed branch is stronger than the tail",
				inb.Seq, inb.Branch, inb.Marker, turn.Text),
			tail.Kind, size)
	}
	continues := st.continueCount(ctx, tk.TicketID)
	limit := st.continueLimit()
	if continues < limit {
		reason := fmt.Sprintf("silent end_turn continue %d/%d text=%d marker=%t repeated=%t",
			continues+1, limit, turn.Text, turn.HasMarker, turn.Repeated)
		if _, err := st.store.RequeueContinueFenced(ctx, tk.TicketID, tk.Epoch, reason, settleContinuePrompt(turn), st.continueBackoff()); err != nil {
			return nil, err
		}
		return &SettleDecision{
			TicketID: tk.TicketID, DispatchID: tk.DispatchID, LaneID: tk.LaneID, ExternalID: tk.ExternalID,
			Outcome: "continue", Kind: "silent_continue", Tail: tail.Kind, Bytes: size,
			Detail: fmt.Sprintf("%s stopped=%s", reason, stopped.Round(time.Second)),
		}, nil
	}
	shadow := fmt.Sprintf("shadow=true dispatched=false continues=%d limit=%d text=%d repeated=%t stop=%q",
		continues, limit, turn.Text, turn.Repeated, strings.TrimSpace(turn.StopReason))
	if _, err := st.store.noteSettlementEvent(ctx, tk, "settle_shadow_resplit", shadow); err != nil {
		return nil, err
	}
	return st.terminate(ctx, tk,
		"failed", "silent_continue_exhausted",
		fmt.Sprintf("silent after %d continues (limit=%d) text=%d marker=%t repeated=%t; shadow resplit recorded, no automatic redispatch",
			continues, limit, turn.Text, turn.HasMarker, turn.Repeated),
		tail.Kind, size)
}

func (t *turnEvidence) addTool(name string) {
	t.HasTool = true
	t.TextAfterTool = 0
	name = strings.TrimSpace(name)
	if name == "" {
		name = "tool"
	}
	if name == t.lastTool {
		t.sameTools++
	} else {
		t.lastTool, t.sameTools = name, 1
	}
	if t.sameTools >= 4 && t.Text == 0 {
		t.Repeated = true
	}
}

// readTranscriptTail reads at most max bytes from the end of path. The first
// line is dropped when the read starts mid-file because it may be partial.
// Malformed lines are skipped: settlement must not fail a ticket on a torn
// append.
func readTranscriptTail(path string, max int64) (transcriptTail, error) {
	var out transcriptTail
	f, err := os.Open(path)
	if err != nil {
		return out, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() <= 0 {
		return out, nil
	}
	start := info.Size() - max
	if start < 0 {
		start = 0
	}
	buf := make([]byte, info.Size()-start)
	if _, err := f.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
		return out, err
	}
	lines := strings.Split(string(buf), "\n")
	if start > 0 && len(lines) > 0 {
		lines = lines[1:]
	}
	var cur turnEvidence
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var rec transcriptRecord
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		kind := rec.normalizedKind()
		switch {
		case isUsageOnly(kind, rec):
			// Usage does not start or end a turn; ignore for liveness.
		case kind == "turn_end":
			cur.StopReason = rec.stopReason()
			cur.HasMarker = settleMarkerRe.MatchString(cur.seenText)
			cur.Silent = cur.silentLength()
			cur.Normal = cur.normalEnd()
			out.HasTurnEnd = true
			out.Turn = cur
			out.TurnStale = false
			cur = turnEvidence{}
		case isToolCall(kind):
			if out.HasTurnEnd {
				out.TurnStale = true
			}
			cur.addTool(rec.toolName())
		case isAgentText(kind):
			if out.HasTurnEnd {
				out.TurnStale = true
			}
			cur.addText(rec.agentText())
		case kind == "turn_start" || kind == "message_start":
			if out.HasTurnEnd {
				out.TurnStale = true
			}
		}
		if kind != "" && !isUsageOnly(kind, rec) {
			out.Kind = kind
		} else if kind != "" && out.Kind == "" {
			out.Kind = kind
		}
	}
	return out, nil
}

// --- transcript path index ------------------------------------------------

// transcriptPath resolves <root>/<pool>/<external_id>.jsonl without assuming a
// pool name. .jsonl.gz archives are never considered. The index is rebuilt at
// most every settleTranscriptIndexTTL and on clock rollback; duplicate ids pick
// the newest file, mirroring dash's UUID dedupe intent.
func (st *Settler) transcriptPath(externalID string) string {
	externalID = strings.TrimSpace(externalID)
	root := strings.TrimSpace(st.cfg.TranscriptsDir)
	if externalID == "" || root == "" {
		return ""
	}
	now := st.now()
	key := strings.ToLower(externalID)
	refresh := st.index == nil || now.Before(st.indexAt) || now.Sub(st.indexAt) >= settleTranscriptIndexTTL
	if !refresh {
		if _, ok := st.index[key]; !ok && (st.missAt.IsZero() || now.Sub(st.missAt) >= settleTranscriptMissRefresh) {
			refresh = true
			st.missAt = now
		}
	}
	if refresh {
		st.index = map[string]transcriptIndexEntry{}
		st.indexAt = now
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil || d == nil || d.IsDir() {
				return nil
			}
			name := d.Name()
			lower := strings.ToLower(name)
			if !strings.HasSuffix(lower, ".jsonl") {
				return nil
			}
			id := strings.ToLower(strings.TrimSuffix(name, filepath.Ext(name)))
			info, err := d.Info()
			if err != nil {
				return nil
			}
			if prev, ok := st.index[id]; !ok || info.ModTime().After(prev.MTime) {
				st.index[id] = transcriptIndexEntry{Path: path, MTime: info.ModTime(), Size: info.Size()}
			}
			return nil
		})
	}
	if ent, ok := st.index[key]; ok {
		return ent.Path
	}
	return ""
}
