package dash

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
)

func (c *Collector) credsBrokerSocket() string {
	return strings.TrimSpace(c.cfg.CredsBrokerSocket)
}

// credsUseBroker is true when dash must talk to cred-broker instead of
// touching keys.json/master.key directly.
func (c *Collector) credsUseBroker() bool {
	return c.credsBrokerSocket() != ""
}

type brokerKeystoreClient struct {
	socket string
	client *http.Client
}

func newBrokerKeystoreClient(socket string) *brokerKeystoreClient {
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socket)
		},
		DisableKeepAlives: true,
	}
	return &brokerKeystoreClient{
		socket: socket,
		client: &http.Client{Transport: tr, Timeout: 8 * time.Second},
	}
}

func (b *brokerKeystoreClient) do(method, path string, body any) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, "http://unix"+path, rdr)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, raw, nil
}

func (b *brokerKeystoreClient) listStatus() ([]credbroker.KeyEntry, bool, error) {
	status, raw, err := b.do(http.MethodGet, "/v1/keystore/list", nil)
	if err != nil {
		return nil, false, err
	}
	var out struct {
		OK             bool                  `json:"ok"`
		Entries        []credbroker.KeyEntry `json:"entries"`
		ManifestWindow bool                  `json:"manifest_window"`
		Error          string                `json:"error"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, false, fmt.Errorf("cred-broker 响应无效")
	}
	if status != http.StatusOK || !out.OK {
		if out.Error != "" {
			return nil, false, fmt.Errorf("%s", out.Error)
		}
		return nil, false, fmt.Errorf("cred-broker 返回 %d", status)
	}
	if out.Entries == nil {
		out.Entries = []credbroker.KeyEntry{}
	}
	return out.Entries, out.ManifestWindow, nil
}

func (b *brokerKeystoreClient) list() ([]credbroker.KeyEntry, error) {
	entries, _, err := b.listStatus()
	return entries, err
}

func (b *brokerKeystoreClient) post(path string, body any) (int, *brokerKeystoreResponse, error) {
	status, raw, err := b.do(http.MethodPost, path, body)
	if err != nil {
		return 0, nil, err
	}
	var out brokerKeystoreResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return status, nil, fmt.Errorf("cred-broker 响应无效")
	}
	return status, &out, nil
}

type brokerKeystoreResponse struct {
	OK    bool                 `json:"ok"`
	Entry *credbroker.KeyEntry `json:"entry"`
	Error string               `json:"error"`
}

type brokerPutBody struct {
	Actor           string   `json:"actor"`
	Replace         bool     `json:"replace"`
	Name            string   `json:"name"`
	Kind            string   `json:"kind"`
	AppID           int64    `json:"app_id,omitempty"`
	Username        string   `json:"username"`
	Upstream        string   `json:"upstream"`
	Secret          string   `json:"secret"`
	Ops             []string `json:"ops"`
	Repos           []string `json:"repos"`
	Refs            []string `json:"refs"`
	Hosts           []string `json:"hosts"`
	Models          []string `json:"models"`
	ExpiresAt       string   `json:"expires_at,omitempty"`
	RotateAfterDays int      `json:"rotate_after_days"`
}

func (c *Collector) credsBrokerViewList() credsView {
	v := credsView{OK: true, Enabled: true,
		Kinds:   []string{credbroker.KindGit, credbroker.KindGitApp, credbroker.KindAI, credbroker.KindAPI, credbroker.KeyKindSite},
		Entries: []credsEntryView{}, Store: "cred-broker (bridge.db)"}
	client := newBrokerKeystoreClient(c.credsBrokerSocket())
	entries, manifestOn, err := client.listStatus()
	if err != nil {
		v.OK = false
		v.Error = "密钥库服务不可用：" + err.Error()
		return v
	}
	v.Entries = credsEntryViews(entries, time.Now())
	v.ManifestWindow = manifestOn
	return v
}

// handleCredsBroker performs import/update/rotate/delete through the broker's
// 0600 admin socket. The secret is sent only in that local request and is never
// logged, returned, or stored by dash.
func (c *Collector) handleCredsBroker(w http.ResponseWriter, r *http.Request, req *credsRequest, op, actor string) {
	action := "creds." + op
	client := newBrokerKeystoreClient(c.credsBrokerSocket())

	var (
		path string
		body any
	)
	switch op {
	case "delete":
		body = map[string]any{"actor": actor, "name": req.Name}
		path = "/v1/keystore/delete"
	case "rotate":
		body = map[string]any{"actor": actor, "name": req.Name, "secret": req.Secret}
		path = "/v1/keystore/rotate"
	case "import", "update":
		exp := ""
		if strings.TrimSpace(req.ExpiresAt) != "" {
			t, err := parseDashExpiry(req.ExpiresAt)
			if err != nil {
				c.audit(r, action, req.Name, false, "invalid expires_at")
				writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
			if !t.IsZero() {
				exp = t.UTC().Format(time.RFC3339)
			}
		}
		body = brokerPutBody{
			Actor: actor, Replace: op == "update", Name: req.Name, Kind: req.Kind,
			AppID: req.AppID, Username: req.Username, Upstream: req.Upstream, Secret: req.Secret,
			Ops: req.Ops, Repos: req.Repos, Refs: req.Refs, Hosts: req.Hosts,
			Models: req.Models, ExpiresAt: exp, RotateAfterDays: req.RotateAfterDays,
		}
		path = "/v1/keystore/put"
	default:
		c.audit(r, action, req.Name, false, "unknown op")
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "未知 op"})
		return
	}
	req.Secret = ""

	status, resp, err := client.post(path, body)
	if err != nil {
		c.audit(r, action, req.Name, false, "broker unavailable")
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "error": "密钥库服务不可用：" + err.Error()})
		return
	}
	if status != http.StatusOK || resp == nil || !resp.OK {
		msg := "密钥库操作失败"
		if resp != nil && resp.Error != "" {
			msg = resp.Error
		}
		switch status {
		case http.StatusServiceUnavailable:
			c.audit(r, action, req.Name, false, "keystore unavailable")
			writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": msg})
		case http.StatusInternalServerError:
			c.audit(r, action, req.Name, false, "verify failed")
			writeJSONStatus(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": msg})
		default:
			c.audit(r, action, req.Name, false, "denied")
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": msg})
		}
		return
	}

	c.audit(r, action, req.Name, true, op)
	out := map[string]any{"ok": true, "op": op, "name": req.Name}
	if resp.Entry != nil {
		views := credsEntryViews([]credbroker.KeyEntry{*resp.Entry}, time.Now())
		if len(views) > 0 {
			out["entry"] = views[0]
		}
	}
	entries, lerr := client.list()
	if lerr != nil {
		entries = []credbroker.KeyEntry{}
	}
	out["entries"] = credsEntryViews(entries, time.Now())
	writeJSON(w, out)
}
