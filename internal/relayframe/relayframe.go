// Package relayframe is the relay-side caller of the frame protocol (reuse-4):
// it wraps payloads for transport and unwraps them on receipt.
package relayframe

import "github.com/stickland1101/bridge/internal/frame"

// Wrap encodes one relay payload into a wire frame.
func Wrap(payload []byte) []byte { return frame.Encode(payload) }

// Unwrap decodes one wire frame back into its relay payload.
func Unwrap(wire []byte) ([]byte, error) { return frame.Decode(wire) }
