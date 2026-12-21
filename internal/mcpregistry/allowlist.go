package mcpregistry

import (
	"fmt"
	"strings"
)

// DenyReason 说明 allow-list 拒绝的原因，错误文本里会带出。
type DenyReason string

const (
	// ReasonUnknownEndpoint 表示调用方给出的 endpoint 没有配置。
	ReasonUnknownEndpoint DenyReason = "unknown endpoint"
	// ReasonHostOnly 表示工具属于部署/密钥类宿主专属工具，默认拒绝远端调用。
	ReasonHostOnly DenyReason = "host-only tool (deploy/secret/credential class); remote agents may not call it"
	// ReasonNotAllowed 表示工具不在该 endpoint 的白名单里。
	ReasonNotAllowed DenyReason = "tool not in endpoint allow-list"
	// ReasonUnknownTool 表示工具不在注册表里（Decide 的记录存在性判定）。
	ReasonUnknownTool DenyReason = "unknown tool (not in registry)"
	// ReasonBackendNotAllowed 表示 backend 不在该 endpoint 允许范围。
	ReasonBackendNotAllowed DenyReason = "backend not allowed for endpoint"
	// ReasonRuntimeNotAllowed 表示 runtime 不在该 endpoint 允许范围。
	ReasonRuntimeNotAllowed DenyReason = "runtime not allowed for endpoint"
)

// hostOnlyMarkers 是宿主专属工具的判定标记（不区分大小写，子串匹配）。
// 覆盖需求点名的 deploy / secret / credential / api-key 及其常见写法。
var hostOnlyMarkers = []string{
	"deploy", "secret", "credential", "api-key", "api_key", "apikey",
	"private-key", "private_key", "privkey",
}

