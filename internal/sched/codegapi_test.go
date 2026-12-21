package sched

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCodegHTTPAPIListAndDisconnect(t *testing.T) {
	var gotAuth []string
	var gotDisconnect string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		switch r.URL.Path {
		case "/api/acp_list_connections":
			_ = json.NewEncoder(w).Encode([]CodegConnection{
				{ID: "a9cfa916-17e0-4146-b993-9365e6b0b233", AgentType: "claude_code", Status: "connected"},
			})
		case "/api/acp_disconnect":
			var body struct {
				ConnectionID string `json:"connectionId"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode body: %v", err)
			}
			gotDisconnect = body.ConnectionID
			_, _ = w.Write([]byte("null"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	api := &CodegHTTPAPI{BaseURL: srv.URL, Token: "secret"}
	conns, err := api.ListConnections(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(conns) != 1 || conns[0].ID != "a9cfa916-17e0-4146-b993-9365e6b0b233" || conns[0].Status != "connected" {
		t.Fatalf("connections = %+v", conns)
	}
	if err := api.DisconnectConnection(context.Background(), "a9cfa916-17e0-4146-b993-9365e6b0b233"); err != nil {
		t.Fatal(err)
	}
	if gotDisconnect != "a9cfa916-17e0-4146-b993-9365e6b0b233" {
		t.Fatalf("disconnect id = %q", gotDisconnect)
	}
	for _, a := range gotAuth {
		if a != "Bearer secret" {
			t.Fatalf("authorization = %q", a)
		}
	}
}

func TestCodegHTTPAPIDisconnectNotFoundIsIdempotent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"code":"task_execution_failed","message":"connection not found: x"}`))
	}))
	defer srv.Close()
	api := &CodegHTTPAPI{BaseURL: srv.URL, Token: "t"}
	if err := api.DisconnectConnection(context.Background(), "x"); err != nil {
		t.Fatalf("connection-not-found should be idempotent: %v", err)
	}
}

func TestCodegHTTPAPIListErrorIncludesBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`Invalid or missing token`))
	}))
	defer srv.Close()
	api := &CodegHTTPAPI{BaseURL: srv.URL, Token: "bad"}
	_, err := api.ListConnections(context.Background())
	if err == nil || !strings.Contains(err.Error(), "Invalid or missing token") {
		t.Fatalf("error = %v", err)
	}
}
