package credbroker

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// test upstream: an OpenAI-compatible mock, standing in for newapi/gpt-load
// ---------------------------------------------------------------------------

// mockAIUpstream is the broker-side "real" credential holder. It refuses any
// request that does not carry the injected upstream key, records what the
// broker forwarded, and reports deterministic usage.
type mockAIUpstream struct {
	t   *testing.T
	key string

	srv  *httptest.Server
	hits int64

	mu         sync.Mutex
	seenAuth   []string
	seenBridge []string
	seenModels []string
}

func newMockAIUpstream(t *testing.T, key string) *mockAIUpstream {
	t.Helper()
	m := &mockAIUpstream{t: t, key: key}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&m.hits, 1)
		m.mu.Lock()
		m.seenAuth = append(m.seenAuth, r.Header.Get("Authorization"))
		m.seenBridge = append(m.seenBridge, r.Header.Get("X-Bridge-Lane"))
		m.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":"bad-upstream-key"}}`))
			return
		}
		var req struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &req)
		m.mu.Lock()
		m.seenModels = append(m.seenModels, req.Model)
		m.mu.Unlock()
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"hi"}}]}`+"\n\n")
			if fl != nil {
				fl.Flush()
			}
			fmt.Fprint(w, `data: {"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`+"\n\n")
			if fl != nil {
				fl.Flush()
			}
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-mock",
			"object":  "chat.completion",
			"model":   req.Model,
			"choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": "ok"}}},
			"usage":   map[string]int{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
		})
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list",
			"data": []any{
				map[string]any{"id": "gpt-4o-mini", "object": "model"},
				map[string]any{"id": "gpt-4o", "object": "model"},
				map[string]any{"id": "text-embedding-3-small", "object": "model"},
			},
		})
	})
	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

// upstreamKey is a clearly fake placeholder. It intentionally has the "sk-"
// shape so the audit leak tests prove that shape is scrubbed.
const upstreamKey = "sk-stage2-test-upstream-placeholder-0001"

// ---------------------------------------------------------------------------
// harness
// ---------------------------------------------------------------------------

type aiHarness struct {
	t        *testing.T
	store    *Store
	audit    *AuditLog
	relay    *httptest.Server
	admin    *httptest.Server
	entries  map[string]Entry
	mock     *mockAIUpstream
	stateDir string
}

func newAIHarness(t *testing.T) *aiHarness {
	t.Helper()
	t.Setenv("CREDBROKER_TEST_AI_UPSTREAM", upstreamKey)
	mock := newMockAIUpstream(t, upstreamKey)
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "capabilities.json"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	audit, err := OpenAuditLog(filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatalf("open audit: %v", err)
	}
	entries := map[string]Entry{
		"ai/mock": {Name: "ai/mock", Kind: KindAI, Upstream: mock.srv.URL,
			TokenEnv: "CREDBROKER_TEST_AI_UPSTREAM"},
		"cloud/instabox": {Name: "cloud/instabox", Kind: KindAI, Upstream: mock.srv.URL,
			TokenEnv: "CREDBROKER_TEST_AI_UPSTREAM"},
		"git/mock": {Name: "git/mock", Kind: KindGit, Upstream: "http://127.0.0.1:1",
			TokenEnv: "CREDBROKER_TEST_GIT_UPSTREAM"},
	}
	server := NewServer(store, audit, entries)
	srv := httptest.NewServer(server.DataHandler())
	t.Cleanup(srv.Close)
	admin := httptest.NewServer(server.AdminHandler())
	t.Cleanup(admin.Close)
	return &aiHarness{t: t, store: store, audit: audit, relay: srv, admin: admin,
		entries: entries, mock: mock, stateDir: dir}
}

func (h *aiHarness) issue(lane string, models []string, quotaReq int, quotaTok int64, ttl time.Duration) string {
	h.t.Helper()
	return h.issueEntry("ai/mock", lane, models, quotaReq, quotaTok, ttl)
}

