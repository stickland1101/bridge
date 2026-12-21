package agents

// remote agent 清单（manifest）：~/.config/bridge/remote-agents.yaml。
//
// manifest 是「期望态」的唯一事实来源：哪些 agent 登记了、是否常驻、版本 pin、
// adapter 落点。codeg 的 DB 行是运行态，spec 文件是持久态；manifest 描述期望。
//
// 磁盘格式（每 agent 一条）：
//
//	agents:
//	  - registryId: pi-remote
//	    resident: true
//	    adapter: /work/pi-acp-pkg.cjs
//	  - registryId: codebuddy-remote
//	    resident: false
//	    adapter: /work/codebuddy
//	    pin: "2.187.0"
//	    autoUnloadAfterDays: 14
//
// 通用层（另一条线）的 reconcile 读此文件核对/补齐；本包只提供类型与读写，
// 不实现 reconcile 循环。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// ManifestAgent 是 manifest 里的一个 agent 条目。
type ManifestAgent struct {
	// RegistryID 是 codeg 注册号，如 codebuddy-remote。必填。
	RegistryID string `yaml:"registryId" json:"registry_id"`
	// Resident=true 表示常驻：永不自动卸载，缺失自动补注册。默认 false（按需）。
	Resident bool `yaml:"resident" json:"resident"`
	// Adapter 是远端 adapter 落点，如 /work/codebuddy。
	Adapter string `yaml:"adapter,omitempty" json:"adapter,omitempty"`
	// Pin 是版本 pin（覆盖驱动默认值；升级时改这里）。
	Pin string `yaml:"pin,omitempty" json:"pin,omitempty"`
	// AutoUnloadAfterDays 是闲置自动卸载阈值（仅按需 agent 生效，0=用全局默认）。
	AutoUnloadAfterDays int `yaml:"autoUnloadAfterDays,omitempty" json:"auto_unload_after_days,omitempty"`
	// Note 是人工备注，不影响行为。
	Note string `yaml:"note,omitempty" json:"note,omitempty"`
}

// Manifest 是 remote-agents.yaml 的顶层结构。
type Manifest struct {
	Agents []ManifestAgent `yaml:"agents" json:"agents"`
}

// DefaultManifestPath 返回 manifest 默认路径（~/.config/bridge/remote-agents.yaml）。
func DefaultManifestPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "bridge", "remote-agents.yaml")
}

// LoadManifest 读取 manifest。文件不存在时返回空清单（不报错）——
// 首次部署还没有这个文件是正常的，reconcile 从零开始登记。
func LoadManifest(path string) (*Manifest, error) {
	m := &Manifest{Agents: []ManifestAgent{}}
	if path == "" {
		return m, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return m, nil
		}
		return nil, fmt.Errorf("读 manifest %s: %w", path, err)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return m, nil
	}
	var parsed Manifest
	if err := yaml.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("解析 manifest %s: %w", path, err)
	}
	for _, a := range parsed.Agents {
		if strings.TrimSpace(a.RegistryID) == "" {
			return nil, fmt.Errorf("manifest %s 有条目缺少 registryId", path)
		}
	}
	if parsed.Agents == nil {
		parsed.Agents = []ManifestAgent{}
	}
	return &parsed, nil
}

// Get 按 registryId 查 manifest 条目。
func (m *Manifest) Get(id string) (ManifestAgent, bool) {
	if m == nil {
		return ManifestAgent{}, false
	}
	for _, a := range m.Agents {
		if a.RegistryID == id {
			return a, true
		}
	}
	return ManifestAgent{}, false
}

// Upsert 新增或替换一条 manifest 条目（按 registryId）。
func (m *Manifest) Upsert(a ManifestAgent) {
	for i := range m.Agents {
		if m.Agents[i].RegistryID == a.RegistryID {
			m.Agents[i] = a
			return
		}
	}
	m.Agents = append(m.Agents, a)
}

// SaveManifest 原子写回 manifest（0600，临时文件 + rename）。
func SaveManifest(path string, m *Manifest) error {
	if path == "" {
		return fmt.Errorf("manifest 路径为空")
	}
	raw, err := yaml.Marshal(m)
	if err != nil {
		return fmt.Errorf("序列化 manifest: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".remote-agents-*.yaml")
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
