package dash

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
)

// GitHub App manifest single-window wizard. The admin clicks one button in
// dash; dash starts a flow (in-memory one-time state), the browser posts the
// manifest to GitHub in the same window, GitHub redirects back with ?code &
// ?state, and dash asks the broker to exchange the code and write the AppID +
// private key straight into the encrypted keystore. The private key never
// passes through dash's response or logs.

type manifestFlowState struct {
	Actor   string
	Expires time.Time
}

type manifestRequest struct {
	Name               string            `json:"name"`
	URL                string            `json:"url"`
	RedirectURL        string            `json:"redirect_url"`
	Public             bool              `json:"public"`
	DefaultPermissions map[string]string `json:"default_permissions"`
	DefaultEvents      []string          `json:"default_events"`
}

const manifestStateTTL = 10 * time.Minute

func (c *Collector) manifestClock() time.Time {
	if c.manifestNow != nil {
		return c.manifestNow()
	}
	return time.Now()
}

func (c *Collector) manifestBasePath(r *http.Request) string {
	path := r.URL.Path
	switch {
	case strings.HasSuffix(path, "/api/creds/manifest/start"):
		return strings.TrimSuffix(path, "/api/creds/manifest/start")
	case strings.HasSuffix(path, "/api/creds/manifest/callback"):
		return strings.TrimSuffix(path, "/api/creds/manifest/callback")
	default:
		return ""
	}
}

func manifestRequestScheme(r *http.Request) string {
	if r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		return "https"
	}
	return "http"
}

func manifestRequestHost(r *http.Request) string {
	if h := strings.TrimSpace(r.Host); h != "" {
		return h
	}
	return "127.0.0.1"
}

func (c *Collector) manifestAppURL(r *http.Request) string {
	base := c.manifestBasePath(r)
	if base == "" {
		base = "/"
	}
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	return manifestRequestScheme(r) + "://" + manifestRequestHost(r) + base
}

func (c *Collector) manifestCallbackURL(r *http.Request) string {
	if s := strings.TrimSpace(c.cfg.ManifestRedirectURL); s != "" {
		return s
	}
	return manifestRequestScheme(r) + "://" + manifestRequestHost(r) + c.manifestBasePath(r) + "/api/creds/manifest/callback"
}

func manifestWantsJSON(r *http.Request) bool {
	if r.URL.Query().Get("format") == "json" {
		return true
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json")
}

func (c *Collector) manifestRedirectLocation(r *http.Request, query string) string {
	base := strings.TrimSuffix(c.manifestBasePath(r), "/")
	if base == "" {
		return "/?" + query
	}
	return base + "/?" + query
}

func (c *Collector) manifestFail(w http.ResponseWriter, r *http.Request, status int, msg string) {
	c.audit(r, "creds.manifest.callback", "", false, msg)
	if manifestWantsJSON(r) {
		writeJSONStatus(w, status, map[string]any{"ok": false, "error": msg})
		return
	}
	loc := c.manifestRedirectLocation(r, "creds_manifest=error&error="+url.QueryEscape(msg))
	w.Header().Set("Location", loc)
	w.WriteHeader(http.StatusSeeOther)
}

func (c *Collector) handleCredsManifestStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONStatus(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "POST only"})
		return
	}
	if !c.requireAdmin(w, r, "creds.manifest.start", "") {
		return
	}
	if !c.credsUseBroker() {
		c.audit(r, "creds.manifest.start", "", false, "broker unavailable")
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "密钥库服务未启用"})
		return
	}
	client := newBrokerKeystoreClient(c.credsBrokerSocket())
	_, manifestOn, err := client.listStatus()
	if err != nil {
		c.audit(r, "creds.manifest.start", "", false, "broker unavailable")
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "密钥库服务不可用：" + err.Error()})
		return
	}
	if !manifestOn {
		c.audit(r, "creds.manifest.start", "", false, "manifest window disabled")
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "Manifest 向导未启用"})
		return
	}
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		c.audit(r, "creds.manifest.start", "", false, "state generation failed")
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "无法生成 state"})
		return
	}
	state := base64.RawURLEncoding.EncodeToString(buf[:])
	now := c.manifestClock()
	c.manifestMu.Lock()
	if c.manifestStates == nil {
		c.manifestStates = map[string]manifestFlowState{}
	}
	for k, st := range c.manifestStates {
		if now.After(st.Expires) {
			delete(c.manifestStates, k)
		}
	}
	c.manifestStates[state] = manifestFlowState{
		Actor:   principalName(r),
		Expires: now.Add(manifestStateTTL),
	}
	c.manifestMu.Unlock()

	appName := strings.TrimSpace(c.cfg.ManifestAppName)
	if appName == "" {
		appName = "bridge-cred-broker"
	}
	webBase := strings.TrimRight(strings.TrimSpace(c.cfg.ManifestGitHubWebBase), "/")
	if webBase == "" {
		webBase = "https://github.com"
	}
	manifest := manifestRequest{
		Name:        appName,
		URL:         c.manifestAppURL(r),
		RedirectURL: c.manifestCallbackURL(r),
		Public:      false,
		DefaultPermissions: map[string]string{
			"contents": "write",
			"metadata": "read",
		},
		DefaultEvents: []string{},
	}
	action := webBase + "/settings/apps/new?state=" + url.QueryEscape(state)
	c.audit(r, "creds.manifest.start", "", true, "started")
	writeJSON(w, map[string]any{
		"ok":       true,
		"action":   action,
		"state":    state,
		"manifest": manifest,
	})
}

