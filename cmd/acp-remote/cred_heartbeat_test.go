package main

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
)

// heartbeatClock is a race-free virtual clock: credHeartbeat reads it from the
// renewal goroutine while the test advances it.
type heartbeatClock struct{ ns atomic.Int64 }

func newHeartbeatClock(t time.Time) *heartbeatClock {
	c := &heartbeatClock{}
	c.ns.Store(t.UnixNano())
	return c
}

func (c *heartbeatClock) now() time.Time          { return time.Unix(0, c.ns.Load()).UTC() }
func (c *heartbeatClock) set(t time.Time)         { c.ns.Store(t.UnixNano()) }
func (c *heartbeatClock) advance(d time.Duration) { c.ns.Add(int64(d)) }

func waitHeartbeat(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// waitHeartbeatIdle waits until the renewal goroutine finished and published
// its result, so assertions on the schedule are not racing it.
func waitHeartbeatIdle(t *testing.T, h *credHeartbeat) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		busy := h.inFlight
		h.mu.Unlock()
		if !busy {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("heartbeat stayed in flight")
}

// TestCredHeartbeatRenewsOnlyNearExpiry pins the MaxRenews protection: a 25s
// heartbeat must not renew a capability that is nowhere near expiry.
func TestCredHeartbeatRenewsOnlyNearExpiry(t *testing.T) {
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	clock := newHeartbeatClock(base)
	expires := base.Add(20 * time.Minute)
	var renews atomic.Int32
	done := make(chan struct{}, 4)
	h := newCredHeartbeat(
		func() (string, time.Time) { return "cap-1", expires },
		func(time.Duration) (time.Time, error) {
			renews.Add(1)
			done <- struct{}{}
			return clock.now().Add(30 * time.Minute), nil
		},
		30*time.Minute, nil)
	h.now = clock.now

	// lead = ttl/2 = 15m, so nothing is due until expiry-15m = base+5m.
	h.tick()
	if n := renews.Load(); n != 0 {
		t.Fatalf("renewed %d times before the renewal window", n)
	}
	clock.set(base.Add(5*time.Minute + time.Second))
	h.tick()
	waitHeartbeat(t, done, "near-expiry renewal")
	waitHeartbeatIdle(t, h)
	if n := renews.Load(); n != 1 {
		t.Fatalf("renews = %d, want 1", n)
	}
	// The successful renewal slid the expiry out by a full TTL: the next tick
	// is outside the window again.
	h.tick()
	time.Sleep(20 * time.Millisecond)
	if n := renews.Load(); n != 1 {
		t.Fatalf("renewed again immediately after success: %d", n)
	}
}

// TestCredHeartbeatSingleFlight pins "no double watcher": a tick that lands
// while the broker call is in flight is dropped, not queued as a second
// renewal goroutine.
func TestCredHeartbeatSingleFlight(t *testing.T) {
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	clock := newHeartbeatClock(base)
	block := make(chan struct{})
	started := make(chan struct{}, 4)
	var renews atomic.Int32
	h := newCredHeartbeat(
		func() (string, time.Time) { return "cap-1", base.Add(time.Minute) },
		func(time.Duration) (time.Time, error) {
			renews.Add(1)
			started <- struct{}{}
			<-block
			return base.Add(30 * time.Minute), nil
		},
		30*time.Minute, nil)
	h.now = clock.now

	h.tick()
	waitHeartbeat(t, started, "first renewal")
	h.tick()
	h.tick()
	close(block)
	// Give the dropped ticks a chance to (wrongly) start something.
	time.Sleep(20 * time.Millisecond)
	if n := renews.Load(); n != 1 {
		t.Fatalf("renews = %d, want exactly 1 while the first was in flight", n)
	}
}

// TestCredHeartbeatTooSoonBacksOff pins the failure backoff: a 429 with a
// broker retry_after must delay the next attempt instead of retrying on the
// very next heartbeat tick, and it must never stop the lease.
func TestCredHeartbeatTooSoonBacksOff(t *testing.T) {
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	clock := newHeartbeatClock(base)
	var renews atomic.Int32
	done := make(chan struct{}, 4)
	h := newCredHeartbeat(
		func() (string, time.Time) { return "cap-1", base.Add(time.Minute) },
		func(time.Duration) (time.Time, error) {
			renews.Add(1)
			done <- struct{}{}
			return time.Time{}, &credbroker.LeaseClientError{
				Status: 429, Code: credbroker.CodeRenewTooSoon,
				Message:    "renewal arrived before the lease renew interval elapsed",
				RetryAfter: 2 * time.Minute,
			}
		},
		30*time.Minute, nil)
	h.now = clock.now

	h.tick()
	waitHeartbeat(t, done, "too-soon refusal")
	waitHeartbeatIdle(t, h)
	clock.advance(time.Minute)
	h.tick()
	time.Sleep(20 * time.Millisecond)
	if n := renews.Load(); n != 1 {
		t.Fatalf("retried inside retry_after: renews = %d", n)
	}
	clock.set(base.Add(2*time.Minute + time.Second))
	h.tick()
	waitHeartbeat(t, done, "retry after retry_after")
	if n := renews.Load(); n != 2 {
		t.Fatalf("renews = %d, want 2 after the backoff", n)
	}
}

// TestCredHeartbeatFatalBacksOff pins that a fatal refusal is not hammered on
// every tick either (the revoke path owns the lease's fate).
func TestCredHeartbeatFatalBacksOff(t *testing.T) {
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	clock := newHeartbeatClock(base)
	var renews atomic.Int32
	done := make(chan struct{}, 4)
	h := newCredHeartbeat(
		func() (string, time.Time) { return "cap-1", base.Add(time.Minute) },
		func(time.Duration) (time.Time, error) {
			renews.Add(1)
			done <- struct{}{}
			return time.Time{}, errors.New("broker gone")
		},
		30*time.Minute, nil)
	h.now = clock.now

	h.tick()
	waitHeartbeat(t, done, "fatal refusal")
	waitHeartbeatIdle(t, h)
	h.tick()
	time.Sleep(20 * time.Millisecond)
	if n := renews.Load(); n != 1 {
		t.Fatalf("retried immediately after a fatal refusal: %d", n)
	}
	clock.advance(credbroker.DefaultLeaseRenewInterval + time.Second)
	h.tick()
	waitHeartbeat(t, done, "retry after the fatal backoff")
	if n := renews.Load(); n != 2 {
		t.Fatalf("renews = %d, want 2", n)
	}
}

// TestCredHeartbeatHandleSwapResetsSchedule covers migration: a reissued
// handle with a later expiry must reset the schedule, and the old renewal's
// result must not overwrite the new handle's expiry.
func TestCredHeartbeatHandleSwapResetsSchedule(t *testing.T) {
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	clock := newHeartbeatClock(base)
	var cur atomic.Value // string
	cur.Store("cap-old")
	expiry := map[string]time.Time{
		"cap-old": base.Add(time.Minute),
		"cap-new": base.Add(time.Hour),
	}
	block := make(chan struct{})
	started := make(chan struct{}, 4)
	h := newCredHeartbeat(
		func() (string, time.Time) {
			id := cur.Load().(string)
			return id, expiry[id]
		},
		func(time.Duration) (time.Time, error) {
			started <- struct{}{}
			<-block
			return base.Add(30 * time.Minute), nil
		},
		30*time.Minute, nil)
	h.now = clock.now

	h.tick()
	waitHeartbeat(t, started, "old-handle renewal")
	cur.Store("cap-new")
	h.tick() // must observe the new handle, not renew it (an hour out)
	close(block)
	waitHeartbeatIdle(t, h)

	h.mu.Lock()
	gotID, gotExp := h.handleID, h.expires
	h.mu.Unlock()
	if gotID != "cap-new" || !gotExp.Equal(expiry["cap-new"]) {
		t.Fatalf("heartbeat state = %q/%s, want cap-new/%s", gotID, gotExp, expiry["cap-new"])
	}
}
