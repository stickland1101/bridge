package frame

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
)

// Wire format: magic "BF" + version 1 + uint32be payload length + payload + crc32(payload).
const (
	version    = 1
	headerLen  = 7
	crcLen     = 4
	overhead   = headerLen + crcLen
)

var ErrFrame = errors.New("frame")

func Encode(p []byte) []byte {
	out := make([]byte, 0, len(p)+overhead)
	out = append(out, 'B', 'F', version)
	out = binary.BigEndian.AppendUint32(out, uint32(len(p)))
	out = append(out, p...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(p))
}

func Decode(in []byte) ([]byte, error) {
	if len(in) < overhead || in[0] != 'B' || in[1] != 'F' || in[2] != version {
		return nil, ErrFrame
	}
	n := binary.BigEndian.Uint32(in[3:headerLen])
	if uint32(len(in)) != overhead+n {
		return nil, ErrFrame
	}
	p := in[headerLen : headerLen+n]
	if crc32.ChecksumIEEE(p) != binary.BigEndian.Uint32(in[headerLen+n:]) {
		return nil, ErrFrame
	}
	return append([]byte(nil), p...), nil
}