func (c *Collector) handleCredsManifestCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSONStatus(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "GET only"})
		return
	}
	if !c.requireAdminRole(w, r, "creds.manifest.callback", "") {
		return
	}
	q := r.URL.Query()
	code := strings.TrimSpace(q.Get("code"))
	state := strings.TrimSpace(q.Get("state"))
	if code == "" || state == "" {
		c.manifestFail(w, r, http.StatusBadRequest, "缺少 code 或 state")
		return
	}
	c.manifestMu.Lock()
	st, ok := c.manifestStates[state]
	if ok {
		delete(c.manifestStates, state)
	}
	c.manifestMu.Unlock()
	if !ok {
		c.manifestFail(w, r, http.StatusBadRequest, "state 无效或已使用")
		return
	}
	if c.manifestClock().After(st.Expires) {
		c.manifestFail(w, r, http.StatusBadRequest, "state 已过期")
		return
	}
	if st.Actor != principalName(r) {
		c.manifestFail(w, r, http.StatusForbidden, "state 不属于当前管理员")
		return
	}
	if !c.credsUseBroker() {
		c.manifestFail(w, r, http.StatusServiceUnavailable, "密钥库服务未启用")
		return
	}
	client := newBrokerKeystoreClient(c.credsBrokerSocket())
	client.client.Timeout = 25 * time.Second
	status, raw, err := client.do(http.MethodPost,
		"/app-manifests/"+url.PathEscape(code)+"/conversions",
		map[string]any{"actor": principalName(r)})
	if err != nil {
		c.manifestFail(w, r, http.StatusServiceUnavailable, "cred-broker 不可用")
		return
	}
	var out brokerKeystoreResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		c.manifestFail(w, r, http.StatusBadGateway, "cred-broker 响应无效")
		return
	}
	if status != http.StatusOK || !out.OK || out.Entry == nil {
		msg := "Manifest 转换失败"
		if out.Error != "" {
			msg = out.Error
		}
		failStatus := http.StatusBadGateway
		if status >= 400 && status < 600 {
			failStatus = status
		}
		c.manifestFail(w, r, failStatus, msg)
		return
	}
	c.audit(r, "creds.manifest.callback", out.Entry.Name, true, "converted")
	if manifestWantsJSON(r) {
		views := credsEntryViews([]credbroker.KeyEntry{*out.Entry}, time.Now())
		resp := map[string]any{"ok": true, "name": out.Entry.Name}
		if len(views) > 0 {
			resp["entry"] = views[0]
		}
		writeJSON(w, resp)
		return
	}
	loc := c.manifestRedirectLocation(r, "creds_manifest=ok&name="+url.QueryEscape(out.Entry.Name))
	w.Header().Set("Location", loc)
	w.WriteHeader(http.StatusSeeOther)
}
