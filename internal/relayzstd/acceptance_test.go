package relayzstd_test

// 验收（fail-first）：流级 zstd 的压缩比、双向流式、断连/半帧、已压缩直通、
// 延迟预算。脚本 scripts/acceptance/relay_zstd.sh 独立复跑。
//
// 这些断言在实现存在之前会编译失败（relayzstd 包/API 尚未落地），这就是
// 本 lane 的 FAIL 证据；实现后同一脚本必须 PASS。

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand"
	"net"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/relayzstd"
)

// memConn 是测试用的内存 net.Conn：Write 追加，Read 消费；无并发时序噪声。
type memConn struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	closed bool
}

func (c *memConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.buf.Len() == 0 {
		if c.closed {
			return 0, io.EOF
		}
		return 0, io.EOF
	}
	return c.buf.Read(p)
}

func (c *memConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, net.ErrClosed
	}
	return c.buf.Write(p)
}

func (c *memConn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	return nil
}

func (c *memConn) LocalAddr() net.Addr                { return memAddr("local") }
func (c *memConn) RemoteAddr() net.Addr               { return memAddr("remote") }
func (c *memConn) SetDeadline(t time.Time) error      { return nil }
func (c *memConn) SetReadDeadline(t time.Time) error  { return nil }
func (c *memConn) SetWriteDeadline(t time.Time) error { return nil }

func (c *memConn) bytes() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.buf.Bytes()...)
}

type memAddr string

func (a memAddr) Network() string { return "mem" }
func (a memAddr) String() string  { return string(a) }

type closeWriter interface{ CloseWrite() error }

func closeWrite(t *testing.T, c net.Conn) {
	t.Helper()
	cw, ok := c.(closeWriter)
	if !ok {
		t.Fatalf("%T does not implement CloseWrite", c)
	}
	if err := cw.CloseWrite(); err != nil {
		t.Fatalf("CloseWrite: %v", err)
	}
}

// acceptancePayload 模拟真实租约会话 JSON：混合多轮助手指令、工具日志、
// 代码片段、递增 id/路径，以及约 1/5 的不可压缩工具输出（base64 二进制）。
// 不全是重复文本，避免把压缩比测得过于乐观。
func acceptancePayload(n int) []byte {
	var b bytes.Buffer
	r := rand.New(rand.NewSource(11))
	paths := []string{
		"/work/bridge/internal/relay/relay.go", "/work/bridge/internal/tunnel/tunnel.go",
		"/work/bridge/cmd/bridge/serve.go", "/work/bridge/internal/relayzstd/relayzstd.go",
	}
	b.WriteString(`{"type":"session","id":"01JRELAY","messages":[`)
	for i := 0; b.Len() < n; i++ {
		p := paths[i%len(paths)]
		switch i % 5 {
		case 0:
			fmt.Fprintf(&b, `{"role":"assistant","seq":%d,"content":"I will inspect %s (revision %d) and run the focused test before changing the forwarding path."},`, i, p, i)
		case 1:
			fmt.Fprintf(&b, `{"role":"tool","name":"bash","seq":%d,"content":"$ go test ./internal/relay -run TestForward\nok  \tgithub.com/stickland1101/bridge/internal/relay\t%d.%03ds\n# stream %d forwarded %d bytes"},`, i, i%9, i%1000, i, i*1024)
		case 2:
			fmt.Fprintf(&b, `{"role":"tool","name":"read","seq":%d,"content":"%s:%d: func (s *Server) handleConn(conn net.Conn, name string, f fence) {\n\tst, err := ag.mux.Open()\n\t// forward bytes unchanged\n}"},`, i, p, 2289+i)
		case 3:
			fmt.Fprintf(&b, `{"role":"assistant","seq":%d,"content":"Analysis %d: the relay is a byte-transparent aggregation point; compression must stay on the stream face and never parse business bytes. Next step: verify counter %d."},`, i, i, i)
		case 4:
			blob := make([]byte, 96)
			_, _ = r.Read(blob)
			fmt.Fprintf(&b, `{"role":"tool","name":"image","seq":%d,"content":"%s"},`, i, base64.StdEncoding.EncodeToString(blob))
		}
	}
	b.WriteString(`],"usage":{"input_tokens":12345,"output_tokens":678}}`)
	return b.Bytes()
}

func incompressiblePayload(n int) []byte {
	r := rand.New(rand.NewSource(7))
	p := make([]byte, n)
	r.Read(p)
	return p
}

