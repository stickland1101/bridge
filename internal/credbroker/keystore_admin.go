package credbroker

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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
	AppID           int64    `json:"app_id"`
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
	writeKeystoreJSON(w, http.StatusOK, map[string]any{
		"ok": true, "entries": entries, "manifest_window": s.ManifestWindow != nil,
	})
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
		Name: req.Name, Kind: req.Kind, AppID: req.AppID, Username: req.Username, Upstream: req.Upstream,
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

func keystoreErrMessage(err error) string {
	if errors.Is(err, ErrKeyNotFound) || errors.Is(err, ErrKeyExists) || errors.Is(err, ErrKeyLocked) {
		return err.Error()
	}
	return fmt.Sprintf("%v", err)
}
