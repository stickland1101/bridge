package dash

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/channelhealth"
	"github.com/stickland1101/bridge/internal/credbroker"
)

const (
	tempKeyDefaultProvider = "temp-key-"
	tempKeyProbeTimeout    = 15 * time.Second
)

var (
	tempKeyNameRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	tempKeyProviderRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,63}$`)
)

type tempKeyAddRequest struct {
	Op           string   `json:"op"`
	Name         string   `json:"name"`
	Secret       string   `json:"secret"`
	Key          string   `json:"key"`
	APIKey       string   `json:"api_key"`
	BaseURL      string   `json:"base_url"`
	BaseURLCamel string   `json:"baseUrl"`
	BaseURLUpper string   `json:"baseURL"`
	APIKeyCamel  string   `json:"apiKey"`
	Upstream     string   `json:"upstream"`
	Model        string   `json:"model"`
	Models       []string `json:"models"`
	API          string   `json:"api"`
	Provider     string   `json:"provider"`
}

type tempKeyDeleteRequest struct {
	Op   string `json:"op"`
	Name string `json:"name"`
}

type tempKeyModelsSnapshot struct {
	path    string
	existed bool
	data    []byte
	mode    os.FileMode
}

// DefaultTempKeysModelsPath resolves the control-plane models.json that is
// single-source generated from the DB-backed temp-key pool. The file is synced
// to executors by piauth; it stores only cred:// references.
func DefaultTempKeysModelsPath() string {
	if p := strings.TrimSpace(os.Getenv("BRIDGE_TEMP_KEYS_MODELS")); p != "" {
		return expandTempKeyPath(p)
	}
	if dir := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR")); dir != "" {
		return filepath.Join(expandTempKeyPath(dir), "models.json")
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".pi", "agent", "models.json")
	}
	return ""
}

func expandTempKeyPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				return home
			}
			return filepath.Join(home, strings.TrimPrefix(p, "~/"))
		}
	}
	return p
}

func (c *Collector) tempKeysModelsPath() string {
	if p := strings.TrimSpace(c.cfg.TempKeysModelsPath); p != "" {
		return expandTempKeyPath(p)
	}
	return DefaultTempKeysModelsPath()
}

func (c *Collector) tempKeyDBPath() string {
	if p := strings.TrimSpace(c.cfg.BridgeDBPath); p != "" {
		return expandTempKeyPath(p)
	}
	if p := strings.TrimSpace(c.cfg.CredsDBPath); p != "" {
		return expandTempKeyPath(p)
	}
	return bridgedb.DefaultPath()
}

func tempKeyDBWriteDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("BRIDGE_DB_WRITE"))) {
	case "0", "false", "no", "off", "disabled":
		return true
	}
	return false
}

// tempKeyWiringReady is the pre-pool poison guard: the keystore, the DB write
// path, the cred:// injection env, and the models.json target must all be
// usable before a candidate key is probed/admitted.
func (c *Collector) tempKeyWiringReady() error {
	if !c.credsEnabled() {
		return fmt.Errorf("凭据密钥库未启用（需 -creds-broker-socket，或旧版 -creds-store 与 -creds-key-file）")
	}
	if tempKeyDBWriteDisabled() || strings.TrimSpace(c.tempKeyDBPath()) == "" {
		return fmt.Errorf("统一 DB 写入未启用（BRIDGE_DB_WRITE 或 DB 路径缺失）")
	}
	if strings.TrimSpace(c.tempKeysModelsPath()) == "" {
		return fmt.Errorf("models.json 路径未接线")
	}
	storePath := strings.TrimSpace(os.Getenv("BRIDGE_PI_CRED_STORE"))
	keyPath := strings.TrimSpace(os.Getenv("BRIDGE_PI_CRED_KEY_FILE"))
	if storePath == "" || keyPath == "" {
		return fmt.Errorf("cred:// 注入未接线（缺少 BRIDGE_PI_CRED_STORE 与 BRIDGE_PI_CRED_KEY_FILE）")
	}
	storePath = expandTempKeyPath(storePath)
	keyPath = expandTempKeyPath(keyPath)
	if _, err := credbroker.LoadKeyMaster(keyPath); err != nil {
		return fmt.Errorf("cred:// 密钥文件不可用")
	}
	if fi, err := os.Stat(storePath); err != nil || !fi.IsDir() {
		return fmt.Errorf("cred:// 密钥库目录不可用")
	}
	if c.credsUseBroker() {
		if _, err := newBrokerKeystoreClient(c.credsBrokerSocket()).list(); err != nil {
			return fmt.Errorf("密钥库服务不可用")
		}
	}
	return nil
}

func normalizeTempKeyName(raw string) (short, entry string, err error) {
	short = strings.TrimSpace(raw)
	short = strings.TrimPrefix(short, "ai/")
	if !tempKeyNameRe.MatchString(short) {
		return "", "", fmt.Errorf("name 非法（需匹配 [A-Za-z0-9][A-Za-z0-9._-]{0,63}）")
	}
	return short, "ai/" + short, nil
}

func normalizeTempKeyProvider(raw, name string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		base := strings.ToLower(name)
		base = strings.NewReplacer("_", "-", ".", "-").Replace(base)
		p = tempKeyDefaultProvider + base
	}
	if !tempKeyProviderRe.MatchString(p) {
		return "", fmt.Errorf("provider 非法")
	}
	return p, nil
}

func (c *Collector) openTempKeyDBWrite() (*bridgedb.Store, error) {
	path := strings.TrimSpace(c.tempKeyDBPath())
	if path == "" {
		return nil, fmt.Errorf("统一 DB 路径为空")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, err := bridgedb.Open(ctx, bridgedb.Options{
		Path: path, Role: "dash", Version: "temp-keys", NoRegister: true,
		WriterLockTimeout: 3 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	return st, nil
}

func (c *Collector) listTempKeyPool(ctx context.Context) ([]bridgedb.TempKeyPoolEntry, bool, error) {
	path := strings.TrimSpace(c.tempKeyDBPath())
	if path == "" {
		return []bridgedb.TempKeyPoolEntry{}, true, nil
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []bridgedb.TempKeyPoolEntry{}, true, nil
		}
		return nil, false, err
	}
	st, err := bridgedb.Open(ctx, bridgedb.Options{Path: path, ReadOnly: true, NoRegister: true})
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "no such table") {
			return []bridgedb.TempKeyPoolEntry{}, true, nil
		}
		return nil, false, err
	}
	defer st.Close()
	list, err := st.ListTempKeyPool(ctx)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "no such table") {
			return []bridgedb.TempKeyPoolEntry{}, true, nil
		}
		return nil, false, err
	}
	return list, false, nil
}

func (c *Collector) exportTempKeyList(ctx context.Context) ([]bridgedb.TempKeyPoolEntry, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return c.listTempKeyPool(ctx)
}

func (c *Collector) handleTempKeys(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if !c.requireAdminRole(w, r, "temp-keys.list", "") {
			return
		}
		list, missing, err := c.exportTempKeyList(r.Context())
		if err != nil {
			writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
				"ok": false, "error": "读取临时 key 池失败：" + err.Error()})
			return
		}
		wiringErr := c.tempKeyWiringReady()
		out := map[string]any{
			"ok": true, "enabled": c.credsEnabled(), "wiring_ready": wiringErr == nil,
			"missing_db": missing, "entries": list,
		}
		if wiringErr != nil {
			out["wiring_error"] = wiringErr.Error()
		}
		writeJSON(w, out)
	case http.MethodPost:
		c.handleTempKeyAdd(w, r)
	case http.MethodDelete:
		c.handleTempKeyDelete(w, r)
	default:
		writeJSONStatus(w, http.StatusMethodNotAllowed, map[string]any{
			"ok": false, "error": "只接受 GET / POST / DELETE"})
	}
}

func tempKeyProbeOutcome(baseURL, model, secret, id string) channelhealth.ProbeOutcome {
	rc := channelhealth.ResolvedChannel{
		ID: id, Provider: "temp-key", BaseURL: baseURL, Model: model, APIKey: secret,
		UserAgent:     channelhealth.DefaultUserAgent,
		SessionHeader: channelhealth.DefaultSessionHeader,
		SessionID:     "temp-key-" + id,
	}
	ctx, cancel := context.WithTimeout(context.Background(), tempKeyProbeTimeout)
	defer cancel()
	return channelhealth.ProbeCandidate(ctx, rc, tempKeyProbeTimeout, &http.Client{Timeout: tempKeyProbeTimeout})
}

func (c *Collector) handleTempKeyAdd(w http.ResponseWriter, r *http.Request) {
	var req tempKeyAddRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
		return
	}
	if req.Op != "" {
		switch strings.ToLower(strings.TrimSpace(req.Op)) {
		case "add", "create", "pool", "import":
		default:
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "未知 op"})
			return
		}
	}
	if !c.requireAdmin(w, r, "temp-keys.add", strings.TrimSpace(req.Name)) {
		return
	}
	short, entry, err := normalizeTempKeyName(req.Name)
	if err != nil {
		c.audit(r, "temp-keys.add", "", false, "invalid name")
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	// Hold an in-flight lease across probe + persistence so a concurrent gate
	// sweep cannot retire/remove a key that is being admitted.
	lease := c.tempKeyGate().Acquire(short)
	defer lease.Release()
	actor := principalName(r)
	secret := req.Secret
	if secret == "" {
		secret = req.Key
	}
	if secret == "" {
		secret = req.APIKey
	}
	if secret == "" {
		secret = req.APIKeyCamel
	}
	req.Secret, req.Key, req.APIKey, req.APIKeyCamel = "", "", "", ""
	if secret == "" || strings.ContainsAny(secret, "\r\n") {
		c.audit(r, "temp-keys.add", entry, false, "invalid secret")
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少 secret"})
		return
	}
	baseURL := strings.TrimSpace(req.BaseURL)
	if baseURL == "" {
		baseURL = strings.TrimSpace(req.BaseURLCamel)
	}
	if baseURL == "" {
		baseURL = strings.TrimSpace(req.BaseURLUpper)
	}
	if baseURL == "" {
		baseURL = strings.TrimSpace(req.Upstream)
	}
	if err := validateTempKeyBaseURL(baseURL); err != nil {
		c.audit(r, "temp-keys.add", entry, false, "invalid base_url")
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		for _, m := range req.Models {
			if strings.TrimSpace(m) != "" {
				model = strings.TrimSpace(m)
				break
			}
		}
	}
	if model == "" || strings.ContainsAny(model, "\r\n") || strings.Contains(model, " ") {
		c.audit(r, "temp-keys.add", entry, false, "invalid model")
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少合法 model"})
		return
	}
	apiType := strings.TrimSpace(req.API)
	if apiType == "" {
		apiType = "openai-completions"
	}
	if strings.ContainsAny(apiType, "\r\n ") {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "api 非法"})
		return
	}
	provider, err := normalizeTempKeyProvider(req.Provider, short)
	if err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	if err := c.tempKeyWiringReady(); err != nil {
		c.audit(r, "temp-keys.add", entry, false, "wiring unavailable")
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "code": "wiring_unavailable", "error": err.Error()})
		return
	}

	// Probe before any keystore/DB/models mutation. Admission requires the
	// chat and tool probe to both return 200 (channelhealth's double-200).
	outcome := tempKeyProbeOutcome(baseURL, model, secret, short)
	if outcome.Classification != channelhealth.ClassOK || outcome.HTTPStatus != http.StatusOK || outcome.Requests != 2 {
		c.audit(r, "temp-keys.add", entry, false, "probe failed: "+string(outcome.Classification))
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{
			"ok": false, "code": "probe_failed", "error": "探针未通过（chat 与 tool 需各返回 200），key 未入池",
			"probe": map[string]any{
				"classification": outcome.Classification, "http_status": outcome.HTTPStatus,
				"stage": outcome.Stage, "code": outcome.Code, "requests": outcome.Requests,
				"duration_ms": outcome.DurationMS,
			},
		})
		return
	}

	// Serialize the DB + models.json mutation with the gate sweep so neither
	// side can overwrite the other's projection from a stale snapshot.
	c.tempKeyApplyMu.Lock()
	defer c.tempKeyApplyMu.Unlock()
	modelsPath := c.tempKeysModelsPath()
	snapshot, err := readTempKeyModelsSnapshot(modelsPath)
	if err != nil {
		c.audit(r, "temp-keys.add", entry, false, "models.json unreadable")
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{
			"ok": false, "code": "models_generate_failed", "error": "models.json 读取失败，key 未入池"})
		return
	}
	dbCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	existing, _, err := c.listTempKeyPool(dbCtx)
	if err != nil {
		c.audit(r, "temp-keys.add", entry, false, "temp key pool unreadable")
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "error": "读取临时 key 池失败：" + err.Error()})
		return
	}
	for _, e := range existing {
		if e.Name == short || e.Entry == entry {
			c.audit(r, "temp-keys.add", entry, false, "duplicate name")
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "临时 key 名称已存在"})
			return
		}
		if e.Provider == provider {
			c.audit(r, "temp-keys.add", entry, false, "duplicate provider")
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "provider 已被占用"})
			return
		}
	}

	now := time.Now().UTC()
	newRow := bridgedb.TempKeyPoolEntry{
		Name: short, Entry: entry, Provider: provider, BaseURL: baseURL,
		Model: model, API: apiType, CredRef: "cred://" + entry,
		State: bridgedb.TempKeyPoolStatePooled, ProbeStatus: "ok",
		ProbeChatHTTP: http.StatusOK, ProbeToolHTTP: http.StatusOK,
		ProbeRequests: outcome.Requests, ProbeAtMS: now.UnixMilli(),
		UpdatedAtMS: now.UnixMilli(),
	}
	// Precompute the generated models.json before writing either side so a
	// malformed/conflicting models file fails without touching keystore or DB.
	nextPool := append(append([]bridgedb.TempKeyPoolEntry{}, existing...), newRow)
	modelsBytes, err := generateTempKeyModels(snapshot, existing, nextPool)
	if err != nil {
		c.audit(r, "temp-keys.add", entry, false, "models generation failed")
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{
			"ok": false, "code": "models_generate_failed", "error": err.Error()})
		return
	}

	keystorePut := credbroker.KeyInput{
		Name: entry, Kind: credbroker.KindAI, Upstream: baseURL, Secret: secret,
		Policy: credbroker.KeyPolicy{
			Ops:    []string{credbroker.OpChat, credbroker.OpModels},
			Models: []string{model},
		},
	}
	secret = ""
	if err := c.tempKeyKeystorePut(actor, keystorePut); err != nil {
		c.audit(r, "temp-keys.add", entry, false, "keystore put failed")
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{
			"ok": false, "code": "keystore_failed", "error": "密钥库写入失败：" + err.Error()})
		return
	}
	keystoreWritten := true
	rollbackKeystore := func() {
		if keystoreWritten {
			_ = c.tempKeyKeystoreDelete(actor, entry)
			keystoreWritten = false
		}
	}

	st, err := c.openTempKeyDBWrite()
	if err != nil {
		rollbackKeystore()
		c.audit(r, "temp-keys.add", entry, false, "db unavailable")
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "error": "统一 DB 不可写：" + err.Error()})
		return
	}
	saved, err := st.UpsertTempKeyPool(dbCtx, newRow)
	if err != nil {
		_ = st.Close()
		rollbackKeystore()
		c.audit(r, "temp-keys.add", entry, false, "db write failed")
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "error": "临时 key 池写入失败：" + err.Error()})
		return
	}
	if err := writeTempKeyModelsAtomic(modelsPath, modelsBytes, snapshot.mode); err != nil {
		// Roll back DB then keystore then models. Ordering leaves no DB row or
		// keystore secret pretending to be a pooled key.
		_, _ = st.DeleteTempKeyPool(dbCtx, short)
		_ = st.Close()
		rollbackKeystore()
		_ = restoreTempKeyModels(snapshot)
		c.audit(r, "temp-keys.add", entry, false, "models write failed; rolled back")
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{
			"ok": false, "code": "models_generate_failed", "error": "models.json 生成失败，已回滚"})
		return
	}
	_ = st.Close()

	c.audit(r, "temp-keys.add", entry, true, "pooled")
	final, _, lerr := c.exportTempKeyList(context.Background())
	if lerr != nil {
		final = nextPool
	}
	writeJSON(w, map[string]any{
		"ok": true, "op": "add", "name": short, "entry": saved,
		"entries": final, "cred_ref": saved.CredRef,
	})
}

func validateTempKeyBaseURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("缺少 base_url")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("base_url 非法")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("base_url 只允许 http/https")
	}
	if u.User != nil {
		return fmt.Errorf("base_url 不允许携带用户信息")
	}
	if strings.ContainsAny(raw, "\r\n") {
		return fmt.Errorf("base_url 非法")
	}
	return nil
}

func (c *Collector) tempKeyKeystorePut(actor string, in credbroker.KeyInput) error {
	if c.credsUseBroker() {
		client := newBrokerKeystoreClient(c.credsBrokerSocket())
		body := brokerPutBody{
			Actor: actor, Replace: false, Name: in.Name, Kind: in.Kind,
			Upstream: in.Upstream, Secret: in.Secret, Ops: in.Policy.Ops,
			Models: in.Policy.Models,
		}
		status, resp, err := client.post("/v1/keystore/put", body)
		if err != nil {
			return err
		}
		if status != http.StatusOK || resp == nil || !resp.OK {
			msg := "cred-broker 拒绝"
			if resp != nil && resp.Error != "" {
				msg = resp.Error
			}
			return errors.New(msg)
		}
		return nil
	}
	ks, err := c.openCreds()
	if err != nil {
		return err
	}
	if _, err := ks.Put(actor, in, false); err != nil {
		return err
	}
	if err := ks.Verify(in.Name); err != nil {
		return fmt.Errorf("条目写入后不可解密")
	}
	return nil
}

func (c *Collector) tempKeyKeystoreDelete(actor, entry string) error {
	if c.credsUseBroker() {
		client := newBrokerKeystoreClient(c.credsBrokerSocket())
		status, resp, err := client.post("/v1/keystore/delete", map[string]any{
			"actor": actor, "name": entry,
		})
		if err != nil {
			return err
		}
		if status == http.StatusOK && resp != nil && resp.OK {
			return nil
		}
		msg := ""
		if resp != nil {
			msg = resp.Error
		}
		if strings.Contains(msg, "不存在") || strings.Contains(strings.ToLower(msg), "not found") {
			return fmt.Errorf("%w: %s", credbroker.ErrKeyNotFound, entry)
		}
		if msg == "" {
			msg = fmt.Sprintf("status %d", status)
		}
		return errors.New(msg)
	}
	ks, err := c.openCreds()
	if err != nil {
		return err
	}
	return ks.Delete(actor, entry)
}

func (c *Collector) handleTempKeyDelete(w http.ResponseWriter, r *http.Request) {
	rawName := strings.TrimSpace(r.URL.Query().Get("name"))
	if rawName == "" {
		var req tempKeyDeleteRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err == nil {
			rawName = strings.TrimSpace(req.Name)
		} else if !errors.Is(err, io.EOF) {
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
			return
		}
	}
	if !c.requireAdmin(w, r, "temp-keys.delete", rawName) {
		return
	}
	if !c.credsEnabled() {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "error": "密钥库未启用"})
		return
	}
	short, entry, err := normalizeTempKeyName(rawName)
	if err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	// Never delete a secret that a live request may still be using. The gate
	// retires it and the last lease release makes it removable.
	if n := c.tempKeyGate().InFlight(short); n > 0 {
		c.audit(r, "temp-keys.delete", entry, false, "in flight")
		writeJSONStatus(w, http.StatusConflict, map[string]any{
			"ok": false, "code": "in_flight", "in_flight": n,
			"error": "临时 key 仍有在飞请求，已改为 retiring，等请求结束后由自动移除门清理"})
		return
	}
	// Same projection lock as admission and the gate sweep.
	c.tempKeyApplyMu.Lock()
	defer c.tempKeyApplyMu.Unlock()
	actor := principalName(r)
	if tempKeyDBWriteDisabled() {
		c.audit(r, "temp-keys.delete", entry, false, "db write disabled")
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "error": "统一 DB 写入未启用"})
		return
	}
	dbCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	existing, _, err := c.listTempKeyPool(dbCtx)
	if err != nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "error": "读取临时 key 池失败：" + err.Error()})
		return
	}
	var old *bridgedb.TempKeyPoolEntry
	remaining := make([]bridgedb.TempKeyPoolEntry, 0, len(existing))
	for i := range existing {
		if existing[i].Name == short || existing[i].Entry == entry {
			e := existing[i]
			old = &e
			continue
		}
		remaining = append(remaining, existing[i])
	}
	if old == nil {
		c.audit(r, "temp-keys.delete", entry, false, "not found")
		writeJSONStatus(w, http.StatusNotFound, map[string]any{
			"ok": false, "error": "临时 key 不存在"})
		return
	}
	modelsPath := c.tempKeysModelsPath()
	snapshot, err := readTempKeyModelsSnapshot(modelsPath)
	if err != nil {
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{
			"ok": false, "error": "models.json 读取失败：" + err.Error()})
		return
	}
	modelsBytes, err := generateTempKeyModels(snapshot, existing, remaining)
	if err != nil {
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{
			"ok": false, "code": "models_generate_failed", "error": err.Error()})
		return
	}
	st, err := c.openTempKeyDBWrite()
	if err != nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "error": "统一 DB 不可写：" + err.Error()})
		return
	}
	deleted, err := st.DeleteTempKeyPool(dbCtx, short)
	if err != nil || !deleted {
		_ = st.Close()
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "error": "临时 key 池删除失败"})
		return
	}
	restoreDB := func() {
		_, _ = st.UpsertTempKeyPool(dbCtx, *old)
	}
	if err := writeTempKeyModelsAtomic(modelsPath, modelsBytes, snapshot.mode); err != nil {
		restoreDB()
		_ = st.Close()
		c.audit(r, "temp-keys.delete", entry, false, "models write failed; rolled back")
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{
			"ok": false, "code": "models_generate_failed", "error": "models.json 生成失败，已回滚"})
		return
	}
	if err := c.tempKeyKeystoreDelete(actor, entry); err != nil && !errors.Is(err, credbroker.ErrKeyNotFound) {
		restoreDB()
		_ = st.Close()
		_ = restoreTempKeyModels(snapshot)
		c.audit(r, "temp-keys.delete", entry, false, "keystore delete failed; rolled back")
		writeJSONStatus(w, http.StatusBadGateway, map[string]any{
			"ok": false, "code": "keystore_failed", "error": "密钥库删除失败，已回滚：" + err.Error()})
		return
	}
	_ = st.Close()
	c.audit(r, "temp-keys.delete", entry, true, "deleted")
	final, _, lerr := c.exportTempKeyList(context.Background())
	if lerr != nil {
		final = remaining
	}
	writeJSON(w, map[string]any{
		"ok": true, "op": "delete", "name": short, "entry": entry, "entries": final,
	})
}

func readTempKeyModelsSnapshot(path string) (tempKeyModelsSnapshot, error) {
	snap := tempKeyModelsSnapshot{path: path, mode: 0o600}
	if path == "" {
		return snap, fmt.Errorf("models.json 路径为空")
	}
	fi, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return snap, nil
		}
		return snap, err
	}
	if fi.IsDir() {
		return snap, fmt.Errorf("models.json 是目录")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return snap, err
	}
	snap.existed = true
	snap.data = raw
	snap.mode = fi.Mode().Perm()
	if snap.mode == 0 {
		snap.mode = 0o600
	}
	return snap, nil
}

func parseTempKeyModelsDoc(snapshot tempKeyModelsSnapshot) (map[string]any, error) {
	doc := map[string]any{}
	if len(bytes.TrimSpace(snapshot.data)) == 0 {
		return doc, nil
	}
	dec := json.NewDecoder(bytes.NewReader(snapshot.data))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("models.json 解析失败")
	}
	if doc == nil {
		return nil, fmt.Errorf("models.json 顶层必须是对象")
	}
	return doc, nil
}

// tempKeyProjectable reports whether a pool row may still receive new work and
// therefore belongs in the generated models.json projection. Isolated and
// retiring rows keep their DB row and secret so in-flight requests can finish,
// but they must never be re-advertised to new work.
func tempKeyProjectable(e bridgedb.TempKeyPoolEntry) bool {
	if e.State == bridgedb.TempKeyPoolStateIsolated || e.State == bridgedb.TempKeyPoolStateRetiring {
		return false
	}
	return e.IsolatedAtMS <= 0 && e.RetireAtMS <= 0
}

// generateTempKeyModels rebuilds the generated provider section solely from
// the DB pool rows (plus the preserved non-temp providers in models.json).
// Every generated provider uses apiKey=cred://ai/<name>; plaintext never enters
// models.json.
func generateTempKeyModels(snapshot tempKeyModelsSnapshot, oldEntries, newEntries []bridgedb.TempKeyPoolEntry) ([]byte, error) {
	doc, err := parseTempKeyModelsDoc(snapshot)
	if err != nil {
		return nil, err
	}
	providers := map[string]any{}
	if raw, ok := doc["providers"]; ok && raw != nil {
		m, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("models.json providers 必须是对象")
		}
		providers = m
	}
	oldManaged := map[string]bool{}
	for _, e := range oldEntries {
		oldManaged[e.Provider] = true
	}
	nextManaged := map[string]bool{}
	for _, e := range newEntries {
		nextManaged[e.Provider] = true
	}
	for k := range providers {
		if strings.HasPrefix(k, tempKeyDefaultProvider) || oldManaged[k] {
			delete(providers, k)
		}
	}
	for _, e := range newEntries {
		if !tempKeyProjectable(e) {
			continue
		}
		if !strings.HasPrefix(e.Provider, tempKeyDefaultProvider) {
			if _, exists := providers[e.Provider]; exists && !oldManaged[e.Provider] {
				return nil, fmt.Errorf("models.json provider 冲突：%s", e.Provider)
			}
		}
		if e.CredRef != "cred://"+e.Entry || !strings.HasPrefix(e.CredRef, "cred://ai/") {
			return nil, fmt.Errorf("临时 key 引用非法")
		}
		providers[e.Provider] = map[string]any{
			"name":    "Temp Key " + e.Name,
			"api":     e.API,
			"baseUrl": e.BaseURL,
			"apiKey":  e.CredRef,
			"models":  []any{map[string]any{"id": e.Model}},
		}
	}
	doc["providers"] = providers
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("models.json 序列化失败")
	}
	return append(raw, '\n'), nil
}

// tempKeyModelsHasManagedProvider reports whether models.json still carries a
// provider owned by the temp-key pool. It lets startup reconciliation skip a
// file that has nothing to do with temp keys (and therefore must not be
// reformatted or rewritten).
func tempKeyModelsHasManagedProvider(snapshot tempKeyModelsSnapshot) bool {
	doc, err := parseTempKeyModelsDoc(snapshot)
	if err != nil {
		// Let the generate path surface the real parse error.
		return true
	}
	providers, _ := doc["providers"].(map[string]any)
	for name, raw := range providers {
		if strings.HasPrefix(name, tempKeyDefaultProvider) {
			return true
		}
		m, _ := raw.(map[string]any)
		apiKey, _ := m["apiKey"].(string)
		label, _ := m["name"].(string)
		if strings.HasPrefix(apiKey, "cred://ai/") && strings.HasPrefix(label, "Temp Key ") {
			return true
		}
	}
	return false
}

// reconcileTempKeyModels makes the generated models.json projection match the
// durable pool rows at process start. It repairs both directions: missing
// active providers are added and stale isolated/retiring/orphaned temp
// providers are dropped. It never mutates the pool or the keystore, so a
// restart cannot delete a secret that an in-flight request still needs.
func (c *Collector) reconcileTempKeyModels(ctx context.Context) error {
	modelsPath := strings.TrimSpace(c.tempKeysModelsPath())
	dbPath := strings.TrimSpace(c.tempKeyDBPath())
	if modelsPath == "" || dbPath == "" {
		return nil
	}
	if _, err := os.Stat(dbPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	c.tempKeyApplyMu.Lock()
	defer c.tempKeyApplyMu.Unlock()
	snapshot, err := readTempKeyModelsSnapshot(modelsPath)
	if err != nil {
		return err
	}
	rows, _, err := c.listTempKeyPool(ctx)
	if err != nil {
		return err
	}
	if len(rows) == 0 && !tempKeyModelsHasManagedProvider(snapshot) {
		return nil
	}
	modelsBytes, err := generateTempKeyModels(snapshot, rows, rows)
	if err != nil {
		return err
	}
	if snapshot.existed && bytes.Equal(snapshot.data, modelsBytes) {
		return nil
	}
	return writeTempKeyModelsAtomic(modelsPath, modelsBytes, snapshot.mode)
}

func writeTempKeyModelsAtomic(path string, data []byte, mode os.FileMode) error {
	if path == "" {
		return fmt.Errorf("models.json 路径为空")
	}
	if mode == 0 {
		mode = 0o600
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".models.json.tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func restoreTempKeyModels(snapshot tempKeyModelsSnapshot) error {
	if snapshot.existed {
		return writeTempKeyModelsAtomic(snapshot.path, snapshot.data, snapshot.mode)
	}
	if err := os.Remove(snapshot.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
