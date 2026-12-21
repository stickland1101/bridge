package session

// 读游标契约单测（GUGU-READ-CURSOR-DONE）：
//   - 后到的进度点不得越过前面未确认的段（gap）；
//   - 只有带租约/会话/内容指纹的回执能推进；
//   - SessionStart / Stop / compact / turn_end 不是证据。

import (
	"errors"
	"testing"
)

func testTranscript(n int) []byte {
	data := []byte("{\"type\":\"session\",\"id\":\"sid-1\",\"cwd\":\"/a\"}\n")
	for i := 0; i < n; i++ {
		data = append(data, []byte("{\"type\":\"message\",\"id\":\"m"+string(rune('a'+i))+"\"}\n")...)
	}
	return data
}

func testHash(t *testing.T, data []byte, from, to int64) string {
	t.Helper()
	h, err := HashDelivered(data, from, to)
	if err != nil {
		t.Fatalf("HashDelivered(%d,%d): %v", from, to, err)
	}
	return h
}

func ackFor(t *testing.T, data []byte, from, to int64) DeliveryAck {
	t.Helper()
	return DeliveryAck{
		Lease: "lease-b", SessionID: "sid-1", Kind: DeliveryKindSessionLoad,
		From: from, To: to, Hash: testHash(t, data, from, to),
	}
}

func TestReadCursorGapDoesNotSkipUnconfirmedSegments(t *testing.T) {
	data := testTranscript(10)
	var c ReadCursor

	// 后到的进度点 [4,8) 不能越过尚未确认的 [0,4)。
	if err := c.Advance(ackFor(t, data, 4, 8), testHash(t, data, 4, 8)); !errors.Is(err, ErrDeliveryGap) {
		t.Fatalf("越 gap 的回执应被拒绝，得到 %v", err)
	}
	if c.Delivered != 0 {
		t.Fatalf("gap 未补时 Delivered=%d，want 0", c.Delivered)
	}
	if c.PendingCount() != 1 {
		t.Fatalf("后到回执应暂存，pending=%d", c.PendingCount())
	}
	if _, err := c.ResumePoint(8); !errors.Is(err, ErrSourceAhead) {
		t.Fatalf("源端 8 行但只投递 0 行，ResumePoint 应报源端 gap，得到 %v", err)
	}

	// 先补前面的段；后到回执必须立即接上，而不是跳过或丢弃。
	if err := c.Advance(ackFor(t, data, 0, 4), testHash(t, data, 0, 4)); err != nil {
		t.Fatalf("补 gap 失败: %v", err)
	}
	if c.Delivered != 8 || c.PendingCount() != 0 {
		t.Fatalf("补 gap 后应连续推进到 8，得到 Delivered=%d pending=%d", c.Delivered, c.PendingCount())
	}
	if point, err := c.ResumePoint(8); err != nil || point != 8 {
		t.Fatalf("ResumePoint = %d, %v; want 8, nil", point, err)
	}

	// 再来一条更高的进度点，但起点仍与已投递前缀不连续：依旧不能跳读。
	if err := c.Advance(ackFor(t, data, 7, 10), testHash(t, data, 7, 10)); !errors.Is(err, ErrDeliveryInvalid) {
		t.Fatalf("起点落后于 Delivered 且越过它的回执应拒绝，得到 %v", err)
	}
	if c.Delivered != 8 {
		t.Fatalf("拒绝后 Delivered 被改动: %d", c.Delivered)
	}
}

func TestDeliveryEvidenceOnlyAdvancesOnReceipt(t *testing.T) {
	data := testTranscript(4)
	good := ackFor(t, data, 0, 4)
	var c ReadCursor

	for _, kind := range []string{"SessionStart", "Stop", "compact", "turn_end", "transcript_growth", "file_exists"} {
		bad := good
		bad.Kind = kind
		if err := c.Advance(bad, bad.Hash); !errors.Is(err, ErrNotDeliveryEvidence) {
			t.Fatalf("%s 不应算已投递证据，得到 %v", kind, err)
		}
	}
	if c.Delivered != 0 {
		t.Fatalf("非证据事件推进了游标: %d", c.Delivered)
	}
	if !IsDeliveryEvidence(DeliveryKindSegment) || !IsDeliveryEvidence(DeliveryKindSessionLoad) {
		t.Fatal("白名单回执应算证据")
	}

	// 回执必须绑定目标租约与会话。
	wrongLease := good
	wrongLease.Lease = ""
	if err := c.Advance(wrongLease, wrongLease.Hash); !errors.Is(err, ErrDeliveryInvalid) {
		t.Fatalf("缺租约的回执应拒绝，得到 %v", err)
	}
	// 回执与实际投递内容不一致：不推进。
	if err := c.Advance(good, "deadbeef"); !errors.Is(err, ErrDeliveryHash) {
		t.Fatalf("hash 不符应拒绝，得到 %v", err)
	}
	if err := c.Advance(good, good.Hash); err != nil {
		t.Fatalf("有效回执应推进: %v", err)
	}
	if c.Delivered != 4 {
		t.Fatalf("Delivered=%d, want 4", c.Delivered)
	}
}
