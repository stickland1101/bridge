package credevents

import (
	"sort"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
)

// BrokerAuditSink adapts credbroker's JSONL audit Event to an append-only
// cred_events row. It carries only sanitized scalars and the public capability
// id (token sha256 prefix), never the token or its full hash.
type BrokerAuditSink struct {
	Sink *Sink
}

// NewBrokerAuditSink returns an AuditSink backed by the unified database with
// local-spool fallback.
func NewBrokerAuditSink(s *Sink) *BrokerAuditSink {
	return &BrokerAuditSink{Sink: s}
}

func (a *BrokerAuditSink) WriteAuditEvent(ev credbroker.Event) error {
	if a == nil || a.Sink == nil {
		return nil
	}
	return a.Sink.WriteEvent(nil, brokerEventToEvent(ev))
}

// BrokerCapabilitySink adapts credbroker's current Capability metadata into
// cred_capabilities. TokenSHA256 is deliberately never copied.
type BrokerCapabilitySink struct {
	Sink *Sink
}

// NewBrokerCapabilitySink returns a CapabilitySink backed by the unified DB.
func NewBrokerCapabilitySink(s *Sink) *BrokerCapabilitySink {
	return &BrokerCapabilitySink{Sink: s}
}

func (a *BrokerCapabilitySink) WriteCapability(c credbroker.Capability) error {
	if a == nil || a.Sink == nil {
		return nil
	}
	entries := make([]string, 0)
	ops := make([]string, 0)
	refAllow := make([]string, 0)
	refDeny := make([]string, 0)
	for _, g := range c.Grants {
		if g.Entry != "" {
			entries = append(entries, g.Entry)
		}
		ops = append(ops, g.Ops...)
		refAllow = append(refAllow, g.RefAllow...)
		refDeny = append(refDeny, g.RefDeny...)
	}
	rec := CapabilityRecord{
		ID:             c.ID,
		Kind:           c.Kind,
		Status:         c.Status,
		Entries:        uniqueSorted(entries),
		Ops:            uniqueSorted(ops),
		RefAllow:       uniqueSorted(refAllow),
		RefDeny:        uniqueSorted(refDeny),
		Repo:           c.Repo,
		Trace:          c.Trace,
		Session:        c.Session,
		Lane:           c.Lane,
		Lease:          c.Lease,
		Backend:        c.Backend,
		DerivedFrom:    c.DerivedFrom,
		IssuedAtMS:     unixMS(c.IssuedAt),
		ExpiresAtMS:    unixMS(c.ExpiresAt),
		MaxExpiresAtMS: unixMS(c.MaxExpiresAt),
		RevokedAtMS:    unixMS(c.RevokedAt),
		RevokeReason:   c.RevokeReason,
		RenewCount:     c.RenewCount,
		LastRenewAtMS:  unixMS(c.LastRenewAt),
		RenewIntervalS: c.RenewIntervalS,
		MaxRenews:      c.MaxRenews,
		UpdatedAtMS:    time.Now().UTC().UnixMilli(),
	}
	if rec.Kind == "" {
		rec.Kind = "git"
	}
	if rec.Status == "" {
		rec.Status = "active"
	}
	return a.Sink.WriteCapability(nil, rec)
}

func unixMS(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UTC().UnixMilli()
}

func uniqueSorted(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}
