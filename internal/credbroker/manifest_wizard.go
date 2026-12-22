package credbroker

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// DefaultManifestAPIBase is GitHub's API origin for the manifest code →
	// App conversion exchange. It can only be overridden by configuration;
	// requests never choose it.
	DefaultManifestAPIBase = "https://api.github.com"
	// DefaultManifestEntryName is the single fixed keystore entry the wizard
	// writes. The browser cannot choose another name.
	DefaultManifestEntryName = "git/github-app"
	// ManifestWizardPath is admin unix-socket only (see AdminHandler).
	ManifestWizardPath = "/v1/keystore/app-manifests/convert"

	maxManifestCodeLen       = 256
	maxManifestResponseBytes = 1 << 20
)

// ManifestWizard exchanges a one-time GitHub App manifest code for an App ID
// and private key, then seals both into the encrypted keystore in memory. The
// PEM is never written to a loose file, logged, or returned by HTTP.
type ManifestWizard struct {
	keys      *KeyStore
	apiBase   string
	entryName string
	client    *http.Client
}

// NewManifestWizard builds the wizard. apiBase/entryName are operator config,
// never request input; empty selects the fail-closed defaults.
func NewManifestWizard(keys *KeyStore, apiBase, entryName string) *ManifestWizard {
	apiBase = strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if apiBase == "" {
		apiBase = DefaultManifestAPIBase
	}
	entryName = strings.TrimSpace(entryName)
	if entryName == "" {
		entryName = DefaultManifestEntryName
	}
	return &ManifestWizard{
		keys: keys, apiBase: apiBase, entryName: entryName,
		client: &http.Client{
			Timeout: 20 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				// Conversion is a fixed POST; never follow a redirect to an
				// attacker-controlled host (or metadata service).
				return http.ErrUseLastResponse
			},
		},
	}
}

// EnableManifestWizard mounts the conversion route on the admin handler. It is
// explicit opt-in (config.manifest_wizard); when not called the route does not
// exist at all. Requires a keystore because there is no plaintext fallback.
func (s *Server) EnableManifestWizard(apiBase, entryName string) error {
	if s.Keys == nil {
		return fmt.Errorf("cred-broker: manifest wizard requires keystore")
	}
	w := NewManifestWizard(s.Keys, apiBase, entryName)
	if !keyNamePattern.MatchString(w.entryName) {
		return fmt.Errorf("cred-broker: manifest_entry_name %q must match %s", w.entryName, keyNamePattern)
	}
	s.Manifest = w
	return nil
}

type manifestConvertRequest struct {
	Actor string `json:"actor"`
	Code  string `json:"code"`
}

type githubManifestConversion struct {
	ID    int64  `json:"id"`
	AppID int64  `json:"app_id"`
	PEM   string `json:"pem"`
}

func validManifestCode(code string) bool {
	if code == "" || len(code) > maxManifestCodeLen {
		return false
	}
	for _, r := range code {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.', r == '~':
		default:
			return false
		}
	}
	return true
}

func (w *ManifestWizard) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	rw.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		http.Error(rw, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if w == nil || w.keys == nil {
		http.Error(rw, "manifest wizard unavailable", http.StatusServiceUnavailable)
		return
	}
	var req manifestConvertRequest
	if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(rw, "bad json", http.StatusBadRequest)
		return
	}
	code := strings.TrimSpace(req.Code)
	if !validManifestCode(code) {
		http.Error(rw, "invalid manifest code", http.StatusBadRequest)
		return
	}
	actor := strings.TrimSpace(req.Actor)
	if actor == "" {
		actor = "manifest-wizard"
	}
	if len(actor) > 200 {
		http.Error(rw, "invalid actor", http.StatusBadRequest)
		return
	}

	upstream := w.apiBase + "/app-manifests/" + url.PathEscape(code) + "/conversions"
	httpReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, upstream, nil)
	if err != nil {
		http.Error(rw, "manifest exchange unavailable", http.StatusBadGateway)
		return
	}
	httpReq.Header.Set("Accept", "application/vnd.github+json")
	httpReq.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	httpReq.Header.Set("User-Agent", "cred-broker-manifest-wizard")
	resp, err := w.client.Do(httpReq)
	if err != nil {
		// Never include upstream response/body or key material in logs.
		http.Error(rw, "manifest exchange failed", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestResponseBytes+1))
	if err != nil || len(body) > maxManifestResponseBytes {
		http.Error(rw, "manifest exchange failed", http.StatusBadGateway)
		return
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		http.Error(rw, fmt.Sprintf("manifest exchange rejected (status %d)", resp.StatusCode), http.StatusBadGateway)
		return
	}
	var out githubManifestConversion
	if err := json.Unmarshal(body, &out); err != nil {
		http.Error(rw, "manifest exchange returned invalid JSON", http.StatusBadGateway)
		return
	}
	if out.ID == 0 {
		out.ID = out.AppID
	}
	if out.ID <= 0 || strings.TrimSpace(out.PEM) == "" {
		http.Error(rw, "manifest exchange response missing app id or private key", http.StatusBadGateway)
		return
	}

	entry, err := w.keys.Put(actor, KeyInput{
		Name:     w.entryName,
		Kind:     KindGitApp,
		Username: "x-access-token",
		Upstream: "https://github.com",
		AppID:    out.ID,
		Secret:   out.PEM,
	}, true)
	if err != nil {
		// Put's errors name the entry, never the secret. Keep them off the
		// wire as well; an operator can inspect the broker audit/store.
		_ = err
		http.Error(rw, "failed to store converted app credential", http.StatusInternalServerError)
		return
	}
	writeJSON(rw, http.StatusOK, map[string]any{
		"ok":     true,
		"app_id": entry.AppID,
		"entry":  entry,
	})
}
