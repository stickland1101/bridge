package dash

// 凭据密钥库视图（/api/creds）：管理员在面板里一次性粘贴或上传凭据，
// broker 侧加密落盘，面板此后只显示元数据（名称/类型/策略/版本/轮换/使用计数）。
//
// 安全约束：
//   - 只有 admin 可读写；viewer 连列表都拿不到（凭据名称本身就是攻击面）。
//   - 值只进不出：本文件的任何响应体都不含凭据值，也不含值指纹；
//     POST 成功后面板侧清空输入框，服务端从不回显。
//   - 值只走请求体（JSON），不走 URL/query/argv；dash 不记录请求体。
//   - 每次导入/更新/删除/轮换都写两条审计：keystore 的 audit.jsonl（含版本/
//     指纹）与 dash 的管理员审计（谁在哪个 IP 做的）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/credevents"
)

// credsEntryView 是面板可见的条目元数据。它刻意不是 KeyEntry：值之外，
// 面板需要的只是格式化的时间与"是否该轮换"的结论。
type credsEntryView struct {
	Name            string               `json:"name"`
	Kind            string               `json:"kind"`
	Username        string               `json:"username,omitempty"`
	Upstream        string               `json:"upstream,omitempty"`
	Version         int                  `json:"version"`
	Status          string               `json:"status"`
	UseCount        int64                `json:"use_count"`
	ExpiresAt       string               `json:"expires_at"`
	UpdatedAt       string               `json:"updated_at"`
	LastUsedAt      string               `json:"last_used_at,omitempty"`
	RotateAfterDays int                  `json:"rotate_after_days,omitempty"`
	NeedsRotation   bool                 `json:"needs_rotation"`
	Policy          credbroker.KeyPolicy `json:"policy"`
}

func credsEntryViews(entries []credbroker.KeyEntry, now time.Time) []credsEntryView {
	out := make([]credsEntryView, 0, len(entries))
	for _, e := range entries {
		v := credsEntryView{
			Name: e.Name, Kind: e.Kind, Username: e.Username, Upstream: e.Upstream,
			Version: e.Version, Status: e.Status, UseCount: e.UseCount,
			ExpiresAt:       credbroker.FormatExpiry(e.ExpiresAt),
			UpdatedAt:       e.UpdatedAt.UTC().Format(time.RFC3339),
			RotateAfterDays: e.RotateAfterDays, NeedsRotation: e.NeedsRotation(now),
			Policy: e.Policy,
		}
		if !e.LastUsedAt.IsZero() {
			v.LastUsedAt = e.LastUsedAt.UTC().Format(time.RFC3339)
		}
		out = append(out, v)
	}
	return out
}

// credsView 是 /api/creds 的返回体。
type credsView struct {
	OK           bool             `json:"ok"`
	Enabled      bool             `json:"enabled"`
	Entries      []credsEntryView `json:"entries"`
	Kinds        []string         `json:"kinds"`
	Store        string           `json:"store,omitempty"`
	MissingStore bool             `json:"missing_store,omitempty"`
	Error        string           `json:"error,omitempty"`
}

// credsStorePath 返回 keys.json 的生效路径。
func (c *Collector) credsStorePath() string {
	dir := strings.TrimSpace(c.cfg.CredsStorePath)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, credbroker.KeystoreFile)
}

// credsEnabled 表示是否配置了密钥库：优先 broker 管理面 socket；仅未配置
// socket 时保留旧版直连（目录 + 主密钥）作为逃生期兼容。
func (c *Collector) credsEnabled() bool {
	if c.credsUseBroker() {
		return true
	}
	return strings.TrimSpace(c.cfg.CredsStorePath) != "" && strings.TrimSpace(c.cfg.CredsKeyFile) != ""
}

// credsDBPath resolves the unified credential-event database path.
func (c *Collector) credsDBPath() string {
	if p := strings.TrimSpace(c.cfg.CredsDBPath); p != "" {
		return p
	}
	return credevents.DefaultPath()
}

// credsAuditJSONLDisabled mirrors the broker switch: once dash has cut over to
// reading cred_events, operators set BRIDGE_CRED_AUDIT_JSONL=off and dash stops
// creating/appending audit.jsonl (unified DB remains the audit trail).
func credsAuditJSONLDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("BRIDGE_CRED_AUDIT_JSONL"))) {
	case "off", "0", "false", "no":
		return true
	}
	return false
}