// IsHostOnlyTool 判断工具是否为宿主专属工具（部署、密钥/凭证类）。
//
// 规则：工具名小写后包含 hostOnlyMarkers 中任一子串即为宿主专属。
// 例如 deploy_prod、delete-secret、issue_credential、get-api-key 都会命中。
func IsHostOnlyTool(toolName string) bool {
	lower := strings.ToLower(toolName)
	for _, marker := range hostOnlyMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// AuthRef 是端点认证信息的引用，不存明文凭据：
// 只记录认证方式、凭据存储引用名和可选 header 名。
type AuthRef struct {
	Scheme    string `json:"scheme,omitempty"`    // 如 "bearer" / "api-key" / "none"
	SecretRef string `json:"secretRef,omitempty"` // 指向密钥存储的引用名
	Header    string `json:"header,omitempty"`    // 如 "Authorization"
}

// Endpoint 是一个 A2A 端点的调用白名单配置（形态参考 Strands
// makeA2AClient 的 allowedEndpoints + 每端点认证，以及 ADK 的
// tool_filter / tool_name_prefix）。
type Endpoint struct {
	// Name 是端点标识，Allow 的第一个参数按它匹配；URL 也可作为别名匹配。
	Name string `json:"name"`
	// URL 是端点地址，可选。
	URL string `json:"url,omitempty"`
	// AllowedTools 是精确允许的工具名列表。
	AllowedTools []string `json:"allowedTools,omitempty"`
	// AllowedPrefixes 是允许的工具名前缀（ADK tool_name_prefix 形态）。
	AllowedPrefixes []string `json:"allowedPrefixes,omitempty"`
	// AllowedBackends 非空时，backend 必须在此列表内。
	AllowedBackends []string `json:"allowedBackends,omitempty"`
	// AllowedRuntimes 非空时，runtime 必须在此列表内。
	AllowedRuntimes []string `json:"allowedRuntimes,omitempty"`
	// Auth 是该端点的认证引用。
	Auth AuthRef `json:"auth"`
	// AllowHostOnly 为 true 时才允许宿主专属工具通过（默认 false）。
	AllowHostOnly bool `json:"allowHostOnly,omitempty"`
}

// Policy 是每端点 allow-list 的集合。白名单语义：工具名既不在
// AllowedTools 也不匹配 AllowedPrefixes 时一律拒绝。
type Policy struct {
	byName map[string]Endpoint
	byURL  map[string]Endpoint
}

// DeniedError 是 allow-list 拒绝时返回的明确错误，包含被拒工具名与原因。
type DeniedError struct {
	Endpoint string
	Backend  string
	Runtime  string
	ToolName string
	Reason   DenyReason
}

// Error 实现 error，错误文本包含工具名、端点与拒绝原因。
func (e *DeniedError) Error() string {
	return fmt.Sprintf("mcpregistry: tool %q denied for endpoint %q (backend %q, runtime %q): %s",
		e.ToolName, e.Endpoint, e.Backend, e.Runtime, e.Reason)
}

// NewPolicy 用端点配置构造白名单策略；名称或 URL 重复、名称为空都会报错。
func NewPolicy(endpoints ...Endpoint) (*Policy, error) {
	p := &Policy{
		byName: make(map[string]Endpoint, len(endpoints)),
		byURL:  make(map[string]Endpoint, len(endpoints)),
	}
	for _, ep := range endpoints {
		if strings.TrimSpace(ep.Name) == "" {
			return nil, fmt.Errorf("mcpregistry: endpoint with empty name")
		}
		if _, dup := p.byName[ep.Name]; dup {
			return nil, fmt.Errorf("mcpregistry: duplicate endpoint name %q", ep.Name)
		}
		p.byName[ep.Name] = ep
		if ep.URL != "" {
			if _, dup := p.byURL[ep.URL]; dup {
				return nil, fmt.Errorf("mcpregistry: duplicate endpoint URL %q", ep.URL)
			}
			p.byURL[ep.URL] = ep
		}
	}
	return p, nil
}

// Allow 判定某端点下的工具调用是否允许。允许时返回 (true, nil)；
// 拒绝时返回 (false, *DeniedError)，错误里写明被拒工具名与原因
// （host-only / not-in-allow-list / unknown-endpoint / backend/runtime 越界）。
//
// 判定顺序：端点存在 → 宿主专属工具（AllowHostOnly 可豁免）→
// backend 范围 → runtime 范围 → 白名单（精确名或前缀）。
func (p *Policy) Allow(endpoint, backend, runtime, toolName string) (bool, error) {
	ep, ok := p.lookup(endpoint)
	if !ok {
		return false, &DeniedError{Endpoint: endpoint, Backend: backend, Runtime: runtime, ToolName: toolName, Reason: ReasonUnknownEndpoint}
	}
	if toolName == "" {
		return false, &DeniedError{Endpoint: endpoint, Backend: backend, Runtime: runtime, ToolName: toolName, Reason: ReasonNotAllowed}
	}
	if !ep.AllowHostOnly && IsHostOnlyTool(toolName) {
		return false, &DeniedError{Endpoint: endpoint, Backend: backend, Runtime: runtime, ToolName: toolName, Reason: ReasonHostOnly}
	}
	if len(ep.AllowedBackends) > 0 && !containsString(ep.AllowedBackends, backend) {
		return false, &DeniedError{Endpoint: endpoint, Backend: backend, Runtime: runtime, ToolName: toolName, Reason: ReasonBackendNotAllowed}
	}
	if len(ep.AllowedRuntimes) > 0 && !containsString(ep.AllowedRuntimes, runtime) {
		return false, &DeniedError{Endpoint: endpoint, Backend: backend, Runtime: runtime, ToolName: toolName, Reason: ReasonRuntimeNotAllowed}
	}
	if !toolAllowed(ep, toolName) {
		return false, &DeniedError{Endpoint: endpoint, Backend: backend, Runtime: runtime, ToolName: toolName, Reason: ReasonNotAllowed}
	}
	return true, nil
}

// AuthFor 返回端点配置的认证引用。
func (p *Policy) AuthFor(endpoint string) (AuthRef, bool) {
	ep, ok := p.lookup(endpoint)
	if !ok {
		return AuthRef{}, false
	}
	return ep.Auth, true
}

// Endpoints 返回已配置端点，按名称排序。
func (p *Policy) Endpoints() []Endpoint {
	out := make([]Endpoint, 0, len(p.byName))
	for _, ep := range p.byName {
		out = append(out, ep)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].Name < out[j-1].Name; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func (p *Policy) lookup(endpoint string) (Endpoint, bool) {
	if ep, ok := p.byName[endpoint]; ok {
		return ep, true
	}
	if ep, ok := p.byURL[endpoint]; ok {
		return ep, true
	}
	return Endpoint{}, false
}

func toolAllowed(ep Endpoint, toolName string) bool {
	for _, name := range ep.AllowedTools {
		if name == toolName {
			return true
		}
	}
	for _, prefix := range ep.AllowedPrefixes {
		if prefix != "" && strings.HasPrefix(toolName, prefix) {
			return true
		}
	}
	return false
}
