package dash

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
)

const (
	manifestStartPath    = "/api/creds/manifest/start"
	manifestCallbackPath = "/api/creds/manifest/callback"
	manifestStateTTL     = 15 * time.Minute
)

func (c *Collector) manifestNowTime() time.Time {
	if c.manifestNow != nil {
		return c.manifestNow()
	}
	return time.Now()
}

func (c *Collector) newManifestState() (string, error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	state := hex.EncodeToString(raw)
	now := c.manifestNowTime()
	c.manifestMu.Lock()
	if c.manifestStates == nil {
		c.manifestStates = map[string]time.Time{}
	}
	for k, exp := range c.manifestStates {
		if !now.Before(exp) {
			delete(c.manifestStates, k)
		}
	}
	c.manifestStates[state] = now.Add(manifestStateTTL)
	c.manifestMu.Unlock()
	return state, nil
}

func (c *Collector) consumeManifestState(state string) bool {
	state = strings.TrimSpace(state)
	if state == "" || len(state) > 128 {
		return false
	}
	now := c.manifestNowTime()
	c.manifestMu.Lock()
	defer c.manifestMu.Unlock()
	exp, ok := c.manifestStates[state]
	if !ok {
		return false
	}
	delete(c.manifestStates, state)
	return now.Before(exp)
}

func manifestRequestOrigin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if fp := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]); fp == "https" || fp == "http" {
		scheme = fp
	}
	host := strings.TrimSpace(r.Host)
	if host == "" || strings.ContainsAny(host, "/\\?#@ \t\r\n") {
		return ""
	}
	return scheme + "://" + host
}

func (c *Collector) handleManifestStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONStatus(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只接受 POST"})
		return
	}
	if !c.credsEnabled() || !c.credsUseBroker() {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "error": "一键接入需 broker 密钥库 socket",
		})
		return
	}
	if !c.requireAdmin(w, r, "creds.manifest.start", "") {
		return
	}
	origin := manifestRequestOrigin(r)
	if origin == "" {
		c.audit(r, "creds.manifest.start", "", false, "invalid host")
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 Host"})
		return
	}
	state, err := c.newManifestState()
	if err != nil {
		c.audit(r, "creds.manifest.start", "", false, "state generation failed")
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "无法生成 state"})
		return
	}
	cb := origin + manifestCallbackPath
	manifest := map[string]any{
		"name":         "bridge-cred-" + state[:8],
		"url":          origin,
		"redirect_url": cb,
		"public":       false,
		"default_permissions": map[string]string{
			"contents": "write",
			"metadata": "read",
		},
		"default_events": []string{},
	}
	action := "https://github.com/settings/apps/new?state=" + url.QueryEscape(state)
	c.audit(r, "creds.manifest.start", "", true, "state issued")
	writeJSON(w, map[string]any{
		"ok":       true,
		"action":   action,
		"state":    state,
		"manifest": manifest,
	})
}

func (c *Collector) handleManifestCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONStatus(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只接受 GET"})
		return
	}
	if !c.credsEnabled() || !c.credsUseBroker() {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "一键接入未启用"})
		return
	}
	if !c.requireAdminRole(w, r, "creds.manifest.convert", "") {
		return
	}
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	state := strings.TrimSpace(r.URL.Query().Get("state"))
	if code == "" || !c.consumeManifestState(state) {
		c.audit(r, "creds.manifest.convert", "", false, "invalid state or code")
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效或过期的 state/code"})
		return
	}
	client := newBrokerKeystoreClient(c.credsBrokerSocket())
	status, resp, err := client.post("/v1/keystore/app-manifests/convert", map[string]any{
		"actor": principalName(r),
		"code":  code,
	})
	if err != nil {
		c.audit(r, "creds.manifest.convert", "", false, "broker unavailable")
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "密钥库服务不可用"})
		return
	}
	if status != http.StatusOK || resp == nil || !resp.OK {
		msg := "一键接入转换失败"
		if resp != nil && resp.Error != "" {
			msg = resp.Error
		}
		c.audit(r, "creds.manifest.convert", "", false, "broker denied")
		codeOut := http.StatusBadGateway
		if status == http.StatusBadRequest {
			codeOut = http.StatusBadRequest
		} else if status == http.StatusInternalServerError {
			codeOut = http.StatusInternalServerError
		}
		writeJSONStatus(w, codeOut, map[string]any{"ok": false, "error": msg})
		return
	}
	name := ""
	if resp.Entry != nil {
		name = resp.Entry.Name
	}
	c.audit(r, "creds.manifest.convert", name, true, "converted")
	if strings.Contains(r.Header.Get("Accept"), "text/html") {
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, "/#creds", http.StatusSeeOther)
		return
	}
	out := map[string]any{"ok": true, "name": name}
	if resp.Entry != nil {
		views := credsEntryViews([]credbroker.KeyEntry{*resp.Entry}, time.Now())
		if len(views) > 0 {
			out["entry"] = views[0]
		}
		out["app_id"] = resp.Entry.AppID
	}
	writeJSON(w, out)
}
