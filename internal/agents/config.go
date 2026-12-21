package agents

// 配置渲染 + schema 校验：把远端配置文件（providers.json / config.json /
// config.toml / settings.json）的生成与校验收敛到驱动声明里。
//
// 原则：写入前校验、失败信息只带 key 路径不带值；任何配置缺失/格式漂移都
// fail-closed，不注册半成品。

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	bridgeconfig "github.com/stickland1101/bridge/internal/config"
)

// AuthMaterial 是渲染配置时可用的认证材料（密钥值不进错误/日志）。
type AuthMaterial struct {
	Key     string
	BaseURL string
}

// RenderConfigs 逐个渲染并校验驱动的配置文件，返回 localName -> 内容。
func RenderConfigs(d Driver, auth AuthMaterial) (map[string][]byte, error) {
	out := make(map[string][]byte, len(d.Configs))
	for _, cf := range d.Configs {
		if strings.TrimSpace(cf.LocalName) == "" {
			return nil, fmt.Errorf("%s: 配置缺少 LocalName", d.RegistryID)
		}
		var raw []byte
		var err error
		if cf.Render != nil {
			raw, err = cf.Render(auth, d)
		} else {
			raw = []byte(cf.Template)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", cf.LocalName, err)
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			return nil, fmt.Errorf("%s: 内容为空", cf.LocalName)
		}
		if cf.Validate != nil {
			if err := cf.Validate(raw); err != nil {
				return nil, fmt.Errorf("%s: %w", cf.LocalName, err)
			}
		}
		out[cf.LocalName] = raw
	}
	return out, nil
}

// ValidateConfigs 对已渲染的内容再校验一遍（spec 渲染后再走一次，防止改坏）。
func ValidateConfigs(d Driver, rendered map[string][]byte) error {
	for _, cf := range d.Configs {
		if cf.Validate == nil {
			continue
		}
		raw, ok := rendered[cf.LocalName]
		if !ok {
			return fmt.Errorf("%s: 缺少渲染结果", cf.LocalName)
		}
		if err := cf.Validate(raw); err != nil {
			return fmt.Errorf("%s: %w", cf.LocalName, err)
		}
	}
	return nil
}

// AgentConfigDir 返回控制面配置文件目录：~/.local/state/bridge/agent-configs/<id>/。
func AgentConfigDir(id string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "state", "bridge", "agent-configs", id)
}

// AgentConfigManifest 是 acp-remote 读取的配置清单文件名。
const AgentConfigManifest = "agent-configs.json"

// configManifestEntry 是配置清单的一行；sha256 用于推送前后校验。
type configManifestEntry struct {
	Remote string `json:"remote"`
	File   string `json:"file"`
	Mode   string `json:"mode"`
	SHA256 string `json:"sha256"`
}

// WriteAgentConfigs 渲染并写盘（0600），同时写 manifest（含 sha256）。
func WriteAgentConfigs(d Driver, auth AuthMaterial, dir string) (map[string][]byte, error) {
	rendered, err := RenderConfigs(d, auth)
	if err != nil {
		return nil, err
	}
	if dir == "" {
		return nil, fmt.Errorf("配置目录为空")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建配置目录 %s: %w", dir, err)
	}
	entries := make([]configManifestEntry, 0, len(d.Configs))
	for _, cf := range d.Configs {
		raw := rendered[cf.LocalName]
		mode := cf.Mode
		if mode == "" {
			mode = "0600"
		}
		path := filepath.Join(dir, cf.LocalName)
		if err := writeFileAtomic(path, raw, 0o600); err != nil {
			return nil, fmt.Errorf("写配置 %s: %w", path, err)
		}
		sum := sha256.Sum256(raw)
		entries = append(entries, configManifestEntry{
			Remote: cf.RemotePath,
			File:   cf.LocalName,
			Mode:   mode,
			SHA256: hex.EncodeToString(sum[:]),
		})
	}
	manifest, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic(filepath.Join(dir, AgentConfigManifest), append(manifest, '\n'), 0o600); err != nil {
		return nil, fmt.Errorf("写配置清单: %w", err)
	}
	return rendered, nil
}