func (h *aiHarness) issueEntry(entry, lane string, models []string, quotaReq int, quotaTok int64, ttl time.Duration) string {
	h.t.Helper()
	if ttl == 0 {
		ttl = time.Hour
	}
	ops := []string{OpChat}
	if len(models) > 0 {
		ops = []string{OpChat, OpModels}
	}
	token, _, err := h.store.Issue(IssueInput{
		Kind: KindAI, Lane: lane, Trace: "trace-" + lane, Session: "sess-" + lane,
		TTL: ttl, Grants: []Grant{{
			Entry: entry, Ops: ops, Models: models,
			QuotaRequests: quotaReq, QuotaTokens: quotaTok,
		}},
	})
	if err != nil {
		h.t.Fatalf("issue: %v", err)
	}
	return token
}

// adminIssue mints a virtual key through the unix-socket-equivalent admin
// handler, which is the real dispatcher path (and writes the cap.issue row).
func (h *aiHarness) adminIssue(lane string, models []string, quotaReq int, quotaTok int64, ttlSec int) (string, string) {
	h.t.Helper()
	return h.adminIssueEntry("ai/mock", lane, models, quotaReq, quotaTok, ttlSec)
}

func (h *aiHarness) adminIssueEntry(entry, lane string, models []string, quotaReq int, quotaTok int64, ttlSec int) (string, string) {
	h.t.Helper()
	payload := map[string]any{
		"lane": lane, "trace": "trace-" + lane, "session": "sess-" + lane,
		"entry": entry, "models": models,
		"quota_requests": quotaReq, "quota_tokens": quotaTok, "ttl_s": ttlSec,
	}
	body, _ := json.Marshal(payload)
	resp, err := http.Post(h.admin.URL+"/v1/ai/key", "application/json", bytes.NewReader(body))
	if err != nil {
		h.t.Fatalf("admin issue: %v", err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != http.StatusOK {
		h.t.Fatalf("admin issue status %d: %v", resp.StatusCode, out)
	}
	key, _ := out["key"].(string)
	id, _ := out["id"].(string)
	if len(key) == 0 || len(id) != 12 {
		h.t.Fatalf("admin issue response missing key/id: %v", out)
	}
	return key, id
}

// adminRevoke revokes through the admin handler, the path acp-remote uses at
// turn end (it writes the cap.revoke row).
func (h *aiHarness) adminRevoke(key, reason string) {
	h.t.Helper()
	body, _ := json.Marshal(map[string]string{"token": key, "reason": reason})
	resp, err := http.Post(h.admin.URL+"/v1/capability/revoke", "application/json", bytes.NewReader(body))
	if err != nil {
		h.t.Fatalf("admin revoke: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		h.t.Fatalf("admin revoke status = %d", resp.StatusCode)
	}
}

// chat performs one OpenAI-compatible call through the relay.
func (h *aiHarness) chat(key, lane, model string, extra map[string]any) (int, map[string]any) {
	h.t.Helper()
	return h.chatEntry("ai/mock", key, lane, model, extra)
}

func (h *aiHarness) chatEntry(entry, key, lane, model string, extra map[string]any) (int, map[string]any) {
	h.t.Helper()
	payload := map[string]any{"model": model, "messages": []any{
		map[string]string{"role": "user", "content": "ping"},
	}, "max_tokens": 10}
	for k, v := range extra {
		payload[k] = v
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequest("POST", h.relay.URL+"/v1/ai/"+url.PathEscape(entry)+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if lane != "" {
		req.Header.Set("X-Bridge-Lane", lane)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatalf("chat: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

func errCode(t *testing.T, body map[string]any) string {
	t.Helper()
	e, ok := body["error"].(map[string]any)
	if !ok {
		t.Fatalf("no error envelope in %v", body)
	}
	code, _ := e["code"].(string)
	return code
}

func (h *aiHarness) usage(key string) AIUsage {
	h.t.Helper()
	cap, err := h.store.Lookup(key)
	if err != nil {
		h.t.Fatalf("lookup: %v", err)
	}
	u := AIUsage{RequestsUsed: cap.RequestsUsed, TokensUsed: cap.TokensUsed,
		TokensReserved: cap.TokensReserved}
	return u
}

// ---------------------------------------------------------------------------
// happy path: issue -> chat -> quota deducted
// ---------------------------------------------------------------------------

func TestAIKeyIssueAndChatDeductsQuota(t *testing.T) {
	h := newAIHarness(t)
	key := h.issue("lane-a", []string{"gpt-4o-mini"}, 3, 1000, time.Hour)
	if !strings.HasPrefix(key, TokenPrefixAI) {
		t.Fatalf("virtual key must carry the AI prefix, got %q", key)
	}

	status, body := h.chat(key, "lane-a", "gpt-4o-mini", nil)
	if status != http.StatusOK {
		t.Fatalf("chat status %d: %v", status, body)
	}
	if got := body["model"]; got != "gpt-4o-mini" {
		t.Fatalf("unexpected model echo: %v", got)
	}
	if atomic.LoadInt64(&h.mock.hits) != 1 {
		t.Fatalf("upstream hits = %d, want 1", h.mock.hits)
	}
	u := h.usage(key)
	if u.RequestsUsed != 1 || u.TokensUsed != 15 || u.TokensReserved != 0 {
		t.Fatalf("quota after one call = %+v, want requests=1 tokens=15 reserved=0", u)
	}

	status, body = h.chat(key, "lane-a", "gpt-4o-mini", nil)
	if status != http.StatusOK {
		t.Fatalf("second chat status %d: %v", status, body)
	}
	u = h.usage(key)
	if u.RequestsUsed != 2 || u.TokensUsed != 30 {
		t.Fatalf("quota after two calls = %+v, want requests=2 tokens=30", u)
	}
}

func TestAIModelsEndpointFiltersWhitelist(t *testing.T) {
	h := newAIHarness(t)
	key := h.issue("lane-m", []string{"gpt-4o-mini", "text-embedding-3-*"}, 5, 1000, time.Hour)
	req, _ := http.NewRequest("GET", h.relay.URL+"/v1/ai/ai%2Fmock/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("models: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("models status = %d", resp.StatusCode)
	}
	var doc struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatalf("decode models: %v", err)
	}
	var ids []string
	for _, m := range doc.Data {
		ids = append(ids, m.ID)
	}
	got := strings.Join(ids, ",")
	if got != "gpt-4o-mini,text-embedding-3-small" {
		t.Fatalf("filtered models = %q", got)
	}
	// Model listing is discovery: it must not burn the chat quota.
	if u := h.usage(key); u.RequestsUsed != 0 || u.TokensUsed != 0 {
		t.Fatalf("models call consumed quota: %+v", u)
	}
}

func TestAIInstaBoxEntryModelsChatUsage(t *testing.T) {
	h := newAIHarness(t)
	key, _ := h.adminIssueEntry("cloud/instabox", "lane-ib", []string{"gpt-4o-mini"}, 2, 1000, 3600)

	// Probe: model listing goes through the same capability and entry path,
	// filters to the grant whitelist, and does not burn chat quota.
	req, _ := http.NewRequest("GET", h.relay.URL+"/v1/ai/cloud%2Finstabox/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("models: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("models status = %d", resp.StatusCode)
	}
	var doc struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatalf("decode models: %v", err)
	}
	if len(doc.Data) != 1 || doc.Data[0].ID != "gpt-4o-mini" {
		t.Fatalf("filtered models = %+v", doc.Data)
	}
	if u := h.usage(key); u.RequestsUsed != 0 || u.TokensUsed != 0 {
		t.Fatalf("models probe consumed quota: %+v", u)
	}

	status, body := h.chatEntry("cloud/instabox", key, "lane-ib", "gpt-4o-mini", nil)
	if status != http.StatusOK {
		t.Fatalf("chat status %d: %v", status, body)
	}
	if u := h.usage(key); u.RequestsUsed != 1 || u.TokensUsed != 15 {
		t.Fatalf("usage after chat = %+v, want requests=1 tokens=15", u)
	}

	// The settled usage event must name the exact entry so the unified DB
	// (credevents.BrokerAuditSink) attributes it to cloud/instabox.
	raw, err := os.ReadFile(filepath.Join(h.stateDir, "audit.jsonl"))
	if err != nil {
		t.Fatalf("read audit: %v", err)
	}
	found := false
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("audit row: %v", err)
		}
		if ev.Event == "ai.usage" && ev.Entry == "cloud/instabox" && ev.Op == OpChat &&
			strings.Contains(ev.Detail, "tokens=15") {
			found = true
		}
		if strings.Contains(line, key) || strings.Contains(line, upstreamKey) {
			t.Fatalf("audit leaked a credential: %s", line)
		}
	}
	if !found {
		t.Fatalf("missing ai.usage entry=cloud/instabox tokens=15 in audit: %s", raw)
	}
}

func TestAIStreamingUsageIsAccounted(t *testing.T) {
	h := newAIHarness(t)
	key := h.issue("lane-s", []string{"gpt-4o-mini"}, 5, 1000, time.Hour)
	status, _ := h.chat(key, "lane-s", "gpt-4o-mini", map[string]any{"stream": true})
	if status != http.StatusOK {
		t.Fatalf("stream status = %d", status)
	}
	if u := h.usage(key); u.RequestsUsed != 1 || u.TokensUsed != 7 {
		t.Fatalf("stream quota = %+v, want requests=1 tokens=7", u)
	}
}

// ---------------------------------------------------------------------------
// rejection matrix
// ---------------------------------------------------------------------------

func TestAIDenyMatrix(t *testing.T) {
	t.Run("model_not_in_whitelist", func(t *testing.T) {
		h := newAIHarness(t)
		key := h.issue("lane-a", []string{"gpt-4o-mini"}, 5, 1000, time.Hour)
		status, body := h.chat(key, "lane-a", "gpt-4o", nil)
		if status != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", status)
		}
		if got := errCode(t, body); got != string(CodeModelNotAllowed) {
			t.Fatalf("code = %q", got)
		}
		if h.usage(key).RequestsUsed != 0 {
			t.Fatalf("denied request must not consume quota")
		}
	})

	t.Run("request_quota_exhausted", func(t *testing.T) {
		h := newAIHarness(t)
		key := h.issue("lane-q", []string{"gpt-4o-mini"}, 1, 1000, time.Hour)
		if status, body := h.chat(key, "lane-q", "gpt-4o-mini", nil); status != http.StatusOK {
			t.Fatalf("first call status = %d: %v", status, body)
		}
		status, body := h.chat(key, "lane-q", "gpt-4o-mini", nil)
		if status != http.StatusTooManyRequests {
			t.Fatalf("second call status = %d, want 429", status)
		}
		if got := errCode(t, body); got != string(CodeQuotaExceeded) {
			t.Fatalf("code = %q", got)
		}
		if atomic.LoadInt64(&h.mock.hits) != 1 {
			t.Fatalf("upstream must not be reached after quota exhaustion, hits=%d", h.mock.hits)
		}
	})

	t.Run("token_quota_exhausted", func(t *testing.T) {
		h := newAIHarness(t)
		key := h.issue("lane-t", []string{"gpt-4o-mini"}, 0, 15, time.Hour)
		if status, body := h.chat(key, "lane-t", "gpt-4o-mini", nil); status != http.StatusOK {
			t.Fatalf("first call status = %d: %v", status, body)
		}
		status, body := h.chat(key, "lane-t", "gpt-4o-mini", nil)
		if status != http.StatusTooManyRequests {
			t.Fatalf("status = %d, want 429", status)
		}
		if got := errCode(t, body); got != string(CodeQuotaExceeded) {
			t.Fatalf("code = %q", got)
		}
	})

	t.Run("expired", func(t *testing.T) {
		h := newAIHarness(t)
		key := h.issue("lane-e", []string{"gpt-4o-mini"}, 5, 1000, time.Minute)
		h.store.SetClock(func() time.Time { return time.Now().Add(2 * time.Minute) })
		status, body := h.chat(key, "lane-e", "gpt-4o-mini", nil)
		if status != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", status)
		}
		if got := errCode(t, body); got != string(CodeTokenExpired) {
			t.Fatalf("code = %q", got)
		}
	})

	t.Run("revoked", func(t *testing.T) {
		h := newAIHarness(t)
		key := h.issue("lane-r", []string{"gpt-4o-mini"}, 5, 1000, time.Hour)
		if _, err := h.store.Revoke(key, "test"); err != nil {
			t.Fatalf("revoke: %v", err)
		}
		status, body := h.chat(key, "lane-r", "gpt-4o-mini", nil)
		if status != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", status)
		}
		if got := errCode(t, body); got != string(CodeTokenRevoked) {
			t.Fatalf("code = %q", got)
		}
	})

	t.Run("lane_mismatch", func(t *testing.T) {
		h := newAIHarness(t)
		key := h.issue("lane-a", []string{"gpt-4o-mini"}, 5, 1000, time.Hour)
		status, body := h.chat(key, "lane-other", "gpt-4o-mini", nil)
		if status != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", status)
		}
		if got := errCode(t, body); got != string(CodeLaneMismatch) {
			t.Fatalf("code = %q", got)
		}
	})

	t.Run("forged_key", func(t *testing.T) {
		h := newAIHarness(t)
		h.issue("lane-a", []string{"gpt-4o-mini"}, 5, 1000, time.Hour)
		status, body := h.chat(TokenPrefixAI+"AAAAforgedkeyAAAA", "lane-a", "gpt-4o-mini", nil)
		if status != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", status)
		}
		if got := errCode(t, body); got != string(CodeTokenInvalid) {
			t.Fatalf("code = %q", got)
		}
	})

	t.Run("tampered_key", func(t *testing.T) {
		h := newAIHarness(t)
		key := h.issue("lane-a", []string{"gpt-4o-mini"}, 5, 1000, time.Hour)
		tampered := key[:len(key)-1] + flipLast(key)
		status, body := h.chat(tampered, "lane-a", "gpt-4o-mini", nil)
		if status != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", status)
		}
		if got := errCode(t, body); got != string(CodeTokenInvalid) {
			t.Fatalf("code = %q", got)
		}
	})

	t.Run("no_key", func(t *testing.T) {
		h := newAIHarness(t)
		status, body := h.chat("", "lane-a", "gpt-4o-mini", nil)
		if status != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", status)
		}
		if got := errCode(t, body); got != string(CodeTokenMissing) {
			t.Fatalf("code = %q", got)
		}
	})

	t.Run("entry_not_granted", func(t *testing.T) {
		h := newAIHarness(t)
		// The capability only covers ai/mock; ask for another entry name.
		key := h.issue("lane-a", []string{"gpt-4o-mini"}, 5, 1000, time.Hour)
		h.entries["ai/other"] = Entry{Name: "ai/other", Kind: KindAI, Upstream: h.mock.srv.URL,
			TokenEnv: "CREDBROKER_TEST_AI_UPSTREAM"}
		srv := httptest.NewServer(NewServer(h.store, h.audit, h.entries).DataHandler())
		defer srv.Close()
		req, _ := http.NewRequest("POST", srv.URL+"/v1/ai/ai%2Fother/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-4o-mini","messages":[]}`))
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("chat: %v", err)
		}
		defer resp.Body.Close()
		var body map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&body)
		if resp.StatusCode != http.StatusForbidden || errCode(t, body) != string(CodeEntryNotAllowed) {
			t.Fatalf("status=%d body=%v", resp.StatusCode, body)
		}
	})

	t.Run("op_not_granted", func(t *testing.T) {
		h := newAIHarness(t)
		key, _, err := h.store.Issue(IssueInput{
			Kind: KindAI, Lane: "lane-op", TTL: time.Hour,
			Grants: []Grant{{Entry: "ai/mock", Ops: []string{OpChat},
				Models: []string{"gpt-4o-mini"}, QuotaRequests: 5}},
		})
		if err != nil {
			t.Fatalf("issue: %v", err)
		}
		req, _ := http.NewRequest("GET", h.relay.URL+"/v1/ai/ai%2Fmock/v1/models", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("models: %v", err)
		}
		defer resp.Body.Close()
		var body map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&body)
		if resp.StatusCode != http.StatusForbidden || errCode(t, body) != string(CodeOpNotAuthorized) {
			t.Fatalf("status=%d body=%v", resp.StatusCode, body)
		}
	})

	t.Run("git_entry_on_ai_plane", func(t *testing.T) {
		h := newAIHarness(t)
		key := h.issue("lane-a", []string{"gpt-4o-mini"}, 5, 1000, time.Hour)
		req, _ := http.NewRequest("POST", h.relay.URL+"/v1/ai/git%2Fmock/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-4o-mini"}`))
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("chat: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", resp.StatusCode)
		}
	})

	t.Run("ai_key_on_git_plane", func(t *testing.T) {
		h := newAIHarness(t)
		key := h.issue("lane-a", []string{"gpt-4o-mini"}, 5, 1000, time.Hour)
		req, _ := http.NewRequest("GET",
			h.relay.URL+"/v1/git/git%2Fmock/owner/repo.git/info/refs?service=git-upload-pack", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("git: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("AI key on git plane status = %d, want 403", resp.StatusCode)
		}
	})

	t.Run("bad_json", func(t *testing.T) {
		h := newAIHarness(t)
		key := h.issue("lane-a", []string{"gpt-4o-mini"}, 5, 1000, time.Hour)
		req, _ := http.NewRequest("POST", h.relay.URL+"/v1/ai/ai%2Fmock/v1/chat/completions",
			strings.NewReader("{not json"))
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("chat: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", resp.StatusCode)
		}
	})

	t.Run("model_missing", func(t *testing.T) {
		h := newAIHarness(t)
		key := h.issue("lane-a", []string{"gpt-4o-mini"}, 5, 1000, time.Hour)
		req, _ := http.NewRequest("POST", h.relay.URL+"/v1/ai/ai%2Fmock/v1/chat/completions",
			strings.NewReader(`{"messages":[]}`))
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("chat: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", resp.StatusCode)
		}
	})
}

