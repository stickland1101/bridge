package lanequeue

// Phase-1 lanequeue <-> bridgedb adapter.
//
// Writes are shadow mirrors: legacy SQLite commits first and remains
// authoritative; a unified error is recorded/logged but never fails the queue
// operation. Reads are explicit and fall back to ReadView on any error or
// degraded schema. The mapper omits the raw prompt and free-form error
// detail (which may echo the prompt). It mirrors the trusted prompt_ref and
// a one-way SHA-256 in payload_json.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

type unifiedLanePayload struct {
	Legacy           string   `json:"legacy,omitempty"`
	Model            string   `json:"model,omitempty"`
	RequestedBackend string   `json:"requested_backend,omitempty"`
	ExternalID       string   `json:"external_id,omitempty"`
	PromptSHA256     string   `json:"prompt_sha256,omitempty"`
	DependsOn        []string `json:"depends_on,omitempty"`
}

// UnifiedLaneTicketForExport exposes the prompt-free mapping for db import.
func UnifiedLaneTicketForExport(t Ticket) bridgedb.LaneTicket {
	return ticketToUnified(t)
}

func ticketToUnified(t Ticket) bridgedb.LaneTicket {
	p := unifiedLanePayload{
		Legacy: "lanequeue", Model: t.Model,
		RequestedBackend: t.RequestedBackend, ExternalID: t.ExternalID,
		DependsOn: append([]string(nil), t.DependsOn...),
	}
	if t.Prompt != "" {
		sum := sha256.Sum256([]byte(t.Prompt))
		p.PromptSHA256 = hex.EncodeToString(sum[:])
	}
	payload, _ := json.Marshal(p)
	maxAttempts := DefaultMaxAttempts
	return bridgedb.LaneTicket{
		TicketID: t.TicketID, DispatchID: t.DispatchID,
		AgentType: t.AgentType, WorkingDir: t.WorkingDir,
		PromptRef: t.PromptRef, PayloadJSON: string(payload),
		Priority: t.Priority, EstMB: t.EstMB, State: t.State,
		Backend: t.Backend, Attempts: t.Attempts, Epoch: t.Epoch, MaxAttempts: maxAttempts,
		EnqueuedAt: t.EnqueuedAtMS, UpdatedAt: t.UpdatedAtMS,
		NotBeforeAt: t.NextAttemptAtMS, ExpiresAt: t.DeadlineMS,
		GrantedAt: t.GrantedAtMS, DispatchedAt: t.DispatchedAtMS,
		FinishedAt: t.FinishedAtMS,
	}
}

func unifiedToTicket(u bridgedb.LaneTicket) Ticket {
	var p unifiedLanePayload
	_ = json.Unmarshal([]byte(u.PayloadJSON), &p)
	return Ticket{
		TicketID: u.TicketID, DispatchID: u.DispatchID,
		AgentType: u.AgentType, WorkingDir: u.WorkingDir,
		PromptRef: u.PromptRef, Model: p.Model,
		Priority: u.Priority, EstMB: u.EstMB,
		RequestedBackend: p.RequestedBackend, State: u.State,
		Backend: u.Backend, ExternalID: p.ExternalID,
		Attempts: u.Attempts, Epoch: u.Epoch, EnqueuedAtMS: u.EnqueuedAt,
		DeadlineMS: u.ExpiresAt, GrantedAtMS: u.GrantedAt,
		DispatchedAtMS: u.DispatchedAt, FinishedAtMS: u.FinishedAt,
		NextAttemptAtMS: u.NotBeforeAt, LastError: u.LastError,
		UpdatedAtMS: u.UpdatedAt, DependsOn: append([]string(nil), p.DependsOn...),
	}
}

func (s *Store) mirrorTicket(ctx context.Context, t Ticket) {
	if s == nil || s.unified == nil {
		return
	}
	mctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := s.unified.UpsertLaneTicket(mctx, ticketToUnified(t))
	s.mirrorMu.Lock()
	s.mirrorErr = err
	s.mirrorMu.Unlock()
	if err != nil {
		s.opts.logf("lanequeue: unified mirror write failed: %v", err)
	}
}

