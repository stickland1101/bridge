// Package relayzstd implements the stream-level zstd codec used on the
// relay<->executor data plane. It sits below HTTP/WS and above a tunnel stream:
// every logical stream carries an independent, framed, bidirectional codec so a
// single corrupt stream can never take down the tunnel or the relay process.
//
// Wire format (per direction, starts at the first byte written in that direction):
//
//	8 bytes magic "BRGZSTD1" (includes codec version 1)
//	repeated frame:
//	  byte 0       frame type: 0=RAW, 1=ZSTD, 2=END
//	  byte 1..4    wire payload length (big endian uint32)
//	  byte 5..8    uncompressed length (big endian uint32)
//	  byte 9..12   CRC32C of the uncompressed payload
//	  payload      RAW: verbatim bytes; ZSTD: one complete zstd frame
//
// A reader that does not see the magic on the first bytes treats the whole
// stream as plaintext and replays what it peeked: that is the fail-open path for
// un-negotiated/old peers. Frames are independent, so the writer can switch
// between RAW and ZSTD at any frame boundary (already-compressed payload or no
// measured gain goes RAW) without breaking the stream. Each Write is framed and
// sent immediately; no whole-stream buffering is done.
package relayzstd

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"sync"
	"sync/atomic"

	"github.com/klauspost/compress/zstd"
)

// Magic is the per-direction stream preamble. The last byte is the codec
// version; bump it when the frame format changes (peers only negotiate a
// matching version at registration).
const Magic = "BRGZSTD1"

// Version is the codec version carried by the last byte of Magic and
// negotiated at registration ("zstd=1").
const Version = 1

const (
	frameHeaderLen = 13
	frameRaw       = byte(0)
	frameZstd      = byte(1)
	frameEnd       = byte(2)

	// DefaultLevel is klauspost/compress zstd SpeedDefault (level 3): the
	// library's balanced default. Review trigger: if a canary shows p99 latency
	// above budget or ratio below the shadow estimate, compare level 1/3/7 with
	// the same acceptance script before changing this default.
	DefaultLevel = 3

	// DefaultPlainBelow is the first-write plaintext cutoff used by the relay
	// wiring. Measured on the 2026-12-23 smoke: HTTP GET request directions were
	// ~85 B per stream; framing costs 21 B (8 magic + 13 header), i.e. +25% on
	// those streams, while response frames were ~766 B and compressed well.
	// Below this cutoff the direction stays plaintext forever (the peer's
	// fail-open reader handles it), so tiny requests pay zero framing overhead.
	// Review trigger: re-measure frame size distribution (acceptance script
	// logs it) before changing; a first write just above the cutoff must still
	// show net savings, not just zstd ratio.
	DefaultPlainBelow = 256
)

// ErrCorruptFrame means a frame failed length/CRC/zstd validation. The stream is
// unusable from that point; the tunnel itself stays up and the next stream
// starts clean.
var ErrCorruptFrame = errors.New("relayzstd: corrupt frame")

var crcTable = crc32.MakeTable(crc32.Castagnoli)

// Config tunes the codec. Zero values are deliberately unlimited/default:
//   - Level 0 -> DefaultLevel.
//   - PlainBelow 0 -> always framed (per-frame RAW is still chosen whenever
//     zstd is not smaller). A positive value sends a direction as plaintext
//     when its first Write is smaller: no magic, no frame header, zero
//     overhead. The decision is per direction and irrevocable; relay wiring
//     defaults it to DefaultPlainBelow based on measured frame sizes.
//   - MaxFrame 0 -> unlimited; callers that know their transport frame size
//     (relay passes tunnel.MaxPayload) set it to bound per-frame memory.
type Config struct {
	Level      int
	PlainBelow int
	MaxFrame   int
}

func (c Config) withDefaults() Config {
	if c.Level == 0 {
		c.Level = DefaultLevel
	}
	if c.Level < 1 {
		c.Level = 1
	}
	if c.Level > 22 {
		c.Level = 22
	}
	if c.PlainBelow < 0 {
		c.PlainBelow = 0
	}
	if c.MaxFrame < 0 {
		c.MaxFrame = 0
	}
	return c
}

