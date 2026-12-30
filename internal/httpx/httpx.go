// Package httpx 收口 bridge 内散落的 HTTP 有界读与 JSON 写出副本
// (decouple-3-httpx-git)。语义按现存调用点 characterization 冻结:
//
//   - ReadLimited: 现存 io.ReadAll(io.LimitReader(r, max)) 的截断语义，逐字节等价。
//   - ReadBounded: 超限显式报错版，供新调用点 opt-in，不改旧截断行为。
//   - Encode: internal/server writeJSON 语义（不设头，纯 Encode）。
//   - WriteJSON / WriteJSONStatus: internal/dash writeJSON/writeJSONStatus 语义
//     （Content-Type application/json; charset=utf-8 + Cache-Control no-store）。
package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// ErrTooLarge is returned by ReadBounded when the body exceeds max bytes.
var ErrTooLarge = errors.New("httpx: body exceeds limit")

// ReadLimited reads at most max bytes from r, silently truncating beyond
// max. It is byte-equivalent to io.ReadAll(io.LimitReader(r, max)).
func ReadLimited(r io.Reader, max int64) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r, max))
}

// ReadBounded reads the whole body but fails with ErrTooLarge when it is
// longer than max bytes. A body of exactly max bytes succeeds.
func ReadBounded(r io.Reader, max int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, ErrTooLarge
	}
	return b, nil
}

// Encode writes v as JSON with no extra headers (server.writeJSON semantics).
func Encode(w http.ResponseWriter, v any) {
	_ = json.NewEncoder(w).Encode(v)
}

// WriteJSON writes v as JSON with dash.writeJSON headers.
func WriteJSON(w http.ResponseWriter, v any) { writeJSON(w, 0, false, v) }

// WriteJSONStatus is WriteJSON with an explicit status code written
// before the body (dash.writeJSONStatus semantics).
func WriteJSONStatus(w http.ResponseWriter, code int, v any) { writeJSON(w, code, true, v) }

func writeJSON(w http.ResponseWriter, code int, explicit bool, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if explicit {
		w.WriteHeader(code)
	}
	Encode(w, v)
}

// DecodeBounded decodes one JSON value from r, failing with ErrTooLarge
// when the body exceeds max bytes and on trailing data.
func DecodeBounded(r io.Reader, max int64, v any) error {
	b, err := ReadBounded(r, max)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
