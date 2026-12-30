package httpx

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadLimitedTruncates(t *testing.T) {
	b, err := ReadLimited(strings.NewReader("0123456789"), 4)
	if err != nil || string(b) != "0123" {
		t.Fatalf("got %q err %v", b, err)
	}
}

func TestReadBounded(t *testing.T) {
	if b, err := ReadBounded(strings.NewReader("0123"), 4); err != nil || string(b) != "0123" {
		t.Fatalf("exact: %q %v", b, err)
	}
	if _, err := ReadBounded(strings.NewReader("01234"), 4); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("over: err %v want ErrTooLarge", err)
	}
	if b, err := ReadBounded(strings.NewReader(""), 0); err != nil || len(b) != 0 {
		t.Fatalf("empty: %q %v", b, err)
	}
}

func TestEncodeNoHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	Encode(rec, map[string]int{"a": 1})
	// characterization: Encode 不设头，net/http 嗅探为 text/plain（server 现状）。
	if rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" || rec.Body.String() != "{\"a\":1}\n" {
		t.Fatalf("ct=%q body=%q", rec.Header().Get("Content-Type"), rec.Body.String())
	}
}

func TestWriteJSONDashSemantics(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteJSON(rec, map[string]int{"a": 1})
	if rec.Header().Get("Content-Type") != "application/json; charset=utf-8" ||
		rec.Header().Get("Cache-Control") != "no-store" ||
		rec.Body.String() != "{\"a\":1}\n" {
		t.Fatalf("h=%v body=%q", rec.Header(), rec.Body.String())
	}
}

func TestWriteJSONStatus(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteJSONStatus(rec, 503, map[string]string{"e": "x"})
	if rec.Code != 503 || rec.Body.String() != "{\"e\":\"x\"}\n" {
		t.Fatalf("code=%d body=%q", rec.Code, rec.Body.String())
	}
}

var errSentinel = errors.New("sentinel read failure")

// errReader yields data (optionally together with err in the same Read),
// then err on every subsequent Read.
type errReader struct {
	data    string
	err     error
	withErr bool // return err alongside the final data chunk
	done    bool
}

func (r *errReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, r.err
	}
	r.done = true
	n := copy(p, r.data)
	if r.withErr {
		return n, r.err
	}
	return n, nil
}

// chunkReader yields one byte per Read.
type chunkReader struct{ s string }

func (r *chunkReader) Read(p []byte) (int, error) {
	if r.s == "" {
		return 0, io.EOF
	}
	p[0] = r.s[0]
	r.s = r.s[1:]
	return 1, nil
}

func TestReadLimitedBoundaries(t *testing.T) {
	cases := []struct {
		name string
		in   string
		max  int64
		want string
	}{
		{"empty-max0", "", 0, ""},
		{"data-max0", "0123", 0, ""},
		{"data-max-negative", "0123", -1, ""},
		{"data-max-negative-large", "0123", -100, ""},
		{"empty-max-negative", "", -1, ""},
		{"max1", "0123", 1, "0"},
		{"exact-minus-1-input", "012", 4, "012"},
		{"exact", "0123", 4, "0123"},
		{"exact-plus-1-input", "01234", 4, "0123"},
		{"empty-positive-max", "", 4, ""},
		{"single-exact", "x", 1, "x"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b, err := ReadLimited(strings.NewReader(c.in), c.max)
			if err != nil {
				t.Fatalf("err %v want nil", err)
			}
			if b == nil {
				t.Fatalf("got nil slice, want non-nil %q", c.want)
			}
			if string(b) != c.want {
				t.Fatalf("got %q want %q", b, c.want)
			}
		})
	}
}