func TestAcceptanceRoundTripCompressionRatio(t *testing.T) {
	cfg := relayzstd.Config{Level: 3, MaxFrame: 32 << 10}
	wire := &memConn{}
	wstats, rstats := relayzstd.NewStats(), relayzstd.NewStats()
	w := relayzstd.NewConn(wire, cfg, wstats)
	r := relayzstd.NewConn(wire, cfg, rstats)

	payload := acceptancePayload(1 << 20)
	if _, err := w.Write(payload); err != nil {
		t.Fatalf("write: %v", err)
	}
	closeWrite(t, w)
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("round trip mismatch: got %d want %d", len(got), len(payload))
	}
	ws := wstats.Snapshot()
	if ws.PayloadOut != uint64(len(payload)) {
		t.Fatalf("payload_out=%d want %d", ws.PayloadOut, len(payload))
	}
	if ws.WireOut == 0 || ws.WireOut >= ws.PayloadOut {
		t.Fatalf("compressible wire_out=%d payload_out=%d, want smaller", ws.WireOut, ws.PayloadOut)
	}
	ratio := float64(ws.WireOut) / float64(ws.PayloadOut)
	t.Logf("compression sample: payload=%d wire=%d ratio=%.4f frames=%d zstd=%d raw=%d",
		ws.PayloadOut, ws.WireOut, ratio, ws.FramesOut, ws.ZstdFramesOut, ws.RawFramesOut)
	if ratio > 0.60 {
		t.Fatalf("ratio %.4f > 0.60 (样本：1MiB 会话 JSON + 工具结果)", ratio)
	}
	if rs := rstats.Snapshot(); rs.PayloadIn != uint64(len(payload)) {
		t.Fatalf("payload_in=%d want %d", rs.PayloadIn, len(payload))
	}
}

func TestAcceptanceSmallFirstWriteStaysPlaintext(t *testing.T) {
	// 实测 GET 方向约 85 B/流；21 B 帧头是 +25%。低于 PlainBelow 的首写
	// 应整方向明文，零开销；后续即使有大块数据也不再切换（对端 fail-open）。
	cfg := relayzstd.Config{Level: 3, PlainBelow: relayzstd.DefaultPlainBelow, MaxFrame: 32 << 10}
	wire := &memConn{}
	wstats := relayzstd.NewStats()
	w := relayzstd.NewConn(wire, cfg, wstats)
	r := relayzstd.NewConn(wire, cfg, relayzstd.NewStats())

	first := []byte("GET /metrics HTTP/1.1\r\nHost: relay\r\nUser-Agent: smoke\r\n\r\n")
	rest := acceptancePayload(1 << 20)
	if _, err := w.Write(first); err != nil {
		t.Fatalf("write first: %v", err)
	}
	if _, err := w.Write(rest); err != nil {
		t.Fatalf("write rest: %v", err)
	}
	closeWrite(t, w)
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	want := append(append([]byte(nil), first...), rest...)
	if !bytes.Equal(got, want) {
		t.Fatalf("round trip mismatch: got %d want %d", len(got), len(want))
	}
	ws := wstats.Snapshot()
	if ws.WireOut != ws.PayloadOut {
		t.Fatalf("plaintext direction must have zero framing overhead: wire=%d payload=%d", ws.WireOut, ws.PayloadOut)
	}
	if ws.FallbacksOut != 1 || ws.ZstdFramesOut != 0 || ws.FramesOut != 0 {
		t.Fatalf("expected one plaintext direction: %+v", ws)
	}
}

func TestAcceptanceCorruptFrameFailsOpenToPlaintext(t *testing.T) {
	cfg := relayzstd.Config{Level: 3, MaxFrame: 32 << 10}
	srcWire := &memConn{}
	w := relayzstd.NewConn(srcWire, cfg, relayzstd.NewStats())
	if _, err := w.Write(acceptancePayload(64 << 10)); err != nil {
		t.Fatalf("write: %v", err)
	}
	closeWrite(t, w)
	wire := srcWire.bytes()
	if len(wire) < len(relayzstd.Magic)+13+8 {
		t.Fatalf("wire too short: %d", len(wire))
	}
	wireLen := binary.BigEndian.Uint32(wire[len(relayzstd.Magic)+1 : len(relayzstd.Magic)+5])
	corrupt := append([]byte(nil), wire...)
	corrupt[len(relayzstd.Magic)+13+int(wireLen/2)] ^= 0xff

	stats := relayzstd.NewStats()
	src := &memConn{}
	_, _ = src.Write(corrupt)
	r := relayzstd.NewConn(src, cfg, stats)
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("corrupt frame must fail open, got error %v after %d bytes", err, len(got))
	}
	if len(got) == 0 {
		t.Fatal("fail-open delivered no bytes")
	}
	ss := stats.Snapshot()
	if ss.DecodeErrors == 0 || ss.FallbacksIn == 0 {
		t.Fatalf("fail-open counters missing: %+v", ss)
	}
	t.Logf("fail-open: delivered=%d decode_errors=%d fallbacks_in=%d", len(got), ss.DecodeErrors, ss.FallbacksIn)
}

