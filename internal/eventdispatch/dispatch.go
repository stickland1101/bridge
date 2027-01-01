// Package eventdispatch is the production Go port of the super-2
// two-level event filter (topic prefix -> predicate), batching and
// direct subscription passthrough. The root-level Python prototype
// (event_dispatch.py) had no production caller and was not shipped in
// the bridge image; this package is wired from cmd/bridge flag-audit.
package eventdispatch

import (
	"reflect"
	"slices"
	"strings"
)

// Event is one dispatchable event.
type Event struct {
	ID    int
	Topic string
	Prio  string
}

type subscription struct {
	prefix  string
	pred    func(Event) bool
	handler func([]Event)
	direct  bool
}

// matches is the two-level filter: topic prefix, then predicate.
func (s subscription) matches(e Event) bool {
	return strings.HasPrefix(e.Topic, s.prefix) && (s.pred == nil || s.pred(e))
}

type pendingEvent struct {
	handler func([]Event)
	event   Event
}

// Dispatcher routes events to subscribers: direct handlers fire
// immediately, others batch until batchSize pending or Flush.
type Dispatcher struct {
	batchSize int
	subs      []subscription
	pending   []pendingEvent
}

// New returns a Dispatcher flushing batches at batchSize pending events.
func New(batchSize int) *Dispatcher {
	return &Dispatcher{batchSize: batchSize}
}

// Subscribe registers handler for topicPrefix; pred may be nil.
func (d *Dispatcher) Subscribe(topicPrefix string, pred func(Event) bool, handler func([]Event), direct bool) {
	d.subs = append(d.subs, subscription{topicPrefix, pred, handler, direct})
}

// Publish routes one event and returns delivered event IDs.
func (d *Dispatcher) Publish(event Event) []int {
	var delivered []int
	for _, s := range d.subs {
		if !s.matches(event) {
			continue
		}
		if s.direct {
			s.handler([]Event{event})
			delivered = append(delivered, event.ID)
		} else {
			d.pending = append(d.pending, pendingEvent{s.handler, event})
		}
	}
	if len(d.pending) >= d.batchSize {
		delivered = append(delivered, d.Flush()...)
	}
	return delivered
}

// Flush delivers all pending batched events grouped by handler, in
// first-seen handler order, and returns delivered event IDs.
func (d *Dispatcher) Flush() []int {
	type group struct {
		handler func([]Event)
		events  []Event
	}
	var groups []group
	for _, p := range d.pending {
		i := slices.IndexFunc(groups, func(g group) bool {
			return reflect.ValueOf(g.handler).Pointer() == reflect.ValueOf(p.handler).Pointer()
		})
		if i < 0 {
			groups = append(groups, group{handler: p.handler})
			i = len(groups) - 1
		}
		groups[i].events = append(groups[i].events, p.event)
	}
	d.pending = nil
	var out []int
	for _, g := range groups {
		g.handler(g.events)
		for _, e := range g.events {
			out = append(out, e.ID)
		}
	}
	return out
}