func TestReadLimitedErrReader(t *testing.T) {
	// Error immediately: no bytes, sentinel propagates unwrapped-identifiable.
	b, err := ReadLimited(&errReader{err: errSentinel}, 4)
	if !errors.Is(err, errSentinel) || len(b) != 0 {
		t.Fatalf("immediate: b=%q err=%v", b, err)
	}
	// Data then error (separate Reads): data before error is returned with err.
	b, err = ReadLimited(&errReader{data: "01", err: errSentinel}, 4)
	if !errors.Is(err, errSentinel) || string(b) != "01" {
		t.Fatalf("data-then-err: b=%q err=%v", b, err)
	}
	// Data and error in the same Read: same outcome.
	b, err = ReadLimited(&errReader{data: "01", err: errSentinel, withErr: true}, 4)
	if !errors.Is(err, errSentinel) || string(b) != "01" {
		t.Fatalf("data-with-err: b=%q err=%v", b, err)
	}
	// Error beyond the truncation point is never observed: LimitReader
	// reports EOF at max, so the result is a clean truncated read.
	b, err = ReadLimited(&errReader{data: "012345", err: errSentinel}, 4)
	if err != nil || string(b) != "0123" {
		t.Fatalf("err-beyond-max: b=%q err=%v", b, err)
	}
	// Exactly max bytes followed by error: error is beyond the limit too.
	b, err = ReadLimited(&errReader{data: "0123", err: errSentinel}, 4)
	if err != nil || string(b) != "0123" {
		t.Fatalf("err-at-max: b=%q err=%v", b, err)
	}
	// max=0 never touches the reader's error.
	b, err = ReadLimited(&errReader{data: "01", err: errSentinel}, 0)
	if err != nil || len(b) != 0 {
		t.Fatalf("max0-err: b=%q err=%v", b, err)
	}
}

func TestReadLimitedChunked(t *testing.T) {
	b, err := ReadLimited(&chunkReader{s: "012345"}, 4)
	if err != nil || string(b) != "0123" {
		t.Fatalf("got %q err %v", b, err)
	}
	b, err = ReadLimited(&chunkReader{s: "012"}, 4)
	if err != nil || string(b) != "012" {
		t.Fatalf("short: got %q err %v", b, err)
	}
}

func TestReadBoundedBoundaries(t *testing.T) {
	ok := []struct {
		name string
		in   string
		max  int64
		want string
	}{
		{"empty-max0", "", 0, ""},
		{"exact-minus-1", "012", 4, "012"},
		{"exact", "0123", 4, "0123"},
		{"max1-exact", "x", 1, "x"},
		{"empty-positive", "", 4, ""},
	}
	for _, c := range ok {
		t.Run(c.name, func(t *testing.T) {
			b, err := ReadBounded(strings.NewReader(c.in), c.max)
			if err != nil || string(b) != c.want {
				t.Fatalf("got %q err %v want %q nil", b, err, c.want)
			}
			if b == nil {
				t.Fatalf("got nil slice, want non-nil %q", c.want)
			}
		})
	}
	tooLarge := []struct {
		name string
		in   string
		max  int64
	}{
		{"exact-plus-1", "01234", 4},
		{"way-over", "0123456789", 4},
		{"one-byte-max0", "x", 0},
		{"empty-max-negative", "", -1},
		{"data-max-negative", "0123", -1},
		{"empty-max-negative-large", "", -100},
	}
	for _, c := range tooLarge {
		t.Run(c.name, func(t *testing.T) {
			b, err := ReadBounded(strings.NewReader(c.in), c.max)
			if !errors.Is(err, ErrTooLarge) {
				t.Fatalf("err %v want ErrTooLarge", err)
			}
			if b != nil {
				t.Fatalf("got %q want nil slice on ErrTooLarge", b)
			}
		})
	}
	if ErrTooLarge.Error() != "httpx: body exceeds limit" {
		t.Fatalf("ErrTooLarge message %q", ErrTooLarge.Error())
	}
}