func flipLast(key string) string {
	last := key[len(key)-1]
	if last == 'A' {
		return "B"
	}
	return "A"
}

// ---------------------------------------------------------------------------
// concurrency: the quota must be exact under parallel requests
// ---------------------------------------------------------------------------

func TestAIQuotaConcurrentIsExact(t *testing.T) {
	h := newAIHarness(t)
	const budget = 10
	key := h.issue("lane-c", []string{"gpt-4o-mini"}, budget, 1_000_000, time.Hour)

	const parallel = 60
	var ok, limited, other int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < parallel; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			status, _ := h.chat(key, "lane-c", "gpt-4o-mini", nil)
			switch status {
			case http.StatusOK:
				atomic.AddInt64(&ok, 1)
			case http.StatusTooManyRequests:
				atomic.AddInt64(&limited, 1)
			default:
				atomic.AddInt64(&other, 1)
			}
		}()
	}
	close(start)
	wg.Wait()

	if ok != budget {
		t.Fatalf("admitted %d requests, want exactly %d (limited=%d other=%d)", ok, budget, limited, other)
	}
	if limited != parallel-budget || other != 0 {
		t.Fatalf("limited=%d other=%d, want limited=%d other=0", limited, other, parallel-budget)
	}
	if got := atomic.LoadInt64(&h.mock.hits); got != budget {
		t.Fatalf("upstream hits = %d, want %d", got, budget)
	}
	u := h.usage(key)
	if u.RequestsUsed != budget || u.TokensReserved != 0 {
		t.Fatalf("counters = %+v, want requests=%d reserved=0", u, budget)
	}
	if u.TokensUsed != budget*15 {
		t.Fatalf("tokens = %d, want %d", u.TokensUsed, budget*15)
	}
}

