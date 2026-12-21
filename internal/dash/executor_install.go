package dash

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// 执行端安装控制层：读写 colab-lab 的运行时契约目录。
//
// 契约（与 colab-lab 4791 对齐中）：
//   <config-dir>/executor.yaml           运行时配置（JSON 是 YAML 子集）
//   <config-dir>/manifests/agents/*.json overlay manifest 根
//   <config-dir>/manifests/mcp/*/server.json
//   <config-dir>/manifests/skills/*/SKILL.md
//
// colab-lab 读取优先级：环境变量 COLAB_LEASE_EXECUTOR_CONFIG > 该目录 >
// 镜像内 /app/executor.yaml；manifest 按 overlay 优先、镜像兜底解析。
// 配置与 manifest 禁放凭据；本文件所有写入口都会递归拒绝凭据字段。

const (
	// DefaultExecutorConfigDir 是 dash 看到的执行端配置目录。部署时把宿主
	// ~/.config/colab-lab/executor/ 挂到这个路径（见报告里的 -v 命令）。
	DefaultExecutorConfigDir = "/home/bridge/.config/colab-lab-executor"
	executorConfigName       = "executor.yaml"
	executorManifestsDirName = "manifests"
	executorBackupKeep       = 5
	// ExecutorApplyNote 是保存后的生效说明。文案留成常量：4791 的结论
	// （新租约生效 / 需重启）落地后只改这一处。
	ExecutorApplyNote = "保存后对新租约生效；已在运行的租约需重启或换租约后生效（生效口径待与 colab-lab 4791 对齐）"
)

// executorBuiltinDoc 是镜像内 executor.yaml 的只读快照：没有运行时配置时
// 页面展示它，保存后才在契约目录生成文件。内容与 colab-lab 仓库里的
// executor.yaml 保持一致（default/agents/mcp/skills/pi-plus 五个 profile）。
const executorBuiltinDoc = `{
  "default_profile": "default",
  "profiles": {
    "agents": {
      "agents": [
        {"manifest": "agents/pi.json"},
        {"enabled": true, "manifest": "agents/claude.json"},
        {"enabled": true, "manifest": "agents/qoder.json"},
        {"enabled": true, "manifest": "agents/codex.json"}
      ],
      "artifacts": [{"manifest": "artifacts/pi-acp-pkg.json"}],
      "default_model": "pi/1.8.0",
      "description": "pi + claude + qoder + codex（可选 agent 单元，显式选择才装）",
      "mcp": [],
      "skills": []
    },
    "default": {
      "agents": [{"manifest": "agents/pi.json"}],
      "artifacts": [{"manifest": "artifacts/pi-acp-pkg.json"}],
      "default_model": "pi/1.8.0",
      "description": "默认单 pi（+ 必需 pi-acp-pkg）",
      "mcp": [],
      "skills": []
    },
    "mcp": {
      "agents": [{"manifest": "agents/pi.json"}],
      "artifacts": [{"manifest": "artifacts/pi-acp-pkg.json"}],
      "default_model": "pi/1.8.0",
      "description": "pi + 官方 filesystem MCP server（server.json 清单）",
      "mcp": [{"enabled": true, "manifest": "mcp/server-filesystem/server.json"}],
      "skills": []
    },
    "pi-plus": {
      "agents": [
        {"manifest": "agents/pi.json"},
        {"enabled": true, "manifest": "agents/claude.json"},
        {"enabled": true, "manifest": "agents/qoder.json"},
        {"enabled": true, "manifest": "agents/codex.json"}
      ],
      "artifacts": [{"manifest": "artifacts/pi-acp-pkg.json"}],
      "default_model": "pi/1.8.0",
      "description": "pi + claude/qoder/codex + 两个 MCP 清单 + skill 样例（全部显式 opt-in）",
      "mcp": [
        {"enabled": true, "manifest": "mcp/executor-probe/server.json"},
        {"enabled": true, "manifest": "mcp/server-filesystem/server.json"}
      ],
      "skills": [{"dir": "skills/executor-probe", "enabled": true}]
    },
    "skills": {
      "agents": [{"manifest": "agents/pi.json"}],
      "artifacts": [{"manifest": "artifacts/pi-acp-pkg.json"}],
      "default_model": "pi/1.8.0",
      "description": "pi + executor-probe skill（三级渐进披露）",
      "mcp": [],
      "skills": [{"dir": "skills/executor-probe", "enabled": true}]
    }
  },
  "version": 1,
  "warmup": {"profiles": ["default"]}
}`

