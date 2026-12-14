package credbroker

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Stage2 AI relay limits. Bodies are bounded because the request must be
// parsed (model whitelist) before anything is forwarded; a body we cannot
// inspect is refused, never forwarded blind (same rule as the git relay).
const (
	maxAIBody            = 8 << 20
	maxAIResponse        = 32 << 20
	defaultTokenEstimate = 512
)

// AIRelay is the AI data plane: a lane presents its virtual key (cbk_...) to
// /v1/ai/<entry>/v1/... ; the broker verifies the key binding, the model
// whitelist, expiry, revocation and the quota, then forwards the call to the
// OpenAI-compatible upstream with the *upstream* credential injected. The lane
// never sees the upstream key, and the upstream never sees the virtual key.
type AIRelay struct {
	store   *Store
	audit   *AuditLog
	entries map[string]Entry
	client  *http.Client
	secrets secretResolverSlot
}

// SetSecretResolver attaches the encrypted keyring.
func (a *AIRelay) SetSecretResolver(r SecretResolver) { a.secrets.Set(r) }

// NewAIRelay builds the AI relay. The transport deliberately does not inherit
// HTTP_PROXY (the broker is the egress point) and does not follow redirects
// (an upstream redirect must not become an SSRF primitive).
func NewAIRelay(store *Store, audit *AuditLog, entries map[string]Entry) *AIRelay {
	tr := &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 120 * time.Second,
		ExpectContinueTimeout: time.Second,
		MaxIdleConnsPerHost:   4,
	}
	return &AIRelay{
		store:   store,
		audit:   audit,
		entries: entries,
		client: &http.Client{
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// aiRoute is /v1/ai/<entry>/<tail>. The tail is a closed set: only the two
// OpenAI-compatible endpoints a lane needs are forwarded.
type aiRoute struct {
	entryName string
	entry     Entry
	tail      string
	rawQuery  string
}

func (a *AIRelay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rt, d := a.route(r)
	if d != nil {
		a.deny(w, nil, d, r)
		return
	}
	token := aiTokenFromRequest(r)
	lane := r.Header.Get("X-Bridge-Lane")

	switch rt.tail {
	case "v1/models":
		a.handleModels(w, r, rt, token, lane)
	default:
		a.handleChat(w, r, rt, token, lane)
	}
}

func (a *AIRelay) route(r *http.Request) (*aiRoute, *Denial) {
	esc := r.URL.EscapedPath()
	if !strings.HasPrefix(esc, "/v1/ai/") {
		return nil, &Denial{Code: CodeBadRequest, Hint: "unknown route"}
	}
	segs := strings.Split(strings.TrimPrefix(esc, "/v1/ai/"), "/")
	name, entry, used := "", Entry{}, 0
	for i := len(segs); i >= 1; i-- {
		cand, err := url.PathUnescape(strings.Join(segs[:i], "/"))
		if err != nil {
			continue
		}
		if e, ok := a.entries[cand]; ok {
			name, entry, used = cand, e, i
			break
		}
	}
	if name == "" {
		return nil, &Denial{Code: CodeBadRequest, Hint: "unknown entry"}
	}
	if entry.KindOrDefault() != KindAI {
		// A git entry must never be reachable through the AI plane: the
		// upstream credential would be sent as a Bearer token to a git host.
		return nil, &Denial{Code: CodeBadRequest, Entry: name, Hint: "entry is not an AI entry"}
	}
	tail, err := url.PathUnescape(strings.Join(segs[used:], "/"))
	if err != nil {
		return nil, &Denial{Code: CodeBadRequest, Entry: name, Hint: "malformed path"}
	}
	switch tail {
	case "v1/chat/completions":
	case "v1/models":
		if r.Method != http.MethodGet {
			return nil, &Denial{Code: CodeBadRequest, Entry: name, Hint: "models requires GET"}
		}
	default:
		return nil, &Denial{Code: CodeBadRequest, Entry: name, Hint: "unsupported AI endpoint"}
	}
	return &aiRoute{entryName: name, entry: entry, tail: tail, rawQuery: r.URL.RawQuery}, nil
}

// aiRequest is the subset of the OpenAI chat body the broker needs. Anything
// else is forwarded byte-for-byte.
type aiRequest struct {
	Model               string `json:"model"`
	Stream              bool   `json:"stream"`
	MaxTokens           int64  `json:"max_tokens"`
	MaxCompletionTokens int64  `json:"max_completion_tokens"`
	StreamOptions       *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
}

func (a *AIRelay) handleChat(w http.ResponseWriter, r *http.Request, rt *aiRoute, token, lane string) {
	if r.Method != http.MethodPost {
		a.deny(w, nil, &Denial{Code: CodeBadRequest, Entry: rt.entryName, Op: OpChat,
			Hint: "chat completions requires POST"}, r)
		return
	}
	body, d := readAIBody(r)
	if d != nil {
		d.Entry, d.Op = rt.entryName, OpChat
		a.deny(w, nil, d, r)
		return
	}
	var req aiRequest
	if err := json.Unmarshal(body, &req); err != nil {
		a.deny(w, nil, &Denial{Code: CodeBadRequest, Entry: rt.entryName, Op: OpChat,
			Hint: "request body is not valid JSON"}, r)
		return
	}
	if strings.TrimSpace(req.Model) == "" {
		a.deny(w, nil, &Denial{Code: CodeBadRequest, Entry: rt.entryName, Op: OpChat,
			Hint: "model is required"}, r)
		return
	}

	estimate := req.MaxTokens
	if req.MaxCompletionTokens > estimate {
		estimate = req.MaxCompletionTokens
	}
	if estimate <= 0 {
		estimate = defaultTokenEstimate
	}

	cap, res, d, err := a.store.ReserveAI(token, rt.entryName, req.Model, lane, estimate)
	if err != nil {
		a.deny(w, cap, &Denial{Code: CodeAuditDown, Entry: rt.entryName, Op: OpChat,
			Hint: "quota state unavailable; refusing the request"}, r)
		return
	}
	if d != nil {
		a.deny(w, cap, d, r)
		return
	}

	// Allow is written before the upstream call (fail-closed): a use we cannot
	// account for must not happen.
	allow := eventFor(cap)
	allow.Event = "use.ai"
	allow.Entry = rt.entryName
	allow.Op = OpChat
	allow.Scope = req.Model
	allow.Decision = "allow"
	allow.Result = "ok"
	allow.Detail = fmt.Sprintf("endpoint=%s stream=%t reserved_tokens=%d", rt.tail, req.Stream, res.Tokens)
	if err := a.audit.Write(allow); err != nil {
		_ = a.store.ReleaseAI(token, res)
		a.deny(w, cap, &Denial{Code: CodeAuditDown, Entry: rt.entryName, Op: OpChat,
			Hint: "audit log unavailable; refusing the request"}, r)
		return
	}

	out, secret, err := a.upstreamRequest(r, rt, body)
	if err != nil {
		_ = a.store.SettleAI(token, res, 0)
		a.denySettled(w, cap, &Denial{Code: "upstream-error", Entry: rt.entryName, Op: OpChat,
			Hint: "upstream credential unavailable"}, r, res, 0, 0)
		return
	}
	a.audit.AddSecret(secret)

	resp, err := a.client.Do(out)
	if err != nil {
		_ = a.store.SettleAI(token, res, 0)
		a.denySettled(w, cap, &Denial{Code: "upstream-error", Entry: rt.entryName, Op: OpChat,
			Hint: "upstream request failed"}, r, res, 0, 0)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxAIResponse))
		_ = a.store.SettleAI(token, res, 0)
		a.auditSettle(cap, rt, req.Model, res, 0, resp.StatusCode, false)
		copyAIResponseHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(raw)
		return
	}

	if req.Stream || strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		copyAIResponseHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		flusher, _ := w.(http.Flusher)
		flush := func() {}
		if flusher != nil {
			flush = flusher.Flush
		}
		actual, found := streamUsage(resp.Body, w, flush)
		if !found {
			// No usage block in the stream (client did not ask for one): charge
			// the reservation, which is the worst case we admitted.
			actual = res.Tokens
		}
		_ = a.store.SettleAI(token, res, actual)
		a.auditSettle(cap, rt, req.Model, res, actual, resp.StatusCode, true)
		return
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAIResponse+1))
	if err != nil || len(raw) > maxAIResponse {
		_ = a.store.SettleAI(token, res, res.Tokens)
		a.auditSettle(cap, rt, req.Model, res, res.Tokens, resp.StatusCode, false)
		writeAIError(w, http.StatusBadGateway, &Denial{Code: "upstream-error", Entry: rt.entryName,
			Op: OpChat, Hint: "upstream response unreadable or too large"})
		return
	}
	actual, found := usageTokens(raw)
	if !found {
		actual = res.Tokens
	}
	_ = a.store.SettleAI(token, res, actual)
	a.auditSettle(cap, rt, req.Model, res, actual, resp.StatusCode, false)
	copyAIResponseHeaders(w.Header(), resp.Header)
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(raw)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(raw)
}

