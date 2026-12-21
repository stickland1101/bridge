package dash

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// executorSaveRequest 是 POST /api/executor/config 的请求体。
//
// 前端回送完整 profile 列表（每个单元带 present/enabled）：present=false 且
// enabled=false 的单元不会写进文件，因此“只打开页面再保存”不会把镜像默认
// profile 膨胀成一堆 disabled 条目。
type executorSaveRequest struct {
	Op             string                          `json:"op"`
	Expected       string                          `json:"expected"`
	DefaultProfile string                          `json:"default_profile"`
	Profiles       map[string]executorProfileInput `json:"profiles"`
}

type executorProfileInput struct {
	Description  string              `json:"description"`
	DefaultModel string              `json:"default_model"`
	Agents       []executorUnitInput `json:"agents"`
	Artifacts    []executorUnitInput `json:"artifacts"`
	MCP          []executorUnitInput `json:"mcp"`
	Skills       []executorUnitInput `json:"skills"`
}

type executorUnitInput struct {
	Key      string `json:"key"`
	Manifest string `json:"manifest"`
	Dir      string `json:"dir"`
	Present  bool   `json:"present"`
	Enabled  bool   `json:"enabled"`
}

func (c *Collector) withExecutorWrite(path, expected string, fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("创建执行端配置目录失败：%w", err)
	}
	c.syncMu.Lock()
	defer c.syncMu.Unlock()
	unlock, err := lockConfigFile(path)
	if err != nil {
		return fmt.Errorf("获取 executor.yaml 写锁失败：%w", err)
	}
	defer unlock()
	cur := c.executorVersion(path)
	if expected != "" && expected != cur {
		return fmt.Errorf("%w：executor.yaml 已被其他页面或实例修改（提交版本 %s，当前版本 %s），请刷新后重试",
			errConfigConflict, expected, cur)
	}
	return fn()
}

