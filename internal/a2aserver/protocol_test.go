package a2aserver

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Result json.RawMessage `json:"result"`
}

func postRPC(t *testing.T, url, body string, headers map[string]string) (int, rpcEnvelope) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	var env rpcEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	return resp.StatusCode, env
}

// TestMissingA2AVersionHeaderReturns32009 is the protocol guard: a request
// without A2A-Version must be rejected with -32009, never served as 0.3.
func TestMissingA2AVersionHeaderReturns32009(t *testing.T) {
	rt := newTestRuntime(t, BackendClaude, newFakeRunner(replyText("ok")))
	body := `{"jsonrpc":"2.0","id":"1","method":"GetTask","params":{"id":"does-not-exist"}}`

	_, env := postRPC(t, rt.ts.URL, body, nil)
	if env.Error == nil {
		t.Fatalf("missing A2A-Version: got result %s, want JSON-RPC error", env.Result)
	}
	if env.Error.Code != -32009 {
		t.Fatalf("missing A2A-Version: code = %d, want -32009", env.Error.Code)
	}

	_, env = postRPC(t, rt.ts.URL, body, map[string]string{"A2A-Version": "1.0"})
	if env.Error == nil {
		t.Fatalf("A2A-Version 1.0: got no error, want task-not-found")
	}
	if env.Error.Code != -32001 {
		t.Fatalf("A2A-Version 1.0: code = %d, want -32001 (task not found)", env.Error.Code)
	}
}

func TestUnsupportedA2AVersionIsRejected(t *testing.T) {
	rt := newTestRuntime(t, BackendClaude, newFakeRunner(replyText("ok")))
	body := `{"jsonrpc":"2.0","id":"1","method":"GetTask","params":{"id":"does-not-exist"}}`
	_, env := postRPC(t, rt.ts.URL, body, map[string]string{"A2A-Version": "0.3"})
	if env.Error == nil || env.Error.Code != -32009 {
		t.Fatalf("A2A-Version 0.3: got %+v, want -32009", env.Error)
	}
}

// TestServedCardMatchesRuntime checks the well-known card points at this
// server and never advertises push notifications on a Colab runtime.
func TestServedCardMatchesRuntime(t *testing.T) {
	rt := newTestRuntime(t, BackendOpenCode, newFakeRunner(replyText("ok")))

	served := fetchServedCard(t, rt.ts.URL)
	if len(served.SupportedInterfaces) != 1 {
		t.Fatalf("interfaces = %d, want 1", len(served.SupportedInterfaces))
	}
	if got := served.SupportedInterfaces[0].URL; got != rt.ts.URL {
		t.Errorf("interface URL = %q, want %q", got, rt.ts.URL)
	}
	if served.Capabilities.PushNotifications {
		t.Errorf("served card advertises push notifications on an ephemeral Colab runtime")
	}
	if !strings.Contains(served.Name, "opencode") {
		t.Errorf("served card name %q does not identify the opencode backend", served.Name)
	}
}

func fetchServedCard(t *testing.T, baseURL string) *a2a.AgentCard {
	t.Helper()
	resp, err := http.Get(baseURL + "/.well-known/agent-card.json")
	if err != nil {
		t.Fatalf("get card: %v", err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Errorf("card content-type = %q", ct)
	}
	var card a2a.AgentCard
	if err := json.NewDecoder(resp.Body).Decode(&card); err != nil {
		t.Fatalf("decode card: %v", err)
	}
	return &card
}
