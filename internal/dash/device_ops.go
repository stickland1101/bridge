package dash

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/executor"
	"github.com/stickland1101/bridge/internal/sched"
)

// DeviceOp 是面板上的设备删除任务状态。删除是异步的：排空/等待归零不能
// 把一个 HTTP 请求挂住几分钟。UI 通过快照里的 device_op 显示进度。
type DeviceOp struct {
	Name      string `json:"name"`
	State     string `json:"state"` // draining|needs_force|deleting|deleted|failed
	Since     int64  `json:"since"`
	Updated   int64  `json:"updated"`
	Remaining int64  `json:"remaining,omitempty"`
	Forced    bool   `json:"forced,omitempty"`
	Error     string `json:"error,omitempty"`
}

func trimName(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func (c *Collector) getDeviceOp(name string) (DeviceOp, bool) {
	c.deviceMu.Lock()
	defer c.deviceMu.Unlock()
	op, ok := c.deviceOps[name]
	return op, ok
}

func (c *Collector) setDeviceOp(op DeviceOp) {
	op.Updated = time.Now().Unix()
	c.deviceMu.Lock()
	c.deviceOps[op.Name] = op
	c.deviceMu.Unlock()
}

func (c *Collector) clearDeviceOp(name string) {
	c.deviceMu.Lock()
	delete(c.deviceOps, name)
	c.deviceMu.Unlock()
}

func (c *Collector) deviceOpSnapshot() map[string]DeviceOp {
	c.deviceMu.Lock()
	defer c.deviceMu.Unlock()
	out := make(map[string]DeviceOp, len(c.deviceOps))
	for k, v := range c.deviceOps {
		out[k] = v
	}
	return out
}

// handleDeviceHidden 切换“只隐藏不注销”（管理员）。
func (c *Collector) handleDeviceHidden(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if c.deviceState == nil || c.deviceState.path == "" {
		writeJSONStatus(w, http.StatusNotFound, map[string]any{"ok": false, "error": "设备状态存储未启用"})
		return
	}
	var req struct {
		Name   string `json:"name"`
		Hidden bool   `json:"hidden"`
	}
	if err := decodeJSONBody(w, r, &req, deviceEnrollMaxBody); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name := trimName(req.Name)
	if name == "" || !executorNameOK(name) {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "设备名非法"})
		return
	}
	if !c.requireAdmin(w, r, "device.hidden", name) {
		return
	}
	if err := c.deviceState.setHidden(name, req.Hidden); err != nil {
		c.audit(r, "device.hidden", name, false, err.Error())
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存隐藏状态失败"})
		return
	}
	c.audit(r, "device.hidden", name, true, fmt.Sprintf("hidden=%v", req.Hidden))
	writeJSON(w, map[string]any{"ok": true, "name": name, "hidden": req.Hidden})
}

// handleDeviceDelete 启动异步删除：排空 → 等待会话归零（超时转 needs_force，
// 需第二次确认）→ 删策略 → 注销 backends/executors → 吊销 token。
func (c *Collector) handleDeviceDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Name  string `json:"name"`
		Force bool   `json:"force"`
	}
	if err := decodeJSONBody(w, r, &req, deviceEnrollMaxBody); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name := trimName(req.Name)
	if name == "" || !executorNameOK(name) {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "设备名非法"})
		return
	}
	if !c.requireAdmin(w, r, "device.delete", name) {
		return
	}
	polDir := c.policyDir()
	p, err := executor.Load(filepath.Join(polDir, name+".json"))
	if err != nil {
		c.audit(r, "device.delete", name, false, "policy not found")
		writeJSONStatus(w, http.StatusNotFound, map[string]any{"ok": false, "error": "设备不存在或没有策略文件"})
		return
	}
	if p.IsLeasedRuntime() {
		c.audit(r, "device.delete", name, false, "leased runtime")
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "租约设备不提供删除；请走租约生命周期"})
		return
	}
	if op, ok := c.getDeviceOp(name); ok {
		switch op.State {
		case "draining", "deleting":
			writeJSONStatus(w, http.StatusConflict, map[string]any{"ok": false, "error": "该设备已在删除流程中", "state": op.State})
			return
		case "needs_force":
			if !req.Force {
				writeJSONStatus(w, http.StatusConflict, map[string]any{"ok": false, "error": "仍有会话在跑，需要确认强制删除", "state": op.State, "remaining": op.Remaining})
				return
			}
		case "failed":
			// 上次中途失败：策略文件仍在（删策略放最后），允许直接重试。
		default:
			if !req.Force {
				writeJSONStatus(w, http.StatusConflict, map[string]any{"ok": false, "error": "该设备已有删除任务", "state": op.State})
				return
			}
		}
	}
	actor := principalName(r)
	remote := r.RemoteAddr
	op := DeviceOp{Name: name, State: "draining", Since: time.Now().Unix(), Forced: req.Force}
	c.setDeviceOp(op)
	c.audit(r, "device.delete", name, true, fmt.Sprintf("started force=%v", req.Force))
	go c.runDeviceDelete(p, polDir, req.Force, actor, remote)
	writeJSONStatus(w, http.StatusAccepted, map[string]any{"ok": true, "name": name, "state": op.State})
}