func TestReadBoundedErrReader(t *testing.T) {
	// Error immediately: nil slice, sentinel (not ErrTooLarge).
	b, err := ReadBounded(&errReader{err: errSentinel}, 4)
	if b != nil || !errors.Is(err, errSentinel) || errors.Is(err, ErrTooLarge) {
		t.Fatalf("immediate: b=%q err=%v", b, err)
	}
	// Partial data then error: data is discarded, nil slice.
	b, err = ReadBounded(&errReader{data: "01", err: errSentinel}, 4)
	if b != nil || !errors.Is(err, errSentinel) {
		t.Fatalf("data-then-err: b=%q err=%v", b, err)
	}
	b, err = ReadBounded(&errReader{data: "01", err: errSentinel, withErr: true}, 4)
	if b != nil || !errors.Is(err, errSentinel) {
		t.Fatalf("data-with-err: b=%q err=%v", b, err)
	}
	// Exactly max bytes then error: the max+1 probe Read surfaces the
	// error, so this is a read error, not success and not ErrTooLarge.
	b, err = ReadBounded(&errReader{data: "0123", err: errSentinel}, 4)
	if b != nil || !errors.Is(err, errSentinel) || errors.Is(err, ErrTooLarge) {
		t.Fatalf("err-at-exact: b=%q err=%v", b, err)
	}
	// Over-limit data before the error: LimitReader caps at max+1 and
	// reports EOF, so ErrTooLarge wins and the sentinel is never seen.
	b, err = ReadBounded(&errReader{data: "01234", err: errSentinel}, 4)
	if b != nil || !errors.Is(err, ErrTooLarge) || errors.Is(err, errSentinel) {
		t.Fatalf("over-then-err: b=%q err=%v", b, err)
	}
}

func TestReadBoundedChunked(t *testing.T) {
	b, err := ReadBounded(&chunkReader{s: "0123"}, 4)
	if err != nil || string(b) != "0123" {
		t.Fatalf("exact chunked: %q %v", b, err)
	}
	b, err = ReadBounded(&chunkReader{s: "01234"}, 4)
	if b != nil || !errors.Is(err, ErrTooLarge) {
		t.Fatalf("over chunked: %q %v", b, err)
	}
}

// jsonValues pins the exact encoder output: single trailing newline, no
// indent, HTML escaping on, map keys sorted.
var jsonValues = []struct {
	name string
	v    any
	want string
}{
	{"nil", nil, "null\n"},
	{"string", "hello", "\"hello\"\n"},
	{"empty-string", "", "\"\"\n"},
	{"html-escaped-string", "<a>&", "\"\\u003ca\\u003e\\u0026\"\n"},
	{"int", 42, "42\n"},
	{"zero", 0, "0\n"},
	{"bool-true", true, "true\n"},
	{"bool-false", false, "false\n"},
	{"slice", []int{1, 2}, "[1,2]\n"},
	{"empty-slice", []int{}, "[]\n"},
	{"nil-slice", []int(nil), "null\n"},
	{"map-sorted-keys", map[string]int{"b": 2, "a": 1}, "{\"a\":1,\"b\":2}\n"},
	{"nested", map[string]any{"x": []string{"y"}}, "{\"x\":[\"y\"]}\n"},
}

func TestEncodeValuesAndHeaders(t *testing.T) {
	for _, c := range jsonValues {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			Encode(rec, c.v)
			res := rec.Result()
			if res.StatusCode != http.StatusOK {
				t.Fatalf("status %d want 200", res.StatusCode)
			}
			if got := res.Header.Get("Content-Type"); got != "text/plain; charset=utf-8" {
				t.Fatalf("Content-Type %q want sniffed text/plain; charset=utf-8", got)
			}
			if got := res.Header.Get("Cache-Control"); got != "" {
				t.Fatalf("Cache-Control %q want unset", got)
			}
			if len(res.Header) != 1 {
				t.Fatalf("headers %v want only Content-Type", res.Header)
			}
			if rec.Body.String() != c.want {
				t.Fatalf("body %q want %q", rec.Body.String(), c.want)
			}
		})
	}
}

func TestEncodePreservesPresetHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "text/html")
	rec.Header().Set("Cache-Control", "max-age=60")
	Encode(rec, nil)
	res := rec.Result()
	if got := res.Header.Get("Content-Type"); got != "text/html" {
		t.Fatalf("Content-Type %q want preset text/html untouched", got)
	}
	if got := res.Header.Get("Cache-Control"); got != "max-age=60" {
		t.Fatalf("Cache-Control %q want preset untouched", got)
	}
	if rec.Body.String() != "null\n" {
		t.Fatalf("body %q", rec.Body.String())
	}
}

func TestEncodeUnmarshalable(t *testing.T) {
	rec := httptest.NewRecorder()
	Encode(rec, make(chan int)) // error swallowed
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("code=%d body=%q want 200 empty", rec.Code, rec.Body.String())
	}
}