// credsUnifiedSink lazily opens one process-shared unified sink so concurrent
// dash requests do not race each other's spool replay.
func (c *Collector) credsUnifiedSink() *credevents.Sink {
	c.credsSinkOnce.Do(func() {
		c.credsSink = credevents.OpenSink(credevents.Options{Path: c.credsDBPath()})
	})
	return c.credsSink
}

// openCreds 打开密钥库。主密钥缺失/权限不对时返回错误而不是降级为明文。
// Keystore audit rows dual-write to audit.jsonl (transition) and cred_events
// in bridge.db; when BRIDGE_CRED_AUDIT_JSONL=off the JSONL copy is not even
// created.
func (c *Collector) openCreds() (*credbroker.KeyStore, error) {
	if !c.credsEnabled() {
		return nil, fmt.Errorf("密钥库未启用（需 -creds-broker-socket，或旧版 -creds-store 与 -creds-key-file）")
	}
	master, err := credbroker.LoadKeyMaster(c.cfg.CredsKeyFile)
	if err != nil {
		return nil, err
	}
	jsonlOff := credsAuditJSONLDisabled()
	auditPath := c.cfg.CredsAuditPath
	if jsonlOff {
		auditPath = ""
	} else if auditPath == "" {
		auditPath = filepath.Join(c.cfg.CredsStorePath, "audit.jsonl")
	}
	audit, err := credbroker.OpenAuditLog(auditPath)
	if err != nil {
		return nil, err
	}
	if sink := c.credsUnifiedSink(); sink != nil {
		audit.SetSink(credevents.NewBrokerAuditSink(sink))
		if jsonlOff {
			audit.SetFileEnabled(false)
		}
	}
	return credbroker.OpenKeyStore(c.credsStorePath(), master, audit)
}

// openCredsQueryStore keeps missing separate from initialized empty audit
// results. Direct SQLite is only available in the explicit compatibility mode.
func (c *Collector) openCredsQueryStore(ctx context.Context) (*credevents.Store, bool, error) {
	path := c.credsDBPath()
	if !c.cfg.LegacySQLiteReads {
		err := passiveSQLiteStatus(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil, true, nil
		}
		return nil, false, err
	}
	// OpenForQuery reports existed; invert to this helper's missing semantics.
	st, existed, err := credevents.OpenForQuery(ctx, credevents.Options{Path: path})
	return st, !existed, err
}

// handleCredsEvents serves GET /api/creds/events: cred_events filtered by
// lane/repo/ref/decision(allow|deny)/code/entry and time window (admin only).
// Params: lane= repo= ref= decision= code= entry= since_s=<seconds ago>
// since_ms=<epoch ms> until_ms=<epoch ms> until_s=<epoch s> limit=<n>.
// No since bound means all time. Missing DB renders an empty list (200,
// missing_db=true) and creates no file. Rows come from the sanitized-at-
// write audit table; no credential values exist in this surface.
func (c *Collector) handleCredsEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	if !c.requireAdminRole(w, r, "creds.events", "") {
		return
	}
	q := r.URL.Query()
	decision := strings.ToLower(strings.TrimSpace(q.Get("decision")))
	if decision != "" && decision != "allow" && decision != "deny" {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "decision must be allow|deny"})
		return
	}
	nowMS := time.Now().UTC().UnixMilli()
	sinceMS := int64(0)
	if raw := strings.TrimSpace(q.Get("since_ms")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad since_ms"})
			return
		}
		sinceMS = v
	} else if raw := strings.TrimSpace(q.Get("since_s")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad since_s"})
			return
		}
		if v > 0 {
			sinceMS = nowMS - v*1000
		}
	}
	untilMS := int64(0)
	if raw := strings.TrimSpace(q.Get("until_ms")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad until_ms"})
			return
		}
		untilMS = v
	} else if raw := strings.TrimSpace(q.Get("until_s")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad until_s"})
			return
		}
		if v > 0 {
			untilMS = v * 1000
		}
	}
	if sinceMS > 0 && untilMS > 0 && untilMS < sinceMS {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "until before since"})
		return
	}
	limit, _ := strconv.Atoi(strings.TrimSpace(q.Get("limit")))
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	st, missing, err := c.openCredsQueryStore(ctx)
	if err != nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if missing {
		writeJSON(w, map[string]any{"ok": true, "db_path": c.credsDBPath(), "missing_db": true, "count": 0, "events": []credevents.Event{}})
		return
	}
	defer st.Close()
	events, err := st.QueryEvents(ctx, credevents.EventQuery{
		SinceMS: sinceMS, UntilMS: untilMS, Decision: decision,
		Code: strings.TrimSpace(q.Get("code")), Entry: strings.TrimSpace(q.Get("entry")),
		Lane: strings.TrimSpace(q.Get("lane")), Repo: strings.TrimSpace(q.Get("repo")),
		Ref: strings.TrimSpace(q.Get("ref")), Trace: strings.TrimSpace(q.Get("trace")),
		Limit: limit,
	})
	if err != nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if events == nil {
		events = []credevents.Event{}
	}
	for i := range events {
		events[i].Detail = redactCredDetail(events[i].Detail)
	}
	writeJSON(w, map[string]any{"ok": true, "db_path": st.Path(), "missing_db": false, "count": len(events), "events": events})
}

