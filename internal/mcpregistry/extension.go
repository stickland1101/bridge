package mcpregistry

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

const (
	// ExtensionPath 是 mcp-tools Extension URI 的路径部分。
	ExtensionPath = "/extensions/mcp-tools/v1"
	// ExtensionVersion 是 Extension 载荷格式版本。
	ExtensionVersion = "1"
	// ExtensionMediaType 是 DataPart 携带工具 schema 时使用的私有 media type。
	ExtensionMediaType = "application/vnd.bridge.mcp-tools+json"
	// ExtensionName 是扩展的人类可读名称。
	ExtensionName = "MCP tool schemas"
	// DefaultExtensionHost 是未显式指定 bridge 主机时的占位主机名。
	DefaultExtensionHost = "bridge"
)

// ExtensionURI 返回 mcp-tools Extension 的完整 URI，
// 形如 https://<bridge>/extensions/mcp-tools/v1。
// host 可带或不带 https:// 前缀，也允许带端口。
func ExtensionURI(host string) string {
	host = strings.TrimSpace(host)
	host = strings.TrimPrefix(host, "https://")
	host = strings.TrimPrefix(host, "http://")
	host = strings.TrimRight(host, "/")
	if host == "" {
		host = DefaultExtensionHost
	}
	return "https://" + host + ExtensionPath
}

// DefaultExtensionURI 用默认占位主机返回 Extension URI。
func DefaultExtensionURI() string {
	return ExtensionURI(DefaultExtensionHost)
}