// handleModels lists the upstream models filtered to the virtual key's
// whitelist. It consumes no chat quota but still requires a live key: the
// read-only path is how a lane discovers what it may call.
func (a *AIRelay) handleModels(w http.ResponseWriter, r *http.Request, rt *aiRoute, token, lane string) {
	cap, d := a.store.AuthorizeAIKey(token, rt.entryName, "", lane)
	if d != nil {
		a.deny(w, cap, d, r)
		return
	}
	g := cap.grant(rt.entryName)
	if g == nil || !containsOp(g.Ops, OpModels) {
		a.deny(w, cap, &Denial{Code: CodeOpNotAuthorized, Entry: rt.entryName, Op: OpModels,
			Hint: "model listing is not granted for this entry"}, r)
		return
	}
	allow := eventFor(cap)
	allow.Event = "use.ai"
	allow.Entry = rt.entryName
	allow.Op = OpModels
	allow.Decision = "allow"
	allow.Result = "ok"
	allow.Detail = "endpoint=" + rt.tail
	if err := a.audit.Write(allow); err != nil {
		a.deny(w, cap, &Denial{Code: CodeAuditDown, Entry: rt.entryName, Op: OpModels,
			Hint: "audit log unavailable; refusing the request"}, r)
		return
	}

	out, secret, err := a.upstreamRequest(r, rt, nil)
	if err != nil {
		a.denySettled(w, cap, &Denial{Code: "upstream-error", Entry: rt.entryName, Op: OpModels,
			Hint: "upstream credential unavailable"}, r, nil, 0, 0)
		return
	}
	a.audit.AddSecret(secret)
	resp, err := a.client.Do(out)
	if err != nil {
		a.denySettled(w, cap, &Denial{Code: "upstream-error", Entry: rt.entryName, Op: OpModels,
			Hint: "upstream request failed"}, r, nil, 0, 0)
		return
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxAIResponse))
	if resp.StatusCode >= 400 {
		copyAIResponseHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(raw)
		return
	}
	filtered, err := filterModels(raw, g.Models)
	if err != nil {
		writeAIError(w, http.StatusBadGateway, &Denial{Code: "upstream-error", Entry: rt.entryName,
			Op: OpModels, Hint: "upstream model list unreadable"})
		return
	}
	copyAIResponseHeaders(w.Header(), resp.Header)
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(filtered)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(filtered)
}