func TestWriteJSONValuesAndHeaders(t *testing.T) {
	for _, c := range jsonValues {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			WriteJSON(rec, c.v)
			res := rec.Result()
			if res.StatusCode != http.StatusOK {
				t.Fatalf("status %d want 200", res.StatusCode)
			}
			if got := res.Header.Get("Content-Type"); got != "application/json; charset=utf-8" {
				t.Fatalf("Content-Type %q", got)
			}
			if got := res.Header.Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control %q want no-store", got)
			}
			if len(res.Header) != 2 {
				t.Fatalf("headers %v want exactly Content-Type+Cache-Control", res.Header)
			}
			if rec.Body.String() != c.want {
				t.Fatalf("body %q want %q", rec.Body.String(), c.want)
			}
		})
	}
}

func TestWriteJSONOverwritesPresetHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "text/html")
	rec.Header().Add("Cache-Control", "max-age=60")
	WriteJSON(rec, "x")
	res := rec.Result()
	if got := res.Header.Values("Content-Type"); len(got) != 1 || got[0] != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type values %v want single application/json; charset=utf-8", got)
	}
	if got := res.Header.Values("Cache-Control"); len(got) != 1 || got[0] != "no-store" {
		t.Fatalf("Cache-Control values %v want single no-store", got)
	}
	if rec.Body.String() != "\"x\"\n" {
		t.Fatalf("body %q", rec.Body.String())
	}
}

func TestWriteJSONUnmarshalable(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteJSON(rec, func() {}) // error swallowed, headers still set
	res := rec.Result()
	if res.StatusCode != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("code=%d body=%q want 200 empty", res.StatusCode, rec.Body.String())
	}
	if res.Header.Get("Content-Type") != "application/json; charset=utf-8" ||
		res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("headers %v", res.Header)
	}
}

func TestWriteJSONStatusValuesHeadersCodes(t *testing.T) {
	for _, code := range []int{200, 201, 400, 404, 500, 503} {
		for _, c := range jsonValues {
			rec := httptest.NewRecorder()
			WriteJSONStatus(rec, code, c.v)
			res := rec.Result()
			// Result() snapshots headers at WriteHeader: this also pins
			// that headers are set before the status is written.
			if res.StatusCode != code {
				t.Fatalf("code %d: status %d", code, res.StatusCode)
			}
			if got := res.Header.Get("Content-Type"); got != "application/json; charset=utf-8" {
				t.Fatalf("code %d %s: Content-Type %q", code, c.name, got)
			}
			if got := res.Header.Get("Cache-Control"); got != "no-store" {
				t.Fatalf("code %d %s: Cache-Control %q", code, c.name, got)
			}
			if len(res.Header) != 2 {
				t.Fatalf("code %d %s: headers %v want exactly 2", code, c.name, res.Header)
			}
			if rec.Body.String() != c.want {
				t.Fatalf("code %d %s: body %q want %q", code, c.name, rec.Body.String(), c.want)
			}
		}
	}
}

func TestWriteJSONStatusOverwritesPresetAndUnmarshalable(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "text/html")
	rec.Header().Add("Cache-Control", "max-age=60")
	WriteJSONStatus(rec, http.StatusTeapot, nil)
	res := rec.Result()
	if res.StatusCode != http.StatusTeapot {
		t.Fatalf("status %d want 418", res.StatusCode)
	}
	if got := res.Header.Values("Content-Type"); len(got) != 1 || got[0] != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type values %v", got)
	}
	if got := res.Header.Values("Cache-Control"); len(got) != 1 || got[0] != "no-store" {
		t.Fatalf("Cache-Control values %v", got)
	}
	if rec.Body.String() != "null\n" {
		t.Fatalf("body %q", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	WriteJSONStatus(rec, http.StatusInternalServerError, make(chan int))
	res = rec.Result()
	if res.StatusCode != http.StatusInternalServerError || rec.Body.Len() != 0 {
		t.Fatalf("unmarshalable: code=%d body=%q want 500 empty", res.StatusCode, rec.Body.String())
	}
	if res.Header.Get("Content-Type") != "application/json; charset=utf-8" ||
		res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("unmarshalable headers %v", res.Header)
	}
}
