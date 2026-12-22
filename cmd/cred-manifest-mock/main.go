// Command cred-manifest-mock is a test-only loopback stand-in for GitHub's
// POST /app-manifests/{code}/conversions endpoint. It returns a freshly
// generated RSA key in the conversion response and never logs or echoes that
// key anywhere else; GET /report exposes only counters and booleans so a smoke
// test can prove the broker called the mock and stored the credential.
package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

type mock struct {
	code  string
	appID int64
	slug  string
	pem   string

	mu       sync.Mutex
	hits     int
	denied   int
	lastPath string
	sawAuth  bool
}

func (m *mock) report(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"hits": m.hits, "denied": m.denied,
		"last_path": m.lastPath, "saw_auth": m.sawAuth,
		"app_id": m.appID, "slug": m.slug,
	})
}

func (m *mock) conversions(w http.ResponseWriter, r *http.Request) {
	want := "/app-manifests/" + m.code + "/conversions"
	if r.Method != http.MethodPost || r.URL.Path != want {
		m.mu.Lock()
		m.denied++
		m.lastPath = r.URL.Path
		m.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("Authorization") != "" {
		m.mu.Lock()
		m.sawAuth = true
		m.mu.Unlock()
	}
	m.mu.Lock()
	m.hits++
	m.lastPath = r.URL.Path
	m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id":       m.appID,
		"slug":     m.slug,
		"name":     m.slug,
		"pem":      m.pem,
		"html_url": "https://github.com/apps/" + m.slug,
	})
}

func main() {
	addr := flag.String("addr", "127.0.0.1:18899", "loopback listen address")
	code := flag.String("code", "smoke-code", "expected one-time manifest code")
	appID := flag.Int64("app-id", 123456, "App ID returned by conversion")
	slug := flag.String("slug", "bridge-smoke-app", "App slug returned by conversion")
	flag.Parse()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		log.Fatalf("cred-manifest-mock: generate key: %v", err)
	}
	m := &mock{
		code:  strings.TrimSpace(*code),
		appID: *appID,
		slug:  strings.TrimSpace(*slug),
		pem: string(pem.EncodeToMemory(&pem.Block{
			Type:  "RSA PRIVATE KEY",
			Bytes: x509.MarshalPKCS1PrivateKey(key),
		})),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/report", m.report)
	mux.HandleFunc("/", m.conversions)
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	fmt.Printf("cred-manifest-mock listening on %s\n", *addr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("cred-manifest-mock: %v", err)
	}
}