// upstreamRequest builds the outbound call. The lane's Authorization and any
// X-Bridge-* header stay local; only protocol headers are forwarded, and the
// upstream credential is injected here and nowhere else.
func (a *AIRelay) upstreamRequest(r *http.Request, rt *aiRoute, body []byte) (*http.Request, string, error) {
	secret, err := rt.entry.credential(r.Context(), a.secrets.Get())
	if err != nil {
		return nil, "", err
	}
	target := strings.TrimSuffix(rt.entry.Upstream, "/") + "/" + rt.tail
	if rt.rawQuery != "" {
		target += "?" + rt.rawQuery
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target, rd)
	if err != nil {
		return nil, "", err
	}
	for _, h := range []string{"Content-Type", "Accept", "OpenAI-Beta"} {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	if req.Header.Get("Content-Type") == "" && body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", "cred-broker-stage2")
	req.Header.Set("Authorization", "Bearer "+secret)
	if body != nil {
		req.ContentLength = int64(len(body))
	}
	return req, secret, nil
}

// auditSettle records the settled usage after the upstream answered. Failures
// here cannot un-send a request, so they are not fail-closed; the quota state
// itself is already updated.
func (a *AIRelay) auditSettle(cap *Capability, rt *aiRoute, model string, res *AIReservation, tokens int64, upstreamStatus int, streamed bool) {
	ev := eventFor(cap)
	ev.Event = "ai.usage"
	ev.Entry = rt.entryName
	ev.Op = OpChat
	ev.Scope = model
	ev.Decision = "allow"
	ev.Result = "ok"
	if upstreamStatus >= 400 {
		ev.Result = "error"
		ev.Code = "upstream-error"
	}
	detail := fmt.Sprintf("tokens=%d reserved=%d stream=%t upstream_status=%d", tokens, res.Tokens, streamed, upstreamStatus)
	if g := cap.grant(rt.entryName); g != nil {
		detail += fmt.Sprintf(" requests=%d/%d tokens_total=%d/%d",
			cap.RequestsUsed, g.QuotaRequests, cap.TokensUsed+tokens, g.QuotaTokens)
	}
	ev.Detail = detail
	_ = a.audit.Write(ev)
}

func (a *AIRelay) deny(w http.ResponseWriter, cap *Capability, d *Denial, r *http.Request) {
	ev := eventFor(cap)
	ev.Event = "deny"
	ev.Entry = d.Entry
	ev.Op = d.Op
	ev.Scope = d.Scope
	ev.Decision = "deny"
	ev.Result = "denied"
	ev.Code = string(d.Code)
	ev.Detail = "method=" + r.Method + " path=" + r.URL.Path
	_ = a.audit.Write(ev)
	writeAIError(w, statusForAI(d.Code), d)
}

// denySettled is a refusal after the reservation was settled (upstream
// failure); it records the same deny row and the settled usage.
func (a *AIRelay) denySettled(w http.ResponseWriter, cap *Capability, d *Denial, r *http.Request, res *AIReservation, tokens int64, upstreamStatus int) {
	ev := eventFor(cap)
	ev.Event = "deny"
	ev.Entry = d.Entry
	ev.Op = d.Op
	ev.Decision = "deny"
	ev.Result = "error"
	ev.Code = string(d.Code)
	ev.Detail = fmt.Sprintf("method=%s path=%s tokens=%d", r.Method, r.URL.Path, tokens)
	_ = a.audit.Write(ev)
	writeAIError(w, statusForAI(d.Code), d)
}

func statusForAI(code DenialCode) int {
	switch code {
	case CodeTokenMissing, CodeTokenInvalid, CodeTokenExpired, CodeTokenRevoked:
		return http.StatusUnauthorized
	case CodeQuotaExceeded:
		return http.StatusTooManyRequests
	case CodeBadRequest:
		return http.StatusBadRequest
	case CodeAuditDown, "upstream-error":
		return http.StatusBadGateway
	default:
		return http.StatusForbidden
	}
}

// writeAIError emits an OpenAI-compatible error envelope: lanes already parse
// error.code, so the refusal is actionable without a bespoke client.
func writeAIError(w http.ResponseWriter, status int, d *Denial) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{
		"message": d.Error(),
		"type":    "cred_denied",
		"code":    string(d.Code),
		"entry":   d.Entry,
		"op":      d.Op,
		"scope":   d.Scope,
		"hint":    d.Hint,
	}})
}