func TestAcceptanceIncompressibleStaysRawWithoutExpansion(t *testing.T) {
	cfg := relayzstd.Config{Level: 3, MaxFrame: 32 << 10}
	wire := &memConn{}
	wstats := relayzstd.NewStats()
	w := relayzstd.NewConn(wire, cfg, wstats)
	r := relayzstd.NewConn(wire, cfg, relayzstd.NewStats())

	payload := incompressiblePayload(256 << 10)
	if _, err := w.Write(payload); err != nil {
		t.Fatalf("write: %v", err)
	}
	closeWrite(t, w)
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("round trip mismatch")
	}
	ws := wstats.Snapshot()
	if ws.RawFramesOut == 0 {
		t.Fatalf("incompressible payload should use raw frames: %+v", ws)
	}
	// 每帧 13 字节头 + 8 字节 preamble + END 帧；无压缩收益时不得再膨胀。
	if max := ws.PayloadOut + 13*ws.FramesOut + uint64(len(relayzstd.Magic)) + 13; ws.WireOut > max {
		t.Fatalf("wire_out=%d exceeds raw+header bound %d", ws.WireOut, max)
	}
}

func TestAcceptanceAlreadyCompressedPassesThrough(t *testing.T) {
	cfg := relayzstd.Config{Level: 3, MaxFrame: 32 << 10}
	wire := &memConn{}
	wstats := relayzstd.NewStats()
	w := relayzstd.NewConn(wire, cfg, wstats)
	r := relayzstd.NewConn(wire, cfg, relayzstd.NewStats())

	// zstd magic + 不可压缩内容：模拟 transcript zstd(8370) 这类已压缩载荷。
	payload := append([]byte{0x28, 0xb5, 0x2f, 0xfd}, incompressiblePayload(64<<10)...)
	if _, err := w.Write(payload); err != nil {
		t.Fatalf("write: %v", err)
	}
	closeWrite(t, w)
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("already-compressed payload changed")
	}
	ws := wstats.Snapshot()
	if ws.ZstdFramesOut != 0 || ws.RawFramesOut == 0 || ws.SkippedAlreadyCompressed == 0 {
		t.Fatalf("already compressed should bypass zstd: %+v", ws)
	}
}

func TestAcceptanceTruncatedStreamKeepsCompleteFrames(t *testing.T) {
	cfg := relayzstd.Config{Level: 3, MaxFrame: 8 << 10}
	src := &memConn{}
	w := relayzstd.NewConn(src, cfg, relayzstd.NewStats())
	first := bytes.Repeat([]byte("complete-frame-1;"), 1024)
	second := bytes.Repeat([]byte("partial-frame-2;"), 1024)
	if _, err := w.Write(first); err != nil {
		t.Fatalf("write first: %v", err)
	}
	if _, err := w.Write(second); err != nil {
		t.Fatalf("write second: %v", err)
	}
	closeWrite(t, w)
	wire := src.bytes()
	if len(wire) < 20 {
		t.Fatalf("wire too short: %d", len(wire))
	}
	truncated := wire[:len(wire)-5] // 切在最后一帧中间

	rstats := relayzstd.NewStats()
	src2 := &memConn{}
	_, _ = src2.Write(truncated)
	r := relayzstd.NewConn(src2, cfg, rstats)
	got, err := io.ReadAll(r)
	if err == nil {
		t.Fatalf("truncated stream should report an error, got %d bytes", len(got))
	}
	if len(got) < len(first) {
		t.Fatalf("complete frames before truncation lost: got %d want >= %d", len(got), len(first))
	}
	if !bytes.HasPrefix(got, first) {
		t.Fatalf("complete frame content corrupted")
	}
	rs := rstats.Snapshot()
	if rs.Truncated == 0 {
		t.Fatalf("truncated counter not incremented: %+v", rs)
	}
	t.Logf("truncation: delivered=%d err=%v truncated=%d", len(got), err, rs.Truncated)
}