// execCatalogItem 是一个已知单元（镜像默认 + overlay 新增）。
type execCatalogItem struct {
	Key            string `json:"key"`
	Name           string `json:"name"`
	Section        string `json:"section"` // agents | mcp | skills | artifacts
	Manifest       string `json:"manifest,omitempty"`
	Dir            string `json:"dir,omitempty"`
	Description    string `json:"description,omitempty"`
	Required       bool   `json:"required"`
	EnabledDefault bool   `json:"enabled_default"`
	Source         string `json:"source"` // builtin | overlay | config
	Available      bool   `json:"available"`
	Error          string `json:"error,omitempty"`
}

// executorUnitView 是某个 profile 里一行可勾选单元。
type executorUnitView struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	Section     string `json:"section"`
	Manifest    string `json:"manifest,omitempty"`
	Dir         string `json:"dir,omitempty"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required"`
	Present     bool   `json:"present"`
	Enabled     bool   `json:"enabled"`
	Source      string `json:"source"`
	Available   bool   `json:"available"`
	Error       string `json:"error,omitempty"`
}

type executorProfileView struct {
	Name         string             `json:"name"`
	Description  string             `json:"description,omitempty"`
	DefaultModel string             `json:"default_model,omitempty"`
	Agents       []executorUnitView `json:"agents"`
	Artifacts    []executorUnitView `json:"artifacts"`
	MCP          []executorUnitView `json:"mcp"`
	Skills       []executorUnitView `json:"skills"`
}

type executorView struct {
	OK             bool                  `json:"ok"`
	ExecutorOn     bool                  `json:"executor_on"`
	Configured     bool                  `json:"configured"` // 运行时 executor.yaml 是否存在
	ConfigDir      string                `json:"config_dir"`
	ConfigPath     string                `json:"config_path"`
	Version        string                `json:"version"`
	DefaultProfile string                `json:"default_profile"`
	Profiles       []executorProfileView `json:"profiles"`
	Catalog        []execCatalogItem     `json:"catalog"`
	ApplyNote      string                `json:"apply_note"`
	Errors         []string              `json:"errors,omitempty"`
}

func defaultExecutorCatalog() []execCatalogItem {
	return []execCatalogItem{
		{Key: "agents/pi.json", Name: "pi", Section: "agents", Manifest: "agents/pi.json",
			Description: "pi 编码 agent（必需）", Required: true, EnabledDefault: true, Source: "builtin", Available: true},
		{Key: "agents/claude.json", Name: "claude", Section: "agents", Manifest: "agents/claude.json",
			Description: "Claude ACP（显式 opt-in）", Source: "builtin", Available: true},
		{Key: "agents/qoder.json", Name: "qoder", Section: "agents", Manifest: "agents/qoder.json",
			Description: "Qoder CLI（显式 opt-in）", Source: "builtin", Available: true},
		{Key: "agents/codex.json", Name: "codex", Section: "agents", Manifest: "agents/codex.json",
			Description: "Codex ACP（显式 opt-in）", Source: "builtin", Available: true},
		{Key: "artifacts/pi-acp-pkg.json", Name: "pi-acp-pkg", Section: "artifacts", Manifest: "artifacts/pi-acp-pkg.json",
			Description: "pi ACP 工件（必需）", Required: true, EnabledDefault: true, Source: "builtin", Available: true},
		{Key: "mcp/server-filesystem/server.json", Name: "server-filesystem", Section: "mcp", Manifest: "mcp/server-filesystem/server.json",
			Description: "官方 filesystem MCP server", Source: "builtin", Available: true},
		{Key: "mcp/executor-probe/server.json", Name: "executor-probe", Section: "mcp", Manifest: "mcp/executor-probe/server.json",
			Description: "executor-probe MCP 样例", Source: "builtin", Available: true},
		{Key: "skills/executor-probe", Name: "executor-probe", Section: "skills", Dir: "skills/executor-probe",
			Description: "executor-probe skill 样例", EnabledDefault: true, Source: "builtin", Available: true},
	}
}

func (c *Collector) executorConfigDir() string {
	if strings.TrimSpace(c.cfg.ExecutorConfigDir) != "" {
		return c.cfg.ExecutorConfigDir
	}
	return ExecutorConfigDirFromEnv()
}