func writeFileAtomic(path string, raw []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".cfg-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(mode); err != nil {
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

// ---- JSON helpers ----

func decodeJSONObject(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("JSON 解析失败: %w", err)
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("顶层必须是对象")
	}
	return obj, nil
}

func jsonObject(m map[string]any, key string) (map[string]any, bool) {
	v, ok := m[key].(map[string]any)
	return v, ok
}

func isEnvRef(s string) bool {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "$") && len(s) > 1 {
		return true
	}
	if strings.HasPrefix(s, "{env:") && strings.HasSuffix(s, "}") && len(s) > len("{env:}") {
		return true
	}
	// cred://<entry>（或 {cred:entry}）由控制面启动时经密钥库解析，值只经
	// 进程环境/0600 临时 env 文件注入；配置文件里永远不落明文密钥。
	if strings.HasPrefix(s, "cred://") && len(s) > len("cred://") {
		return isCredEntryName(strings.TrimPrefix(s, "cred://"))
	}
	if strings.HasPrefix(s, "{cred:") && strings.HasSuffix(s, "}") && len(s) > len("{cred:}") {
		return isCredEntryName(strings.TrimSuffix(strings.TrimPrefix(s, "{cred:"), "}"))
	}
	return false
}

func isCredEntryName(entry string) bool {
	if entry == "" || entry != strings.TrimSpace(entry) {
		return false
	}
	for _, r := range entry {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// ---- command-code ----

const (
	commandCodeBaseURL = "https://gptload.stickland.top/v1"

	// gatewayFlashModel 是网关当前存活的默认模型 id（单一来源见 internal/config）。
	// 避免再写死已下线的 deepseek-flash；codex 可用 BRIDGE_CODEX_MODEL 覆盖。
	gatewayFlashModel = bridgeconfig.DefaultGatewayFlashModel
)

func validateCommandCodeProviders(raw []byte) error {
	root, err := decodeJSONObject(raw)
	if err != nil {
		return err
	}
	provs, ok := jsonObject(root, "providers")
	if !ok {
		return fmt.Errorf("providers 必须是对象")
	}
	gp, ok := jsonObject(provs, "gptload")
	if !ok {
		return fmt.Errorf("providers.gptload 必须是对象")
	}
	models, ok := jsonObject(gp, "models")
	if !ok {
		return fmt.Errorf("providers.gptload.models 必须是对象（CLI 只解析对象式 models；数组式会被静默跳过）")
	}
	if _, ok := models[gatewayFlashModel]; !ok {
		return fmt.Errorf("providers.gptload.models 缺少 %s", gatewayFlashModel)
	}
	apiKey, _ := gp["apiKey"].(string)
	if !isEnvRef(apiKey) {
		return fmt.Errorf("providers.gptload.apiKey 必须是 $ENV_VAR 或 {env:VAR} 引用，不能是裸密钥")
	}
	headers, ok := jsonObject(gp, "headers")
	if !ok {
		return fmt.Errorf("providers.gptload.headers 必须是对象")
	}
	if v, _ := headers["x-opencode-session"].(string); strings.TrimSpace(v) == "" {
		return fmt.Errorf("providers.gptload.headers.x-opencode-session 必须存在且非空")
	}
	base, _ := gp["baseURL"].(string)
	if strings.TrimSpace(base) != commandCodeBaseURL {
		return fmt.Errorf("providers.gptload.baseURL 必须等于驱动的网关入口")
	}
	return nil
}

func validateCommandCodeConfig(raw []byte) error {
	root, err := decodeJSONObject(raw)
	if err != nil {
		return err
	}
	if got, _ := root["model"].(string); got != commandCodeModel {
		return fmt.Errorf("model 必须等于 %s", commandCodeModel)
	}
	return nil
}

func renderCommandCodeProviders(auth AuthMaterial, _ Driver) ([]byte, error) {
	base := strings.TrimSpace(auth.BaseURL)
	if base == "" {
		base = commandCodeBaseURL
	}
	cfg := map[string]any{
		"providers": map[string]any{
			"gptload": map[string]any{
				"api":     "openai-completions",
				"baseURL": base,
				"apiKey":  "$COMMAND_CODE_GPTLOAD_API_KEY",
				"headers": map[string]string{
					"x-opencode-session": commandCodeSession,
				},
				"models": map[string]any{
					gatewayFlashModel: map[string]any{},
				},
			},
		},
	}
	return json.MarshalIndent(cfg, "", "  ")
}

// commandCodeSession 是 gptload 要求的固定会话头（非密钥）。
const commandCodeSession = "00000000-0000-4000-8000-000000000001"

// ---- pi ----
//
// pi 的 models 在该 schema 下是数组（与 command-code 相反），必须按 agent 分开校验。

func validatePiModels(raw []byte) error {
	root, err := decodeJSONObject(raw)
	if err != nil {
		return err
	}
	provs, ok := jsonObject(root, "providers")
	if !ok {
		return fmt.Errorf("providers 必须是对象")
	}
	gp, ok := jsonObject(provs, "gptload")
	if !ok {
		return fmt.Errorf("providers.gptload 必须是对象")
	}
	if _, ok := gp["models"].([]any); !ok {
		return fmt.Errorf("providers.gptload.models 必须是数组（pi schema）")
	}
	if v, exists := gp["apiKey"]; exists {
		key, ok := v.(string)
		if !ok || !isEnvRef(key) {
			return fmt.Errorf("providers.gptload.apiKey 必须是 $ENV_VAR、{env:VAR} 或 cred://ENTRY 引用，不能是裸密钥")
		}
	}
	headers, ok := jsonObject(gp, "headers")
	if !ok {
		return fmt.Errorf("providers.gptload.headers 必须是对象")
	}
	if v, _ := headers["x-opencode-session"].(string); strings.TrimSpace(v) == "" {
		return fmt.Errorf("providers.gptload.headers.x-opencode-session 必须存在且非空")
	}
	return nil
}

func validatePiSettings(raw []byte) error {
	root, err := decodeJSONObject(raw)
	if err != nil {
		return err
	}
	for _, k := range []string{"defaultProvider", "defaultModel"} {
		if v, _ := root[k].(string); strings.TrimSpace(v) == "" {
			return fmt.Errorf("%s 必须非空", k)
		}
	}
	return nil
}

func validatePiAuth(raw []byte) error {
	root, err := decodeJSONObject(raw)
	if err != nil {
		return err
	}
	if len(root) == 0 {
		return fmt.Errorf("auth.json 至少需要一个 provider 条目")
	}
	for name, raw := range root {
		prov, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		for _, field := range []string{"key", "apiKey", "token"} {
			v, exists := prov[field]
			if !exists {
				continue
			}
			key, ok := v.(string)
			if !ok || !isEnvRef(key) {
				return fmt.Errorf("auth.json[%s].%s 必须是 $ENV_VAR、{env:VAR} 或 cred://ENTRY 引用，不能是裸密钥", name, field)
			}
		}
	}
	return nil
}

// ---- codex ----

// codexModelForEnv 解析 codex-remote 当前生效模型：BRIDGE_CODEX_MODEL 可覆盖，
// 未设/为空时回落到 gatewayFlashModel。渲染与校验共用同一解析，保证一致。
func codexModelForEnv() (string, error) {
	model, err := bridgeconfig.ResolveCodexModel(os.LookupEnv)
	if err != nil {
		return "", fmt.Errorf("解析 codex 模型配置: %w", err)
	}
	return model, nil
}

func validateCodexConfig(raw []byte) error {
	s := string(raw)
	for _, key := range []string{"model_provider", "model", "base_url", "wire_api", "env_key", "http_headers"} {
		if !tomlHasKey(s, key) {
			return fmt.Errorf("config.toml 缺少 %s", key)
		}
	}
	for _, h := range []string{"x-opencode-session", "User-Agent"} {
		if !strings.Contains(s, h) {
			return fmt.Errorf("config.toml 的 http_headers 缺少 %s", h)
		}
	}
	// 只校验 key 存在还不够：手改/旧租约遗留的已下线模型也能混过校验，
	// 下次 create 就继续跑死模型。这里与 command-code 的 validate 保持一致，
	// 精确要求当前生效模型（BRIDGE_CODEX_MODEL 覆盖值或默认 gatewayFlashModel）。
	want, err := codexModelForEnv()
	if err != nil {
		return err
	}
	model, ok := tomlStringValue(s, "model")
	if !ok {
		return fmt.Errorf("config.toml 的 model 必须是字符串")
	}
	if model != want {
		return fmt.Errorf("config.toml 的 model 必须是 %s（当前 %q；可用 %s 覆盖默认）", want, model, bridgeconfig.EnvCodexModel)
	}
	return nil
}

func tomlHasKey(s, key string) bool {
	_, ok := tomlStringValue(s, key)
	if ok {
		return true
	}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, key) {
			rest := strings.TrimSpace(strings.TrimPrefix(line, key))
			if strings.HasPrefix(rest, "=") {
				return true
			}
		}
	}
	return false
}

