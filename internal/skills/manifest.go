package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
)

// 重装 manifest 的条目类型。
const (
	// KindSkillFile 是 skill 内容文件（SKILL.md / 脚本 / 资源）。
	KindSkillFile = "skill"
	// KindMCPConfig 是 mcp.json 配置文件。
	KindMCPConfig = "mcp"
)

// MCPConfigLogicalPath 是 Pi 原生 mcp.json 在逻辑路径空间中的默认位置。
// 映射约定与 skill 一致：pi/ 根对应远端 ~/.pi/agent/。
const MCPConfigLogicalPath = "pi/mcp.json"

// reinstallManifestDomain 混进整体 hash，给格式升级留版本位。
const reinstallManifestDomain = "bridge-reinstall-manifest-v1\n"

// ReinstallFile 是重装清单里的一项。
//
// LogicalPath 是仓库/配置相对路径，永不绝对——绝对路径在远端毫无意义
// （控制面与 Colab 没有共享文件系统），还会泄露宿主路径。LocalPath 只供
// 同机读取字节，绝不序列化。
type ReinstallFile struct {
	LogicalPath string `json:"logicalPath"`
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size"`
	Kind        string `json:"kind"`
	SkillID     string `json:"skillId,omitempty"`
	LocalPath   string `json:"-"`
}

// ReinstallManifest 是“租约就绪时重装”清单：租约 healthy 后、接会话前，
// 消费方按本清单把 skill 内容与 mcp.json 推到新运行时，并用 sha256 核对。
type ReinstallManifest struct {
	Backend string          `json:"backend"`
	Files   []ReinstallFile `json:"files"`
	Hash    string          `json:"hash"`
}

// ReinstallOptions 控制清单生成。
type ReinstallOptions struct {
	// Backend 是目标后端短名，必须是 KnownBackends 之一。
	Backend string
	// MCPConfigPath 是本地 mcp.json 的绝对路径；空表示本次不带 mcp.json。
	MCPConfigPath string
	// SkipProject 为 true 时不把项目内 skill 写入清单（它们随工作区 tar
	// 走）。默认 false：把项目内 skill 也列上，消费方按 hash 校验是幂等的，
	// 且能发现 tar 后内容漂移。
	SkipProject bool
}

// BuildReinstallManifest 按注册表生成某后端的重装清单。
//
// 过滤规则：skill 的 BackendAllowList 为空 → 所有后端可用；非空 → 只含
// 列出的后端。请求的后端或 allow-list 中出现未知后端一律报错，不静默
// 生成空清单。
func BuildReinstallManifest(reg *Registry, opt ReinstallOptions) (*ReinstallManifest, error) {
	if reg == nil {
		return nil, fmt.Errorf("skills: nil registry")
	}
	sel, err := reg.FilterBackend(opt.Backend)
	if err != nil {
		return nil, err
	}
	m := &ReinstallManifest{Backend: opt.Backend}
	for _, s := range sel {
		if opt.SkipProject && s.Source.IsProject() {
			continue
		}
		for _, f := range s.Files {
			if err := m.AddFile(KindSkillFile, f.LogicalPath, f.LocalPath, s.ID); err != nil {
				return nil, err
			}
		}
	}
	if opt.MCPConfigPath != "" {
		if err := m.AddFile(KindMCPConfig, MCPConfigLogicalPath, opt.MCPConfigPath, ""); err != nil {
			return nil, err
		}
	}
	if err := m.Finalize(); err != nil {
		return nil, err
	}
	return m, nil
}

// AddFile 计算 localPath 的 sha256 并追加一项。logicalPath 必须是规范的
// 相对路径，绝对路径 / 反斜杠 / .. / 未规范化路径一律拒绝。
func (m *ReinstallManifest) AddFile(kind, logicalPath, localPath, skillID string) error {
	if err := ValidateLogicalPath(logicalPath); err != nil {
		return fmt.Errorf("skills: 重装清单: %w", err)
	}
	switch kind {
	case KindSkillFile, KindMCPConfig:
	default:
		return fmt.Errorf("skills: 重装清单: 未知条目类型 %q", kind)
	}
	sum, size, err := hashLocalFile(localPath)
	if err != nil {
		return err
	}
	m.Files = append(m.Files, ReinstallFile{
		LogicalPath: logicalPath,
		SHA256:      sum,
		Size:        size,
		Kind:        kind,
		SkillID:     skillID,
		LocalPath:   localPath,
	})
	return nil
}

