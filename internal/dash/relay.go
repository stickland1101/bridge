package dash

// Relay 域启停：dash 只写控制文件，relay 进程轮询并应用；relay 把实际状态
// 写进状态文件，dash 读出来展示。这样 dash 不需要知道 relay 的地址/密钥，
// relay 也不需要为了一个开关再暴露一个管理端口。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/relayctl"
	"github.com/stickland1101/bridge/internal/stateowner"
)

// RelayBackendState 是 relay 回报的单个后端端口状态（监听失败/最近被拒原因）。
type RelayBackendState struct {
	Name     string `json:"name"`
	Addr     string `json:"addr,omitempty"`
	Listen   bool   `json:"listen"`
	Error    string `json:"error,omitempty"`
	FailedAt int64  `json:"failed_at,omitempty"`
	Reject   string `json:"reject,omitempty"`
	RejectAt int64  `json:"reject_at,omitempty"`
}

// RelayGroup 是面板上的一个 relay 域。
type RelayGroup struct {
	ID       string   `json:"id"` // 当前用 register 端口字符串，如 "18881"
	Listen   string   `json:"listen,omitempty"`
	Desired  bool     `json:"desired"` // 控制文件里的期望状态
	Enabled  bool     `json:"enabled"` // relay 上报的实际状态
	Pending  bool     `json:"pending"`
	Stale    bool     `json:"stale"` // relay 尚未上报/心跳过期
	Agents   int      `json:"agents"`
	Members  []string `json:"members,omitempty"`
	Backends []string `json:"backends,omitempty"`
	Reason   string   `json:"reason,omitempty"`
	Error    string   `json:"error,omitempty"`
	Updated  int64    `json:"updated,omitempty"`
	// BackendStates 是后端端口级状态；Reject/RejectName/RejectAt 是 group 级
	// 最近一次 REGISTER 被拒记录（握手期失败时没有后端名）。
	BackendStates []RelayBackendState `json:"backend_states,omitempty"`
	Reject        string              `json:"reject,omitempty"`
	RejectName    string              `json:"reject_name,omitempty"`
	RejectAt      int64               `json:"reject_at,omitempty"`
	// StreamDrops/HotReload 透传 relay 进程的累计计数，供面板与回测脚本
	// 判断“日志行少了”是否真的对应计数下降。
	StreamDrops *relayctl.StreamDropStats `json:"stream_drops,omitempty"`
	HotReload   *relayctl.HotReloadStatus `json:"hot_reload,omitempty"`
}

// RelayState 是 /api/state 与 /api/relay/groups 的下发结构。
type RelayState struct {
	OK          bool   `json:"ok"`
	ControlPath string `json:"control_path,omitempty"`
	StatusPath  string `json:"status_path,omitempty"`
	PID         int    `json:"pid,omitempty"`
	Updated     int64  `json:"updated,omitempty"`
	Stale       bool   `json:"stale,omitempty"`
	Observed    bool   `json:"observed,omitempty"`
	Source      string `json:"source,omitempty"`
	Fallback    string `json:"fallback,omitempty"`
	// Reported 表示状态文件确实上报过内容（有 groups）。面板据此决定是否
	// 按 relay 成员合成服务器卡片；缺失时回落到 backends.json 的旧行为。
	Reported bool         `json:"reported,omitempty"`
	Groups   []RelayGroup `json:"groups"`
	Error    string       `json:"error,omitempty"`
}

// relayStaleAfter 是状态文件心跳的有效期。relay 每 5s 刷一次状态，
// 超过这个时间说明进程可能已经不在了，面板应提示“状态过期”。
const relayStaleAfter = 30 * time.Second