// tomlStringValue 读取顶层 `key = "value"` 的字符串值（仅用于本文件的简单 schema）。
func tomlStringValue(s, key string) (string, bool) {
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, key) {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(line, key))
		if !strings.HasPrefix(rest, "=") {
			continue
		}
		rest = strings.TrimSpace(strings.TrimPrefix(rest, "="))
		if len(rest) < 2 || rest[0] != '"' {
			return "", false
		}
		var b strings.Builder
		escaped := false
		for _, r := range rest[1:] {
			if escaped {
				b.WriteRune(r)
				escaped = false
				continue
			}
			switch r {
			case '\\':
				escaped = true
			case '"':
				return b.String(), true
			default:
				b.WriteRune(r)
			}
		}
	}
	return "", false
}

func renderCodexConfig(auth AuthMaterial, _ Driver) ([]byte, error) {
	base := strings.TrimSpace(auth.BaseURL)
	if base == "" {
		base = "https://gptload.stickland.top/v1"
	}
	model, err := codexModelForEnv()
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString("model_provider = \"gptload\"\n")
	b.WriteString("model = \"" + model + "\"\n\n")
	b.WriteString("[model_providers.gptload]\n")
	b.WriteString("name = \"gptload\"\n")
	b.WriteString("base_url = \"" + base + "\"\n")
	b.WriteString("wire_api = \"responses\"\n")
	b.WriteString("env_key = \"CODEX_GPTLOAD_API_KEY\"\n")
	b.WriteString("http_headers = { \"x-opencode-session\" = \"" + commandCodeSession + "\", \"User-Agent\" = \"pi/1.0\" }\n")
	return []byte(b.String()), nil
}

// ---- antigravity ----

func validateAntigravitySettings(raw []byte) error {
	root, err := decodeJSONObject(raw)
	if err != nil {
		return err
	}
	auth, ok := jsonObject(root, "auth")
	if !ok {
		return fmt.Errorf("auth 必须是对象")
	}
	if got, _ := auth["type"].(string); got != "gateway" {
		return fmt.Errorf("auth.type 必须是 gateway")
	}
	return nil
}

// probeTimeout 返回探针超时（默认 30s）。
func probeTimeout(p Probe) time.Duration {
	if p.Timeout > 0 {
		return p.Timeout
	}
	return 30 * time.Second
}