func (c *Collector) saveExecutorConfig(path string, req executorSaveRequest) error {
	if len(req.Profiles) == 0 {
		return fmt.Errorf("缺少 profiles")
	}
	if strings.TrimSpace(req.DefaultProfile) == "" {
		return fmt.Errorf("缺少 default_profile")
	}
	for name := range req.Profiles {
		if !executorProfileNameRe.MatchString(name) {
			return fmt.Errorf("profile 名 %q 非法：只能用小写字母、数字、连字符", name)
		}
	}

	base := builtinExecutorDoc()
	if raw, err := os.ReadFile(path); err == nil {
		parsed, perr := parseExecutorDoc(raw)
		if perr != nil {
			return fmt.Errorf("现有 executor.yaml 解析失败，拒绝覆盖：%w", perr)
		}
		base = parsed
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("读取现有 executor.yaml 失败：%w", err)
	}
	profilesBase := asMap(base["profiles"])
	if profilesBase == nil {
		profilesBase = map[string]any{}
	}

	for name, in := range req.Profiles {
		pm := map[string]any{}
		if old := asMap(profilesBase[name]); old != nil {
			for k, v := range old {
				pm[k] = v
			}
		}
		pm["description"] = strings.TrimSpace(in.Description)
		if strings.TrimSpace(in.DefaultModel) != "" {
			pm["default_model"] = strings.TrimSpace(in.DefaultModel)
		} else {
			delete(pm, "default_model")
		}
		existing := map[string]map[string]map[string]any{}
		for _, section := range []string{"agents", "artifacts", "mcp", "skills"} {
			existing[section] = entriesByKey(pm[section])
		}
		var err error
		if pm["agents"], err = buildExecutorUnits("agents", in.Agents, existing["agents"]); err != nil {
			return fmt.Errorf("profile %s agents: %w", name, err)
		}
		if pm["artifacts"], err = buildExecutorUnits("artifacts", in.Artifacts, existing["artifacts"]); err != nil {
			return fmt.Errorf("profile %s artifacts: %w", name, err)
		}
		if pm["mcp"], err = buildExecutorUnits("mcp", in.MCP, existing["mcp"]); err != nil {
			return fmt.Errorf("profile %s mcp: %w", name, err)
		}
		if pm["skills"], err = buildExecutorUnits("skills", in.Skills, existing["skills"]); err != nil {
			return fmt.Errorf("profile %s skills: %w", name, err)
		}
		profilesBase[name] = pm
	}

	base["version"] = 1
	base["default_profile"] = strings.TrimSpace(req.DefaultProfile)
	base["profiles"] = profilesBase
	if err := validateExecutorDoc(base); err != nil {
		return err
	}
	out, err := json.MarshalIndent(base, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	if _, err := backupFileKeep(path, executorBackupKeep); err != nil {
		return fmt.Errorf("备份 executor.yaml 失败：%w", err)
	}
	if err := atomicWriteFile(path, out); err != nil {
		return fmt.Errorf("写入 executor.yaml 失败：%w", err)
	}
	return nil
}

func entriesByKey(v any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, row := range asSlice(v) {
		entry := asMap(row)
		if entry == nil {
			continue
		}
		if key := executorUnitKey(entry); key != "" {
			out[key] = entry
		}
	}
	return out
}

func requiredExecutorUnit(section, key string) bool {
	switch section {
	case "agents":
		return key == "agents/pi.json"
	case "artifacts":
		return key == "artifacts/pi-acp-pkg.json"
	}
	return false
}

// buildExecutorUnits 把 UI 的勾选状态落成 executor.yaml 的 section 数组：
//   - 必需单元永远写 enabled=true；
//   - 本来不存在且未勾选的单元不写（避免无意义膨胀）；
//   - 原本存在、这次取消勾选的单元写 enabled=false（显式停用）；
//   - 同 key 的旧条目字段原样保留，只改 enabled。
func buildExecutorUnits(section string, inputs []executorUnitInput, existing map[string]map[string]any) ([]any, error) {
	out := []any{}
	seen := map[string]bool{}
	for _, in := range inputs {
		manifest := strings.TrimSpace(in.Manifest)
		dir := strings.TrimSpace(in.Dir)
		key := manifest
		if section == "skills" {
			key = dir
		}
		if key == "" {
			if in.Enabled || in.Present {
				return nil, fmt.Errorf("单元缺少 %s", map[bool]string{true: "dir", false: "manifest"}[section == "skills"])
			}
			continue
		}
		if err := validateExecutorRelPath(key); err != nil {
			return nil, err
		}
		if seen[key] {
			return nil, fmt.Errorf("单元重复：%q", key)
		}
		required := requiredExecutorUnit(section, key)
		enabled := in.Enabled || required
		if !in.Present && !enabled {
			continue
		}
		entry := map[string]any{}
		if old := existing[key]; old != nil {
			for k, v := range old {
				entry[k] = v
			}
		}
		if section == "skills" {
			entry["dir"] = dir
			delete(entry, "manifest")
		} else {
			entry["manifest"] = manifest
			delete(entry, "dir")
		}
		entry["enabled"] = enabled
		if err := assertNoCredentials(entry, "executor."+section+"."+key); err != nil {
			return nil, err
		}
		out = append(out, entry)
		seen[key] = true
	}
	// pi / pi-acp-pkg 是 loader 的硬依赖；无论 UI 传什么，都补齐并锁成 enabled。
	for _, need := range []struct{ section, key string }{
		{"agents", "agents/pi.json"},
		{"artifacts", "artifacts/pi-acp-pkg.json"},
	} {
		if need.section != section || seen[need.key] {
			continue
		}
		entry := map[string]any{"manifest": need.key, "enabled": true}
		if old := existing[need.key]; old != nil {
			entry = map[string]any{}
			for k, v := range old {
				entry[k] = v
			}
			entry["manifest"] = need.key
			entry["enabled"] = true
		}
		out = append(out, entry)
		seen[need.key] = true
	}
	return out, nil
}

func validateExecutorRelPath(p string) error {
	p = strings.TrimSpace(p)
	if p == "" {
		return fmt.Errorf("路径为空")
	}
	if filepath.IsAbs(p) || strings.Contains(p, "\\") {
		return fmt.Errorf("路径必须是 overlay 内的相对路径：%q", p)
	}
	clean := path.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("路径不能越出 overlay 目录：%q", p)
	}
	return nil
}

