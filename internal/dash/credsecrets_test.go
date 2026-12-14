package dash

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestCredSecretsPageAdminOnly(t *testing.T) {
	dir := t.TempDir()
	st, err := NewAdminStore(filepath.Join(dir, "admins.json"), "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	st.UpsertUser("boss", "pw", RoleAdmin)
	st.UpsertUser("watcher", "pw", RoleViewer)
	rt := loadRouter(t, `{"name":"local","local":true,"priority":0}`)
	c := New(rt, Config{History: 5, AdminStore: st, CredBrokerSocket: filepath.Join(dir, "missing.sock")})
	srv := httptest.NewServer(c.Handler(""))
	defer srv.Close()

	get := func(path, user string) *http.Response {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		req.SetBasicAuth(user, "pw")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	resp := get("/cred-secrets", "boss")
	body := make([]byte, 4096)
	n, _ := resp.Body.Read(body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body[:n]), "凭据库") {
		t.Fatalf("admin page status=%d body=%q", resp.StatusCode, body[:n])
	}
	if resp := get("/cred-secrets", "watcher"); resp.StatusCode != http.StatusForbidden {
		resp.Body.Close()
		t.Fatalf("viewer page status=%d, want 403", resp.StatusCode)
	} else {
		resp.Body.Close()
	}
	if resp := get("/api/cred/secrets", "watcher"); resp.StatusCode != http.StatusForbidden {
		resp.Body.Close()
		t.Fatalf("viewer list status=%d, want 403", resp.StatusCode)
	} else {
		resp.Body.Close()
	}

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/cred/secrets",
		strings.NewReader(`{"action":"import","name":"cred/github_app/x","type":"github_app"}`))
	req.SetBasicAuth("watcher", "pw")
	req.Header.Set("X-Bridge-Dash", "1")
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer import status=%d, want 403", resp2.StatusCode)
	}
}

func TestCredSecretsDisabledWithoutSocket(t *testing.T) {
	rt := loadRouter(t, `{"name":"local","local":true,"priority":0}`)
	c := New(rt, Config{History: 5})
	srv := httptest.NewServer(c.Handler("admin:pw"))
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/cred-secrets", nil)
	req.SetBasicAuth("admin", "pw")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("disabled page status=%d, want 404", resp.StatusCode)
	}
}
