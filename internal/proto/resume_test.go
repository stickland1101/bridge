package proto

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestLegacyFrameTypesUnchanged(t *testing.T) {
	// 向后兼容的硬约束：热路径帧类型值绝不能变。
	want := map[string]byte{
		"stdin": TypeStdin, "stdout": TypeStdout, "stderr": TypeStderr,
		"exit": TypeExit, "meta": TypeMeta, "ctrl": TypeCtrl,
	}
	exp := map[string]byte{"stdin": 0x01, "stdout": 0x02, "stderr": 0x03, "exit": 0x04, "meta": 0x06, "ctrl": 0x07}
	for k, v := range want {
		if v != exp[k] {
			t.Fatalf("%s 类型值漂移: got 0x%02x want 0x%02x", k, v, exp[k])
		}
	}
	// 新类型不与旧类型冲突。
	for _, nt := range []byte{TypeHello, TypeWelcome, TypeSeq, TypeSnapshot, TypeHeartbeat} {
		for _, ot := range exp {
			if nt == ot {
				t.Fatalf("新类型 0x%02x 与旧类型冲突", nt)
			}
		}
	}
}

func TestHelloRoundTrip(t *testing.T) {
	in := Hello{SessionID: "s-123", ResumeToken: "tok", LastSeen: 42, Protocol: ProtocolVersion, CommandID: "cmd-1"}
	f := HelloFrame(in)
	if f[0] != TypeHello {
		t.Fatalf("帧类型错误: 0x%02x", f[0])
	}
	out, err := ParseHello(f[1:])
	if err != nil {
		t.Fatal(err)
	}
	if out != in {
		t.Fatalf("Hello 往返不一致: got %+v want %+v", out, in)
	}
}

func TestWelcomeRoundTrip(t *testing.T) {
	in := Welcome{SessionID: "s-1", Resumed: true, Head: 99, Reason: "ok"}
	out, err := ParseWelcome(WelcomeFrame(in)[1:])
	if err != nil || out != in {
		t.Fatalf("Welcome 往返不一致: got %+v err=%v", out, err)
	}
}

func TestHeartbeatRoundTrip(t *testing.T) {
	in := Heartbeat{TS: 1700000000123456789, RTT: 23456}
	out, err := ParseHeartbeat(HeartbeatFrame(in)[1:])
	if err != nil || out != in {
		t.Fatalf("Heartbeat 往返不一致: got %+v err=%v", out, err)
	}
}

func TestSnapshotRoundTrip(t *testing.T) {
	in := Snapshot{SessionID: "s-1", Head: 7, Payload: []byte("hello\x00world")}
	out, err := ParseSnapshot(SnapshotFrame(in)[1:])
	if err != nil {
		t.Fatal(err)
	}
	if out.SessionID != in.SessionID || out.Head != in.Head || !bytes.Equal(out.Payload, in.Payload) {
		t.Fatalf("Snapshot 往返不一致: got %+v", out)
	}
}

func TestSeqFrameBigEndian(t *testing.T) {
	for _, seq := range []uint64{0, 1, 255, 256, 1 << 32, ^uint64(0)} {
		f := SeqFrame(seq)
		if f[0] != TypeSeq {
			t.Fatalf("帧类型错误")
		}
		if got := binary.BigEndian.Uint64(f[1:9]); got != seq {
			t.Fatalf("seq=%d 编码错误: got %d", seq, got)
		}
		out, ok := ParseSeq(f[1:])
		if !ok || out != seq {
			t.Fatalf("seq=%d 解析错误: got %d ok=%v", seq, out, ok)
		}
	}
}

func TestParseSeqShort(t *testing.T) {
	if _, ok := ParseSeq([]byte{1, 2, 3}); ok {
		t.Fatal("短帧应解析失败")
	}
}
