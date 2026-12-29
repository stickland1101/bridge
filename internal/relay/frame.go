package relay

import "github.com/stickland1101/bridge/internal/frame"

// WrapFrame encodes one relay payload into a wire frame.
// (decouple-5-smallfam: merged from internal/relayframe, behaviour unchanged.)
func WrapFrame(payload []byte) []byte { return frame.Encode(payload) }

// UnwrapFrame decodes one wire frame back into its relay payload.
func UnwrapFrame(wire []byte) ([]byte, error) { return frame.Decode(wire) }
