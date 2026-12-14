package credbroker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// SecretList is the admin client's metadata response. It deliberately mirrors
// the server's wire shape and never contains a payload.
type SecretList struct {
	OK      bool         `json:"ok"`
	Entries []SecretInfo `json:"entries,omitempty"`
}

// ListSecrets reads keyring metadata over the admin socket. The dash uses it to
// render names/fingerprints; it never receives a private key or token.
func (c *AdminClient) ListSecrets(ctx context.Context) ([]SecretInfo, error) {
	if c == nil || strings.TrimSpace(c.socket) == "" {
		return nil, fmt.Errorf("cred-secret: admin socket is not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint("/v1/secret/list"), nil)
	if err != nil {
		return nil, fmt.Errorf("cred-secret: build request: %w", err)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cred-secret: admin socket: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cred-secret: admin status %d", resp.StatusCode)
	}
	var out SecretList
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("cred-secret: decode list: %w", err)
	}
	return out.Entries, nil
}

// PutSecret imports (replace=false) or updates (replace=true) one keyring
// entry. The payload travels only over the 0600 unix socket.
func (c *AdminClient) PutSecret(ctx context.Context, actor string, in SecretInput, replace bool) (*SecretInfo, error) {
	reqBody := struct {
		Actor          string `json:"actor,omitempty"`
		Replace        bool   `json:"replace,omitempty"`
		Name           string `json:"name"`
		Type           string `json:"type"`
		Upstream       string `json:"upstream,omitempty"`
		AppID          int64  `json:"app_id,omitempty"`
		InstallationID int64  `json:"installation_id,omitempty"`
		PrivateKey     string `json:"private_key,omitempty"`
		Username       string `json:"username,omitempty"`
		Token          string `json:"token,omitempty"`
	}{
		Actor: actor, Replace: replace, Name: in.Name, Type: in.Type,
		Upstream: in.Upstream, AppID: in.AppID, InstallationID: in.InstallationID,
		PrivateKey: in.PrivateKeyPEM, Username: in.Username, Token: in.Token,
	}
	path := "/v1/secret/import"
	if replace {
		path = "/v1/secret/update"
	}
	var out struct {
		OK    bool        `json:"ok"`
		Entry *SecretInfo `json:"entry"`
		Error string      `json:"error"`
	}
	if err := c.post(ctx, path, reqBody, &out); err != nil {
		return nil, err
	}
	if !out.OK || out.Entry == nil {
		if out.Error != "" {
			return nil, fmt.Errorf("cred-secret: %s", out.Error)
		}
		return nil, fmt.Errorf("cred-secret: import failed")
	}
	return out.Entry, nil
}

// DeleteSecret removes an entry and invalidates its cached installation token.
func (c *AdminClient) DeleteSecret(ctx context.Context, actor, name string) error {
	reqBody := struct {
		Actor string `json:"actor,omitempty"`
		Name  string `json:"name"`
	}{Actor: actor, Name: name}
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint("/v1/secret/delete"), bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("cred-secret: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("cred-secret: admin socket: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var out struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &out)
		if out.Error != "" {
			return fmt.Errorf("cred-secret: %s", out.Error)
		}
		return fmt.Errorf("cred-secret: admin status %d", resp.StatusCode)
	}
	return nil
}