// ---------------------------------------------------------------------------
// injection + isolation + audit
// ---------------------------------------------------------------------------

func TestAIUpstreamInjectionAndHeaderIsolation(t *testing.T) {
	h := newAIHarness(t)
	key := h.issue("lane-i", []string{"gpt-4o-mini"}, 5, 1000, time.Hour)
	if status, body := h.chat(key, "lane-i", "gpt-4o-mini", nil); status != http.StatusOK {
		t.Fatalf("chat status = %d: %v", status, body)
	}
	h.mock.mu.Lock()
	defer h.mock.mu.Unlock()
	if len(h.mock.seenAuth) != 1 {
		t.Fatalf("upstream saw %d requests", len(h.mock.seenAuth))
	}
	if h.mock.seenAuth[0] != "Bearer "+upstreamKey {
		t.Fatalf("upstream key was not injected (got %q)", redact(h.mock.seenAuth[0]))
	}
	if strings.Contains(h.mock.seenAuth[0], TokenPrefixAI) {
		t.Fatalf("lane virtual key leaked to the upstream")
	}
	if h.mock.seenBridge[0] != "" {
		t.Fatalf("lane header was forwarded upstream: %q", h.mock.seenBridge[0])
	}
}

func redact(s string) string {
	if s == "" {
		return ""
	}
	if i := strings.IndexByte(s, ' '); i >= 0 {
		return s[:i] + " [redacted]"
	}
	return "[redacted]"
}