// Finalize 按逻辑路径排序并重算整体 hash。
func (m *ReinstallManifest) Finalize() error {
	sort.Slice(m.Files, func(i, j int) bool {
		if m.Files[i].LogicalPath != m.Files[j].LogicalPath {
			return m.Files[i].LogicalPath < m.Files[j].LogicalPath
		}
		return m.Files[i].Kind < m.Files[j].Kind
	})
	h, err := m.ComputeHash()
	if err != nil {
		return err
	}
	m.Hash = h
	return nil
}

// ComputeHash 对排序后的条目求规范化整体摘要（json.Marshal 字段顺序固定）。
func (m *ReinstallManifest) ComputeHash() (string, error) {
	if m == nil {
		return "", fmt.Errorf("skills: nil reinstall manifest")
	}
	raw, err := json.Marshal(m.Files)
	if err != nil {
		return "", fmt.Errorf("skills: 序列化重装清单: %w", err)
	}
	h := sha256.New()
	_, _ = io.WriteString(h, reinstallManifestDomain)
	_, _ = h.Write(raw)
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Validate 校验逻辑路径、sha256、大小、重复项与整体 hash 自洽。
func (m *ReinstallManifest) Validate() error {
	if m == nil {
		return fmt.Errorf("skills: nil reinstall manifest")
	}
	if !IsKnownBackend(m.Backend) {
		return fmt.Errorf("skills: 重装清单后端非法: %q", m.Backend)
	}
	seen := make(map[string]struct{}, len(m.Files))
	for i, f := range m.Files {
		if err := ValidateLogicalPath(f.LogicalPath); err != nil {
			return fmt.Errorf("skills: 重装清单第 %d 项: %w", i, err)
		}
		if len(f.SHA256) != 64 || strings.ToLower(f.SHA256) != f.SHA256 {
			return fmt.Errorf("skills: 重装清单第 %d 项 (%s): 非法 sha256", i, f.LogicalPath)
		}
		if _, err := hex.DecodeString(f.SHA256); err != nil {
			return fmt.Errorf("skills: 重装清单第 %d 项 (%s): 非法 sha256", i, f.LogicalPath)
		}
		if f.Size < 0 {
			return fmt.Errorf("skills: 重装清单第 %d 项 (%s): 负数大小", i, f.LogicalPath)
		}
		if _, dup := seen[f.LogicalPath]; dup {
			return fmt.Errorf("skills: 重装清单重复逻辑路径 %q", f.LogicalPath)
		}
		seen[f.LogicalPath] = struct{}{}
	}
	if m.Hash != "" {
		want, err := m.ComputeHash()
		if err != nil {
			return err
		}
		if !strings.EqualFold(m.Hash, want) {
			return fmt.Errorf("skills: 重装清单整体 hash 与条目不一致")
		}
	}
	return nil
}

// ValidateLogicalPath 只接受规范的相对路径：斜杠分隔、无前导 /、无 ..、
// 无 ./ 前缀、无反斜杠、path.Clean 后不变。与 archive 的 workspace
// manifest 同一口径，两者 logicalPath 可直接比较。
func ValidateLogicalPath(p string) error {
	if p == "" {
		return fmt.Errorf("空 logicalPath")
	}
	if strings.ContainsRune(p, '\\') {
		return fmt.Errorf("logicalPath 含反斜杠: %q", p)
	}
	if path.IsAbs(p) {
		return fmt.Errorf("logicalPath 不能是绝对路径: %q", p)
	}
	if p != path.Clean(p) {
		return fmt.Errorf("logicalPath 未规范化: %q", p)
	}
	if p == ".." || strings.HasPrefix(p, "../") {
		return fmt.Errorf("logicalPath 越界: %q", p)
	}
	return nil
}

func hashLocalFile(localPath string) (string, int64, error) {
	f, err := os.Open(localPath)
	if err != nil {
		return "", 0, fmt.Errorf("skills: 读 %s: %w", localPath, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", 0, fmt.Errorf("skills: stat %s: %w", localPath, err)
	}
	if !fi.Mode().IsRegular() {
		return "", 0, fmt.Errorf("skills: 不是普通文件: %s", localPath)
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", 0, fmt.Errorf("skills: 读 %s: %w", localPath, err)
	}
	return hex.EncodeToString(h.Sum(nil)), fi.Size(), nil
}