// handleCredsAudit serves GET /api/creds/audit: unified denial distribution and
// renewal health from bridge.db (admin only; no credential values exist here).
func (c *Collector) handleCredsAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	if !c.requireAdminRole(w, r, "creds.audit", "") {
		return
	}
	nowMS := time.Now().UTC().UnixMilli()
	sinceMS := queryDurationMS(r, "since_s", 24*time.Hour, nowMS)
	windowMS := queryWindowMS(r, "window_s", time.Hour)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	st, missing, err := c.openCredsQueryStore(ctx)
	if err != nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if missing {
		writeJSON(w, credevents.Overview{
			OK: true, DBPath: c.credsDBPath(), GeneratedMS: nowMS, MissingDB: true,
			Denials:  credevents.EmptyDenialStats(sinceMS, 0),
			Renewals: credevents.RenewalHealth{NowMS: nowMS, WindowMS: windowMS, FailedRenewCodes: []credevents.Bucket{}},
		})
		return
	}
	defer st.Close()
	writeJSON(w, st.Overview(ctx, sinceMS, nowMS, windowMS))
}

// handleCredsDenials serves GET /api/creds/denials (denial distribution).
func (c *Collector) handleCredsDenials(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	if !c.requireAdminRole(w, r, "creds.denials", "") {
		return
	}
	nowMS := time.Now().UTC().UnixMilli()
	sinceMS := queryDurationMS(r, "since_s", 24*time.Hour, nowMS)
	limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
	q := r.URL.Query()
	var untilMS int64
	if raw := strings.TrimSpace(q.Get("until_ms")); raw != "" {
		v, perr := strconv.ParseInt(raw, 10, 64)
		if perr != nil || v < 0 {
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad until_ms"})
			return
		}
		untilMS = v
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	st, missing, err := c.openCredsQueryStore(ctx)
	if err != nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if missing {
		writeJSON(w, map[string]any{"ok": true, "db_path": c.credsDBPath(), "missing_db": true, "denials": credevents.EmptyDenialStats(sinceMS, untilMS)})
		return
	}
	defer st.Close()
	d, err := st.DenialStatsFor(ctx, credevents.DenialQuery{
		SinceMS: sinceMS, UntilMS: untilMS, RecentLimit: limit,
		Lane: strings.TrimSpace(q.Get("lane")), Repo: strings.TrimSpace(q.Get("repo")),
		Ref: strings.TrimSpace(q.Get("ref")), Entry: strings.TrimSpace(q.Get("entry")),
	})
	if err != nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	for i := range d.Recent {
		d.Recent[i].Detail = redactCredDetail(d.Recent[i].Detail)
	}
	writeJSON(w, map[string]any{"ok": true, "db_path": st.Path(), "missing_db": false, "denials": d})
}

// handleCredsRenewals serves GET /api/creds/renewals (renewal health).
func (c *Collector) handleCredsRenewals(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	if !c.requireAdminRole(w, r, "creds.renewals", "") {
		return
	}
	nowMS := time.Now().UTC().UnixMilli()
	windowMS := queryWindowMS(r, "window_s", time.Hour)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	st, missing, err := c.openCredsQueryStore(ctx)
	if err != nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if missing {
		writeJSON(w, map[string]any{"ok": true, "db_path": c.credsDBPath(), "missing_db": true, "renewals": credevents.RenewalHealth{NowMS: nowMS, WindowMS: windowMS, FailedRenewCodes: []credevents.Bucket{}}})
		return
	}
	defer st.Close()
	h, err := st.RenewalHealth(ctx, nowMS, windowMS)
	if err != nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "db_path": st.Path(), "missing_db": false, "renewals": h})
}