func (c *Collector) runDeviceDelete(p executor.Policy, polDir string, force bool, actor, remote string) {
	fail := func(err error) {
		c.setDeviceOp(DeviceOp{Name: p.Name, State: "failed", Since: time.Now().Unix(), Forced: force, Error: err.Error()})
		c.auditRemote(actor, remote, "device.delete", p.Name, false, err.Error())
	}

	// 排空：停新会话。租约设备已在入口拒绝，这里只处理常驻。
	mgr := c.deviceSchedManager()
	if !force {
		if err := mgr.ColabDrain(p.Name, c.deleteDrainTimeout(), "dash-delete"); err != nil {
			// 排空失败不阻断摘除（与 CLI offboard 一致），但记在任务状态里。
			c.setDeviceOp(DeviceOp{Name: p.Name, State: "draining", Since: time.Now().Unix(), Forced: force, Error: "drain: " + err.Error()})
		}
		remaining, _ := executor.WaitSessions(context.Background(), p.EffectiveBackendURL(), c.deleteWaitTimeout(), 500*time.Millisecond)
		if remaining > 0 {
			c.setDeviceOp(DeviceOp{Name: p.Name, State: "needs_force", Since: time.Now().Unix(), Forced: false,
				Remaining: remaining, Error: fmt.Sprintf("仍有 %d 个会话在跑；确认后可强制删除", remaining)})
			c.auditRemote(actor, remote, "device.delete", p.Name, false, fmt.Sprintf("needs force: %d sessions", remaining))
			return
		}
	}
	c.setDeviceOp(DeviceOp{Name: p.Name, State: "deleting", Since: time.Now().Unix(), Forced: force})

	// 顺序刻意让策略文件最后删：它是重试的锚点。中途失败时策略仍在，
	// 管理员再次删除即可幂等清理，而不是留下删不掉的 token/状态。
	if _, err := executor.DeregisterBackend(p.Name, c.executorOptions()); err != nil {
		fail(fmt.Errorf("注销后端失败: %w", err))
		return
	}
	if p.TokenFile != "" {
		if err := os.Remove(p.TokenFile); err != nil && !os.IsNotExist(err) {
			fail(fmt.Errorf("吊销 token 失败: %w", err))
			return
		}
	}
	if err := os.Remove(filepath.Join(polDir, p.Name+".json")); err != nil && !os.IsNotExist(err) {
		fail(fmt.Errorf("删策略失败: %w", err))
		return
	}
	// 不 disable relay group：注册组通常与其它常驻设备共用（默认 18880），
	// 停组会把无关设备一起掐断。策略删除后 relay 热加载会自动摘掉本后端。
	_ = mgr.ColabResume(p.Name)
	c.deviceState.forget(p.Name)
	c.setDeviceOp(DeviceOp{Name: p.Name, State: "deleted", Since: time.Now().Unix(), Forced: force})
	c.auditRemote(actor, remote, "device.delete", p.Name, true, "deleted (policy/backends/token removed; relay group kept)")
}

func (c *Collector) deviceSchedManager() *sched.Manager {
	pol, err := sched.LoadPolicy(c.cfg.SchedPolicyPath)
	if err != nil {
		pol = sched.DefaultPolicy()
	}
	mgr := sched.NewManager(pol, sched.OpenStore(c.cfg.LeasesPath))
	// 面板可能用 -colab-control/-colab-health 指向非默认路径；resident 排空
	// 开关就存在 colab-control 里，必须按本进程配置读取，不能用默认路径。
	mgr.Colab = sched.LoadColabRuntimeStateFrom(c.cfg.LeasesPath, c.cfg.ColabControlPath, c.cfg.ColabHealthPath)
	return mgr
}

func (c *Collector) deleteDrainTimeout() time.Duration {
	if c.cfg.DeleteDrainTimeout > 0 {
		return c.cfg.DeleteDrainTimeout
	}
	return 30 * time.Second
}

func (c *Collector) deleteWaitTimeout() time.Duration {
	if c.cfg.DeleteWaitTimeout > 0 {
		return c.cfg.DeleteWaitTimeout
	}
	return 15 * time.Second
}

func (c *Collector) auditRemote(actor, remote, action, target string, ok bool, reason string) {
	if c.cfg.AdminStore == nil {
		return
	}
	var p *Principal
	if actor != "" {
		p = &Principal{User: actor, Role: RoleAdmin}
	}
	c.cfg.AdminStore.Audit(p, action, target, ok, reason, remote)
}

func executorNameOK(name string) bool {
	if name == "" || len(name) > 32 {
		return false
	}
	for i, r := range name {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			if i == 0 && (r == '-' || r == '_') {
				return false
			}
			continue
		}
		return false
	}
	return true
}
