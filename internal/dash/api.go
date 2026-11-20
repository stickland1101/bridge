package dash

// 管理/日志相关的 HTTP 处理。所有写接口要求 X-Bridge-Dash 头（CSRF）
// 与 admin 角色，并记审计。

import (
	"encoding/json"
	"net/http"
	"strconv"
)

// handleSessions 返回会话生命周期视图（最近 N 个），只读、任何登录用户可见。
func (c *Collector) handleSessions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "只接受 GET", http.StatusMethodNotAllowed)
		return
	}
	n := 100
	if s := r.URL.Query().Get("n"); s != "" {
		if v, err := strconv.Atoi(s); err == nil && v > 0 {
			n = v
		}
	}
	snap := c.Snapshot()
	sessions := snap.Sessions
	if len(sessions) > n {
		sessions = sessions[:n]
	}
	writeJSON(w, map[string]any{
		"ok":       true,
		"enabled":  c.cfg.SessionEventsPath != "",
		"sessions": sessions,
		"err":      snap.EventsErr,
	})
}

// handleFailures 返回失败事件列表（最近 N 条），按时间倒序。
func (c *Collector) handleFailures(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "只接受 GET", http.StatusMethodNotAllowed)
		return
	}
	n := 100
	if s := r.URL.Query().Get("n"); s != "" {
		if v, err := strconv.Atoi(s); err == nil && v > 0 {
			n = v
		}
	}
	snap := c.Snapshot()
	fails := snap.Failures
	if len(fails) > n {
		fails = fails[:n]
	}
	writeJSON(w, map[string]any{
		"ok":       true,
		"enabled":  c.cfg.SessionEventsPath != "",
		"failures": fails,
		"err":      snap.EventsErr,
	})
}

// handleLogs 查日志尾部：?source=shim&lines=200
func (c *Collector) handleLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "只接受 GET", http.StatusMethodNotAllowed)
		return
	}
	if c.cfg.LogStore == nil {
		writeJSON(w, map[string]any{"ok": false, "error": "日志功能未启用"})
		return
	}
	src := r.URL.Query().Get("source")
	lines := 200
	if s := r.URL.Query().Get("lines"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			lines = n
		}
	}
	body, err := c.cfg.LogStore.Read(src, lines)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "source": src, "lines": body})
}

// handleLogSources 列出/管理日志源。
func (c *Collector) handleLogSources(w http.ResponseWriter, r *http.Request) {
	if c.cfg.LogStore == nil {
		writeJSON(w, map[string]any{"ok": false, "error": "日志功能未启用"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, map[string]any{"ok": true, "sources": c.cfg.LogStore.List()})
	case http.MethodPost:
		if !c.requireAdmin(w, r, "logs.source", "") {
			return
		}
		var req struct {
			Op   string `json:"op"` // add | remove
			Name string `json:"name"`
			Path string `json:"path"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "请求体非法"})
			return
		}
		var err error
		switch req.Op {
		case "add":
			err = c.cfg.LogStore.Add(req.Name, req.Path)
		case "remove":
			err = c.cfg.LogStore.Remove(req.Name)
		default:
			err = strconv.ErrSyntax // 复用一个错误占位
		}
		if err != nil {
			c.audit(r, "logs.source", req.Name, false, err.Error())
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		c.audit(r, "logs.source", req.Op+":"+req.Name, true, "")
		writeJSON(w, map[string]any{"ok": true, "sources": c.cfg.LogStore.List()})
	default:
		http.Error(w, "只接受 GET/POST", http.StatusMethodNotAllowed)
	}
}

// handleAdminUsers 列出/管理管理员账号（仅 admin）。
func (c *Collector) handleAdminUsers(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		p := principalFrom(r)
		if !p.IsAdmin() {
			writeJSONStatus(w, http.StatusForbidden, map[string]any{"ok": false, "error": "需要管理员权限"})
			return
		}
		if c.cfg.AdminStore == nil {
			writeJSON(w, map[string]any{"ok": true, "enabled": false, "users": []any{}})
			return
		}
		writeJSON(w, map[string]any{
			"ok": true, "enabled": c.cfg.AdminStore.Enabled(),
			"users": c.cfg.AdminStore.ListUsers(),
		})
		return
	}
	if r.Method == http.MethodPost {
		if !c.requireAdmin(w, r, "admin.users", "") {
			return
		}
		if c.cfg.AdminStore == nil || !c.cfg.AdminStore.Enabled() {
			writeJSON(w, map[string]any{"ok": false, "error": "未启用账号文件(-admin-file)"})
			return
		}
		var req struct {
			Op   string `json:"op"` // add | del | passwd | role
			User string `json:"user"`
			Pass string `json:"pass"`
			Role string `json:"role"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "请求体非法"})
			return
		}
		var err error
		switch req.Op {
		case "add", "passwd":
			err = c.cfg.AdminStore.UpsertUser(req.User, req.Pass, req.Role)
		case "del":
			err = c.cfg.AdminStore.DelUser(req.User)
		case "role":
			err = c.cfg.AdminStore.SetRole(req.User, req.Role)
		default:
			err = strconv.ErrSyntax
		}
		if err != nil {
			c.audit(r, "admin.users", req.Op+":"+req.User, false, err.Error())
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		c.audit(r, "admin.users", req.Op+":"+req.User, true, "")
		writeJSON(w, map[string]any{"ok": true, "users": c.cfg.AdminStore.ListUsers()})
		return
	}
	http.Error(w, "只接受 GET/POST", http.StatusMethodNotAllowed)
}

// handleAdminAudit 查审计日志（仅 admin）。
func (c *Collector) handleAdminAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "只接受 GET", http.StatusMethodNotAllowed)
		return
	}
	p := principalFrom(r)
	if !p.IsAdmin() {
		writeJSONStatus(w, http.StatusForbidden, map[string]any{"ok": false, "error": "需要管理员权限"})
		return
	}
	n := 50
	if s := r.URL.Query().Get("n"); s != "" {
		if v, err := strconv.Atoi(s); err == nil && v > 0 {
			n = v
		}
	}
	var entries []AuditEntry
	if c.cfg.AdminStore != nil {
		entries = c.cfg.AdminStore.RecentAudit(n)
	}
	if entries == nil {
		entries = []AuditEntry{}
	}
	writeJSON(w, map[string]any{"ok": true, "entries": entries})
}
