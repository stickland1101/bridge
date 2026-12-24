package relay

// Stream-level zstd for the relay data plane. The flag is deliberately
// three-state and defaults to off:
//
//	off     no codec, no wire change (per-face byte counters still run)
//	shadow  forward plaintext unchanged, but estimate compressed bytes and
//	        count what zstd would have saved; never negotiates the codec
//	on      negotiate with capable executors and use the framed codec
//
// landing != deploy != enable: merging this code does not turn it on. Enable
// only after shadow data and a single-lease canary; see the lane settlement.

import (
	"net"
	"os"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/stickland1101/bridge/internal/relayzstd"
	"github.com/stickland1101/bridge/internal/tunnel"
)

// ZstdMode is the relay data-plane codec state.
type ZstdMode string

const (
	ZstdOff    ZstdMode = "off"
	ZstdShadow ZstdMode = "shadow"
	ZstdOn     ZstdMode = "on"
)

// ParseZstdMode accepts the operator spellings used by flag/env. Unknown or
// empty values fall back to off (safe: no wire change).
func ParseZstdMode(raw string) ZstdMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "shadow", "measure", "count":
		return ZstdShadow
	case "on", "1", "true", "yes", "enable", "enabled":
		return ZstdOn
	case "off", "0", "false", "no", "disable", "disabled", "":
		return ZstdOff
	default:
		return ZstdOff
	}
}

func envZstdMode(def ZstdMode) ZstdMode {
	raw := strings.TrimSpace(os.Getenv("BRIDGE_RELAY_ZSTD"))
	if raw == "" {
		return def
	}
	return ParseZstdMode(raw)
}

// codecConfig resolves level/min-frame from Config then env. MaxFrame is the
// tunnel's own data frame ceiling, so the codec never holds more than one
// transport frame at a time.
func codecConfig(cfg Config) relayzstd.Config {
	level := cfg.ZstdLevel
	if level <= 0 {
		level = envPositiveInt("BRIDGE_RELAY_ZSTD_LEVEL", relayzstd.DefaultLevel)
	}
	plainBelow := cfg.ZstdPlainBelow
	if plainBelow <= 0 {
		plainBelow = envIntAllowZero("BRIDGE_RELAY_ZSTD_PLAIN_BELOW", relayzstd.DefaultPlainBelow)
	}
	return relayzstd.Config{Level: level, PlainBelow: plainBelow, MaxFrame: tunnel.MaxPayload}
}

func resolveZstdMode(cfg Config) ZstdMode {
	if strings.TrimSpace(cfg.ZstdMode) == "" {
		return envZstdMode(ZstdOff)
	}
	return ParseZstdMode(cfg.ZstdMode)
}

// WireStats is the per-face accounting snapshot exposed by /v1/stats and
// relay-status.json. Bytes are cumulative since process start (monotonic,
// reset on restart), never a rate.
//
// Faces in the actual topology:
//
//	control_in/out   control plane (after Cloudflare terminates TLS) <-> relay
//	tunnel_in/out    relay <-> executor logical streams (wire; compressed in on mode)
//	payload_in/out   application bytes on the tunnel face before the codec
//
// Cloudflare edge bytes and the executor's local backend face are not visible
// to this process; they are absent (UNKNOWN), not reported as 0.
type WireStats struct {
	Mode                     string `json:"mode"`
	Streams                  uint64 `json:"streams"`
	ControlIn                uint64 `json:"control_in"`
	ControlOut               uint64 `json:"control_out"`
	TunnelIn                 uint64 `json:"tunnel_in"`
	TunnelOut                uint64 `json:"tunnel_out"`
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
	ShadowCompressedIn       uint64 `json:"shadow_compressed_in"`
	ShadowCompressedOut      uint64 `json:"shadow_compressed_out"`
	SkippedAlreadyCompressed uint64 `json:"skipped_already_compressed"`
	ZstdStreams              uint64 `json:"zstd_streams"`
}

type wireCounters struct {
	mode        ZstdMode
	codec       *relayzstd.Stats
	controlIn   atomic.Uint64
	controlOut  atomic.Uint64
	streams     atomic.Uint64
	zstdStreams atomic.Uint64
}

func newWireCounters(mode ZstdMode) *wireCounters {
	return &wireCounters{mode: mode, codec: relayzstd.NewStats()}
}

func (w *wireCounters) snapshot() WireStats {
	if w == nil {
		return WireStats{Mode: string(ZstdOff)}
	}
	cs := w.codec.Snapshot()
	return WireStats{
		Mode:                     string(w.mode),
		Streams:                  w.streams.Load(),
		ControlIn:                w.controlIn.Load(),
		ControlOut:               w.controlOut.Load(),
		TunnelIn:                 cs.WireIn,
		TunnelOut:                cs.WireOut,
		PayloadIn:                cs.PayloadIn,
		PayloadOut:               cs.PayloadOut,
		FramesIn:                 cs.FramesIn,
		FramesOut:                cs.FramesOut,
		ZstdFramesIn:             cs.ZstdFramesIn,
		ZstdFramesOut:            cs.ZstdFramesOut,
		RawFramesIn:              cs.RawFramesIn,
		RawFramesOut:             cs.RawFramesOut,
		FallbacksIn:              cs.FallbacksIn,
		FallbacksOut:             cs.FallbacksOut,
		DecodeErrors:             cs.DecodeErrors,
		Truncated:                cs.Truncated,
		ShadowCompressedIn:       cs.ShadowIn,
		ShadowCompressedOut:      cs.ShadowOut,
		SkippedAlreadyCompressed: cs.SkippedAlreadyCompressed,
		ZstdStreams:              w.zstdStreams.Load(),
	}
}

// WireStats returns the current per-face counter snapshot.
func (s *Server) WireStats() WireStats { return s.wire.snapshot() }

// closeWriteConn half-closes when the wrapper supports it. All codec/counting
// wrappers do; a plain net.Conn simply has no clean half-close.
func closeWriteConn(c net.Conn) error {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

// envIntAllowZero is envInt64 without the "<=0 means unset" rule: 0 is a
// meaningful value here (disable the plaintext-first cutoff).
func envIntAllowZero(key string, def int) int {
	raw, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return def
	}
	return n
}
