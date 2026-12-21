package a2a_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/stickland1101/bridge/test/a2a/harness"
)

// TestAgentCardReadable covers the a2a-cli "discover" check: the card must be
// served at the well-known path and declare a JSON-RPC interface.
func TestAgentCardReadable(t *testing.T) {
	srv := startStub(t, t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	card, err := harness.FetchCard(ctx, srv.CardURL)
	if err != nil {
		t.Fatalf("fetch card: %v", err)
	}
	if card.Name == "" || card.Version == "" {
		t.Errorf("card missing name/version: %+v", card)
	}
	if !card.Capabilities.Streaming {
		t.Error("card does not declare streaming support")
	}
	found := false
	for _, iface := range card.SupportedInterfaces {
		if iface.ProtocolBinding == a2a.TransportProtocolJSONRPC && iface.ProtocolVersion == a2a.Version {
			found = true
		}
	}
	if !found {
		t.Errorf("card does not declare a JSON-RPC %s interface: %+v", a2a.Version, card.SupportedInterfaces)
	}
}

// TestVersionHeaderEnforced covers acceptance item 6: a request without the
// A2A-Version header must be rejected with JSON-RPC error -32009 instead of
// being silently served as a 0.3 request.
func TestVersionHeaderEnforced(t *testing.T) {
	srv := startStub(t, t.TempDir())
	body := buildSendRequest(t)

	if got := postJSONRPC(t, srv.URL, body, ""); got != -32009 {
		t.Errorf("missing A2A-Version: error code = %d, want -32009", got)
	}
	if got := postJSONRPC(t, srv.URL, body, "99.0"); got != -32009 {
		t.Errorf("unsupported A2A-Version: error code = %d, want -32009", got)
	}
	if got := postJSONRPC(t, srv.URL, body, string(a2a.Version)); got != 0 {
		t.Errorf("valid A2A-Version: error code = %d, want no error", got)
	}
}

func buildSendRequest(t *testing.T) []byte {
	t.Helper()
	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      "1",
		"method":  "SendMessage",
		"params": a2a.SendMessageRequest{
			Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi")),
		},
	}
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// postJSONRPC returns the JSON-RPC error code, or 0 when the call succeeded.
func postJSONRPC(t *testing.T, url string, body []byte, version string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if version != "" {
		req.Header.Set("A2A-Version", version)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()

	var out struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if out.Error != nil {
		return out.Error.Code
	}
	if len(out.Result) == 0 {
		t.Fatalf("response has neither result nor error")
	}
	return 0
}