// aiTokenFromRequest accepts the three shapes an OpenAI-compatible client can
// produce. A key that is presented but malformed is passed through to the
// store, which answers token-invalid (401) instead of leaking "no such route".
func aiTokenFromRequest(r *http.Request) string {
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); auth != "" {
		if len(auth) > 7 && strings.EqualFold(auth[:7], "bearer ") {
			return strings.TrimSpace(auth[7:])
		}
		if len(auth) > 6 && strings.EqualFold(auth[:6], "bearer") {
			return strings.TrimSpace(auth[6:])
		}
		if len(auth) > 5 && strings.EqualFold(auth[:5], "basic") {
			if rawBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(auth[5:])); err == nil {
				raw := string(rawBytes)
				if i := strings.IndexByte(raw, ':'); i >= 0 {
					if pw := strings.TrimSpace(raw[i+1:]); strings.HasPrefix(pw, TokenPrefixAI) {
						return pw
					}
				}
			}
		}
	}
	if k := strings.TrimSpace(r.Header.Get("X-Api-Key")); k != "" {
		return k
	}
	return ""
}

func readAIBody(r *http.Request) ([]byte, *Denial) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxAIBody+1))
	if err != nil {
		return nil, &Denial{Code: CodeBadRequest, Hint: "cannot read request body"}
	}
	if len(raw) > maxAIBody {
		return nil, &Denial{Code: CodeBadRequest, Hint: "request body exceeds the AI buffer limit"}
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, &Denial{Code: CodeBadRequest, Hint: "empty request body"}
	}
	return raw, nil
}