// Stats is the process-wide (or per-stream) counter set. All fields are
// monotonic; a relay restart clears them. Snapshot is the JSON-stable view.
type Stats struct {
	wireIn, wireOut       atomic.Uint64
	payloadIn, payloadOut atomic.Uint64
	framesIn, framesOut   atomic.Uint64
	zstdFramesIn          atomic.Uint64
	zstdFramesOut         atomic.Uint64
	rawFramesIn           atomic.Uint64
	rawFramesOut          atomic.Uint64
	fallbacksIn           atomic.Uint64
	fallbacksOut          atomic.Uint64
	decodeErrors          atomic.Uint64
	truncated             atomic.Uint64
	shadowIn              atomic.Uint64
	shadowOut             atomic.Uint64
	skippedAlready        atomic.Uint64
}

// NewStats returns an empty counter set.
func NewStats() *Stats { return &Stats{} }

// Snapshot is a plain-value copy suitable for JSON/status files.
type Snapshot struct {
	WireIn                   uint64 `json:"wire_in"`
	WireOut                  uint64 `json:"wire_out"`
	PayloadIn                uint64 `json:"payload_in"`
	PayloadOut               uint64 `json:"payload_out"`
	FramesIn                 uint64 `json:"frames_in"`
	FramesOut                uint64 `json:"frames_out"`
	ZstdFramesIn             uint64 `json:"zstd_frames_in"`
	ZstdFramesOut            uint64 `json:"zstd_frames_out"`
	RawFramesIn              uint64 `json:"raw_frames_in"`
	RawFramesOut             uint64 `json:"raw_frames_out"`
	FallbacksIn              uint64 `json:"fallbacks_in"`
	FallbacksOut             uint64 `json:"fallbacks_out"`
	DecodeErrors             uint64 `json:"decode_errors"`
	Truncated                uint64 `json:"truncated"`
	ShadowIn                 uint64 `json:"shadow_in"`
	ShadowOut                uint64 `json:"shadow_out"`
	SkippedAlreadyCompressed uint64 `json:"skipped_already_compressed"`
}

// Snapshot copies all counters. A nil Stats reports the zero snapshot; callers
// that need "missing" semantics must use a pointer/omitempty, not treat 0 as
// measured truth.
func (s *Stats) Snapshot() Snapshot {
	if s == nil {
		return Snapshot{}
	}
	return Snapshot{
		WireIn: s.wireIn.Load(), WireOut: s.wireOut.Load(),
		PayloadIn: s.payloadIn.Load(), PayloadOut: s.payloadOut.Load(),
		FramesIn: s.framesIn.Load(), FramesOut: s.framesOut.Load(),
		ZstdFramesIn: s.zstdFramesIn.Load(), ZstdFramesOut: s.zstdFramesOut.Load(),
		RawFramesIn: s.rawFramesIn.Load(), RawFramesOut: s.rawFramesOut.Load(),
		FallbacksIn: s.fallbacksIn.Load(), FallbacksOut: s.fallbacksOut.Load(),
		DecodeErrors: s.decodeErrors.Load(), Truncated: s.truncated.Load(),
		ShadowIn: s.shadowIn.Load(), ShadowOut: s.shadowOut.Load(),
		SkippedAlreadyCompressed: s.skippedAlready.Load(),
	}
}

// NewConn wraps conn with the framed zstd codec. The returned net.Conn also
// implements CloseWrite (sends END then half-closes the underlying stream when
// it supports it). stats may be nil; counters are then discarded.
func NewConn(conn net.Conn, cfg Config, stats *Stats) net.Conn {
	if stats == nil {
		stats = NewStats()
	}
	cfg = cfg.withDefaults()
	cc := &countingConn{Conn: conn, stats: stats}
	c := &Conn{
		countingConn: cc,
		cfg:          cfg,
		stats:        stats,
	}
	c.r = &reader{src: bufio.NewReaderSize(cc, 16<<10), cfg: cfg, stats: stats}
	c.w = &writer{dst: cc, cfg: cfg, stats: stats}
	if enc, err := zstd.NewWriter(nil,
		zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(cfg.Level)),
		zstd.WithEncoderConcurrency(1)); err == nil {
		c.w.enc = enc
	}
	if dec, err := zstd.NewReader(nil,
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderLowmem(true)); err == nil {
		c.r.dec = dec
	}
	return c
}

// NewShadow wraps conn with a counter-only codec: reads and writes are passed
// through byte-for-byte, while compressed sizes are estimated and recorded in
// Stats.ShadowIn/ShadowOut. It never writes the magic or any frame header, so
// shadow can run against old peers with zero wire change.
func NewShadow(conn net.Conn, cfg Config, stats *Stats) net.Conn {
	if stats == nil {
		stats = NewStats()
	}
	cfg = cfg.withDefaults()
	s := &shadowConn{Conn: conn, cfg: cfg, stats: stats}
	if enc, err := zstd.NewWriter(nil,
		zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(cfg.Level)),
		zstd.WithEncoderConcurrency(1)); err == nil {
		s.enc = enc
	}
	return s
}

