// Package relayctl 是 relay group 的控制面文件。
//
// 一个 relay group = 一条注册入口 + 一套验签密钥 + 一组后端。多 group 可以
// 跑在同一个 bridge 进程里，各自监听自己的 register 端口；本包只负责两件事：
//
//	relay-control.json  面板/运维写入的期望状态（enabled/reason）
//	relay-status.json   relay 进程回报的实际状态（是否已应用、agent 数）
//
// 为什么用文件而不是给 relay 加管理 HTTP：relay 是隧道数据面，不应为了一个
// 开关再暴露一个需要鉴权的管理端口；dash 与 relay 都在控制面，共享 state
// 目录即可。控制文件只由 dash 写、relay 只读；状态文件反过来，边界清晰。
//
// 缺失文件按“全部启用”处理；损坏文件由调用方决定 fail-safe（relay 保持
// 当前状态，dash 展示错误），本包不擅自覆盖未知内容。
package relayctl

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
)

// Version 是控制/状态文件的格式版本。
const Version = 1

// GroupControl 是某个 relay group 的期望状态。
type GroupControl struct {
	Enabled bool   `json:"enabled"`
	Reason  string `json:"reason,omitempty"`
	Updated int64  `json:"updated,omitempty"`
}

// ControlFile 是 relay-control.json 的磁盘格式。
//
// Groups 以 group id 为键。当前 id 就是 register 端口（如 "18881"），
// 这样不需要给策略增加新字段；同一个端口上的多账号天然属于同一个 group。
type ControlFile struct {
	Version int                     `json:"version"`
	Updated int64                   `json:"updated,omitempty"`
	Groups  map[string]GroupControl `json:"groups"`
}

// NewControl 返回一个空控制文件（所有 group 默认启用）。
func NewControl() *ControlFile {
	return &ControlFile{Version: Version, Groups: map[string]GroupControl{}}
}

// Enabled 返回某个 group 的期望状态；没出现过的 group 默认启用。
func (c *ControlFile) Enabled(id string) bool {
	if c == nil {
		return true
	}
	g, ok := c.Groups[id]
	if !ok {
		return true
	}
	return g.Enabled
}

// Group 返回某个 group 的期望状态。
func (c *ControlFile) Group(id string) GroupControl {
	if c == nil {
		return GroupControl{Enabled: true}
	}
	if g, ok := c.Groups[id]; ok {
		return g
	}
	return GroupControl{Enabled: true}
}

// Set 写入某个 group 的期望状态。reason 只用于面板/排障展示。
func (c *ControlFile) Set(id string, enabled bool, reason string, now time.Time) {
	if c.Groups == nil {
		c.Groups = map[string]GroupControl{}
	}
	c.Groups[id] = GroupControl{
		Enabled: enabled,
		Reason:  strings.TrimSpace(reason),
		Updated: now.Unix(),
	}
	c.Updated = now.Unix()
	c.Version = Version
}

