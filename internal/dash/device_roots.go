package dash

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/stickland1101/bridge/internal/executor"
)

// deviceRootsMaxBody 限制挂载编辑请求体大小：roots 是短路径列表。
const deviceRootsMaxBody = 64 << 10

// handleDeviceRoots 编辑已入网设备的挂载 roots（管理员）。
// POST /api/devices/roots {name, roots:[...]}：清洗/去重/危险根校验与
// 策略面共用 executor.NormalizeRoots；通过后写回策略文件（WritePolicyFile
// 自带备份与形状校验）并 Apply 同步 executors 状态，卡片随后刷新可见。
// 注意：这只改控制面策略；设备侧 serve 的 -roots 需设备重装/重启时
// 带上新值才真正生效，接口不向设备推送。
func (c *Collector) handleDeviceRoots(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Name  string   `json:"name"`
		Roots []string `json:"roots"`
	}
	if err := decodeJSONBody(w, r, &req, deviceRootsMaxBody); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name := trimName(req.Name)
	if name == "" || !executorNameOK(name) {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "设备名非法"})
		return
	}
	if !c.requireAdmin(w, r, "device.roots.update", name) {
		return
	}
	// 与兑换建策略共用一把锁：同一设备不会并发写策略文件。
	c.provisionMu.Lock()
	defer c.provisionMu.Unlock()

	dir := c.policyDir()
	pol, err := executor.Load(filepath.Join(dir, name+".json"))
	if err != nil {
		c.audit(r, "device.roots.update", name, false, "policy not found")
		writeJSONStatus(w, http.StatusNotFound, map[string]any{"ok": false, "error": "设备不存在或没有策略文件"})
		return
	}
	// 路径形式与 enroll 生成时同口径：windows 设备只收盘符/UNC，
	// 其它设备只收 POSIX 绝对路径，避免给 Windows 设备写 /work 这类死值。
	for _, root := range req.Roots {
		root = strings.TrimSpace(root)
		if pol.Bootstrap.Profile == executor.BootstrapWindows {
			if !isWindowsRootForm(root) {
				c.audit(r, "device.roots.update", name, false, "root form mismatch")
				writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": fmt.Sprintf("root %q 非法（windows 设备只接受 C:\\... 或 \\\\server\\share 形式的绝对路径）", root)})
				return
			}
		} else if isWindowsRootForm(root) {
			c.audit(r, "device.roots.update", name, false, "root form mismatch")
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": fmt.Sprintf("root %q 非法（必须是 POSIX 绝对路径）", root)})
			return
		}
	}
	roots, err := executor.NormalizeRoots(req.Roots)
	if err != nil {
		c.audit(r, "device.roots.update", name, false, err.Error())
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if len(roots) == 0 {
		c.audit(r, "device.roots.update", name, false, "roots empty")
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "roots 不能为空"})
		return
	}
	previous := append([]string(nil), pol.Roots...)
	pol.Roots = roots
	if err := executor.WritePolicyFile(dir, pol); err != nil {
		c.audit(r, "device.roots.update", name, false, err.Error())
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if _, err := executor.Apply([]executor.Policy{pol}, c.executorOptions()); err != nil {
		c.audit(r, "device.roots.update", name, false, err.Error())
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "同步后端配置失败"})
		return
	}
	c.audit(r, "device.roots.update", name, true, fmt.Sprintf("roots=%s", strings.Join(roots, ",")))
	writeJSON(w, map[string]any{
		"ok": true, "name": name, "roots": roots, "previous_roots": previous,
	})
}

// isWindowsRootForm 判断是否 Windows 绝对路径形式（盘符或 UNC）。
func isWindowsRootForm(p string) bool {
	if len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		c := p[0]
		return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
	}
	return strings.HasPrefix(p, `\\`)
}
