package dash

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/stickland1101/bridge/internal/placement"
	"github.com/stickland1101/bridge/internal/telemetry"
)

// placementPin 是面板展示/回传的一条放置规则。
type placementPin struct {
	Key       string `json:"key"`
	Backend   string `json:"backend"`
	UpdatedAt int64  `json:"updated_at"`
	Note      string `json:"note,omitempty"`
}

type placementBackend struct {
	Name  string `json:"name"`
	Local bool   `json:"local"`
	// Telemetry is the same read-only projection exposed on dash cards. It is
	// reserved for display/placement UI only and never alters placement rules.
	Telemetry *telemetry.View `json:"telemetry,omitempty"`
}

type placementView struct {
	OK       bool               `json:"ok"`
	Enabled  bool               `json:"enabled"`
	Backends []placementBackend `json:"backends"`
	Pins     []placementPin     `json:"pins"`
	Error    string             `json:"error,omitempty"`
}

func (c *Collector) placementView() placementView {
	st := c.cfg.Placement
	v := placementView{OK: true, Enabled: st != nil, Backends: []placementBackend{}, Pins: []placementPin{}}
	cardTelemetry := map[string]*telemetry.View{}
	for _, card := range c.Snapshot().Backends {
		if card.Telemetry != nil {
			cp := *card.Telemetry
			cardTelemetry[card.Name] = &cp
		}
	}
	for _, b := range c.rt.Config().Backends {
		pb := placementBackend{Name: b.Name, Local: b.Local}
		if tv := cardTelemetry[b.Name]; tv != nil {
			pb.Telemetry = tv
		}
		v.Backends = append(v.Backends, pb)
	}
	if st == nil {
		return v
	}
	_ = st.Reload()
	for _, p := range st.List() {
		v.Pins = append(v.Pins, placementPin{Key: p.Key, Backend: p.Backend, UpdatedAt: p.UpdatedAt, Note: p.Note})
	}
	return v
}

// handlePlacement 读写会话放置规则。
//
// 写操作的门禁与"日志源"一致：必须有 X-Bridge-Dash（CSRF 令牌）；
// 启用账号文件时还要求管理员。未启用认证的回环部署与 kill 一样，凭本机访问即可。
func (c *Collector) handlePlacement(w http.ResponseWriter, r *http.Request) {
	st := c.cfg.Placement
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, c.placementView())
		return
	case http.MethodPost:
	default:
		writeJSONStatus(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只接受 GET / POST"})
		return
	}
	if st == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "未配置放置规则文件"})
		return
	}
	if r.Header.Get("X-Bridge-Dash") != "1" {
		http.Error(w, "缺少 X-Bridge-Dash 头", http.StatusForbidden)
		return
	}
	if as := c.cfg.AdminStore; as != nil && as.Enabled() {
		if !c.requireAdmin(w, r, "placement", "") {
			return
		}
	}

	var req struct {
		Op      string `json:"op"` // set | del
		Key     string `json:"key"`
		Backend string `json:"backend"`
		Note    string `json:"note"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
		return
	}
	var err error
	switch req.Op {
	case "set":
		if !c.knownBackend(req.Backend) {
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false,
				"error": "未知后端 " + req.Backend + "（可用：" + c.backendNames() + "）"})
			return
		}
		if !strings.HasPrefix(req.Key, "sid:") && !strings.HasPrefix(req.Key, "cwd:") {
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false,
				"error": "会话键格式应为 sid:<id> 或 cwd:<path>"})
			return
		}
		err = st.Set(req.Key, req.Backend, req.Note)
	case "del":
		err = st.Delete(req.Key)
	default:
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "op 只能是 set/del"})
		return
	}
	if err != nil {
		c.audit(r, "placement", req.Key, false, err.Error())
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	c.audit(r, "placement", req.Key+"→"+req.Backend, true, req.Op)
	writeJSON(w, c.placementView())
}

func (c *Collector) knownBackend(name string) bool {
	if name == placement.BackendLocal {
		return true
	}
	for _, b := range c.rt.Config().Backends {
		if b.Name == name {
			return true
		}
	}
	return false
}

func (c *Collector) backendNames() string {
	names := []string{placement.BackendLocal}
	for _, b := range c.rt.Config().Backends {
		if !b.Local {
			names = append(names, b.Name)
		}
	}
	return strings.Join(names, ", ")
}