func TestAIAuditHasNoSecretsAndIs0600(t *testing.T) {
	h := newAIHarness(t)
	key, id := h.adminIssue("lane-x", []string{"gpt-4o-mini"}, 2, 1000, 3600)
	h.chat(key, "lane-x", "gpt-4o-mini", nil)
	h.chat(key, "lane-x", "gpt-4o", nil)                                     // model denial
	h.chat(TokenPrefixAI+"forged000000000000", "lane-x", "gpt-4o-mini", nil) // forged key
	h.adminRevoke(key, "stage2-test")

	path := filepath.Join(h.stateDir, "audit.jsonl")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat audit: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("audit mode = %o, want 600", fi.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read audit: %v", err)
	}
	text := string(raw)
	for _, bad := range []string{key, upstreamKey, TokenPrefixAI + "forged", "sk-stage2"} {
		if strings.Contains(text, bad) {
			t.Fatalf("audit leaked %q", bad)
		}
	}
	// Every row must be JSON and the id must be opaque: 12 hex, never the key.
	events := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		if line == "" {
			continue
		}
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("audit row is not JSON: %v", err)
		}
		events[ev.Event]++
		if ev.TokenID != "" && len(ev.TokenID) > 12 {
			t.Fatalf("token_id must be a 12-hex prefix, got %q", ev.TokenID)
		}
	}
	if !strings.Contains(text, `"kind":"ai"`) || !strings.Contains(text, id) {
		t.Fatalf("cap.issue row must carry kind=ai and the key id")
	}
	for _, want := range []string{"cap.issue", "use.ai", "ai.usage", "deny", "cap.revoke"} {
		if events[want] == 0 {
			t.Fatalf("missing audit event %q (have %v)", want, events)
		}
	}
}