// MirrorError returns the most recent best-effort unified mirror error.
func (s *Store) MirrorError() error {
	if s == nil {
		return nil
	}
	s.mirrorMu.Lock()
	defer s.mirrorMu.Unlock()
	return s.mirrorErr
}

// ReadPreferredView prefers a nonempty legacy shadow. Native and unclassified
// rows are not a legacy shadow: pre-v5 rows are frozen on migration, and even
// a few fresh mirrors do not make a mixed view safe to prefer. Explicit unified
// inspection can still see those rows. An empty shadow has no coverage watermark
// and is uninitialized, not zero. Retain an actual read error if neither source
// produced data.
func ReadPreferredView(ctx context.Context, legacy, unified string, limit, maxDepth int) (*View, error) {
	var shadowErr error
	if unified != "" {
		v, err := readUnifiedView(ctx, unified, limit, maxDepth, true)
		if err == nil && v.Stats.Total > 0 {
			return v, nil
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			shadowErr = err
		}
	}
	if legacy != "" {
		v, err := ReadView(legacy, limit)
		if err != nil || !v.Missing || shadowErr == nil {
			return v, err
		}
	}
	if shadowErr != nil {
		return nil, shadowErr
	}
	missingPath := unified
	if legacy != "" {
		missingPath = legacy
	}
	return MissingView(missingPath, maxDepth), nil
}

// ReadUnifiedView explicitly inspects all unified queue rows via mode=ro.
// SQLite may still maintain WAL sidecars. Missing, degraded, and unreadable
// state are errors. Use ReadPreferredView when reading a legacy shadow.
func ReadUnifiedView(ctx context.Context, path string, limit, maxDepth int) (*View, error) {
	return readUnifiedView(ctx, path, limit, maxDepth, false)
}

func readUnifiedView(ctx context.Context, path string, limit, maxDepth int, shadowOnly bool) (*View, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	store, err := bridgedb.Open(ctx, bridgedb.Options{
		Path: path, Role: "dash-laneq", ReadOnly: true, NoRegister: true,
	})
	if err != nil {
		return nil, err
	}
	defer store.Close()
	return UnifiedViewFromStore(ctx, store, limit, maxDepth, shadowOnly)
}

// UnifiedViewFromStore builds a lane view from an already-open unified store.
// shadowOnly restricts it to pure legacy-mirror rows (dash legacy preference).
func UnifiedViewFromStore(ctx context.Context, store *bridgedb.Store, limit, maxDepth int, shadowOnly bool) (*View, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if h := store.Health(ctx); h.Status == "degraded" {
		return nil, fmt.Errorf("unified lane read degraded: %s", h.DegradedReason)
	}
	stats, err := store.LaneQueueStats(ctx)
	if err != nil {
		return nil, err
	}
	if shadowOnly && stats.Total != stats.LegacyMirrors {
		return &View{Path: store.Path(), Missing: true, Tickets: []Ticket{}}, nil
	}
	rows, err := store.QueryLaneQueue(ctx, bridgedb.LaneQueueQuery{Limit: limit})
	if err != nil {
		return nil, err
	}
	if maxDepth < 0 {
		maxDepth = 0
	}
	v := &View{
		Path:        store.Path(),
		Stats:       Stats{MaxDepth: maxDepth},
		Tickets:     make([]Ticket, 0, len(rows)),
		GeneratedMS: time.Now().UnixMilli(),
	}
	v.Stats.Total = stats.Total
	v.Stats.Queued = stats.Queued
	v.Stats.Granted = stats.Granted
	v.Stats.Dispatched = stats.Dispatched
	v.Stats.Completed = stats.Completed
	v.Stats.Cancelled = stats.Cancelled
	v.Stats.Expired = stats.Expired
	v.Stats.Failed = stats.Failed
	v.Stats.Unknown = stats.Unknown
	v.Stats.Depth = stats.Depth
	v.Stats.OldestQueuedMS = stats.OldestQueuedAt
	for _, row := range rows {
		// A writer may have added a non-shadow row since the stats query.
		if shadowOnly && row.Authority != bridgedb.LaneAuthorityLegacyMirror {
			return &View{Path: store.Path(), Missing: true, Tickets: []Ticket{}}, nil
		}
		v.Tickets = append(v.Tickets, unifiedToTicket(row))
	}
	return v, nil
}
