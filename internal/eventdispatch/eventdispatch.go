// Package eventdispatch is the Go home of super-2-event-dispatch
// (two-level topic+predicate filtering, batching, direct delivery),
// ported from the orphaned root event_dispatch.py which had no
// production caller in the bridge binary.
package eventdispatch

import "strings"

type Event struct {
	ID    string
	Topic string
}

type Handler func([]Event)

type subscription struct {
	prefix    string
	predicate func(Event) bool
	handler   Handler
	direct    bool
}

type Dispatcher struct {
	batchSize int
	subs      []subscription
	pending   []Event
}

func New(batchSize int) *Dispatcher {
	if batchSize <= 0 {
		batchSize = 10
	}
	return &Dispatcher{batchSize: batchSize}
}

func (d *Dispatcher) Subscribe(topicPrefix string, predicate func(Event) bool, handler Handler, direct bool) {
	d.subs = append(d.subs, subscription{topicPrefix, predicate, handler, direct})
}

func (d *Dispatcher) matches(s subscription, e Event) bool {
	if !strings.HasPrefix(e.Topic, s.prefix) {
		return false
	}
	return s.predicate == nil || s.predicate(e)
}

// Publish delivers direct subscriptions immediately and queues the
// rest until the batch fills; returns delivered event IDs.
func (d *Dispatcher) Publish(e Event) []string {
	var delivered []string
	queued := false
	for _, s := range d.subs {
		if !d.matches(s, e) {
			continue
		}
		if s.direct {
			s.handler([]Event{e})
			delivered = append(delivered, e.ID)
		} else {
			queued = true
		}
	}
	if queued {
		d.pending = append(d.pending, e)
		if len(d.pending) >= d.batchSize {
			delivered = append(delivered, d.Flush()...)
		}
	}
	return delivered
}

// Flush delivers queued events to matching batched subscriptions.
func (d *Dispatcher) Flush() []string {
	if len(d.pending) == 0 {
		return nil
	}
	pending := d.pending
	d.pending = nil
	var delivered []string
	for _, s := range d.subs {
		if s.direct {
			continue
		}
		var batch []Event
		for _, e := range pending {
			if d.matches(s, e) {
				batch = append(batch, e)
			}
		}
		if len(batch) > 0 {
			s.handler(batch)
			for _, e := range batch {
				delivered = append(delivered, e.ID)
			}
		}
	}
	return delivered
}