// ---------------------------------------------------------------------------
// issue-time validation
// ---------------------------------------------------------------------------

func TestAIKeyIssueValidation(t *testing.T) {
	cases := map[string]IssueInput{
		"no lane": {Kind: KindAI, TTL: time.Hour, Grants: []Grant{{Entry: "ai/mock",
			Ops: []string{OpChat}, Models: []string{"m"}, QuotaRequests: 1}}},
		"no model whitelist": {Kind: KindAI, Lane: "l", TTL: time.Hour, Grants: []Grant{{Entry: "ai/mock",
			Ops: []string{OpChat}, QuotaRequests: 1}}},
		"no quota": {Kind: KindAI, Lane: "l", TTL: time.Hour, Grants: []Grant{{Entry: "ai/mock",
			Ops: []string{OpChat}, Models: []string{"m"}}}},
		"mixed ops": {Kind: KindAI, Lane: "l", TTL: time.Hour, Grants: []Grant{{Entry: "ai/mock",
			Ops: []string{OpChat, OpPush}, Models: []string{"m"}, QuotaRequests: 1, RefAllow: []string{"refs/heads/fix/*"}}}},
		"git grant with ai scope": {Kind: KindGit, Repo: "o/r.git", TTL: time.Hour, Grants: []Grant{{Entry: "git/mock",
			Ops: []string{OpFetch}, Models: []string{"m"}}}},
		"kind op mismatch": {Kind: KindGit, Lane: "l", TTL: time.Hour, Grants: []Grant{{Entry: "ai/mock",
			Ops: []string{OpChat}, Models: []string{"m"}, QuotaRequests: 1}}},
	}
	for name, in := range cases {
		store, err := OpenStore("")
		if err != nil {
			t.Fatalf("%s: open store: %v", name, err)
		}
		if _, _, err := store.Issue(in); err == nil {
			t.Fatalf("%s: expected an issue error", name)
		}
	}

	// A valid AI key must be issuable with a token quota only.
	store, _ := OpenStore("")
	key, cap, err := store.Issue(IssueInput{Kind: KindAI, Lane: "l", TTL: time.Hour,
		Grants: []Grant{{Entry: "ai/mock", Ops: []string{OpChat}, Models: []string{"m*"}, QuotaTokens: 100}}})
	if err != nil {
		t.Fatalf("valid issue: %v", err)
	}
	if !strings.HasPrefix(key, TokenPrefixAI) || cap.KindOrDefault() != KindAI {
		t.Fatalf("unexpected issued key/kind: %q %q", key, cap.Kind)
	}
}