// countingConn records actual bytes on the tunnel face. payload=true is used
// when no framing exists (off mode): wire bytes are also application bytes.
type countingConn struct {
	net.Conn
	stats   *Stats
	payload bool
}

func (c *countingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.stats.wireIn.Add(uint64(n))
		if c.payload {
			c.stats.payloadIn.Add(uint64(n))
		}
	}
	return n, err
}

func (c *countingConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.stats.wireOut.Add(uint64(n))
		if c.payload {
			c.stats.payloadOut.Add(uint64(n))
		}
	}
	return n, err
}

func (c *countingConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

// NewCounting wraps conn with byte counters only (no framing). Off mode uses
// it so per-face accounting stays available while the flag is off.
func NewCounting(conn net.Conn, stats *Stats) net.Conn {
	if stats == nil {
		stats = NewStats()
	}
	return &countingConn{Conn: conn, stats: stats, payload: true}
}

// Conn is the framed codec net.Conn.
type Conn struct {
	*countingConn
	cfg   Config
	stats *Stats
	r     *reader
	w     *writer
}

func (c *Conn) Read(p []byte) (int, error)  { return c.r.Read(p) }
func (c *Conn) Write(p []byte) (int, error) { return c.w.Write(p) }

// CloseWrite ends this direction cleanly: flush the END frame (and the magic if
// nothing was written yet), then half-close the tunnel stream when supported.
func (c *Conn) CloseWrite() error {
	err := c.w.end()
	if cw, ok := c.countingConn.Conn.(interface{ CloseWrite() error }); ok {
		if e := cw.CloseWrite(); err == nil {
			err = e
		}
	}
	return err
}

// Close aborts the stream. A clean direction end must use CloseWrite so the
// peer can distinguish END from a truncated stream.
func (c *Conn) Close() error { return c.countingConn.Close() }

// DecodeErrors reports this stream's fail-open count (not the process total),
// so relay can alert on the exact stream without blaming a concurrent one.
func (c *Conn) DecodeErrors() uint64 {
	c.r.mu.Lock()
	defer c.r.mu.Unlock()
	return c.r.decodeErrors
}

// writer is the per-direction framed encoder.
type writer struct {
	mu          sync.Mutex
	dst         io.Writer
	cfg         Config
	stats       *Stats
	enc         *zstd.Encoder
	scratch     []byte
	wroteHeader bool
	plain       bool
	decided     bool
	err         error
}

func (w *writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return 0, w.err
	}
	if !w.decided && len(p) > 0 {
		w.decided = true
		if w.cfg.PlainBelow > 0 && len(p) < w.cfg.PlainBelow {
			// Tiny first write: stay plaintext for this direction. The reader
			// fail-opens on the missing magic, so old peers and mixed
			// directions need no extra negotiation.
			w.plain = true
			w.stats.fallbacksOut.Add(1)
		}
	}
	if w.plain {
		n, err := w.dst.Write(p)
		if n > 0 {
			w.stats.payloadOut.Add(uint64(n))
		}
		if err != nil {
			w.err = err
		}
		return n, err
	}
	total := 0
	for len(p) > 0 {
		n := len(p)
		if w.cfg.MaxFrame > 0 && n > w.cfg.MaxFrame {
			n = w.cfg.MaxFrame
		}
		if err := w.writeFrameLocked(p[:n]); err != nil {
			w.err = err
			return total, err
		}
		total += n
		p = p[n:]
	}
	return total, nil
}

