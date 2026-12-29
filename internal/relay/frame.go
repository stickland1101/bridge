package relay

import "github.com/stickland1101/bridge/internal/frame"

// Frame wrap/unwrap for relay payloads (decouple-5-smallfam: merged from
// internal/relayframe; aliases keep zero wrapper code).
var (
	WrapFrame   = frame.Encode
	UnwrapFrame = frame.Decode
)
