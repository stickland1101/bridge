package dash

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

// killReq 是面板 POST /api/kill 的请求体。
type killReq struct {
	Backend string `json:"backend"`
	PID     int    `json:"pid"`
	Signal  string `json:"signal"`
}

// 只放行"正常关停"语义的信号。
// 不给 SEGV/ABRT 之类：那是调试手段，出现在运维面板上只会造成误杀和误报崩溃。
var dashSignals = map[string]syscall.Signal{
	"TERM": syscall.SIGTERM,
	"KILL": syscall.SIGKILL,
	"INT":  syscall.SIGINT,
}

// handleKill 终止某个后端上的进程。这是面板唯一的写操作。
//
// 三道闸门，缺一不可：
//  1. 必须带 X-Bridge-Dash 头 —— 跨站表单发不出自定义头，等于 CSRF 令牌；
//  2. basic auth（若启用）—— 由外层中间件负责；
//  3. 目标后端必须存在于配置里，pid 必须 > 1 且不是面板自己。
//
// 权限模型与现有的 `bridge exec` 一致：能签出 exec 请求的人本来就能跑任意命令，
// 所以这里没有引入新的爆炸半径，只是把常用操作变成一次点击。
func (c *Collector) handleKill(w http.ResponseWriter, r *http.Request) {
	reply := func(code int, msg string) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": code == http.StatusOK, "msg": msg})
	}

	if r.Method != http.MethodPost {
		reply(http.StatusMethodNotAllowed, "只接受 POST")
		return
	}
	// 自定义头是跨站请求伪造的天然屏障：跨域表单/图片发不出它。
	if r.Header.Get("X-Bridge-Dash") != "1" {
		reply(http.StatusForbidden, "缺少 X-Bridge-Dash 头")
		return
	}
	// 多账号模式下，kill 只允许 admin（viewer 只读）；单账号兼容模式不拦截。
	if c.cfg.AdminStore != nil && c.cfg.AdminStore.Enabled() {
		p := principalFrom(r)
		if !p.IsAdmin() {
			c.audit(r, "kill", "", false, "forbidden")
			reply(http.StatusForbidden, "需要管理员权限")
			return
		}
	}
	var req killReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		reply(http.StatusBadRequest, "请求体不是合法 JSON")
		return
	}
	if req.Signal == "" {
		req.Signal = "TERM"
	}
	sig, ok := dashSignals[req.Signal]
	if !ok {
		reply(http.StatusBadRequest, "不支持的信号: "+req.Signal)
		return
	}
	if req.PID <= 1 {
		reply(http.StatusBadRequest, "pid 非法")
		return
	}
	if req.PID == os.Getpid() {
		reply(http.StatusBadRequest, "拒绝终止面板自身")
		return
	}

	var target *client.Backend
	for _, b := range c.rt.Config().Backends {
		if b.Name == req.Backend {
			bb := b
			target = &bb
			break
		}
	}
	if target == nil {
		reply(http.StatusBadRequest, "未知后端: "+req.Backend)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	auditTarget := target.Name + "#" + strconv.Itoa(req.PID) + "/" + req.Signal
	log.Printf("dash kill backend=%s pid=%d signal=%s from=%s", target.Name, req.PID, req.Signal, r.RemoteAddr)

	if target.Local {
		// 本机后端：面板就在同一台机器上，直接发信号。
		// 先确认目标属于当前 uid，否则内核会 EPERM，报错信息不如自己写的清楚。
		if err := sameUID(req.PID); err != nil {
			reply(http.StatusBadRequest, err.Error())
			return
		}
		if err := syscall.Kill(req.PID, sig); err != nil {
			c.audit(r, "kill", auditTarget, false, err.Error())
			reply(http.StatusBadRequest, "kill 失败: "+err.Error())
			return
		}
		c.audit(r, "kill", auditTarget, true, "")
		reply(http.StatusOK, "已发送 "+req.Signal)
		return
	}

	if err := client.New(*target).Kill(ctx, req.PID, req.Signal); err != nil {
		c.audit(r, "kill", auditTarget, false, err.Error())
		reply(http.StatusBadGateway, "远端 kill 失败: "+err.Error())
		return
	}
	c.audit(r, "kill", auditTarget, true, "")
	reply(http.StatusOK, "已在 "+target.Name+" 发送 "+req.Signal)
}

// sameUID 确认 /proc/<pid> 属于当前用户。
func sameUID(pid int) error {
	fi, err := os.Stat("/proc/" + strconv.Itoa(pid))
	if err != nil {
		return errStr("进程不存在")
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return errStr("无法读取进程属主")
	}
	if int(st.Uid) != os.Getuid() && os.Getuid() != 0 {
		return errStr("进程不属于当前用户")
	}
	return nil
}

type errStr string

func (e errStr) Error() string { return string(e) }