func (w *writer) writeFrameLocked(chunk []byte) error {
	if !w.wroteHeader {
		if err := writeFull(w.dst, []byte(Magic)); err != nil {
			return err
		}
		w.wroteHeader = true
	}
	typ := frameRaw
	payload := chunk
	if !alreadyCompressed(chunk) && w.enc != nil {
		w.scratch = w.enc.EncodeAll(chunk, w.scratch[:0])
		if len(w.scratch) < len(chunk) {
			typ = frameZstd
			payload = w.scratch
		}
	} else if alreadyCompressed(chunk) {
		w.stats.skippedAlready.Add(1)
	}
	var hdr [frameHeaderLen]byte
	hdr[0] = typ
	binary.BigEndian.PutUint32(hdr[1:5], uint32(len(payload)))
	binary.BigEndian.PutUint32(hdr[5:9], uint32(len(chunk)))
	binary.BigEndian.PutUint32(hdr[9:13], crc32.Checksum(chunk, crcTable))
	if err := writeFull(w.dst, hdr[:]); err != nil {
		return err
	}
	if err := writeFull(w.dst, payload); err != nil {
		return err
	}
	w.stats.payloadOut.Add(uint64(len(chunk)))
	w.stats.framesOut.Add(1)
	if typ == frameZstd {
		w.stats.zstdFramesOut.Add(1)
	} else {
		w.stats.rawFramesOut.Add(1)
	}
	return nil
}

func (w *writer) end() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return w.err
	}
	if w.plain {
		return nil
	}
	if !w.wroteHeader {
		if err := writeFull(w.dst, []byte(Magic)); err != nil {
			w.err = err
			return err
		}
		w.wroteHeader = true
	}
	var hdr [frameHeaderLen]byte
	hdr[0] = frameEnd
	if err := writeFull(w.dst, hdr[:]); err != nil {
		w.err = err
		return err
	}
	return nil
}

// reader is the per-direction framed decoder with plaintext fail-open.
type reader struct {
	mu           sync.Mutex
	src          *bufio.Reader
	cfg          Config
	stats        *Stats
	dec          *zstd.Decoder
	state        int // 0=undetected, 1=framed, 2=plain, 3=terminal
	pending      []byte
	decodeErrors uint64 // this stream only; Stats keeps the process total
	err          error
}

const (
	stateUndetected = iota
	stateFramed
	statePlain
	stateTerminal
)

func (r *reader) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(p) == 0 {
		return 0, nil
	}
	if err := r.detectLocked(); err != nil {
		return 0, err
	}
	for {
		if len(r.pending) > 0 {
			n := copy(p, r.pending)
			r.pending = r.pending[n:]
			r.stats.payloadIn.Add(uint64(n))
			return n, nil
		}
		if r.state == statePlain {
			n, err := r.src.Read(p)
			if n > 0 {
				r.stats.payloadIn.Add(uint64(n))
			}
			return n, err
		}
		if r.err != nil {
			return 0, r.err
		}
		if err := r.readFrameLocked(); err != nil {
			r.err = err
			return 0, err
		}
	}
}

// detectLocked peeks the magic byte-by-byte. A mismatch (or short plaintext
// stream) replays the peeked bytes unchanged: old peers keep working.
func (r *reader) detectLocked() error {
	if r.state != stateUndetected {
		return nil
	}
	peeked := make([]byte, 0, len(Magic))
	for i := 0; i < len(Magic); i++ {
		b, err := r.src.ReadByte()
		if err != nil {
			r.pending = peeked
			r.state = statePlain
			if len(peeked) == 0 {
				r.state = stateTerminal
				r.err = err
				return err
			}
			return nil
		}
		peeked = append(peeked, b)
		if b != Magic[i] {
			r.pending = peeked
			r.state = statePlain
			r.stats.fallbacksIn.Add(1)
			return nil
		}
	}
	r.state = stateFramed
	return nil
}

func (r *reader) readFrameLocked() error {
	var hdr [frameHeaderLen]byte
	if _, err := io.ReadFull(r.src, hdr[:]); err != nil {
		if errors.Is(err, io.EOF) {
			// Peer closed at a frame boundary without END (plain Close, not
			// CloseWrite): every complete frame was delivered. Treat as clean
			// EOF; only a partially read frame is truncation.
			return io.EOF
		}
		r.stats.truncated.Add(1)
		return io.ErrUnexpectedEOF
	}
	typ := hdr[0]
	wireLen := binary.BigEndian.Uint32(hdr[1:5])
	rawLen := binary.BigEndian.Uint32(hdr[5:9])
	wantCRC := binary.BigEndian.Uint32(hdr[9:13])
	if typ == frameEnd {
		if wireLen != 0 || rawLen != 0 {
			return fmt.Errorf("%w: bad END header", ErrCorruptFrame)
		}
		return io.EOF
	}
	if typ != frameRaw && typ != frameZstd {
		return fmt.Errorf("%w: unknown frame type %d", ErrCorruptFrame, typ)
	}
	if r.cfg.MaxFrame > 0 && wireLen > uint32(r.cfg.MaxFrame) {
		return fmt.Errorf("%w: frame %d exceeds max %d", ErrCorruptFrame, wireLen, r.cfg.MaxFrame)
	}
	payload := make([]byte, wireLen)
	if _, err := io.ReadFull(r.src, payload); err != nil {
		r.stats.truncated.Add(1)
		return io.ErrUnexpectedEOF
	}
	var out []byte
	switch typ {
	case frameRaw:
		if wireLen != rawLen {
			return fmt.Errorf("%w: raw length %d != %d", ErrCorruptFrame, wireLen, rawLen)
		}
		out = payload
		r.stats.rawFramesIn.Add(1)
	case frameZstd:
		if r.dec == nil {
			return r.failOpenLocked(payload)
		}
		decoded, err := r.dec.DecodeAll(payload, nil)
		if err != nil {
			return r.failOpenLocked(payload)
		}
		out = decoded
		r.stats.zstdFramesIn.Add(1)
	}
	if uint32(len(out)) != rawLen || crc32.Checksum(out, crcTable) != wantCRC {
		return r.failOpenLocked(out)
	}
	r.pending = out
	r.stats.framesIn.Add(1)
	return nil
}

