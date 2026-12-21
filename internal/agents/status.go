package agents

// Agent 状态视图：把 manifest（期望态）、codeg 注册态、本地安装态、最近操作
// 聚合成一行给 dash 表格与 CLI status 共用。
//
// 面板不直接调 codeg API：注册态由 reconcile/status 写入一个状态文件，dash 只读。
// 本文件只负责“把已知事实拼成行”，不发起任何执行。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// RegistrationState 是 codeg 注册态的枚举。
const (
	RegLoaded   = "loaded"   // 已加载（在 acp_list_custom_agents 里）
	RegUnloaded = "unloaded" // 已卸载
	RegUnknown  = "unknown"  // 未知（没跑过 status/reconcile）
)

// RemoteStatus 是某个远端后端上的 agent 运行时状态。
type RemoteStatus struct {
	Backend string `json:"backend"`
	Adapter string `json:"adapter"`
	Exists  bool   `json:"exists"`
	Version string `json:"version,omitempty"`
	// ConfigsOK/ProbeOK 为 nil 表示未检查（轻量 verify 不下载、不探针）。
	ConfigsOK *bool  `json:"configs_ok,omitempty"`
	ProbeOK   *bool  `json:"probe_ok,omitempty"`
	Error     string `json:"error,omitempty"`
	// Failure 是这一行的失败分类，值与 client.Health.Failure 一致：
	// http / timeout / refused / unreachable / decode。空表示探测成功。
	// 逐后端降级靠它把“超时”和“503/HTTP 错”分开标，而不是合成一条总错误。
	Failure string `json:"failure,omitempty"`
	// StatusCode 是 HTTP 状态码（如 relay 空载的 503）；非 HTTP 失败为 0。
	StatusCode int `json:"status_code,omitempty"`
}

// AgentRow 是 Agents 表格的一行。
type AgentRow struct {
	RegistryID  string `json:"registry_id"`
	DisplayName string `json:"display_name"`
	// HasDriver 表示本仓库有对应驱动（能否自动创建）；否则只是“已知 agent”。
	HasDriver bool `json:"has_driver"`
	// Resident 来自 manifest；HasManifest 表示 manifest 里有这一条。
	Resident    bool `json:"resident"`
	HasManifest bool `json:"has_manifest"`
	// Registration 是 codeg 注册态：loaded/unloaded/unknown。
	Registration string `json:"registration"`
	// Installed 是本地隔离前缀是否已装 adapter（代表“执行端/本机”安装态）。
	Installed        bool   `json:"installed"`
	InstalledVersion string `json:"installed_version,omitempty"`
	// Remote 是远端各后端的 adapter 存在性（status/reconcile 写入状态文件）。
	Remote []RemoteStatus `json:"remote,omitempty"`
	// Pin 是驱动/manifest 约定的版本 pin。
	Pin string `json:"pin,omitempty"`
	// AdapterPath 是远端 adapter 落点（/work/<x>）。
	AdapterPath string `json:"adapter_path,omitempty"`
	// LastUsed 是最近一次被使用的时间（unix 秒，0=未知）。
	LastUsed int64 `json:"last_used,omitempty"`
	// Smoke 是最近一次冒烟结果（来自状态文件，可能为空）。
	Smoke *SmokeResult `json:"smoke,omitempty"`
	// AuthKind / AuthNote 让面板展示认证前置条件。
	AuthKind string `json:"auth_kind,omitempty"`
	AuthNote string `json:"auth_note,omitempty"`
}

// AgentStatusFile 是 reconcile/status 写回的状态文件，dash 只读它。
// 这样面板与 codeg API 解耦（面板不直接调 API）。
type AgentStatusFile struct {
	Updated int64            `json:"updated"`
	Agents  []AgentStatusRec `json:"agents"`
}

// AgentStatusRec 是单个 agent 的运行态记录。
type AgentStatusRec struct {
	RegistryID   string         `json:"registry_id"`
	Registration string         `json:"registration"`
	Smoke        *SmokeResult   `json:"smoke,omitempty"`
	LastUsed     int64          `json:"last_used,omitempty"`
	Error        string         `json:"error,omitempty"`
	Remote       []RemoteStatus `json:"remote,omitempty"`
}

// DefaultStatusPath 返回 agent 状态文件路径（~/.local/state/bridge/agent-status.json）。
func DefaultStatusPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "state", "bridge", "agent-status.json")
}

// LoadStatusFile 读取状态文件；不存在返回空。
func LoadStatusFile(path string) (*AgentStatusFile, error) {
	st := &AgentStatusFile{Agents: []AgentStatusRec{}}
	if path == "" {
		return st, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return st, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(raw, st); err != nil {
		return st, err
	}
	if st.Agents == nil {
		st.Agents = []AgentStatusRec{}
	}
	return st, nil
}

// SaveStatusFile 原子写状态文件（0600）。
func SaveStatusFile(path string, st *AgentStatusFile) error {
	st.Updated = time.Now().Unix()
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".agent-status-*.json")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// BuildRows 把 manifest + 驱动表 + 状态文件拼成表格行。
//
// 行集合 = manifest 里的所有 agent ∪ 有驱动的所有 agent（保证未登记的驱动也可见）。
func BuildRows(mf *Manifest, status *AgentStatusFile) []AgentRow {
	statusByID := map[string]AgentStatusRec{}
	if status != nil {
		for _, r := range status.Agents {
			statusByID[r.RegistryID] = r
		}
	}
	ids := map[string]bool{}
	if mf != nil {
		for _, a := range mf.Agents {
			ids[a.RegistryID] = true
		}
	}
	for _, d := range All() {
		ids[d.RegistryID] = true
	}

	rows := make([]AgentRow, 0, len(ids))
	for id := range ids {
		row := AgentRow{RegistryID: id, Registration: RegUnknown}

		if d, ok := Get(id); ok {
			row.HasDriver = true
			row.DisplayName = d.DisplayName
			row.Pin = d.Install.Pin
			row.AdapterPath = d.AdapterPath
			row.AuthKind = d.Auth.Kind
			row.AuthNote = d.Auth.Note
			prefix := AgentPrefix(id)
			if Installed(prefix, d) {
				row.Installed = true
				row.InstalledVersion = InstalledVersion(prefix, d)
			}
		}

		if mf != nil {
			if a, ok := mf.Get(id); ok {
				row.HasManifest = true
				row.Resident = a.Resident
				if a.Adapter != "" {
					row.AdapterPath = a.Adapter
				}
				if a.Pin != "" {
					row.Pin = a.Pin
				}
			}
		}
		if row.DisplayName == "" {
			row.DisplayName = id
		}

		if s, ok := statusByID[id]; ok {
			if s.Registration != "" {
				row.Registration = s.Registration
			}
			row.Smoke = s.Smoke
			row.LastUsed = s.LastUsed
			row.Remote = s.Remote
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].RegistryID < rows[j].RegistryID })
	return rows
}
