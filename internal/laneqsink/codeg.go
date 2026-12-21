package laneqsink

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type codegClient struct {
	baseURL string
	token   string
	timeout time.Duration
	client  *http.Client
}

type codegHTTPError struct {
	Method string
	Status int
	Body   string
}

func (e *codegHTTPError) Error() string {
	// Never include upstream body text in logs/ledger: it may echo task text.
	return fmt.Sprintf("codeg %s: http %d", e.Method, e.Status)
}

func (c *codegClient) endpoint(method string) string {
	return strings.TrimRight(c.baseURL, "/") + "/" + method
}

func (c *codegClient) call(method string, params any) (json.RawMessage, error) {
	if strings.TrimSpace(c.baseURL) == "" {
		return nil, errors.New("codeg base URL is empty")
	}
	if strings.TrimSpace(c.token) == "" {
		return nil, errors.New("codeg token is empty")
	}
	body, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	timeout := c.timeout
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint(method), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	hc := c.client
	if hc == nil {
		hc = &http.Client{Timeout: timeout}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("codeg %s transport: %w", method, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("codeg %s read: %w", method, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 240 {
			msg = msg[:240]
		}
		return nil, &codegHTTPError{Method: method, Status: resp.StatusCode, Body: msg}
	}
	return json.RawMessage(bytes.TrimSpace(raw)), nil
}

func anyJSON(raw []byte) any {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	return v
}

func asObject(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func rawRoot(raw []byte) map[string]any {
	root := asObject(anyJSON(raw))
	if root == nil {
		return nil
	}
	// Tolerate common envelope shapes without guessing field semantics.
	for _, key := range []string{"data", "result"} {
		if inner := asObject(root[key]); inner != nil {
			// Keep outer keys too by checking caller fallback below.
			_ = inner
		}
	}
	return root
}

func lookupAny(root map[string]any, keys ...string) any {
	if root == nil {
		return nil
	}
	layers := []map[string]any{root}
	for _, key := range []string{"data", "result"} {
		if inner := asObject(root[key]); inner != nil {
			layers = append(layers, inner)
		}
	}
	for _, layer := range layers {
		for _, k := range keys {
			if v, ok := layer[k]; ok {
				return v
			}
		}
	}
	return nil
}

func anyString(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case json.Number:
		return x.String()
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(x, 10)
	default:
		return ""
	}
}

func extractConnectionID(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var direct any
	if err := json.Unmarshal(raw, &direct); err == nil {
		if s, ok := direct.(string); ok {
			return strings.TrimSpace(s)
		}
	}
	root := rawRoot(raw)
	if root == nil {
		return ""
	}
	return anyString(lookupAny(root, "connectionId", "connection_id", "id"))
}

type sessionSnapshot struct {
	ExternalID     string
	ConversationID string
	Mode           string
}

func parseSnapshot(raw json.RawMessage) (sessionSnapshot, error) {
	root := rawRoot(raw)
	if root == nil {
		return sessionSnapshot{}, fmt.Errorf("snapshot is not a JSON object")
	}
	snap := sessionSnapshot{
		ExternalID:     anyString(lookupAny(root, "external_id", "externalId")),
		ConversationID: anyString(lookupAny(root, "conversation_id", "conversationId")),
	}
	if modes := asObject(lookupAny(root, "modes")); modes != nil {
		snap.Mode = anyString(lookupAny(modes, "current_mode_id", "currentModeId", "mode_id", "mode"))
	}
	if snap.Mode == "" {
		snap.Mode = anyString(lookupAny(root, "current_mode_id", "currentModeId", "mode_id"))
	}
	return snap, nil
}

func (c *codegClient) connect(agentType, workingDir string) (string, error) {
	raw, err := c.call("acp_connect", map[string]any{
		"agentType":  agentType,
		"workingDir": workingDir,
		"sessionId":  nil,
	})
	if err != nil {
		return "", err
	}
	cid := extractConnectionID(raw)
	if cid == "" {
		return "", fmt.Errorf("codeg acp_connect returned no connectionId: %s", clampRaw(raw, 160))
	}
	return cid, nil
}

func (c *codegClient) snapshot(connectionID string) (sessionSnapshot, error) {
	raw, err := c.call("acp_get_session_snapshot", map[string]any{"connectionId": connectionID})
	if err != nil {
		return sessionSnapshot{}, err
	}
	return parseSnapshot(raw)
}

func (c *codegClient) setMode(connectionID, modeID string) error {
	_, err := c.call("acp_set_mode", map[string]any{
		"connectionId": connectionID,
		"modeId":       modeID,
	})
	return err
}

func (c *codegClient) prompt(connectionID string, folderID int, prompt string) error {
	_, err := c.call("acp_prompt", map[string]any{
		"connectionId": connectionID,
		"folderId":     folderID,
		"blocks": []map[string]string{
			{"type": "text", "text": prompt},
		},
	})
	return err
}

func clampRaw(raw []byte, max int) string {
	s := strings.TrimSpace(string(raw))
	if len(s) > max {
		s = s[:max]
	}
	return s
}