// ExecutorConfigDirFromEnv 解析 BRIDGE_EXECUTOR_CONFIG_DIR，缺省用契约路径。
func ExecutorConfigDirFromEnv() string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_EXECUTOR_CONFIG_DIR")); v != "" {
		return v
	}
	return DefaultExecutorConfigDir
}

func (c *Collector) executorConfigPath() string {
	return filepath.Join(c.executorConfigDir(), executorConfigName)
}

func (c *Collector) executorManifestRoot() string {
	return filepath.Join(c.executorConfigDir(), executorManifestsDirName)
}

// parseExecutorDoc 读 YAML/JSON。executor.yaml 当前是 JSON 文件，但契约里
// 名字是 yaml，所以两种都接受。
func parseExecutorDoc(raw []byte) (map[string]any, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, fmt.Errorf("配置为空")
	}
	return doc, nil
}

func builtinExecutorDoc() map[string]any {
	doc, err := parseExecutorDoc([]byte(executorBuiltinDoc))
	if err != nil {
		// 内置常量是编译期资产，解析失败属于程序错误。
		panic("内置 executor.yaml 解析失败: " + err.Error())
	}
	return doc
}

// executorCatalog 合并镜像默认目录与 overlay 里新增/覆盖的 manifest。
func (c *Collector) executorCatalog() ([]execCatalogItem, []string) {
	items := defaultExecutorCatalog()
	byKey := map[string]int{}
	for i := range items {
		byKey[items[i].Key] = i
	}
	overlay, errs := scanExecutorOverlay(c.executorManifestRoot())
	for _, it := range overlay {
		if i, ok := byKey[it.Key]; ok {
			items[i] = it
		} else {
			byKey[it.Key] = len(items)
			items = append(items, it)
		}
	}
	return items, errs
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func asBool(v any) (bool, bool) {
	b, ok := v.(bool)
	return b, ok
}

// executorUnitKey 从一个 profile 条目里取稳定键（manifest 或 dir）。
func executorUnitKey(entry map[string]any) string {
	if m := strings.TrimSpace(asString(entry["manifest"])); m != "" {
		return m
	}
	return strings.TrimSpace(asString(entry["dir"]))
}

func entryEnabled(section string, entry map[string]any, item *execCatalogItem) bool {
	if b, ok := asBool(entry["enabled"]); ok {
		return b
	}
	if item != nil {
		return item.EnabledDefault
	}
	switch section {
	case "agents", "artifacts", "skills":
		return true
	default:
		return false
	}
}

func unitFromCatalog(item execCatalogItem, entry map[string]any, present bool) executorUnitView {
	enabled := false
	if present {
		enabled = entryEnabled(item.Section, entry, &item)
	}
	if item.Required {
		enabled = true
	}
	return executorUnitView{
		Key: item.Key, Name: item.Name, Section: item.Section,
		Manifest: item.Manifest, Dir: item.Dir, Description: item.Description,
		Required: item.Required, Present: present, Enabled: enabled,
		Source: item.Source, Available: item.Available, Error: item.Error,
	}
}

func (c *Collector) buildExecutorProfile(name string, p map[string]any, catalog []execCatalogItem) executorProfileView {
	out := executorProfileView{
		Name: name, Description: asString(p["description"]), DefaultModel: asString(p["default_model"]),
		Agents: []executorUnitView{}, Artifacts: []executorUnitView{}, MCP: []executorUnitView{}, Skills: []executorUnitView{},
	}
	sections := []string{"agents", "artifacts", "mcp", "skills"}
	for _, section := range sections {
		entries := map[string]map[string]any{}
		order := []string{}
		for _, row := range asSlice(p[section]) {
			entry := asMap(row)
			if entry == nil {
				continue
			}
			key := executorUnitKey(entry)
			if key == "" {
				continue
			}
			if _, ok := entries[key]; !ok {
				order = append(order, key)
			}
			entries[key] = entry
		}
		seen := map[string]bool{}
		units := []executorUnitView{}
		for _, item := range catalog {
			if item.Section != section {
				continue
			}
			entry, present := entries[item.Key]
			units = append(units, unitFromCatalog(item, entry, present))
			seen[item.Key] = true
		}
		// 配置里引用了 catalog 之外的 manifest：保留并展示，不让保存丢掉。
		for _, key := range order {
			if seen[key] {
				continue
			}
			entry := entries[key]
			item := c.catalogItemForEntry(section, key)
			u := unitFromCatalog(item, entry, true)
			u.Present = true
			u.Enabled = entryEnabled(section, entry, &item)
			units = append(units, u)
		}
		switch section {
		case "agents":
			out.Agents = units
		case "artifacts":
			out.Artifacts = units
		case "mcp":
			out.MCP = units
		case "skills":
			out.Skills = units
		}
	}
	return out
}

// catalogItemForEntry 给配置里出现的未知条目补一个描述；能找到 overlay
// 文件就读 name/description，否则只显示路径尾名。
func (c *Collector) catalogItemForEntry(section, key string) execCatalogItem {
	item := execCatalogItem{Key: key, Name: filepath.Base(key), Section: section, Source: "config"}
	if section == "skills" {
		item.Dir = key
		item.Name = filepath.Base(key)
	} else {
		item.Manifest = key
	}
	root := c.executorManifestRoot()
	var raw []byte
	var err error
	if section == "skills" {
		raw, err = os.ReadFile(filepath.Join(root, filepath.FromSlash(key), "SKILL.md"))
	} else {
		raw, err = os.ReadFile(filepath.Join(root, filepath.FromSlash(key)))
	}
	if err != nil {
		item.Error = "overlay 里找不到该 manifest，按镜像默认解析"
		return item
	}
	meta, name, derr := executorManifestMeta(section, raw)
	if derr != nil {
		item.Error = derr.Error()
		return item
	}
	if name != "" {
		item.Name = name
	}
	if d := asString(meta["description"]); d != "" {
		item.Description = d
	}
	if b, ok := asBool(meta["enabled"]); ok {
		item.EnabledDefault = b
	}
	item.Available = true
	item.Source = "overlay"
	return item
}

// executorViewOf 构造页面/API 的读模型。磁盘是唯一事实源；文件不存在时
// 用内置快照，只读展示。
func (c *Collector) executorViewOf() executorView {
	dir := c.executorConfigDir()
	path := c.executorConfigPath()
	v := executorView{
		OK: true, ExecutorOn: true, ConfigDir: dir, ConfigPath: path,
		ApplyNote: ExecutorApplyNote, Profiles: []executorProfileView{}, Errors: []string{},
	}
	catalog, errs := c.executorCatalog()
	v.Catalog = catalog
	v.Errors = append(v.Errors, errs...)

	doc := builtinExecutorDoc()
	if raw, err := os.ReadFile(path); err == nil {
		v.Configured = true
		parsed, perr := parseExecutorDoc(raw)
		if perr != nil {
			v.Errors = append(v.Errors, "读取 executor.yaml 失败："+perr.Error()+"（下面展示内置默认值）")
		} else {
			doc = parsed
		}
	} else if !os.IsNotExist(err) {
		v.Errors = append(v.Errors, "读取 executor.yaml 失败："+err.Error()+"（下面展示内置默认值）")
	}
	if st, err := fileStampOf(path); err == nil {
		v.Version = st.etag()
	}

	if d := asString(doc["default_profile"]); d != "" {
		v.DefaultProfile = d
	}
	profiles := asMap(doc["profiles"])
	names := make([]string, 0, len(profiles))
	for name := range profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		v.Profiles = append(v.Profiles, c.buildExecutorProfile(name, asMap(profiles[name]), catalog))
	}
	if v.DefaultProfile == "" && len(v.Profiles) > 0 {
		v.DefaultProfile = v.Profiles[0].Name
	}
	return v
}

func (c *Collector) handleExecutorConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSON(w, c.executorViewOf())
		return
	}
	if r.Method != http.MethodPost {
		writeJSONStatus(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "只接受 GET / POST"})
		return
	}
	if !c.requireAdmin(w, r, "executor-install", "save") {
		return
	}
	var req executorSaveRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json"})
		return
	}
	if req.Op != "" && req.Op != "save" {
		writeJSONStatus(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "op 只能是 save"})
		return
	}
	path := c.executorConfigPath()
	err := c.withExecutorWrite(path, req.Expected, func() error {
		return c.saveExecutorConfig(path, req)
	})
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errConfigConflict) {
			status = http.StatusConflict
		}
		c.audit(r, "executor-install", "save", false, err.Error())
		writeJSONStatus(w, status, map[string]any{
			"ok": false, "error": err.Error(), "conflict": status == http.StatusConflict,
			"version": c.executorVersion(path),
		})
		return
	}
	c.audit(r, "executor-install", "save", true, "")
	writeJSON(w, c.executorViewOf())
}

func (c *Collector) executorVersion(path string) string {
	st, err := fileStampOf(path)
	if err != nil {
		return ""
	}
	return st.etag()
}