func TestAcceptanceStreamsBeforeClose(t *testing.T) {
	cfg := relayzstd.Config{Level: 3, MaxFrame: 32 << 10}
	aRaw, bRaw := net.Pipe()
	a := relayzstd.NewConn(aRaw, cfg, relayzstd.NewStats())
	b := relayzstd.NewConn(bRaw, cfg, relayzstd.NewStats())
	defer a.Close()
	defer b.Close()

	msg := []byte("early-bytes-before-close")
	done := make(chan error, 1)
	go func() {
		_, err := a.Write(msg)
		done <- err
	}()
	_ = b.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, len(msg))
	if _, err := io.ReadFull(b, buf); err != nil {
		t.Fatalf("read before writer close: %v", err)
	}
	if !bytes.Equal(buf, msg) {
		t.Fatalf("got %q want %q", buf, msg)
	}
	if err := <-done; err != nil {
		t.Fatalf("write: %v", err)
	}
}

func TestAcceptanceLatencyBudget(t *testing.T) {
	cfg := relayzstd.Config{Level: 3, MaxFrame: 32 << 10}
	aRaw, bRaw := net.Pipe()
	a := relayzstd.NewConn(aRaw, cfg, relayzstd.NewStats())
	b := relayzstd.NewConn(bRaw, cfg, relayzstd.NewStats())
	defer a.Close()
	defer b.Close()

	frame := acceptancePayload(16 << 10)[:16<<10]
	const rounds = 200
	lat := make([]time.Duration, 0, rounds)
	buf := make([]byte, len(frame))
	for i := 0; i < rounds; i++ {
		start := time.Now()
		done := make(chan error, 1)
		go func() {
			_, err := a.Write(frame)
			done <- err
		}()
		if _, err := io.ReadFull(b, buf); err != nil {
			t.Fatalf("round %d read: %v", i, err)
		}
		if err := <-done; err != nil {
			t.Fatalf("round %d write: %v", i, err)
		}
		lat = append(lat, time.Since(start))
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	p50 := lat[len(lat)*50/100]
	p99 := lat[len(lat)*99/100]
	t.Logf("latency per 16KiB round trip: p50=%s p99=%s max=%s (n=%d)", p50, p99, lat[len(lat)-1], len(lat))
	// 预算：单帧端到端 p99 不超过 50ms（流式分帧，不等整包）。
	if p99 > 50*time.Millisecond {
		t.Fatalf("p99=%s exceeds 50ms budget", p99)
	}
}

func TestAcceptanceShadowMeasuresWithoutChangingWire(t *testing.T) {
	cfg := relayzstd.Config{Level: 3, MaxFrame: 32 << 10}
	raw := &memConn{}
	stats := relayzstd.NewStats()
	shadow := relayzstd.NewShadow(raw, cfg, stats)

	payload := acceptancePayload(256 << 10)
	if _, err := shadow.Write(payload); err != nil {
		t.Fatalf("shadow write: %v", err)
	}
	if got := raw.bytes(); !bytes.Equal(got, payload) {
		t.Fatalf("shadow changed wire bytes: got %d want %d", len(got), len(payload))
	}
	ss := stats.Snapshot()
	if ss.ShadowOut == 0 || ss.ShadowOut >= ss.PayloadOut {
		t.Fatalf("shadow compressed estimate out=%d payload=%d", ss.ShadowOut, ss.PayloadOut)
	}
	ratio := float64(ss.ShadowOut) / float64(ss.PayloadOut)
	t.Logf("shadow sample: payload=%d estimated=%d ratio=%.4f", ss.PayloadOut, ss.ShadowOut, ratio)

	// 反方向：底层写入明文，shadow Read 原样返回并估算压缩后大小。
	in := &memConn{}
	_, _ = in.Write(payload)
	sh2 := relayzstd.NewShadow(in, cfg, stats)
	got, err := io.ReadAll(sh2)
	if err != nil {
		t.Fatalf("shadow read: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("shadow read changed bytes")
	}
	if ss2 := stats.Snapshot(); ss2.ShadowIn == 0 {
		t.Fatalf("shadow in estimate missing: %+v", ss2)
	}
}
