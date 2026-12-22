package dash

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestCredsManifestStartSingleButtonFlow(t *testing.T) {
	c, _, _, _, _, _ := setupBrokerDash(t)
	h := c.Handler("")
	w := doReq(h, "GET", "/api/creds/manifest/start", "admin", "apw", "")
	if w.Code == http.StatusOK {
		t.Fatalf("manifest start accepted GET: %s", w.Body.String())
	}
	w = doReq(h, "POST", "/api/creds/manifest/start", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("manifest start status=%d body=%s", w.Code, w.Body.String())
	}
	var out struct {
		OK       bool           `json:"ok"`
		Action   string         `json:"action"`
		State    string         `json:"state"`
		Manifest map[string]any `json:"manifest"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || !out.OK {
		t.Fatalf("manifest start response=%s err=%v", w.Body.String(), err)
	}
	if !strings.HasPrefix(out.Action, "https://github.com/settings/apps/new") || out.State == "" || out.Manifest == nil {
		t.Fatalf("manifest start fields action=%q state=%q manifest=%v", out.Action, out.State, out.Manifest)
	}
	if _, ok := out.Manifest["redirect_url"]; !ok {
		t.Fatalf("manifest missing redirect_url: %v", out.Manifest)
	}
}

func TestCredsManifestCallbackRejectsUnknownState(t *testing.T) {
	c, _, _, _, _, _ := setupBrokerDash(t)
	h := c.Handler("")
	w := doReq(h, "GET", "/api/creds/manifest/callback?code=abc&state=unknown-state", "admin", "apw", "")
	if w.Code == http.StatusOK {
		t.Fatalf("unknown manifest state accepted: %s", w.Body.String())
	}
}
