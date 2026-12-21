package dash

// Agents 视图：一张表列全部已知 agent，操作用意向队列（agent-ops.jsonl）。
//
// 交互模型（§六）：面板不直接调 codeg API，也不跑 reconcile/apply 循环。
//   - 读：manifest（期望态）+ 状态文件（reconcile/status 写回的注册/冒烟态）+ 本地安装态。
//   - 写：把操作（create/load/unload/purge/resident）追加进 agent-ops.jsonl，
//     通用层的 `bridge agent reconcile` 消费执行并写回状态。面板只写队文件。
// 写操作仅 admin 角色（复用 dash 现有 admin/viewer 与审计）。

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/stickland1101/bridge/internal/agents"
)

// AgentsView 是 /api/agents 的返回体。
type AgentsView struct {
	OK      bool              `json:"ok"`
	Enabled bool              `json:"enabled"`
	Rows    []agents.AgentRow `json:"rows"`
	Ops     []agents.Op       `json:"ops"`
	Paths   map[string]string `json:"paths"`
	Error   string            `json:"error,omitempty"`
}

// agentsPaths 返回 manifest / ops / status 的生效路径。
func (c *Collector) agentsPaths() (manifest, ops, status string) {
	manifest = c.cfg.AgentsManifestPath
	if manifest == "" {
		manifest = agents.DefaultManifestPath()
	}
	ops = c.cfg.AgentOpsPath
	if ops == "" {
		ops = agents.DefaultOpsPath()
	}
	status = c.cfg.AgentStatusPath
	if status == "" {
		status = agents.DefaultStatusPath()
	}
	return
}

// agentsEnabled 表示是否配置了 Agents 视图（任一相关路径/开关）。
func (c *Collector) agentsEnabled() bool {
	return c.cfg.AgentsManifestPath != "" || c.cfg.AgentOpsPath != "" || c.cfg.AgentsOn
}

// agentsView 汇总 Agents 表格数据。
func (c *Collector) agentsView() AgentsView {
	manifestPath, opsPath, statusPath := c.agentsPaths()
	v := AgentsView{
		OK:      c.agentsEnabled(),
		Enabled: c.agentsEnabled(),
		Rows:    []agents.AgentRow{},
		Ops:     []agents.Op{},
		Paths: map[string]string{
			"manifest": manifestPath,
			"ops":      opsPath,
			"status":   statusPath,
		},
	}
	if !c.agentsEnabled() {
		return v
	}
	var errs []string
	mf, err := agents.LoadManifest(manifestPath)
	if err != nil {
		errs = append(errs, "manifest: "+err.Error())
		mf = &agents.Manifest{Agents: []agents.ManifestAgent{}}
	}
	st, err := agents.LoadStatusFile(statusPath)
	if err != nil {
		errs = append(errs, "status: "+err.Error())
		st = &agents.AgentStatusFile{}
	}
	v.Rows = agents.BuildRows(mf, st)
	if ops, err := agents.ReadOps(opsPath, 50); err == nil {
		v.Ops = ops
	} else {
		errs = append(errs, "ops: "+err.Error())
	}
	if len(errs) > 0 {
		v.Error = strings.Join(errs, "; ")
	}
	return v
}

// handleAgents 读 Agents 视图，或把一条操作写入意向队列。
//
// GET  只读，任何登录用户可见。
// POST 要求 admin + X-Bridge-Dash 头（requireAdmin，含审计）。
//
// POST 体：{"kind":"create|load|unload|purge|resident","registry_id":"...","args":{...}}
// 面板只追加队列，不执行；消费由通用层 reconcile 负责。
func (c *Collector) handleAgents(w http.ResponseWriter, r *http.Request) {
	if !c.agentsEnabled() {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "error": "未启用 Agents 视图（需 -agents）",
		})
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, c.agentsView())
		return
	case http.MethodPost:
	default:
		writeJSONStatus(w, http.StatusMethodNotAllowed, map[string]any{
			"ok": false, "error": "只接受 GET / POST",
		})
		return
	}
	if !c.requireAdmin(w, r, "agents", "") {
		return
	}

	var req struct {
		Kind       string         `json:"kind"`
		RegistryID string         `json:"registry_id"`
		Args       map[string]any `json:"args"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
		return
	}
	kind := agents.OpKind(strings.TrimSpace(req.Kind))
	if !agents.ValidOpKind(kind) {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{
			"ok": false, "error": "kind 只能是 create/load/unload/purge/resident",
		})
		return
	}
	rid := strings.TrimSpace(req.RegistryID)
	if rid == "" {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少 registry_id"})
		return
	}
	// 只有存在驱动或已在 manifest 里的 agent 才允许入队，避免把拼错的名字写进队列。
	manifestPath, opsPath, _ := c.agentsPaths()
	if _, hasDriver := agents.Get(rid); !hasDriver {
		if mf, err := agents.LoadManifest(manifestPath); err == nil {
			if _, inManifest := mf.Get(rid); !inManifest {
				writeJSONStatus(w, http.StatusBadRequest, map[string]any{
					"ok": false, "error": "未知 agent " + rid,
				})
				return
			}
		}
	}
	// resident 操作要求 args.resident 为 bool。
	if kind == agents.OpResident {
		if _, ok := req.Args["resident"].(bool); !ok {
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{
				"ok": false, "error": "resident 操作需要 args.resident=true/false",
			})
			return
		}
	}

	p := principalFrom(r)
	actor := "anonymous"
	if p != nil {
		actor = p.User
	}
	op, err := agents.AppendOp(opsPath, agents.Op{
		Kind:       kind,
		RegistryID: rid,
		Actor:      actor,
		Args:       req.Args,
	})
	if err != nil {
		c.audit(r, "agents", rid, false, err.Error())
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	c.audit(r, "agents", string(kind)+":"+rid, true, "queued "+op.ID)
	writeJSON(w, c.agentsView())
}