// Declaration 对应 A2A AgentCapabilities.extensions 中的一项声明。
type Declaration struct {
	URI         string `json:"uri"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

// Descriptor 是 mcp-tools Extension 的机器可读描述符。
type Descriptor struct {
	URI         string `json:"uri"`
	Version     string `json:"version"`
	Name        string `json:"name"`
	Description string `json:"description"`
	MediaType   string `json:"mediaType"`
}

// DescriptorFor 返回绑定到指定 bridge 主机的扩展描述符。
func DescriptorFor(host string) Descriptor {
	return Descriptor{
		URI:         ExtensionURI(host),
		Version:     ExtensionVersion,
		Name:        ExtensionName,
		Description: "Carries raw MCP tool inputSchema JSON (byte-exact) in message metadata or a DataPart; A2A skills stay prose-only.",
		MediaType:   ExtensionMediaType,
	}
}

// Declaration 生成在 AgentCard capabilities.extensions 中声明本扩展的结构。
func (d Descriptor) Declaration(required bool) Declaration {
	return Declaration{URI: d.URI, Description: d.Description, Required: required}
}

// Payload 是 metadata / DataPart 中实际承载的载荷。
//
// 注意 InputSchema 是 string 而不是 JSON 对象：string 能保证原始 JSON 文本
// 在 encoding/json 序列化往返后字节级不变（对象会被压缩空白，等价于重排）；
// 解析方用 json.Valid 校验后即可当作 json.RawMessage 使用。
type Payload struct {
	ServerID    string `json:"serverId"`
	ToolName    string `json:"toolName"`
	Version     string `json:"version"`
	InputSchema string `json:"inputSchema"`
}

// DataPart 是 A2A DataPart 的最小镜像；Data 为载荷 JSON 对象。
type DataPart struct {
	MediaType string `json:"mediaType,omitempty"`
	Data      any    `json:"data,omitempty"`
}

// EncodeMetadata 把记录编码进 A2A Message.metadata：key 为扩展 URI，
// value 为 Payload。uri 为空时使用 DefaultExtensionURI。
// 返回的 map 可直接交给 A2A SDK 的 metadata 字段。
func EncodeMetadata(uri string, rec Record) (map[string]any, error) {
	payload, err := payloadFromRecord(rec)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(uri) == "" {
		uri = DefaultExtensionURI()
	}
	return map[string]any{uri: payload}, nil
}

// DecodeMetadata 从 A2A Message.metadata 解回记录。
//
// 识别 key 为扩展 URI（主机可不同，按 ExtensionPath 后缀匹配）的项；
// 支持 Payload / map[string]any / json.RawMessage / []byte / JSON 字符串
// 几种表示（覆盖“进程内构造”与“过线后反序列化”两种情况）。
// 返回记录的 InputSchema 与编码前的原始字节等价。
func DecodeMetadata(metadata map[string]any) (Record, error) {
	if len(metadata) == 0 {
		return Record{}, fmt.Errorf("mcpregistry: metadata is empty, no mcp-tools extension payload")
	}
	keys := make([]string, 0, len(metadata))
	for k := range metadata {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !isExtensionURI(k) {
			continue
		}
		return decodePayloadValue(metadata[k])
	}
	return Record{}, fmt.Errorf("mcpregistry: metadata has no key matching extension uri %q", ExtensionPath)
}

// EncodeDataPart 把记录编码成携带原始 inputSchema 的 DataPart。
// MediaType 固定为 ExtensionMediaType。
func EncodeDataPart(rec Record) (DataPart, error) {
	payload, err := payloadFromRecord(rec)
	if err != nil {
		return DataPart{}, err
	}
	return DataPart{
		MediaType: ExtensionMediaType,
		Data: map[string]any{
			"serverId":    payload.ServerID,
			"toolName":    payload.ToolName,
			"version":     payload.Version,
			"inputSchema": payload.InputSchema,
		},
	}, nil
}

// DecodeDataPart 从 DataPart 解回记录。MediaType 为空或等于
// ExtensionMediaType 才接受；解码结果与 EncodeDataPart 输入字节等价。
func DecodeDataPart(part DataPart) (Record, error) {
	if part.MediaType != "" && part.MediaType != ExtensionMediaType {
		return Record{}, fmt.Errorf("mcpregistry: DataPart mediaType %q is not %q", part.MediaType, ExtensionMediaType)
	}
	if part.Data == nil {
		return Record{}, fmt.Errorf("mcpregistry: DataPart has no data")
	}
	return decodePayloadValue(part.Data)
}

func payloadFromRecord(rec Record) (Payload, error) {
	if rec.ToolName == "" {
		return Payload{}, fmt.Errorf("mcpregistry: cannot encode record with empty toolName")
	}
	if rec.ServerID == "" {
		return Payload{}, fmt.Errorf("mcpregistry: cannot encode record with empty serverId (tool %q)", rec.ToolName)
	}
	if len(rec.InputSchema) == 0 || !json.Valid(rec.InputSchema) {
		return Payload{}, fmt.Errorf("mcpregistry: tool %q from server %q has invalid or empty inputSchema", rec.ToolName, rec.ServerID)
	}
	return Payload{
		ServerID:    rec.ServerID,
		ToolName:    rec.ToolName,
		Version:     rec.Version,
		InputSchema: string(rec.InputSchema),
	}, nil
}

// decodePayloadValue 接受多种内存表示，统一解回 Record。
func decodePayloadValue(v any) (Record, error) {
	switch value := v.(type) {
	case Payload:
		return recordFromPayload(value)
	case *Payload:
		if value == nil {
			return Record{}, fmt.Errorf("mcpregistry: nil payload")
		}
		return recordFromPayload(*value)
	case map[string]any:
		return recordFromMap(value)
	case json.RawMessage:
		return decodePayloadJSON(value)
	case []byte:
		return decodePayloadJSON(value)
	case string:
		return decodePayloadJSON([]byte(value))
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return Record{}, fmt.Errorf("mcpregistry: unsupported payload type %T: %w", v, err)
		}
		return decodePayloadJSON(raw)
	}
}

func decodePayloadJSON(raw []byte) (Record, error) {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return Record{}, fmt.Errorf("mcpregistry: decode payload JSON: %w", err)
	}
	return recordFromMap(m)
}

func recordFromMap(m map[string]any) (Record, error) {
	payload := Payload{
		ServerID: stringField(m, "serverId"),
		ToolName: stringField(m, "toolName"),
		Version:  stringField(m, "version"),
	}
	schema, ok := m["inputSchema"]
	if !ok {
		return Record{}, fmt.Errorf("mcpregistry: payload missing inputSchema (tool %q)", payload.ToolName)
	}
	switch s := schema.(type) {
	case string:
		payload.InputSchema = s
	default:
		// 兼容外部按 JSON 对象嵌入的写法；对象表示已丢空白，只能语义等值。
		raw, err := json.Marshal(s)
		if err != nil {
			return Record{}, fmt.Errorf("mcpregistry: marshal inputSchema: %w", err)
		}
		payload.InputSchema = string(raw)
	}
	return recordFromPayload(payload)
}

func recordFromPayload(p Payload) (Record, error) {
	if p.ToolName == "" || p.ServerID == "" {
		return Record{}, fmt.Errorf("mcpregistry: payload missing toolName or serverId")
	}
	if p.InputSchema == "" || !json.Valid([]byte(p.InputSchema)) {
		return Record{}, fmt.Errorf("mcpregistry: payload for tool %q has invalid inputSchema JSON", p.ToolName)
	}
	return Record{
		ToolName:    p.ToolName,
		ServerID:    p.ServerID,
		Version:     p.Version,
		InputSchema: json.RawMessage(p.InputSchema),
	}, nil
}

func stringField(m map[string]any, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func isExtensionURI(uri string) bool {
	uri = strings.TrimSpace(uri)
	return uri == ExtensionPath || strings.HasSuffix(strings.TrimRight(uri, "/"), ExtensionPath)
}