// usagePayload is the minimal shape of the OpenAI usage block.
type usagePayload struct {
	Usage *struct {
		TotalTokens      *int64 `json:"total_tokens"`
		PromptTokens     *int64 `json:"prompt_tokens"`
		CompletionTokens *int64 `json:"completion_tokens"`
	} `json:"usage"`
}

// usageTokens extracts total token usage from a JSON body. It reports false
// when the upstream did not send a usage block at all.
func usageTokens(raw []byte) (int64, bool) {
	var p usagePayload
	if err := json.Unmarshal(raw, &p); err != nil || p.Usage == nil {
		return 0, false
	}
	if p.Usage.TotalTokens != nil {
		return *p.Usage.TotalTokens, true
	}
	if p.Usage.PromptTokens == nil && p.Usage.CompletionTokens == nil {
		return 0, false
	}
	var total int64
	if p.Usage.PromptTokens != nil {
		total += *p.Usage.PromptTokens
	}
	if p.Usage.CompletionTokens != nil {
		total += *p.Usage.CompletionTokens
	}
	return total, true
}

// streamUsage copies an SSE stream to the client while looking for the final
// usage block, so streaming and non-streaming calls are accounted the same way.
func streamUsage(src io.Reader, dst io.Writer, flush func()) (int64, bool) {
	br := bufio.NewReaderSize(src, 32<<10)
	var usage int64
	found := false
	written := 0
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			if _, werr := dst.Write(line); werr != nil {
				return usage, found
			}
			if flush != nil {
				flush()
			}
			written += len(line)
			if written > maxAIResponse {
				return usage, found
			}
			if payload, ok := ssePayload(line); ok {
				if t, ok := usageTokens(payload); ok {
					usage, found = t, true
				}
			}
		}
		if err != nil {
			break
		}
	}
	return usage, found
}

func ssePayload(line []byte) ([]byte, bool) {
	trimmed := bytes.TrimSpace(line)
	if !bytes.HasPrefix(trimmed, []byte("data:")) {
		return nil, false
	}
	payload := bytes.TrimSpace(bytes.TrimPrefix(trimmed, []byte("data:")))
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
		return nil, false
	}
	return payload, true
}

// filterModels keeps only the models the virtual key is allowed to call. An
// unparseable upstream answer fails closed (no model list at all).
func filterModels(raw []byte, allowed []string) ([]byte, error) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	list, _ := doc["data"].([]any)
	kept := make([]any, 0, len(list))
	for _, item := range list {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := obj["id"].(string)
		if matchAnyModel(allowed, id) {
			kept = append(kept, obj)
		}
	}
	doc["data"] = kept
	return json.Marshal(doc)
}

func copyAIResponseHeaders(dst, src http.Header) {
	for k, vs := range src {
		switch http.CanonicalHeaderKey(k) {
		case "Www-Authenticate", "Set-Cookie", "Connection", "Content-Length", "Transfer-Encoding":
			continue
		}
		for _, v := range vs {
			dst.Add(k, v)
		}
	}
}