// collectRelay 合并控制文件（期望）与状态文件（实际）。
//
// 缺失文件按空处理：控制文件缺失 = 全部启用；状态文件缺失 = 还没有 relay
// 上报。损坏文件不阻塞面板，只把错误显示出来。
func (c *Collector) collectRelay(ctx context.Context) *RelayState {
	if c.cfg.RelayControlPath == "" && c.cfg.RelayStatusPath == "" && c.cfg.BridgeDBPath == "" && c.cfg.BridgeDBSocket == "" {
		return nil
	}
	now := time.Now()
	st := &RelayState{
		OK:          true,
		ControlPath: c.cfg.RelayControlPath,
		StatusPath:  c.cfg.RelayStatusPath,
		Groups:      []RelayGroup{},
	}
	var errs []string

	ctl, err := relayctl.LoadControl(c.cfg.RelayControlPath)
	if err != nil {
		st.OK = false
		errs = append(errs, err.Error())
		ctl = relayctl.NewControl()
	}
	status, source, fallback, err := c.observeRelayStatus(ctx, now)
	if err != nil {
		st.OK = false
		errs = append(errs, err.Error())
	}
	st.Source, st.Fallback = source, fallback
	st.Observed = status != nil
	if status == nil {
		status = &relayctl.StatusFile{}
	}
	st.PID = status.PID
	st.Updated = status.Updated
	staleAll := relayStatusStale(status, now)
	st.Stale = staleAll
	st.Reported = st.Observed && len(status.Groups) > 0

	groups := map[string]RelayGroup{}
	for _, g := range status.Groups {
		groups[g.ID] = RelayGroup{
			ID:          g.ID,
			Listen:      g.Listen,
			Desired:     true,
			Enabled:     g.Enabled,
			Stale:       staleAll,
			Agents:      g.Agents,
			Members:     append([]string(nil), g.Members...),
			Backends:    append([]string(nil), g.Backends...),
			Error:       g.Error,
			Updated:     g.Updated,
			Reject:      g.Reject,
			RejectName:  g.RejectName,
			RejectAt:    g.RejectAt,
			StreamDrops: g.StreamDrops,
			HotReload:   g.HotReload,
		}
		rg := groups[g.ID]
		for _, bs := range g.BackendStates {
			rg.BackendStates = append(rg.BackendStates, RelayBackendState{
				Name: bs.Name, Addr: bs.Addr, Listen: bs.Listen,
				Error: bs.Error, FailedAt: bs.FailedAt,
				Reject: bs.Reject, RejectAt: bs.RejectAt,
			})
		}
		groups[g.ID] = rg
	}
	for _, id := range ctl.IDs() {
		g, ok := groups[id]
		if !ok {
			g = RelayGroup{ID: id, Enabled: ctl.Enabled(id), Stale: true}
		}
		g.Desired = ctl.Enabled(id)
		g.Reason = ctl.Group(id).Reason
		if g.Updated == 0 {
			g.Updated = ctl.Group(id).Updated
		}
		groups[id] = g
	}
	for id, g := range groups {
		g.Pending = g.Desired != g.Enabled
		if staleAll {
			g.Stale = true
		}
		groups[id] = g
	}

	ids := make([]string, 0, len(groups))
	for id := range groups {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		st.Groups = append(st.Groups, groups[id])
	}
	if len(errs) > 0 {
		st.Error = strings.Join(errs, "; ")
	}
	return st
}

func relayStatusStale(st *relayctl.StatusFile, now time.Time) bool {
	age := now.Sub(time.Unix(st.Updated, 0))
	return st.Updated == 0 || age > relayStaleAfter || age < -30*time.Second
}

func (c *Collector) observeRelayStatus(ctx context.Context, now time.Time) (st *relayctl.StatusFile, source, fallback string, err error) {
	switch {
	case c.cfg.BridgeDBSocket != "":
		source = "owner"
		var observation bridgedb.RelayObservation
		observation, err = stateowner.NewClient(c.cfg.BridgeDBSocket).ReadRelay(ctx)
		if err == nil {
			st = relayctl.StatusFromOwner(observation)
		}
	case c.cfg.BridgeDBPath != "" && bridgedb.ReadEnabledFor(os.Getenv(bridgedb.ReadEnv), "relay"):
		source = "sqlite_compat"
		if c.cfg.LegacySQLiteReads {
			st, err = relayctl.LoadUnifiedStatus(ctx, c.cfg.BridgeDBPath)
		} else {
			err = passiveSQLiteStatus(c.cfg.BridgeDBPath)
		}
	}
	if st != nil && !relayStatusStale(st, now) {
		if source == "owner" {
			// JSON commits first and remains authoritative during the pilot.
			// Only borrow rich diagnostics (including bind addresses and reject
			// reasons) when the legacy file corroborates the owner's observation.
			legacy, legacyErr := relayctl.ObserveStatus(c.cfg.RelayStatusPath)
			if legacyErr == nil && !relayStatusStale(legacy, now) && legacy.Updated >= st.Updated {
				if legacy.Updated > st.Updated || !sameRelayProjection(st, legacy) {
					return legacy, "legacy_json", "owner: behind_or_differs", nil
				}
				return legacy, source, "", nil
			}
		}
		return st, source, "", nil
	}
	if source != "" {
		switch {
		case st != nil:
			fallback = source + ": stale"
		case errors.Is(err, bridgedb.ErrNotFound), source == "sqlite_compat" && errors.Is(err, os.ErrNotExist):
			fallback = source + ": no_data"
			err = nil
		case err != nil:
			fallback = source + ": unavailable"
		}
	}
	legacy, legacyErr := relayctl.ObserveStatus(c.cfg.RelayStatusPath)
	if legacyErr == nil {
		return legacy, "legacy_json", fallback, nil
	}
	if !errors.Is(legacyErr, os.ErrNotExist) {
		return nil, "legacy_json", fallback, legacyErr
	}
	return st, source, fallback, err
}