// failOpenLocked is the data-preserving error path: a bad frame never kills the
// tunnel or silently drops bytes. We count the error, switch this direction to
// plaintext, and hand the best available payload to the caller; any following
// bytes are passed through verbatim. The application will likely reject the
// damaged stream, but the relay neither disconnects nor discards it on its own.
func (r *reader) failOpenLocked(deliver []byte) error {
	r.decodeErrors++
	r.stats.decodeErrors.Add(1)
	r.stats.fallbacksIn.Add(1)
	r.state = statePlain
	r.pending = deliver
	return nil
}

// shadowConn measures what the codec would save while forwarding plaintext.
type shadowConn struct {
	mu sync.Mutex
	net.Conn
	cfg   Config
	stats *Stats
	enc   *zstd.Encoder
	buf   []byte
}

func (s *shadowConn) Write(p []byte) (int, error) {
	n, err := s.Conn.Write(p)
	if n > 0 {
		s.stats.wireOut.Add(uint64(n))
		s.stats.payloadOut.Add(uint64(n))
		s.measure(p[:n], &s.stats.shadowOut)
	}
	return n, err
}

func (s *shadowConn) Read(p []byte) (int, error) {
	n, err := s.Conn.Read(p)
	if n > 0 {
		s.stats.wireIn.Add(uint64(n))
		s.stats.payloadIn.Add(uint64(n))
		s.measure(p[:n], &s.stats.shadowIn)
	}
	return n, err
}

func (s *shadowConn) CloseWrite() error {
	if cw, ok := s.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

func (s *shadowConn) measure(p []byte, dst *atomic.Uint64) {
	if s.enc == nil {
		dst.Add(uint64(len(p)))
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var total uint64
	for len(p) > 0 {
		n := len(p)
		if s.cfg.MaxFrame > 0 && n > s.cfg.MaxFrame {
			n = s.cfg.MaxFrame
		}
		chunk := p[:n]
		if alreadyCompressed(chunk) {
			total += uint64(len(chunk))
		} else {
			s.buf = s.enc.EncodeAll(chunk, s.buf[:0])
			if len(s.buf) >= len(chunk) {
				total += uint64(len(chunk))
			} else {
				total += uint64(len(s.buf))
			}
		}
		p = p[n:]
	}
	dst.Add(total)
}

func writeFull(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if n > 0 {
			p = p[n:]
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

// alreadyCompressed recognizes common container magics at a frame start so we
// do not waste CPU re-compressing transcript zstd(8370), gzip, zip, images, etc.
// The frame is then sent RAW; the receiver needs no special case.
func alreadyCompressed(p []byte) bool {
	prefixes := [][]byte{
		{0x28, 0xb5, 0x2f, 0xfd},             // zstd
		{0x1f, 0x8b},                         // gzip
		{0x50, 0x4b, 0x03, 0x04},             // zip
		{0x89, 0x50, 0x4e, 0x47},             // png
		{0xff, 0xd8, 0xff},                   // jpeg
		{0xfd, 0x37, 0x7a, 0x58, 0x5a, 0x00}, // xz
		{0x42, 0x5a, 0x68},                   // bzip2
		{0x04, 0x22, 0x4d, 0x18},             // lz4
	}
	for _, m := range prefixes {
		if bytes.HasPrefix(p, m) {
			return true
		}
	}
	return false
}
