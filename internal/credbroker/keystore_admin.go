package credbroker

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Admin-socket keystore management (0600 unix socket only). These routes never
// expose a decrypt/resolve endpoint: they list metadata, import/update/rotate a
// value into ciphertext, or delete an entry. Decryption stays inside broker
// data-plane credential injection.

type keystorePutRequest struct {
	Actor           string   `json:"actor"`
	Replace         bool     `json:"replace"`
	Name            string   `json:"name"`
	Kind            string   `json:"kind"`
	Username        string   `json:"username"`
	Upstream        string   `json:"upstream"`
	Secret          string   `json:"secret"`
	Ops             []string `json:"ops"`
	Repos           []string `json:"repos"`
	Refs            []string `json:"refs"`
	Hosts           []string `json:"hosts"`
	Models          []string `json:"models"`
	ExpiresAt       string   `json:"expires_at"`
	RotateAfterDays int      `json:"rotate_after_days"`
}

type keystoreRotateRequest struct {
	Actor  string `json:"actor"`
	Name   string `json:"name"`
	Secret string `json:"secret"`
}

type keystoreDeleteRequest struct {
	Actor string `json:"actor"`
	Name  string `json:"name"`
}

type keystoreProbeRequest struct {
	Name string `json:"name"`
}

// keystoreProbeResponse is metadata + the upstream model IDs. It never carries
// the credential value, a fingerprint, or the upstream response body.
type keystoreProbeResponse struct {
	OK             bool     `json:"ok"`
	Name           string   `json:"name"`
	UpstreamStatus int      `json:"upstream_status,omitempty"`
	Models         []string `json:"models,omitempty"`
	Error          string   `json:"error,omitempty"`
}

func writeKeystoreJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handleKeystoreList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeKeystoreJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	entries := []KeyEntry{}
	if s.Keys != nil {
		entries = s.Keys.List()
	}
	writeKeystoreJSON(w, http.StatusOK, map[string]any{"ok": true, "entries": entries})
}

func (s *Server) handleKeystorePut(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeKeystoreJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if s.Keys == nil {
		writeKeystoreJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "keystore unavailable"})
		return
	}
	var req keystorePutRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeKeystoreJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
		return
	}
	in := KeyInput{
		Name: req.Name, Kind: req.Kind, Username: req.Username, Upstream: req.Upstream,
		Secret: req.Secret,
		Policy: KeyPolicy{Ops: req.Ops, Repos: req.Repos, Refs: req.Refs,
			Hosts: req.Hosts, Models: req.Models},
		RotateAfterDays: req.RotateAfterDays,
	}
	if req.ExpiresAt != "" {
		t, err := time.Parse(time.RFC3339, req.ExpiresAt)
		if err != nil {
			writeKeystoreJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "expires_at must be RFC3339"})
			return
		}
		in.ExpiresAt = t
	}
	req.Secret = ""
	entry, err := s.Keys.Put(req.Actor, in, req.Replace)
	if err != nil {
		writeKeystoreJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": keystoreErrMessage(err)})
		return
	}
	if err := s.Keys.Verify(entry.Name); err != nil {
		writeKeystoreJSON(w, http.StatusInternalServerError, map[string]any{
			"ok": false, "error": "条目写入后不可解密，已保留现场"})
		return
	}
	writeKeystoreJSON(w, http.StatusOK, map[string]any{"ok": true, "entry": entry})
}

func (s *Server) handleKeystoreRotate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeKeystoreJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if s.Keys == nil {
		writeKeystoreJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "keystore unavailable"})
		return
	}
	var req keystoreRotateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeKeystoreJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
		return
	}
	secret := req.Secret
	req.Secret = ""
	entry, err := s.Keys.Rotate(req.Actor, req.Name, secret)
	if err != nil {
		writeKeystoreJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": keystoreErrMessage(err)})
		return
	}
	if err := s.Keys.Verify(entry.Name); err != nil {
		writeKeystoreJSON(w, http.StatusInternalServerError, map[string]any{
			"ok": false, "error": "条目轮换后不可解密，已保留现场"})
		return
	}
	writeKeystoreJSON(w, http.StatusOK, map[string]any{"ok": true, "entry": entry})
}

func (s *Server) handleKeystoreDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeKeystoreJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if s.Keys == nil {
		writeKeystoreJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "keystore unavailable"})
		return
	}
	var req keystoreDeleteRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeKeystoreJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
		return
	}
	if err := s.Keys.Delete(req.Actor, req.Name); err != nil {
		writeKeystoreJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": keystoreErrMessage(err)})
		return
	}
	writeKeystoreJSON(w, http.StatusOK, map[string]any{"ok": true, "name": req.Name})
}

// handleKeystoreProbe is a read-only reachability check for one AI entry: it
// resolves the stored value inside the broker, calls the entry's own upstream
// /v1/models, and returns only the model IDs. The target URL always comes from
// the stored entry, never from the request, and redirects are not followed.
func (s *Server) handleKeystoreProbe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeKeystoreJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if s.Keys == nil {
		writeKeystoreJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "keystore unavailable"})
		return
	}
	var req keystoreProbeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeKeystoreJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeKeystoreJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "name required"})
		return
	}
	entry, err := s.Keys.Get(req.Name)
	if err != nil {
		writeKeystoreJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": keystoreErrMessage(err)})
		return
	}
	if strings.ToLower(strings.TrimSpace(entry.Kind)) != KindAI {
		writeKeystoreJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "probe 只支持 ai 类型条目"})
		return
	}
	upstream := strings.TrimSuffix(strings.TrimSpace(entry.Upstream), "/")
	u, err := url.Parse(upstream)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		writeKeystoreJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "条目 upstream 必须是 http(s) URL"})
		return
	}
	secret, err := s.Keys.ResolveEntrySecret(req.Name)
	if err != nil {
		writeKeystoreJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": keystoreErrMessage(err)})
		return
	}
	out := keystoreProbeResponse{Name: req.Name}
	preq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upstream+"/v1/models", nil)
	if err != nil {
		writeKeystoreJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "upstream URL invalid"})
		return
	}
	preq.Header.Set("Authorization", "Bearer "+secret)
	preq.Header.Set("User-Agent", "cred-broker-keystore-probe")
	client := &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(preq)
	if err != nil {
		writeKeystoreJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "name": req.Name, "error": "upstream 不可达"})
		return
	}
	defer resp.Body.Close()
	out.UpstreamStatus = resp.StatusCode
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		out.Error = fmt.Sprintf("upstream 返回 %d", resp.StatusCode)
		writeKeystoreJSON(w, http.StatusOK, out)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		out.Error = "读取 upstream 响应失败"
		writeKeystoreJSON(w, http.StatusOK, out)
		return
	}
	var doc struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		out.Error = "upstream 模型列表不可解析"
		writeKeystoreJSON(w, http.StatusOK, out)
		return
	}
	out.Models = make([]string, 0, len(doc.Data))
	for _, m := range doc.Data {
		id := strings.TrimSpace(m.ID)
		if id == "" {
			continue
		}
		if len(entry.Policy.Models) > 0 && !matchAnyModel(entry.Policy.Models, id) {
			continue
		}
		out.Models = append(out.Models, id)
	}
	out.OK = true
	writeKeystoreJSON(w, http.StatusOK, out)
}

func keystoreErrMessage(err error) string {
	if errors.Is(err, ErrKeyNotFound) || errors.Is(err, ErrKeyExists) || errors.Is(err, ErrKeyLocked) {
		return err.Error()
	}
	return fmt.Sprintf("%v", err)
}
