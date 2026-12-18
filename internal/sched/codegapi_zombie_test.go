package sched

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCodegHTTPAPIListConversationsAndUpdateStatus(t *testing.T) {
	const token = "codeg-zombie-test-token"
	var sawAuth []string
	var listBody map[string]any
	var updateBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		sawAuth = append(sawAuth, r.Header.Get("Authorization"))
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/list_all_conversations":
			_ = json.NewDecoder(r.Body).Decode(&listBody)
			_, _ = w.Write([]byte(`[{"id":5663,"folder_id":74,"title":"t","agent_type":"custom:pi-remote","status":"in_progress","git_branch":"fix/b","external_id":"ext-1","created_at":"2026-12-16T23:37:46Z","updated_at":"2026-12-16T23:37:46Z"}]`))
		case "/api/update_conversation_status":
			_ = json.NewDecoder(r.Body).Decode(&updateBody)
			_, _ = w.Write([]byte("null"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	api := &CodegHTTPAPI{BaseURL: srv.URL, Token: token, Client: srv.Client()}
	ctx := context.Background()
	convs, err := api.ListAllConversations(ctx, "in_progress")
	if err != nil {
		t.Fatal(err)
	}
	if len(convs) != 1 || convs[0].ID != 5663 || convs[0].Status != "in_progress" || convs[0].ExternalID != "ext-1" {
		t.Fatalf("convs = %+v", convs)
	}
	wantUpdated := time.Date(2026, 12, 16, 23, 37, 46, 0, time.UTC)
	if !convs[0].UpdatedAt.Equal(wantUpdated) {
		t.Fatalf("updated_at = %v want %v", convs[0].UpdatedAt, wantUpdated)
	}
	if listBody["status"] != "in_progress" || listBody["includeChildren"] != true {
		t.Fatalf("list body = %+v", listBody)
	}
	if err := api.UpdateConversationStatus(ctx, 5663, "cancelled"); err != nil {
		t.Fatal(err)
	}
	if updateBody["conversationId"] != float64(5663) || updateBody["status"] != "cancelled" {
		t.Fatalf("update body = %+v", updateBody)
	}
	if len(sawAuth) != 2 || sawAuth[0] != "Bearer "+token || sawAuth[1] != "Bearer "+token {
		t.Fatalf("auth headers = %v", sawAuth)
	}
}

func TestCodegHTTPAPIListConversationsRejectsNull(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("null"))
	}))
	defer srv.Close()
	api := &CodegHTTPAPI{BaseURL: srv.URL, Token: "t", Client: srv.Client()}
	if _, err := api.ListAllConversations(context.Background(), "in_progress"); err == nil {
		t.Fatal("null conversation response must fail closed")
	}
}

func TestCodegHTTPAPIUpdateConversationStatusError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"code":"invalid_input","message":"Invalid conversation status"}`, http.StatusBadRequest)
	}))
	defer srv.Close()
	api := &CodegHTTPAPI{BaseURL: srv.URL, Token: "t", Client: srv.Client()}
	err := api.UpdateConversationStatus(context.Background(), 5663, "cancelled")
	if err == nil || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("err = %v", err)
	}
	if err := api.UpdateConversationStatus(context.Background(), 5663, ""); err == nil {
		t.Fatal("empty status must be rejected before HTTP call")
	}
}