func TestAIQuotaReservationIsBounded(t *testing.T) {
	store, _ := OpenStore("")
	key, _, err := store.Issue(IssueInput{Kind: KindAI, Lane: "l", TTL: time.Hour,
		Grants: []Grant{{Entry: "ai/mock", Ops: []string{OpChat}, Models: []string{"m"}, QuotaTokens: 100}}})
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	// A 10k-token estimate against a 100-token budget must reserve 100, not 10k.
	cap, res, d, err := store.ReserveAI(key, "ai/mock", "m", "", 10_000)
	if err != nil || d != nil {
		t.Fatalf("reserve: err=%v denial=%v", err, d)
	}
	if res.Tokens != 100 {
		t.Fatalf("reserved %d, want 100 (clamped)", res.Tokens)
	}
	if cap.TokensReserved != 100 {
		t.Fatalf("store reservation = %d", cap.TokensReserved)
	}
	// The whole budget is reserved: the next request must be refused.
	if _, _, d, _ := store.ReserveAI(key, "ai/mock", "m", "", 10); d == nil || d.Code != CodeQuotaExceeded {
		t.Fatalf("expected quota-exceeded while the budget is fully reserved, got %v", d)
	}
	// Settling releases the reservation and records the actual usage.
	if err := store.SettleAI(key, res, 42); err != nil {
		t.Fatalf("settle: %v", err)
	}
	got, _ := store.Lookup(key)
	if got.TokensReserved != 0 || got.TokensUsed != 42 || got.RequestsUsed != 1 {
		t.Fatalf("after settle: %+v", got)
	}
	// A released reservation gives the request slot back.
	if _, _, _, err := store.ReserveAI(key, "ai/mock", "m", "", 1); err != nil {
		t.Fatalf("reserve 2: %v", err)
	}
	_ = store.ReleaseAI(key, &AIReservation{Tokens: 1})
	got, _ = store.Lookup(key)
	if got.RequestsUsed != 1 {
		t.Fatalf("after release requests_used = %d, want 1", got.RequestsUsed)
	}
}

func TestAIUsageListingOmitsSecrets(t *testing.T) {
	h := newAIHarness(t)
	key := h.issue("lane-u", []string{"gpt-4o-mini"}, 2, 100, time.Hour)
	h.chat(key, "lane-u", "gpt-4o-mini", nil)
	raw, err := json.Marshal(h.store.AIUsage())
	if err != nil {
		t.Fatalf("marshal usage: %v", err)
	}
	for _, bad := range []string{key, upstreamKey, "TokenSHA256"} {
		if strings.Contains(string(raw), bad) {
			t.Fatalf("usage listing leaked %q: %s", bad, raw)
		}
	}
	// The opaque key id is the only identifier exposed.
	cap, _ := h.store.Lookup(key)
	if !strings.Contains(string(raw), cap.ID) {
		t.Fatalf("usage listing should expose the key id")
	}
}