// sameRelayProjection compares only typed owner fields. Owner alias lists
// are sorted; the legacy lists may be in policy order.
func sameRelayProjection(owner, legacy *relayctl.StatusFile) bool {
	if len(owner.Groups) != len(legacy.Groups) {
		return false
	}
	byID := make(map[string]relayctl.GroupStatus, len(owner.Groups))
	for _, g := range owner.Groups {
		byID[g.ID] = g
	}
	equalNames := func(sorted, other []string) bool {
		ordered := slices.Clone(other)
		slices.Sort(ordered)
		return slices.Equal(sorted, ordered)
	}
	for _, g := range legacy.Groups {
		o, ok := byID[g.ID]
		if !ok || o.Enabled != g.Enabled || o.Agents != g.Agents ||
			!equalNames(o.Members, g.Members) || !equalNames(o.Backends, g.Backends) {
			return false
		}
	}
	return true
}

// handleRelayGroups 读取 relay 域状态，或写入某个域的启停期望。
//
// 写操作与 placement/kill 同一套门禁：X-Bridge-Dash CSRF 头；
// 启用账号文件时还要求管理员。停用会断开该域已挂载的执行端，前端会二次确认。
func (c *Collector) handleRelayGroups(w http.ResponseWriter, r *http.Request) {
	if c.cfg.RelayControlPath == "" && c.cfg.RelayStatusPath == "" && c.cfg.BridgeDBSocket == "" {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "error": "未配置 relay 控制/状态文件",
		})
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, c.collectRelay(r.Context()))
		return
	case http.MethodPost:
	default:
		writeJSONStatus(w, http.StatusMethodNotAllowed, map[string]any{
			"ok": false, "error": "只接受 GET / POST",
		})
		return
	}
	if c.cfg.RelayControlPath == "" {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "error": "未配置 relay 控制文件",
		})
		return
	}
	if r.Header.Get("X-Bridge-Dash") != "1" {
		http.Error(w, "缺少 X-Bridge-Dash 头", http.StatusForbidden)
		return
	}
	if as := c.cfg.AdminStore; as != nil && as.Enabled() {
		if !c.requireAdmin(w, r, "relay-group", "") {
			return
		}
	}

	var req struct {
		ID      string `json:"id"`
		Enabled *bool  `json:"enabled"`
		Reason  string `json:"reason"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
		return
	}
	req.ID = strings.TrimSpace(req.ID)
	if req.ID == "" || req.Enabled == nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{
			"ok": false, "error": "id 与 enabled 必填",
		})
		return
	}
	if cur := c.collectRelay(r.Context()); cur != nil {
		known := false
		for _, g := range cur.Groups {
			if g.ID == req.ID {
				known = true
				break
			}
		}
		if !known {
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{
				"ok": false, "error": "未知 relay 域 " + req.ID,
			})
			return
		}
	}

	err := relayctl.UpdateControl(c.cfg.RelayControlPath, func(f *relayctl.ControlFile) error {
		f.Set(req.ID, *req.Enabled, req.Reason, time.Now())
		return nil
	})
	if err != nil {
		c.audit(r, "relay-group", req.ID, false, err.Error())
		writeJSONStatus(w, http.StatusInternalServerError, map[string]any{
			"ok": false, "error": err.Error(),
		})
		return
	}
	action := "enable"
	if !*req.Enabled {
		action = "disable"
	}
	c.audit(r, "relay-group", req.ID, true, action+" "+req.Reason)
	writeJSON(w, c.collectRelay(r.Context()))
}
