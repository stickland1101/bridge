package spawnverdict

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	Path        = "/v1/spawn-verdict"
	MaxBody     = 64 << 10
	MaxReply    = 1 << 20
	MaxList     = 8 << 20
	defaultHTTP = 2 * time.Second
)

// Client speaks the typed spawn-verdict endpoint over the state owner's Unix
// socket. It never opens SQLite in the calling process.
type Client struct {
	socket string
	http   *http.Client
}

// NewClient returns a client for socket. An empty socket makes every call
// return an error; callers on the spawn path treat persistence as best-effort.
func NewClient(socket string) *Client {
	socket = strings.TrimSpace(socket)
	return &Client{
		socket: socket,
		http: &http.Client{
			Timeout:       defaultHTTP,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", socket)
				},
				DisableKeepAlives:      true,
				DisableCompression:     true,
				MaxResponseHeaderBytes: 8 << 10,
			},
		},
	}
}

// Record persists one verdict through the single-writer owner.
func (c *Client) Record(ctx context.Context, in Verdict) (Verdict, error) {
	if c == nil || c.http == nil || c.socket == "" {
		return Verdict{}, fmt.Errorf("%w: no state owner socket", ErrInvalid)
	}
	in = Normalize(in)
	if err := Validate(in); err != nil {
		return Verdict{}, err
	}
	var out Verdict
	if err := c.call(ctx, http.MethodPost, Path, in, &out, MaxReply); err != nil {
		return Verdict{}, err
	}
	if out.VerdictID == "" {
		return Verdict{}, fmt.Errorf("spawn verdict: missing acknowledgement")
	}
	return out, nil
}

// List reads verdicts for traceID newest-first. limit <= 0 defaults to 20.
func (c *Client) List(ctx context.Context, traceID string, limit int) ([]Verdict, error) {
	if c == nil || c.http == nil || c.socket == "" {
		return nil, fmt.Errorf("%w: no state owner socket", ErrInvalid)
	}
	if limit < 0 || limit > 200 {
		return nil, fmt.Errorf("%w: limit max 200", ErrInvalid)
	}
	path := Path + "?trace=" + url.QueryEscape(strings.TrimSpace(traceID))
	if limit > 0 {
		path += "&limit=" + strconv.Itoa(limit)
	}
	var envelope struct {
		Verdicts []Verdict `json:"verdicts"`
	}
	if err := c.call(ctx, http.MethodGet, path, nil, &envelope, MaxList); err != nil {
		return nil, err
	}
	if envelope.Verdicts == nil {
		envelope.Verdicts = []Verdict{}
	}
	return envelope.Verdicts, nil
}

func (c *Client) call(ctx context.Context, method, path string, in, out any, maxResponse int64) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		if len(raw) > MaxBody {
			return fmt.Errorf("%w: request too large", ErrInvalid)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://state-owner"+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > maxResponse {
		return fmt.Errorf("spawn verdict: response too large")
	}
	switch resp.StatusCode {
	case http.StatusOK:
		if out == nil {
			return nil
		}
		return json.Unmarshal(raw, out)
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return ErrInvalid
	case http.StatusConflict:
		return ErrConflict
	case http.StatusNotFound:
		return ErrNotFound
	default:
		return fmt.Errorf("spawn verdict: http %d", resp.StatusCode)
	}
}
