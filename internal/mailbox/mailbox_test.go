package mailbox

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.UnixMilli(1_700_000_000_000).UTC()}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func (c *fakeClock) MS() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t.UnixMilli()
}

func openTestStore(t *testing.T, path string, clock *fakeClock, tweak func(*Options)) *Store {
	t.Helper()
	opts := Options{
		Path: path, Role: "mailbox-test", Now: clock.Now,
		RatePerMinute: -1, MaxPendingPerLane: -1,
	}
	if tweak != nil {
		tweak(&opts)
	}
	s, err := Open(context.Background(), opts)
	if err != nil {
		t.Fatalf("Open(%s): %v", path, err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func newTestStore(t *testing.T, tweak func(*Options)) (*Store, *fakeClock) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bridge.db")
	clock := newFakeClock()
	return openTestStore(t, path, clock, tweak), clock
}

func mustBind(t *testing.T, s *Store, in Binding) Binding {
	t.Helper()
	b, err := s.BindLane(context.Background(), in)
	if err != nil {
		t.Fatalf("BindLane(%+v): %v", in, err)
	}
	return b
}

func mustSend(t *testing.T, s *Store, in SendInput) SendResult {
	t.Helper()
	r, err := s.Send(context.Background(), in)
	if err != nil {
		t.Fatalf("Send(%+v): %v", in, err)
	}
	return r
}

func TestSendIdempotencySequenceAndValidation(t *testing.T) {
	ctx := context.Background()
	s, clock := newTestStore(t, nil)

	r1 := mustSend(t, s, SendInput{
		FromLane: "lane-a", IdempotencyKey: "k1", ToLane: "lane-b",
		Kind: KindRequest, Body: "hello", Trace: "trace-1",
		MetadataJSON: `{"n":1}`,
	})
	if r1.Duplicate || r1.Message.Seq != 1 || r1.Message.ChannelKey != "lane:lane-b" {
		t.Fatalf("r1=%+v", r1)
	}
	if r1.Message.CreatedAtMS != clock.MS() || r1.Message.BodyBytes != 5 || !r1.Message.AckRequired {
		t.Fatalf("message fields=%+v", r1.Message)
	}

	// Replay with the same (from_lane, idempotency_key) returns the original
	// message even if the caller changes fields, and allocates no new delivery.
	replay := mustSend(t, s, SendInput{
		FromLane: "lane-a", IdempotencyKey: "k1", ToLane: "lane-b",
		Kind: KindEvent, Body: "different",
	})
	if !replay.Duplicate || replay.Message.ID != r1.Message.ID ||
		replay.Message.Seq != 1 || replay.Message.Body != "hello" ||
		replay.Message.Kind != KindRequest {
		t.Fatalf("replay=%+v", replay)
	}
	stateB, err := s.State(ctx, "lane-b")
	if err != nil {
		t.Fatal(err)
	}
	if stateB.Pending != 1 || stateB.Unacked != 1 {
		t.Fatalf("lane-b state after duplicate=%+v", stateB)
	}

	r2 := mustSend(t, s, SendInput{
		FromLane: "lane-a", IdempotencyKey: "k2", ToLane: "lane-b",
		Kind: KindEvent, Body: "two", DisableAck: true,
	})
	if r2.Message.Seq != 2 || r2.Message.AckRequired {
		t.Fatalf("r2=%+v", r2)
	}
	// Idempotency is per (from_lane, idempotency_key), not per destination: a
	// reused key from the same sender returns the original even for a new peer.
	r3Dup := mustSend(t, s, SendInput{
		FromLane: "lane-a", IdempotencyKey: "k1", ToLane: "lane-c",
		Kind: KindEvent, Body: "c",
	})
	if !r3Dup.Duplicate || r3Dup.Message.ID != r1.Message.ID || r3Dup.Message.ToLane != "lane-b" {
		t.Fatalf("r3Dup=%+v", r3Dup)
	}
	// Sequence is per (from_lane, channel_key): a different destination stream
	// starts at seq 1, and the same idempotency key from another lane is new.
	r3 := mustSend(t, s, SendInput{
		FromLane: "lane-a", IdempotencyKey: "k3", ToLane: "lane-c",
		Kind: KindEvent, Body: "c",
	})
	if r3.Duplicate || r3.Message.Seq != 1 || r3.Message.ChannelKey != "lane:lane-c" {
		t.Fatalf("r3=%+v", r3)
	}
	r4 := mustSend(t, s, SendInput{
		FromLane: "lane-b", IdempotencyKey: "k1", ToLane: "lane-b",
		Kind: KindEvent, Body: "b",
	})
	if r4.Duplicate || r4.Message.Seq != 1 {
		t.Fatalf("r4=%+v", r4)
	}

	base := func() SendInput {
		return SendInput{
			FromLane: "lane-a", IdempotencyKey: "valid", ToLane: "lane-b",
			Kind: KindRequest, Body: "ok",
		}
	}
	secret := "cbt_ABCDEFGH12345678"
	cases := []struct {
		name   string
		mutate func(*SendInput)
	}{
		{"body too large", func(in *SendInput) { in.Body = strings.Repeat("x", MaxBodyBytes+1) }},
		{"body secret token", func(in *SendInput) { in.Body = "oops " + secret }},
		{"bad kind", func(in *SendInput) { in.Kind = "bogus" }},
		{"both destinations", func(in *SendInput) { in.Topic = "alerts" }},
		{"no destination", func(in *SendInput) { in.ToLane = "" }},
		{"bad payload scheme", func(in *SendInput) { in.PayloadRef = "http://example.test/x" }},
		{"payload userinfo", func(in *SendInput) { in.PayloadRef = "git://user:pass@example.test/repo" }},
		{"invalid metadata json", func(in *SendInput) { in.MetadataJSON = "{not-json" }},
		{"metadata secret", func(in *SendInput) { in.MetadataJSON = `{"token":"` + secret + `"}` }},
		{"expired at now", func(in *SendInput) { in.ExpiresAtMS = clock.MS() }},
		{"missing idempotency", func(in *SendInput) { in.IdempotencyKey = " " }},
		{"bad lane id", func(in *SendInput) { in.ToLane = "lane b" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := base()
			tc.mutate(&in)
			if _, err := s.Send(ctx, in); !errors.Is(err, ErrInvalid) {
				t.Fatalf("Send err=%v want ErrInvalid", err)
			}
		})
	}
}

func TestConcurrentSendSequenceUniqueAcrossHandles(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "bridge.db")
	clock := newFakeClock()
	s1 := openTestStore(t, path, clock, nil)
	s2 := openTestStore(t, path, clock, nil)

	const perHandle = 8
	total := perHandle * 2
	var wg sync.WaitGroup
	errCh := make(chan error, total)
	seqCh := make(chan int64, total)
	send := func(s *Store, prefix string, n int) {
		defer wg.Done()
		for i := 0; i < n; i++ {
			r, err := s.Send(ctx, SendInput{
				FromLane: "lane-a", IdempotencyKey: fmt.Sprintf("%s-%d", prefix, i),
				ToLane: "lane-b", Kind: KindEvent, Body: "x",
			})
			if err != nil {
				errCh <- err
				continue
			}
			seqCh <- r.Message.Seq
		}
	}
	wg.Add(2)
	go send(s1, "a", perHandle)
	go send(s2, "b", perHandle)
	wg.Wait()
	close(errCh)
	close(seqCh)
	for err := range errCh {
		t.Fatalf("concurrent send: %v", err)
	}
	seen := map[int64]bool{}
	for seq := range seqCh {
		if seen[seq] {
			t.Fatalf("duplicate sequence %d", seq)
		}
		seen[seq] = true
	}
	if len(seen) != total {
		t.Fatalf("got %d sequences, want %d", len(seen), total)
	}
	for seq := int64(1); seq <= int64(total); seq++ {
		if !seen[seq] {
			t.Fatalf("missing sequence %d (have %v)", seq, seen)
		}
	}
}

func TestAtLeastOncePollIdempotentAckAndStaleEpoch(t *testing.T) {
	ctx := context.Background()
	s, clock := newTestStore(t, nil)
	b1 := mustBind(t, s, Binding{LaneID: "lane-b", LeaseID: "lease-1", SessionID: "sess-1"})
	if b1.LeaseEpoch != 1 {
		t.Fatalf("first binding epoch=%d", b1.LeaseEpoch)
	}
	m1 := mustSend(t, s, SendInput{
		FromLane: "lane-a", IdempotencyKey: "k1", ToLane: "lane-b",
		Kind: KindRequest, Body: "one",
	}).Message
	m2 := mustSend(t, s, SendInput{
		FromLane: "lane-a", IdempotencyKey: "k2", ToLane: "lane-b",
		Kind: KindRequest, Body: "two",
	}).Message

	poll1, err := s.Poll(ctx, PollInput{LaneID: "lane-b", LeaseID: "lease-1", LeaseEpoch: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(poll1.Messages) != 2 || poll1.Messages[0].ID != m1.ID || poll1.Messages[1].ID != m2.ID {
		t.Fatalf("poll1=%+v", poll1)
	}
	if poll1.Messages[0].Delivery.Attempts != 1 || poll1.Messages[0].Delivery.State != DeliverySent {
		t.Fatalf("delivery1=%+v", poll1.Messages[0].Delivery)
	}
	if poll1.Cursors["lane:lane-a"] != 2 {
		t.Fatalf("poll1 cursors=%+v", poll1.Cursors)
	}
	d1, err := s.GetDelivery(ctx, m1.ID, "lane-b")
	if err != nil || d1.State != DeliverySent || d1.Attempts != 1 || d1.LeaseID != "lease-1" || d1.LeaseEpoch != 1 {
		t.Fatalf("delivery m1=%+v err=%v", d1, err)
	}

	// A second poll before ack returns both messages again (at-least-once).
	poll2, err := s.Poll(ctx, PollInput{LaneID: "lane-b", LeaseID: "lease-1", LeaseEpoch: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(poll2.Messages) != 2 || poll2.Messages[0].Delivery.Attempts != 2 || poll2.Messages[1].Delivery.Attempts != 2 {
		t.Fatalf("poll2=%+v", poll2)
	}

	ack1, err := s.Ack(ctx, AckInput{
		MessageID: m1.ID, LaneID: "lane-b", LeaseID: "lease-1", LeaseEpoch: 1,
		Result: ResultAccepted, DetailRef: "artifact://detail/1",
	})
	if err != nil || ack1.Idempotent || ack1.Ack.Result != ResultAccepted || ack1.Ack.AckedAtMS != clock.MS() {
		t.Fatalf("ack1=%+v err=%v", ack1, err)
	}
	firstAckedAt := ack1.Ack.AckedAtMS
	clock.Advance(time.Second)
	ack1Replay, err := s.Ack(ctx, AckInput{
		MessageID: m1.ID, LaneID: "lane-b", LeaseID: "lease-1", LeaseEpoch: 1,
		Result: ResultAccepted, DetailRef: "artifact://detail/1",
	})
	if err != nil || !ack1Replay.Idempotent || ack1Replay.Ack.AckedAtMS != firstAckedAt {
		t.Fatalf("ack1 replay=%+v err=%v", ack1Replay, err)
	}
	if _, err := s.Ack(ctx, AckInput{
		MessageID: m1.ID, LaneID: "lane-b", LeaseID: "lease-1", LeaseEpoch: 1,
		Result: ResultDone, DetailRef: "artifact://detail/1",
	}); !errors.Is(err, ErrAckConflict) {
		t.Fatalf("conflicting ack err=%v want ErrAckConflict", err)
	}
	if _, err := s.Ack(ctx, AckInput{
		MessageID: m1.ID, LaneID: "lane-b", LeaseID: "lease-1", LeaseEpoch: 1,
		Result: ResultAccepted, DetailRef: "artifact://detail/other",
	}); !errors.Is(err, ErrAckConflict) {
		t.Fatalf("detail conflict ack err=%v want ErrAckConflict", err)
	}
	st, err := s.State(ctx, "lane-b")
	if err != nil {
		t.Fatal(err)
	}
	if st.Acked != 1 || st.Unacked != 1 || st.Cursors["lane:lane-a"].LastSeqSeen != 2 ||
		st.Cursors["lane:lane-a"].LastSeqAcked != 1 {
		t.Fatalf("state after ack1=%+v", st)
	}

	// Acked message m1 is no longer returned; unacked m2 is, with attempts 3.
	poll3, err := s.Poll(ctx, PollInput{LaneID: "lane-b", LeaseID: "lease-1", LeaseEpoch: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(poll3.Messages) != 1 || poll3.Messages[0].ID != m2.ID || poll3.Messages[0].Delivery.Attempts != 3 {
		t.Fatalf("poll3=%+v", poll3)
	}

	// Rebind advances epoch and requeues the unacked delivery to the new lease.
	b2, err := s.RebindLane(ctx, "lane-b", "lease-2", "sess-2", "trace-2")
	if err != nil {
		t.Fatal(err)
	}
	if b2.LeaseEpoch != 2 || b2.LeaseID != "lease-2" {
		t.Fatalf("b2=%+v", b2)
	}
	d2, err := s.GetDelivery(ctx, m2.ID, "lane-b")
	if err != nil || d2.State != DeliveryPending || d2.LeaseID != "lease-2" ||
		d2.LeaseEpoch != 2 || d2.Attempts != 3 {
		t.Fatalf("delivery m2 after rebind=%+v err=%v", d2, err)
	}

	// Old epoch poll and ack are rejected, including a replay of an already
	// committed ack; the new epoch still receives m2 and can ack it.
	if _, err := s.Poll(ctx, PollInput{LaneID: "lane-b", LeaseID: "lease-1", LeaseEpoch: 1}); !errors.Is(err, ErrStaleLeaseEpoch) {
		t.Fatalf("old epoch poll err=%v want ErrStaleLeaseEpoch", err)
	}
	if _, err := s.Ack(ctx, AckInput{
		MessageID: m2.ID, LaneID: "lane-b", LeaseID: "lease-1", LeaseEpoch: 1, Result: ResultOK,
	}); !errors.Is(err, ErrStaleLeaseEpoch) {
		t.Fatalf("old epoch ack m2 err=%v want ErrStaleLeaseEpoch", err)
	}
	if _, err := s.Ack(ctx, AckInput{
		MessageID: m1.ID, LaneID: "lane-b", LeaseID: "lease-1", LeaseEpoch: 1,
		Result: ResultAccepted, DetailRef: "artifact://detail/1",
	}); !errors.Is(err, ErrStaleLeaseEpoch) {
		t.Fatalf("old epoch replay ack m1 err=%v want ErrStaleLeaseEpoch", err)
	}
	poll4, err := s.Poll(ctx, PollInput{LaneID: "lane-b", LeaseID: "lease-2", LeaseEpoch: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(poll4.Messages) != 1 || poll4.Messages[0].ID != m2.ID ||
		poll4.Messages[0].Delivery.Attempts != 4 ||
		poll4.Messages[0].Delivery.LeaseID != "lease-2" ||
		poll4.Messages[0].Delivery.LeaseEpoch != 2 {
		t.Fatalf("poll4=%+v", poll4)
	}
	ack2, err := s.Ack(ctx, AckInput{
		MessageID: m2.ID, LaneID: "lane-b", LeaseID: "lease-2", LeaseEpoch: 2,
		Result: ResultDone, DetailRef: "git://refs/heads/fix/x",
	})
	if err != nil || ack2.Idempotent || ack2.Ack.Result != ResultDone {
		t.Fatalf("ack2=%+v err=%v", ack2, err)
	}
	ack2Replay, err := s.Ack(ctx, AckInput{
		MessageID: m2.ID, LaneID: "lane-b", LeaseID: "lease-2", LeaseEpoch: 2,
		Result: ResultDone, DetailRef: "git://refs/heads/fix/x",
	})
	if err != nil || !ack2Replay.Idempotent {
		t.Fatalf("ack2 replay=%+v err=%v", ack2Replay, err)
	}
	st, err = s.State(ctx, "lane-b")
	if err != nil {
		t.Fatal(err)
	}
	if st.Acked != 2 || st.Unacked != 0 || st.Cursors["lane:lane-a"].LastSeqAcked != 2 {
		t.Fatalf("final state=%+v", st)
	}

	if _, err := s.Ack(ctx, AckInput{
		MessageID: "missing", LaneID: "lane-b", LeaseID: "lease-2", LeaseEpoch: 2, Result: ResultOK,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing message ack err=%v want ErrNotFound", err)
	}
	if _, err := s.Ack(ctx, AckInput{
		MessageID: m2.ID, LaneID: "lane-b", LeaseID: "lease-2", LeaseEpoch: 2, Result: "weird",
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid result ack err=%v want ErrInvalid", err)
	}
}

func TestTTLExpiryDeadLetterFlagAndRetryExhaustion(t *testing.T) {
	ctx := context.Background()
	s, clock := newTestStore(t, func(o *Options) { o.MaxAttempts = 2 })
	mustBind(t, s, Binding{LaneID: "lane-b", LeaseID: "lease-1"})

	exp := mustSend(t, s, SendInput{
		FromLane: "lane-a", IdempotencyKey: "exp", ToLane: "lane-b",
		Kind: KindEvent, Body: "expires", ExpiresAtMS: clock.MS() + 1000,
	}).Message
	clock.Advance(time.Second)
	sr, err := s.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sr.Expired != 1 || sr.DeadLettered != 0 {
		t.Fatalf("sweep expiry=%+v", sr)
	}
	dexp, err := s.GetDelivery(ctx, exp.ID, "lane-b")
	if err != nil || dexp.State != DeliveryExpired || !dexp.DeadLetter || dexp.LastError != "expired" {
		t.Fatalf("expired delivery=%+v err=%v", dexp, err)
	}
	mexp, err := s.GetMessage(ctx, exp.ID)
	if err != nil || !mexp.DeadLetter || mexp.DeadLetterReason != "expired" || mexp.DeadLetterAtMS != clock.MS() {
		t.Fatalf("expired message=%+v err=%v", mexp, err)
	}
	if _, err := s.Ack(ctx, AckInput{
		MessageID: exp.ID, LaneID: "lane-b", LeaseID: "lease-1", LeaseEpoch: 1, Result: ResultOK,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("ack expired err=%v want ErrConflict", err)
	}
	if p, err := s.Poll(ctx, PollInput{LaneID: "lane-b"}); err != nil || len(p.Messages) != 0 {
		t.Fatalf("poll expired=%+v err=%v", p, err)
	}

	retry := mustSend(t, s, SendInput{
		FromLane: "lane-a", IdempotencyKey: "retry", ToLane: "lane-b",
		Kind: KindEvent, Body: "retry",
	}).Message
	for i := 1; i <= 2; i++ {
		p, err := s.Poll(ctx, PollInput{LaneID: "lane-b"})
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Messages) != 1 || p.Messages[0].ID != retry.ID || p.Messages[0].Delivery.Attempts != i {
			t.Fatalf("poll retry %d=%+v", i, p)
		}
	}
	sr, err = s.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sr.DeadLettered != 1 {
		t.Fatalf("sweep retry=%+v", sr)
	}
	dretry, err := s.GetDelivery(ctx, retry.ID, "lane-b")
	if err != nil || dretry.State != DeliveryDead || !dretry.DeadLetter ||
		dretry.LastError != "max_attempts_exceeded" {
		t.Fatalf("dead delivery=%+v err=%v", dretry, err)
	}
	mretry, err := s.GetMessage(ctx, retry.ID)
	if err != nil || !mretry.DeadLetter || mretry.DeadLetterReason != "max_attempts_exceeded" {
		t.Fatalf("dead message=%+v err=%v", mretry, err)
	}
	if p, err := s.Poll(ctx, PollInput{LaneID: "lane-b"}); err != nil || len(p.Messages) != 0 {
		t.Fatalf("poll dead=%+v err=%v", p, err)
	}
	st, err := s.State(ctx, "lane-b")
	if err != nil || st.DeadLetter != 2 || st.Unacked != 0 {
		t.Fatalf("state after dead/expired=%+v err=%v", st, err)
	}

	// Control/handoff messages are retained until TTL even when polled more
	// than MaxAttempts; they expire rather than entering retry-cap dead state.
	ctrl := mustSend(t, s, SendInput{
		FromLane: "lane-a", IdempotencyKey: "ctrl", ToLane: "lane-b",
		Kind: KindControl, Body: "keep", ExpiresAtMS: clock.MS() + 5000,
	}).Message
	for i := 1; i <= 2; i++ {
		p, err := s.Poll(ctx, PollInput{LaneID: "lane-b"})
		if err != nil || len(p.Messages) != 1 || p.Messages[0].ID != ctrl.ID ||
			p.Messages[0].Delivery.Attempts != i {
			t.Fatalf("poll control %d=%+v err=%v", i, p, err)
		}
	}
	sr, err = s.Sweep(ctx)
	if err != nil || sr.DeadLettered != 0 || sr.Expired != 0 {
		t.Fatalf("sweep control before TTL=%+v err=%v", sr, err)
	}
	dctrl, err := s.GetDelivery(ctx, ctrl.ID, "lane-b")
	if err != nil || dctrl.State != DeliverySent || dctrl.DeadLetter || dctrl.Attempts != 2 {
		t.Fatalf("control delivery before TTL=%+v err=%v", dctrl, err)
	}
	clock.Advance(5 * time.Second)
	sr, err = s.Sweep(ctx)
	if err != nil || sr.Expired != 1 || sr.DeadLettered != 0 {
		t.Fatalf("sweep control at TTL=%+v err=%v", sr, err)
	}
	dctrl, err = s.GetDelivery(ctx, ctrl.ID, "lane-b")
	if err != nil || dctrl.State != DeliveryExpired || !dctrl.DeadLetter {
		t.Fatalf("control delivery at TTL=%+v err=%v", dctrl, err)
	}

	manual := mustSend(t, s, SendInput{
		FromLane: "lane-a", IdempotencyKey: "manual", ToLane: "lane-b",
		Kind: KindControl, Body: "manual",
	}).Message
	if err := s.MarkDeadLetter(ctx, manual.ID, "lane-b", "operator stopped"); err != nil {
		t.Fatal(err)
	}
	mmanual, err := s.GetMessage(ctx, manual.ID)
	if err != nil || !mmanual.DeadLetter || mmanual.DeadLetterReason != "operator stopped" {
		t.Fatalf("manual dead message=%+v err=%v", mmanual, err)
	}
	dmanual, err := s.GetDelivery(ctx, manual.ID, "lane-b")
	if err != nil || dmanual.State != DeliveryDead || !dmanual.DeadLetter || dmanual.LastError != "operator stopped" {
		t.Fatalf("manual dead delivery=%+v err=%v", dmanual, err)
	}

	acked := mustSend(t, s, SendInput{
		FromLane: "lane-a", IdempotencyKey: "acked", ToLane: "lane-b",
		Kind: KindControl, Body: "acked",
	}).Message
	if p, err := s.Poll(ctx, PollInput{LaneID: "lane-b"}); err != nil || len(p.Messages) != 1 || p.Messages[0].ID != acked.ID {
		t.Fatalf("poll acked candidate=%+v err=%v", p, err)
	}
	if _, err := s.Ack(ctx, AckInput{
		MessageID: acked.ID, LaneID: "lane-b", LeaseID: "lease-1", LeaseEpoch: 1, Result: ResultOK,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkDeadLetter(ctx, acked.ID, "lane-b", "late"); !errors.Is(err, ErrConflict) {
		t.Fatalf("dead-letter acked err=%v want ErrConflict", err)
	}
}

func TestHandoffPackageRoundTripAndValidation(t *testing.T) {
	ctx := context.Background()
	s, clock := newTestStore(t, nil)
	mustBind(t, s, Binding{LaneID: "lane-b", LeaseID: "lease-1"})

	in := HandoffInput{
		FromLane: "lane-a", ToLane: "lane-b", IdempotencyKey: "handoff-1",
		CorrelationID: "task-77", PayloadRef: "git://refs/heads/fix/task-77",
		Body: "state ready", Trace: "trace-h", ExpiresAtMS: clock.MS() + 60_000,
		Package: HandoffPackage{
			TaskID: "T-77", StateRef: "artifact://runs/T-77/state.tar",
			Branch: "fix/task-77", Commit: "a34bb76",
			Cursor: map[string]int64{"lane:lane-a": 7, "topic:alerts": 2},
		},
	}
	res, err := s.SendHandoff(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if res.Duplicate || res.Message.Kind != KindHandoff || res.Message.ChannelKey != "lane:lane-b" ||
		res.Message.Seq != 1 || !res.Message.AckRequired {
		t.Fatalf("handoff send=%+v", res)
	}
	pkg, err := ParseHandoffPackage(res.Message)
	if err != nil {
		t.Fatal(err)
	}
	if pkg.TaskID != "T-77" || pkg.StateRef != in.Package.StateRef || pkg.FromLane != "lane-a" ||
		pkg.Branch != "fix/task-77" || pkg.Commit != "a34bb76" ||
		pkg.Cursor["lane:lane-a"] != 7 || pkg.Cursor["topic:alerts"] != 2 ||
		pkg.CreatedMS != clock.MS() {
		t.Fatalf("handoff package=%+v", pkg)
	}
	replay, err := s.SendHandoff(ctx, in)
	if err != nil || !replay.Duplicate || replay.Message.ID != res.Message.ID {
		t.Fatalf("handoff replay=%+v err=%v", replay, err)
	}
	poll, err := s.Poll(ctx, PollInput{LaneID: "lane-b"})
	if err != nil || len(poll.Messages) != 1 || poll.Messages[0].ID != res.Message.ID {
		t.Fatalf("handoff poll=%+v err=%v", poll, err)
	}
	pkg2, err := ParseHandoffPackage(poll.Messages[0])
	if err != nil {
		t.Fatalf("parse polled handoff: %v", err)
	}
	if pkg2.TaskID != pkg.TaskID || pkg2.StateRef != pkg.StateRef ||
		pkg2.FromLane != pkg.FromLane || pkg2.Branch != pkg.Branch ||
		pkg2.Commit != pkg.Commit || pkg2.CreatedMS != pkg.CreatedMS ||
		pkg2.Cursor["lane:lane-a"] != 7 || pkg2.Cursor["topic:alerts"] != 2 {
		t.Fatalf("polled handoff=%+v want %+v", pkg2, pkg)
	}

	badCases := []struct {
		name   string
		mutate func(*HandoffInput)
	}{
		{"missing task_id", func(h *HandoffInput) { h.Package.TaskID = "" }},
		{"missing state_ref", func(h *HandoffInput) { h.Package.StateRef = "" }},
		{"from_lane mismatch", func(h *HandoffInput) { h.Package.FromLane = "lane-z" }},
		{"bad cursor key", func(h *HandoffInput) { h.Package.Cursor = map[string]int64{"": 1} }},
		{"negative cursor", func(h *HandoffInput) { h.Package.Cursor = map[string]int64{"lane:lane-a": -1} }},
		{"secret state_ref", func(h *HandoffInput) { h.Package.StateRef = "artifact://cbt_ABCDEFGH12345678" }},
		{"bad to_lane", func(h *HandoffInput) { h.ToLane = "lane b" }},
		{"bad payload ref", func(h *HandoffInput) { h.PayloadRef = "http://example.test/x" }},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			bad := in
			bad.IdempotencyKey = "bad-" + tc.name
			tc.mutate(&bad)
			if _, err := s.SendHandoff(ctx, bad); !errors.Is(err, ErrInvalid) {
				t.Fatalf("SendHandoff err=%v want ErrInvalid", err)
			}
		})
	}
	if _, err := ParseHandoffPackage(Message{Kind: KindEvent}); err == nil {
		t.Fatal("ParseHandoffPackage on non-handoff should fail")
	}
}

func TestTopicFanoutSubscriptionsAndCursors(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t, nil)
	bB := mustBind(t, s, Binding{LaneID: "lane-b", LeaseID: "lease-b"})
	bC := mustBind(t, s, Binding{LaneID: "lane-c", LeaseID: "lease-c"})
	if err := s.Subscribe(ctx, "lane-b", "alerts", "cap-b"); err != nil {
		t.Fatal(err)
	}
	if err := s.Subscribe(ctx, "lane-b", "alerts", "cap-b2"); err != nil {
		t.Fatal(err)
	}
	if err := s.Subscribe(ctx, "lane-c", "alerts", "cap-c"); err != nil {
		t.Fatal(err)
	}

	t1 := mustSend(t, s, SendInput{
		FromLane: "lane-a", IdempotencyKey: "t1", Topic: "alerts", Kind: KindEvent, Body: "one",
	}).Message
	t2 := mustSend(t, s, SendInput{
		FromLane: "lane-a", IdempotencyKey: "t2", Topic: "alerts", Kind: KindEvent, Body: "two",
	}).Message
	if t1.Seq != 1 || t1.ChannelKey != "topic:alerts" || t2.Seq != 2 {
		t.Fatalf("topic messages t1=%+v t2=%+v", t1, t2)
	}
	pB, err := s.Poll(ctx, PollInput{LaneID: "lane-b", LeaseID: bB.LeaseID, LeaseEpoch: bB.LeaseEpoch})
	if err != nil {
		t.Fatal(err)
	}
	if len(pB.Messages) != 2 || pB.Messages[0].ID != t1.ID || pB.Messages[1].ID != t2.ID {
		t.Fatalf("lane-b poll=%+v", pB)
	}
	if pB.Cursors["topic:alerts"] != 2 {
		t.Fatalf("lane-b cursors=%+v", pB.Cursors)
	}
	for _, m := range pB.Messages {
		if _, err := s.Ack(ctx, AckInput{
			MessageID: m.ID, LaneID: "lane-b", LeaseID: bB.LeaseID, LeaseEpoch: bB.LeaseEpoch,
			Result: ResultDone,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Unsubscribing affects future sends only; lane-c keeps t1/t2 deliveries.
	if err := s.Unsubscribe(ctx, "lane-c", "alerts"); err != nil {
		t.Fatal(err)
	}
	if err := s.Unsubscribe(ctx, "lane-c", "alerts"); err != nil {
		t.Fatal(err)
	}
	t3 := mustSend(t, s, SendInput{
		FromLane: "lane-a", IdempotencyKey: "t3", Topic: "alerts", Kind: KindEvent, Body: "three",
	}).Message
	if t3.Seq != 3 {
		t.Fatalf("t3 seq=%d want 3", t3.Seq)
	}
	pB, err = s.Poll(ctx, PollInput{LaneID: "lane-b", LeaseID: bB.LeaseID, LeaseEpoch: bB.LeaseEpoch})
	if err != nil || len(pB.Messages) != 1 || pB.Messages[0].ID != t3.ID {
		t.Fatalf("lane-b poll after t3=%+v err=%v", pB, err)
	}
	if _, err := s.Ack(ctx, AckInput{
		MessageID: t3.ID, LaneID: "lane-b", LeaseID: bB.LeaseID, LeaseEpoch: bB.LeaseEpoch,
		Result: ResultDone,
	}); err != nil {
		t.Fatal(err)
	}
	stB, err := s.State(ctx, "lane-b")
	if err != nil || stB.Cursors["topic:alerts"].LastSeqSeen != 3 ||
		stB.Cursors["topic:alerts"].LastSeqAcked != 3 || len(stB.Subscriptions) != 1 ||
		stB.Subscriptions[0] != "alerts" {
		t.Fatalf("lane-b state=%+v err=%v", stB, err)
	}
	pC, err := s.Poll(ctx, PollInput{LaneID: "lane-c", LeaseID: bC.LeaseID, LeaseEpoch: bC.LeaseEpoch})
	if err != nil || len(pC.Messages) != 2 || pC.Messages[0].ID != t1.ID || pC.Messages[1].ID != t2.ID {
		t.Fatalf("lane-c poll=%+v err=%v", pC, err)
	}
	stC, err := s.State(ctx, "lane-c")
	if err != nil || stC.Unacked != 2 || len(stC.Subscriptions) != 0 {
		t.Fatalf("lane-c state=%+v err=%v", stC, err)
	}
}

func TestPollPreservesPerStreamOrderAndGapDetection(t *testing.T) {
	ctx := context.Background()
	s, _ := newTestStore(t, nil)
	mustBind(t, s, Binding{LaneID: "lane-b", LeaseID: "lease-b"})
	mustSend(t, s, SendInput{FromLane: "lane-a", IdempotencyKey: "a1", ToLane: "lane-b", Kind: KindEvent})
	mustSend(t, s, SendInput{FromLane: "lane-c", IdempotencyKey: "c1", ToLane: "lane-b", Kind: KindEvent})
	mustSend(t, s, SendInput{FromLane: "lane-a", IdempotencyKey: "a2", ToLane: "lane-b", Kind: KindEvent})
	mustSend(t, s, SendInput{FromLane: "lane-c", IdempotencyKey: "c2", ToLane: "lane-b", Kind: KindEvent})
	p, err := s.Poll(ctx, PollInput{LaneID: "lane-b", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Messages) != 4 {
		t.Fatalf("poll len=%d want 4", len(p.Messages))
	}
	seqByStream := map[string][]int64{}
	for _, m := range p.Messages {
		key := m.FromLane + "/" + m.ChannelKey
		seqByStream[key] = append(seqByStream[key], m.Seq)
	}
	for _, stream := range []string{"lane-a/lane:lane-b", "lane-c/lane:lane-b"} {
		got := seqByStream[stream]
		if len(got) != 2 || got[0] != 1 || got[1] != 2 {
			t.Fatalf("stream %s seqs=%v want [1 2]", stream, got)
		}
	}
	if p.Cursors["lane:lane-a"] != 2 || p.Cursors["lane:lane-c"] != 2 {
		t.Fatalf("cursors=%+v", p.Cursors)
	}
	if gaps := DetectSequenceGaps(p.Messages); len(gaps) != 0 {
		t.Fatalf("unexpected gaps=%+v", gaps)
	}
	gaps := DetectSequenceGaps([]Message{
		{FromLane: "lane-a", ChannelKey: "lane:lane-b", Seq: 1},
		{FromLane: "lane-a", ChannelKey: "lane:lane-b", Seq: 3},
		{FromLane: "lane-c", ChannelKey: "lane:lane-b", Seq: 1},
	})
	got := gaps["lane-a/lane:lane-b"]
	if len(gaps) != 1 || len(got) != 1 || got[0] != 2 {
		t.Fatalf("gaps=%+v want lane-a missing [2]", gaps)
	}
}

func TestRateLimitPendingCapAndNoSecretPersistence(t *testing.T) {
	ctx := context.Background()
	s, clock := newTestStore(t, func(o *Options) {
		o.RatePerMinute = 2
		o.MaxPendingPerLane = 2
	})
	for _, key := range []string{"k1", "k2"} {
		mustSend(t, s, SendInput{
			FromLane: "lane-a", IdempotencyKey: key, ToLane: "lane-b",
			Kind: KindEvent, Body: "ok",
		})
	}
	if _, err := s.Send(ctx, SendInput{
		FromLane: "lane-a", IdempotencyKey: "k3", ToLane: "lane-b",
		Kind: KindEvent, Body: "limited",
	}); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("rate limit err=%v want ErrRateLimited", err)
	}
	// Duplicate replay stays idempotent even while the sender is over quota.
	if dup := mustSend(t, s, SendInput{
		FromLane: "lane-a", IdempotencyKey: "k1", ToLane: "lane-b",
		Kind: KindEvent, Body: "ok",
	}); !dup.Duplicate {
		t.Fatalf("duplicate while limited=%+v", dup)
	}
	clock.Advance(61 * time.Second)
	// Recipient lane-b already has 2 pending; the per-lane pending cap rejects
	// k3 even after the rolling minute resets.
	if _, err := s.Send(ctx, SendInput{
		FromLane: "lane-a", IdempotencyKey: "k3", ToLane: "lane-b",
		Kind: KindEvent, Body: "limited",
	}); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("pending cap err=%v want ErrRateLimited", err)
	}
	// A different recipient is unaffected by lane-b's pending cap.
	mustSend(t, s, SendInput{
		FromLane: "lane-a", IdempotencyKey: "k3", ToLane: "lane-c",
		Kind: KindEvent, Body: "ok",
	})

	secret := "cbt_SECRETTOKEN123456"
	before, err := s.State(ctx, "lane-b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(ctx, SendInput{
		FromLane: "lane-a", IdempotencyKey: "secret-key", ToLane: "lane-b",
		Kind: KindEvent, Body: "leak " + secret,
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("secret body err=%v want ErrInvalid", err)
	}
	if _, err := s.Send(ctx, SendInput{
		FromLane: "lane-a", IdempotencyKey: "secret-key", ToLane: "lane-b",
		Kind: KindEvent, Body: "ok", PayloadRef: "git://user:" + secret + "@example.test/repo",
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("secret payload_ref err=%v want ErrInvalid", err)
	}
	var count int
	if err := s.db.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM messages`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("messages count=%d want 3 (rejected sends must not persist)", count)
	}
	after, err := s.State(ctx, "lane-b")
	if err != nil {
		t.Fatal(err)
	}
	if after.Pending != before.Pending {
		t.Fatalf("rejected sends changed lane-b state: before=%+v after=%+v", before, after)
	}
}