func versionIsOne(v any) bool {
	switch n := v.(type) {
	case int:
		return n == 1
	case int64:
		return n == 1
	case float64:
		return n == 1
	case json.Number:
		return n.String() == "1"
	case string:
		return strings.TrimSpace(n) == "1"
	}
	return false
}

func validateExecutorDoc(doc map[string]any) error {
	if err := assertNoCredentials(doc, "executor"); err != nil {
		return err
	}
	if !versionIsOne(doc["version"]) {
		return fmt.Errorf("executor 配置 version 只支持 1")
	}
	profiles := asMap(doc["profiles"])
	if len(profiles) == 0 {
		return fmt.Errorf("executor 配置缺少 profiles")
	}
	defaultProfile := strings.TrimSpace(asString(doc["default_profile"]))
	if defaultProfile == "" {
		return fmt.Errorf("executor 配置缺少 default_profile")
	}
	if _, ok := profiles[defaultProfile]; !ok {
		return fmt.Errorf("default_profile %q 不在 profiles 中", defaultProfile)
	}
	for name, raw := range profiles {
		if !executorProfileNameRe.MatchString(name) {
			return fmt.Errorf("profile 名 %q 非法：只能用小写字母、数字、连字符", name)
		}
		p := asMap(raw)
		if p == nil {
			return fmt.Errorf("profile %q 必须是映射", name)
		}
		for _, section := range []string{"agents", "artifacts", "mcp", "skills"} {
			rowsAny, ok := p[section]
			if !ok || rowsAny == nil {
				continue
			}
			rows := asSlice(rowsAny)
			if rows == nil {
				return fmt.Errorf("profile %q.%s 必须是列表", name, section)
			}
			seen := map[string]bool{}
			for i, row := range rows {
				entry := asMap(row)
				if entry == nil {
					return fmt.Errorf("profile %q.%s[%d] 必须是映射", name, section, i)
				}
				key := executorUnitKey(entry)
				if key == "" {
					return fmt.Errorf("profile %q.%s[%d] 缺少 manifest/dir", name, section, i)
				}
				if err := validateExecutorRelPath(key); err != nil {
					return fmt.Errorf("profile %q.%s[%d]: %w", name, section, i, err)
				}
				if seen[key] {
					return fmt.Errorf("profile %q.%s 单元重复：%q", name, section, key)
				}
				seen[key] = true
				if err := assertNoCredentials(entry, fmt.Sprintf("executor.profiles.%s.%s[%d]", name, section, i)); err != nil {
					return err
				}
			}
		}
		if !profileHasManifest(p, "agents", "agents/pi.json") {
			return fmt.Errorf("profile %q 缺少必需单元 pi（agents/pi.json）", name)
		}
		if !profileHasManifest(p, "artifacts", "artifacts/pi-acp-pkg.json") {
			return fmt.Errorf("profile %q 缺少必需工件 pi-acp-pkg（artifacts/pi-acp-pkg.json）", name)
		}
	}
	if warm := asMap(doc["warmup"]); warm != nil {
		for _, target := range asSlice(warm["profiles"]) {
			if _, ok := profiles[asString(target)]; !ok {
				return fmt.Errorf("warmup.profiles 引用了不存在的 profile: %q", asString(target))
			}
		}
	}
	return nil
}

func profileHasManifest(p map[string]any, section, manifest string) bool {
	for _, row := range asSlice(p[section]) {
		if entry := asMap(row); entry != nil {
			if strings.TrimSpace(asString(entry["manifest"])) == manifest {
				return true
			}
		}
	}
	return false
}