// redactCredDetail removes keystore HMAC fingerprint fields from audit detail
// before it crosses an HTTP route (no route may echo a value fingerprint).
func redactCredDetail(detail string) string {
	const marker = "fingerprint="
	if !strings.Contains(detail, marker) {
		return detail
	}
	var b strings.Builder
	rest := detail
	for {
		idx := strings.Index(rest, marker)
		if idx < 0 {
			b.WriteString(rest)
			break
		}
		b.WriteString(rest[:idx+len(marker)])
		b.WriteString("<redacted>")
		rest = rest[idx+len(marker):]
		if sp := strings.IndexAny(rest, " \t"); sp >= 0 {
			b.WriteString(rest[sp:])
			rest = ""
			break
		}
		rest = ""
	}
	return b.String()
}

func queryWindowMS(r *http.Request, key string, def time.Duration) int64 {
	q := r.URL.Query()
	if raw := strings.TrimSpace(q.Get(strings.TrimSuffix(key, "_s") + "_ms")); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v > 0 {
			return v
		}
	}
	if raw := strings.TrimSpace(q.Get(key)); raw != "" {
		if sec, err := strconv.ParseInt(raw, 10, 64); err == nil && sec > 0 {
			return sec * 1000
		}
	}
	return int64(def / time.Millisecond)
}

func queryDurationMS(r *http.Request, key string, def time.Duration, nowMS int64) int64 {
	q := r.URL.Query()
	if raw := strings.TrimSpace(q.Get(strings.TrimSuffix(key, "_s") + "_ms")); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v > 0 {
			return v
		}
	}
	if raw := strings.TrimSpace(q.Get(key)); raw != "" {
		if sec, err := strconv.ParseInt(raw, 10, 64); err == nil && sec > 0 {
			return nowMS - sec*1000
		}
	}
	return nowMS - int64(def/time.Millisecond)
}

func (c *Collector) credsViewList() credsView {
	v := credsView{OK: true, Enabled: c.credsEnabled(),
		Kinds:   []string{credbroker.KindGit, credbroker.KindAI, credbroker.KindAPI, credbroker.KeyKindSite},
		Entries: []credsEntryView{}}
	if !v.Enabled {
		return v
	}
	if c.credsUseBroker() {
		return c.credsBrokerViewList()
	}
	v.Store = c.credsStorePath()
	master, err := credbroker.LoadKeyMaster(c.cfg.CredsKeyFile)
	if err == nil {
		var entries []credbroker.KeyEntry
		entries, err = credbroker.ReadKeyEntries(v.Store, master)
		if errors.Is(err, os.ErrNotExist) {
			v.MissingStore = true
			return v
		}
		if err == nil {
			v.Entries = credsEntryViews(entries, time.Now())
		}
	}
	if err != nil {
		v.OK = false
		v.Error = err.Error()
	}
	return v
}

