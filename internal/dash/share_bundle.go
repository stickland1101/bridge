package dash

// 会话分享导出（share-bundle）：把一条会话生命周期记录打包为单个 JSON
// 文件供下载，并提供 /api/share/<id> 元数据端点供前端分享页预览。
//
// 契约（与前端 page.go 的全宽分享页对齐）：
//   - GET /api/sessions/<id>/share-bundle
//     下载 bundle。响应头带 Content-Disposition: attachment 与
//     Cache-Control: no-store；文件名由 shareBundleFilename 生成。
//   - GET /api/share/<id>
//     返回分享元数据（文件名、下载路径、会话摘要），不产生新存储。
//
// 鉴权不在本文件重复实现：两个端点都挂在 Collector.Handler 的 mux 上，
// 与其它 /api/* 一样走 proxyAuth / authMiddleware / singleAuth 链，
// 无凭据或凭据错误由外层返回 401（见 dash.go Handler）。分享链接不是
// 公开链接，拿到 bundle 仍需要 dash 登录。
//
// 错误契约沿用现有 dash 口径（writeJSONStatus + {ok:false,error}），
// 错误文案为静态字符串（不回显请求 id 与内部错误细节）：
//   - 会话功能未启用（SessionEventsPath 为空）：500
//   - 会话不存在：404
//   - 方法不符：405（http.Error 纯文本，与 handleSessions 一致）

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	sessionlog "github.com/stickland1101/bridge/internal/session"
)

const shareBundleVersion = 1

const shareBundleContentType = "application/json; charset=utf-8"

// shareBundleFilename 把任意会话 ID 清洗成安全的下载文件名：
// 只保留 [A-Za-z0-9._-]，其余字符一律替换为 '-'，结果为空回退 "session"，截断防超长。
func shareBundleFilename(id string) string {
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	name := strings.Trim(b.String(), ".-")
	if name == "" {
		name = "session"
	}
	const maxLen = 80
	if len(name) > maxLen {
		name = strings.TrimRight(name[:maxLen], ".-")
		if name == "" {
			name = "session"
		}
	}
	return "share-bundle-" + name + ".json"
}

// shareBundleSessionID 提取 /api/sessions/<id>/share-bundle 的 <id>（支持反代前缀）。
func shareBundleSessionID(p string) (string, bool) {
	const marker = "/api/sessions/"
	i := strings.LastIndex(p, marker)
	if i < 0 {
		return "", false
	}
	rest := p[i+len(marker):]
	const suffix = "/share-bundle"
	if !strings.HasSuffix(rest, suffix) {
		return "", false
	}
	id := strings.TrimSuffix(rest, suffix)
	if id == "" {
		return "", false
	}
	return id, true
}

// shareSessionID 提取 /api/share/<id> 的 <id>（支持反代前缀）。
func shareSessionID(p string) (string, bool) {
	const marker = "/api/share/"
	i := strings.LastIndex(p, marker)
	if i < 0 {
		return "", false
	}
	id := p[i+len(marker):]
	if id == "" {
		return "", false
	}
	return id, true
}

func (c *Collector) findSession(id string) (sessionlog.Session, bool) {
	for _, s := range c.Snapshot().Sessions {
		if s.ID == id {
			return s, true
		}
	}
	return sessionlog.Session{}, false
}

// lookupShareSession 共用错误口径：未启用 500，不存在 404。
func (c *Collector) lookupShareSession(w http.ResponseWriter, id string) (sessionlog.Session, bool) {
	if c.cfg.SessionEventsPath == "" {
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "会话功能未启用"})
		return sessionlog.Session{}, false
	}
	// 错误体只回静态文案、不回显请求方给的 id：避免把任意输入（长度/字符）
	// 原样反射给前端与日志，也与缺 id 分支的口径一致。前端只读 ok/error。
	if id == "" || strings.Contains(id, "/") {
		writeJSONStatus(w, http.StatusNotFound, map[string]any{"ok": false, "error": "session not found"})
		return sessionlog.Session{}, false
	}
	s, ok := c.findSession(id)
	if !ok {
		writeJSONStatus(w, http.StatusNotFound, map[string]any{"ok": false, "error": "session not found"})
		return sessionlog.Session{}, false
	}
	return s, true
}

type shareBundle struct {
	OK         bool               `json:"ok"`
	Kind       string             `json:"kind"`
	Version    int                `json:"version"`
	ExportedAt int64              `json:"exported_at"`
	Session    sessionlog.Session `json:"session"`
	Events     []sessionlog.Event `json:"events"`
}

// handleShareBundle 处理 GET /api/sessions/<id>/share-bundle（下载）。
func (c *Collector) handleShareBundle(w http.ResponseWriter, r *http.Request, p string) {
	if r.Method != http.MethodGet {
		http.Error(w, "只接受 GET", http.StatusMethodNotAllowed)
		return
	}
	id, ok := shareBundleSessionID(p)
	if !ok {
		writeJSONStatus(w, http.StatusNotFound, map[string]any{"ok": false, "error": "session not found"})
		return
	}
	s, ok := c.lookupShareSession(w, id)
	if !ok {
		return
	}
	events := s.Events
	if events == nil {
		events = []sessionlog.Event{}
	}
	body, err := json.Marshal(shareBundle{
		OK: true, Kind: "share-bundle", Version: shareBundleVersion,
		ExportedAt: time.Now().Unix(), Session: s, Events: events,
	})
	if err != nil {
		// 编码失败只回静态 500 文案，不把内部错误细节反射给客户端。
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "share bundle encode failed"})
		return
	}
	w.Header().Set("Content-Type", shareBundleContentType)
	w.Header().Set("Content-Disposition", "attachment; filename=\""+shareBundleFilename(s.ID)+"\"")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(body)
}

// handleShare 处理 GET /api/share/<id>（元数据）。bundle_url 用相对路径以兼容反代前缀。
func (c *Collector) handleShare(w http.ResponseWriter, r *http.Request, p string) {
	if r.Method != http.MethodGet {
		http.Error(w, "只接受 GET", http.StatusMethodNotAllowed)
		return
	}
	id, ok := shareSessionID(p)
	if !ok {
		writeJSONStatus(w, http.StatusNotFound, map[string]any{"ok": false, "error": "share not found"})
		return
	}
	s, ok := c.lookupShareSession(w, id)
	if !ok {
		return
	}
	writeJSON(w, map[string]any{
		"ok": true,
		"share": map[string]any{
			"session_id":   s.ID,
			"filename":     shareBundleFilename(s.ID),
			"bundle_url":   "api/sessions/" + url.PathEscape(s.ID) + "/share-bundle",
			"content_type": shareBundleContentType,
			"session": map[string]any{
				"id": s.ID, "state": s.State, "backend": s.Backend, "cwd": s.Cwd,
				"start": s.Start, "end": s.End, "events": len(s.Events),
			},
		},
	})
}