// IDs 返回控制文件里出现过的 group id（升序）。
func (c *ControlFile) IDs() []string {
	if c == nil {
		return nil
	}
	out := make([]string, 0, len(c.Groups))
	for id := range c.Groups {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// BackendStatus 是 relay 回报的单个后端端口状态（监听是否成功、最近一次
// 绑端口失败原因/时间、最近一次 REGISTER 被拒原因）。dash 用它区分
// “端口被占用”与“没有执行端挂载”，不再只能看到一个连不上的端口。
type BackendStatus struct {
	Name     string `json:"name"`
	Addr     string `json:"addr,omitempty"`
	Listen   bool   `json:"listen"`
	Error    string `json:"error,omitempty"`
	FailedAt int64  `json:"failed_at,omitempty"`
	Reject   string `json:"reject,omitempty"`
	RejectAt int64  `json:"reject_at,omitempty"`
}

// StreamDropStats 是 relay 进程上报的 STREAM-DROP 累计口径。
// 与 internal/relay.StreamDropStats 的 JSON 形状一致；relay-status 与
// /v1/stats 两处用同一套字段名，回测脚本无需分支解析。
type StreamDropStats struct {
	Total         uint64            `json:"total"`
	ByClass       map[string]uint64 `json:"by_class,omitempty"`
	LogSuppressed uint64            `json:"log_suppressed,omitempty"`
	LastAt        int64             `json:"last_at,omitempty"`
}

// HotReloadStatus 是 relay 进程上报的动态后端热加载计数。
type HotReloadStatus struct {
	Syncs             uint64   `json:"syncs"`
	Added             uint64   `json:"added"`
	Removed           uint64   `json:"removed"`
	SourceUnavailable uint64   `json:"source_unavailable,omitempty"`
	LastSyncAt        int64    `json:"last_sync_at,omitempty"`
	LastChangeAt      int64    `json:"last_change_at,omitempty"`
	LastAdded         []string `json:"last_added,omitempty"`
	LastRemoved       []string `json:"last_removed,omitempty"`
}

// GroupStatus 是 relay 进程回报的某个 group 的实际状态。
type GroupStatus struct {
	ID       string   `json:"id"`
	Listen   string   `json:"listen,omitempty"`
	Enabled  bool     `json:"enabled"`
	Agents   int      `json:"agents"`
	Members  []string `json:"members,omitempty"`  // 策略里的执行端名
	Backends []string `json:"backends,omitempty"` // 当前允许注册的后端名
	Error    string   `json:"error,omitempty"`
	Updated  int64    `json:"updated,omitempty"`
	// BackendStates 是后端端口级状态；Reject/RejectName/RejectAt 是最近一次
	// REGISTER 被拒的 group 级记录（握手期失败时拿不到后端名）。
	BackendStates []BackendStatus `json:"backend_states,omitempty"`
	Reject        string          `json:"reject,omitempty"`
	RejectName    string          `json:"reject_name,omitempty"`
	RejectAt      int64           `json:"reject_at,omitempty"`
	// StreamDrops/HotReload 是回测可观测面：日志行会被 remote-rst 限频，
	// 这里保留真实累计计数与最近一次热加载变更，避免“日志少了=好了”的误判。
	StreamDrops *StreamDropStats `json:"stream_drops,omitempty"`
	HotReload   *HotReloadStatus `json:"hot_reload,omitempty"`
}

// StatusFile 是 relay-status.json 的磁盘格式。
type StatusFile struct {
	Version int           `json:"version"`
	PID     int           `json:"pid,omitempty"`
	Updated int64         `json:"updated,omitempty"`
	Groups  []GroupStatus `json:"groups"`
}

// SortGroups 按 id 排序，保证文件内容稳定。
func (s *StatusFile) SortGroups() {
	if s == nil {
		return
	}
	sort.Slice(s.Groups, func(i, j int) bool { return s.Groups[i].ID < s.Groups[j].ID })
}

// DefaultControlPath 返回控制文件路径。BRIDGE_RELAY_CONTROL 可覆盖。
func DefaultControlPath() string {
	if v := os.Getenv("BRIDGE_RELAY_CONTROL"); v != "" {
		return v
	}
	return statePath("relay-control.json")
}

// DefaultStatusPath 返回状态文件路径。BRIDGE_RELAY_STATUS 可覆盖。
func DefaultStatusPath() string {
	if v := os.Getenv("BRIDGE_RELAY_STATUS"); v != "" {
		return v
	}
	return statePath("relay-status.json")
}

func statePath(name string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join("/var/lib/bridge", name)
	}
	return filepath.Join(home, ".local", "state", "bridge", name)
}

// LoadControl 读取控制文件。缺失或空文件返回空控制（全部启用），不报错。
// 文件损坏返回错误，调用方应保留当前状态而不是按空文件处理。
func LoadControl(path string) (*ControlFile, error) {
	f := NewControl()
	if path == "" {
		return f, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return f, nil
		}
		return f, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return f, nil
	}
	if err := json.Unmarshal(raw, f); err != nil {
		return nil, fmt.Errorf("解析 relay 控制文件 %s: %w", path, err)
	}
	if f.Groups == nil {
		f.Groups = map[string]GroupControl{}
	}
	return f, nil
}

// LoadStatus 读取状态文件。缺失或空文件返回空状态，不报错。
func LoadStatus(path string) (*StatusFile, error) {
	f := &StatusFile{Version: Version, Groups: []GroupStatus{}}
	if path == "" {
		return f, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return f, nil
		}
		return f, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return f, nil
	}
	if err := json.Unmarshal(raw, f); err != nil {
		return nil, fmt.Errorf("解析 relay 状态文件 %s: %w", path, err)
	}
	if f.Groups == nil {
		f.Groups = []GroupStatus{}
	}
	return f, nil
}

// ObserveStatus reads only atomically published observations. A missing path
// is not a zero; an existing blank/null/unsupported file is not an observation.
func ObserveStatus(path string) (*StatusFile, error) {
	if path == "" {
		return nil, os.ErrNotExist
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var st StatusFile
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("解析 relay 状态文件 %s: %w", path, err)
	}
	if st.Version != Version || st.Groups == nil || st.Updated < 0 {
		return nil, fmt.Errorf("%s: invalid relay status version, groups, or timestamp", path)
	}
	seen := make(map[string]bool, len(st.Groups))
	for _, g := range st.Groups {
		if g.ID == "" || seen[g.ID] || g.Agents < 0 {
			return nil, fmt.Errorf("%s: invalid relay group", path)
		}
		seen[g.ID] = true
	}
	return &st, nil
}

// UpdateControl 在 flock 下做 read-modify-write，并原子替换。
// 文件损坏时返回错误，绝不悄悄用空文件覆盖。
func UpdateControl(path string, fn func(*ControlFile) error) error {
	if path == "" {
		return fmt.Errorf("relay 控制文件路径为空")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := fslock.Lock(lock, true); err != nil {
		return err
	}
	defer fslock.Unlock(lock)

	f, err := LoadControl(path)
	if err != nil {
		return err
	}
	if err := fn(f); err != nil {
		return err
	}
	f.Version = Version
	return writeJSONAtomic(path, f)
}

// WriteStatus 原子写入状态文件。状态是只读展示数据，写入失败不应影响 relay。
func WriteStatus(path string, st *StatusFile) error {
	if path == "" {
		return nil
	}
	if st == nil {
		st = &StatusFile{Version: Version}
	}
	if st.Groups == nil {
		st.Groups = []GroupStatus{}
	}
	st.Version = Version
	st.SortGroups()
	return writeJSONAtomic(path, st)
}

func writeJSONAtomic(path string, v any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".relayctl-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	// 状态/控制文件是展示与运维数据（dash、宿主工具都要读），不能 0600：
	// relay 以 root 跑时写出的文件会变成 root:root 0600，宿主侧 collin/dash
	// 读到 permission denied（2026-11-29 实测 relay-status.json 因此不可读）。
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