// credsRequest 是导入/更新/轮换的请求体。Secret 只在此结构体里存在，
// 写入后立即被丢弃，不出现在任何响应与日志里。
type credsRequest struct {
	Op              string   `json:"op"` // import|update|rotate|delete|probe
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

// handleCreds 是密钥库的管理面。
//
// GET  列表（仅 admin：条目名与策略本身是敏感信息）
// POST {"op":...} 导入/更新/轮换/删除/探测（仅 admin + X-Bridge-Dash）
func (c *Collector) handleCreds(w http.ResponseWriter, r *http.Request) {
	if !c.credsEnabled() {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "error": "密钥库未启用（需 -creds-broker-socket，或旧版 -creds-store 与 -creds-key-file）",
		})
		return
	}
	switch r.Method {
	case http.MethodGet:
		if !c.requireAdminRole(w, r, "creds.list", "") {
			return
		}
		writeJSON(w, c.credsViewList())
		return
	case http.MethodPost:
	default:
		writeJSONStatus(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只接受 GET / POST"})
		return
	}

	var req credsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	op := strings.ToLower(strings.TrimSpace(req.Op))
	action := "creds." + op
	if !c.requireAdmin(w, r, action, req.Name) {
		return
	}
	if c.credsUseBroker() {
		switch op {
		case "import", "update", "rotate", "delete", "probe":
		case "":
			c.audit(r, action, req.Name, false, "missing op")
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少 op"})
			return
		default:
			c.audit(r, action, req.Name, false, "unknown op")
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "未知 op"})
			return
		}
		c.handleCredsBroker(w, r, &req, op, principalName(r))
		return
	}
	if op == "probe" {
		// The probe needs the broker's admin socket to resolve the value and
		// call the upstream; the direct keystore mode has no such surface.
		c.audit(r, action, req.Name, false, "probe needs cred-broker")
		writeJSONStatus(w, http.StatusNotImplemented, map[string]any{
			"ok": false, "error": "probe 需 cred-broker（-creds-broker-socket）"})
		return
	}
	ks, err := c.openCreds()
	if err != nil {
		c.audit(r, action, req.Name, false, "keystore unavailable")
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	actor := principalName(r)
	switch op {
	case "import", "update", "rotate", "delete":
	case "":
		c.audit(r, action, req.Name, false, "missing op")
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少 op"})
		return
	default:
		c.audit(r, action, req.Name, false, "unknown op")
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "未知 op"})
		return
	}

	var entry *credbroker.KeyEntry
	switch op {
	case "delete":
		err = ks.Delete(actor, req.Name)
	case "rotate":
		entry, err = ks.Rotate(actor, req.Name, req.Secret)
	default:
		in := credbroker.KeyInput{
			Name: req.Name, Kind: req.Kind, Username: req.Username, Upstream: req.Upstream,
			Secret:          req.Secret,
			Policy:          credbroker.KeyPolicy{Ops: req.Ops, Repos: req.Repos, Refs: req.Refs, Hosts: req.Hosts, Models: req.Models},
			RotateAfterDays: req.RotateAfterDays,
		}
		if strings.TrimSpace(req.ExpiresAt) != "" {
			t, perr := parseDashExpiry(req.ExpiresAt)
			if perr != nil {
				err = perr
				break
			}
			in.ExpiresAt = t
		}
		entry, err = ks.Put(actor, in, op == "update")
	}
	// The request body is not needed past this point; the value lives only in
	// the keystore ciphertext from here on.
	req.Secret = ""
	if err != nil {
		c.audit(r, action, req.Name, false, "denied")
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if err := ks.Verify(req.Name); err != nil && op != "delete" {
		c.audit(r, action, req.Name, false, "verify failed")
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "条目写入后不可解密，已保留现场"})
		return
	}
	c.audit(r, action, req.Name, true, op)
	out := map[string]any{"ok": true, "op": op, "name": req.Name}
	if entry != nil {
		views := credsEntryViews([]credbroker.KeyEntry{*entry}, time.Now())
		if len(views) > 0 {
			out["entry"] = views[0]
		}
	}
	// Re-list so the UI gets the fresh metadata in the same round trip; it
	// never contains a value.
	out["entries"] = credsEntryViews(ks.List(), time.Now())
	writeJSON(w, out)
}

// requireAdminRole 只做角色校验（GET 无 CSRF 头），写操作仍走 requireAdmin。
func (c *Collector) requireAdminRole(w http.ResponseWriter, r *http.Request, action, target string) bool {
	if p := principalFrom(r); p == nil || !p.IsAdmin() {
		c.audit(r, action, target, false, "forbidden")
		writeJSONStatus(w, http.StatusForbidden, map[string]any{"ok": false, "error": "需要管理员权限"})
		return false
	}
	return true
}

func principalName(r *http.Request) string {
	if p := principalFrom(r); p != nil && p.User != "" {
		return p.User
	}
	return "admin"
}

// parseDashExpiry accepts RFC3339, a Go duration or Nd, matching the CLI.
func parseDashExpiry(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "never" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return time.Now().Add(d).UTC(), nil
	}
	if strings.HasSuffix(s, "d") {
		if n, err := strconv.Atoi(strings.TrimSuffix(s, "d")); err == nil && n > 0 {
			return time.Now().Add(time.Duration(n) * 24 * time.Hour).UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("expires_at 必须是 RFC3339、时长（72h）或 Nd")
}
