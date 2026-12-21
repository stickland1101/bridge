// Command cred-ai-mock is a test-only OpenAI-compatible upstream used by the
// Stage2 backtest. It plays the role of newapi/gpt-load: it holds the "real"
// upstream key (passed by -key, a placeholder in every test), refuses any
// request that does not present it, and reports deterministic token usage so
// the broker's quota accounting can be asserted end to end.
//
// It is not a production component and is never wired into a deployment: the
// real upstream stays newapi/gpt-load, and the real key is injected by the
// broker from a broker-side entry only.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

type server struct {
	key        string
	total      int
	prompt     int
	completion int
	hits       int64
	denied     int64
}

func main() {
	addr := flag.String("addr", "127.0.0.1:18899", "listen address (loopback only)")
	key := flag.String("key", "", "expected upstream bearer key (placeholder; required)")
	models := flag.String("models", "gpt-4o-mini,gpt-4o,text-embedding-3-small", "comma separated model list")
	total := flag.Int("usage-total", 15, "total_tokens reported in the usage block")
	flag.Parse()

	if strings.TrimSpace(*key) == "" {
		fmt.Fprintln(os.Stderr, "cred-ai-mock: -key is required (use a test placeholder, never a real key)")
		os.Exit(2)
	}
	if !strings.HasPrefix(*addr, "127.0.0.1:") && !strings.HasPrefix(*addr, "localhost:") {
		fmt.Fprintln(os.Stderr, "cred-ai-mock: -addr must be loopback")
		os.Exit(2)
	}
	s := &server{
		key: *key, total: *total,
		prompt: *total * 2 / 3, completion: *total - *total*2/3,
	}
	list := strings.Split(*models, ",")

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}` + "\n"))
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(w, r) {
			return
		}
		data := make([]map[string]string, 0, len(list))
		for _, m := range list {
			data = append(data, map[string]string{"id": strings.TrimSpace(m), "object": "model"})
		}
		writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		if !s.authorized(w, r) {
			return
		}
		var req struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		_ = json.Unmarshal(body, &req)
		atomic.AddInt64(&s.hits, 1)
		// Log what was called, never the credential: the header is only ever
		// inspected, never printed.
		log.Printf("chat model=%s stream=%t", req.Model, req.Stream)

		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
			if fl != nil {
				fl.Flush()
			}
			fmt.Fprintf(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":%d,\"completion_tokens\":%d,\"total_tokens\":%d}}\n\n",
				s.prompt, s.completion, s.total)
			if fl != nil {
				fl.Flush()
			}
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id":      fmt.Sprintf("chatcmpl-mock-%d", atomic.LoadInt64(&s.hits)),
			"object":  "chat.completion",
			"created": time.Now().Unix(),
			"model":   req.Model,
			"choices": []any{map[string]any{
				"index": 0, "finish_reason": "stop",
				"message": map[string]string{"role": "assistant", "content": "ok"},
			}},
			"usage": map[string]int{
				"prompt_tokens": s.prompt, "completion_tokens": s.completion, "total_tokens": s.total,
			},
		})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})

	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Printf("cred-ai-mock: listening on %s (models=%s usage_total=%d)", *addr, *models, *total)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Printf("cred-ai-mock: %v", err)
		os.Exit(1)
	}
}

func (s *server) authorized(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Authorization") != "Bearer "+s.key {
		atomic.AddInt64(&s.denied, 1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid upstream key","code":"invalid_api_key"}}`))
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
