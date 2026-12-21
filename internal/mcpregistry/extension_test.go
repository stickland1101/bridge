package mcpregistry

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// prettySchema 带缩进、换行、字段顺序与未知字段，用来证明往返字节级不变。
const prettySchema = `{
  "type": "object",
  "title": "read_file",
  "properties": {
    "path": {"type": "string", "description": "a < b && c"},
    "offset": {"type": "integer", "minimum": 0}
  },
  "required": ["path"],
  "additionalProperties": false
}`

func extensionRecord() Record {
	return Record{
		ToolName:    "read_file",
		InputSchema: json.RawMessage(prettySchema),
		ServerID:    "fs",
		Version:     "1.2",
	}
}

func TestDescriptorAndDeclaration(t *testing.T) {
	desc := DescriptorFor("bridge.local:8080")
	if desc.URI != "https://bridge.local:8080/extensions/mcp-tools/v1" {
		t.Fatalf("URI = %q", desc.URI)
	}
	if desc.Version != ExtensionVersion || desc.MediaType != ExtensionMediaType {
		t.Fatalf("descriptor = %+v", desc)
	}
	decl := desc.Declaration(true)
	if decl.URI != desc.URI || !decl.Required {
		t.Fatalf("declaration = %+v", decl)
	}
	if ExtensionURI("https://bridge.local:8080") != desc.URI {
		t.Fatalf("extension URI should be stable across scheme spellings")
	}
	if ExtensionURI("") != DefaultExtensionURI() {
		t.Fatalf("empty host should fall back to default")
	}
}

func TestMetadataRoundtripByteExact(t *testing.T) {
	rec := extensionRecord()
	md, err := EncodeMetadata("", rec)
	if err != nil {
		t.Fatalf("EncodeMetadata: %v", err)
	}
	if _, ok := md[DefaultExtensionURI()]; !ok {
		t.Fatalf("metadata key = %v, want default extension URI", md)
	}

	// 进程内直接解码。
	got, err := DecodeMetadata(md)
	if err != nil {
		t.Fatalf("DecodeMetadata direct: %v", err)
	}
	if !bytes.Equal(got.InputSchema, rec.InputSchema) {
		t.Fatalf("direct roundtrip changed schema:\n got: %s\nwant: %s", got.InputSchema, rec.InputSchema)
	}
	if got.ServerID != "fs" || got.ToolName != "read_file" || got.Version != "1.2" {
		t.Fatalf("decoded record = %+v", got)
	}

	// 过 A2A 线路：marshal → unmarshal 到无类型 map，再解码。
	wireBytes, err := json.Marshal(md)
	if err != nil {
		t.Fatalf("marshal metadata: %v", err)
	}
	var wire map[string]any
	if err := json.Unmarshal(wireBytes, &wire); err != nil {
		t.Fatalf("unmarshal metadata: %v", err)
	}
	got, err = DecodeMetadata(wire)
	if err != nil {
		t.Fatalf("DecodeMetadata wire: %v", err)
	}
	if !bytes.Equal(got.InputSchema, rec.InputSchema) {
		t.Fatalf("wire roundtrip changed schema:\n got: %s\nwant: %s", got.InputSchema, rec.InputSchema)
	}
}

func TestMetadataDecodeForeignHost(t *testing.T) {
	rec := extensionRecord()
	md, err := EncodeMetadata(ExtensionURI("colab-123.internal"), rec)
	if err != nil {
		t.Fatalf("EncodeMetadata: %v", err)
	}
	// 主机不同但路径相同也应能解码。
	got, err := DecodeMetadata(md)
	if err != nil {
		t.Fatalf("DecodeMetadata: %v", err)
	}
	if !bytes.Equal(got.InputSchema, rec.InputSchema) {
		t.Fatal("schema mismatch")
	}
	// 元数据里混入无关字段不应影响。
	md["trace"] = map[string]any{"id": "x"}
	if _, err := DecodeMetadata(md); err != nil {
		t.Fatalf("DecodeMetadata with extra keys: %v", err)
	}
}

func TestDataPartRoundtripByteExact(t *testing.T) {
	rec := extensionRecord()
	part, err := EncodeDataPart(rec)
	if err != nil {
		t.Fatalf("EncodeDataPart: %v", err)
	}
	if part.MediaType != ExtensionMediaType {
		t.Fatalf("mediaType = %q", part.MediaType)
	}

	got, err := DecodeDataPart(part)
	if err != nil {
		t.Fatalf("DecodeDataPart direct: %v", err)
	}
	if !bytes.Equal(got.InputSchema, rec.InputSchema) {
		t.Fatalf("direct roundtrip changed schema:\n got: %s\nwant: %s", got.InputSchema, rec.InputSchema)
	}

	wireBytes, err := json.Marshal(part)
	if err != nil {
		t.Fatalf("marshal part: %v", err)
	}
	var wire DataPart
	if err := json.Unmarshal(wireBytes, &wire); err != nil {
		t.Fatalf("unmarshal part: %v", err)
	}
	got, err = DecodeDataPart(wire)
	if err != nil {
		t.Fatalf("DecodeDataPart wire: %v", err)
	}
	if !bytes.Equal(got.InputSchema, rec.InputSchema) {
		t.Fatalf("wire roundtrip changed schema:\n got: %s\nwant: %s", got.InputSchema, rec.InputSchema)
	}
}

func TestExtensionRejectsBadInput(t *testing.T) {
	if _, err := EncodeMetadata("", Record{ServerID: "fs", ToolName: "bad", InputSchema: json.RawMessage(`{`)}); err == nil {
		t.Fatal("expected error for invalid schema")
	}
	if _, err := EncodeMetadata("", Record{ServerID: "", ToolName: "x", InputSchema: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("expected error for empty serverId")
	}
	if _, err := EncodeDataPart(Record{ServerID: "fs", ToolName: "", InputSchema: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("expected error for empty toolName")
	}
	if _, err := DecodeMetadata(nil); err == nil {
		t.Fatal("expected error for empty metadata")
	}
	if _, err := DecodeMetadata(map[string]any{"something": "else"}); err == nil || !strings.Contains(err.Error(), ExtensionPath) {
		t.Fatalf("expected missing-extension error mentioning path, got %v", err)
	}
	if _, err := DecodeDataPart(DataPart{MediaType: "application/json", Data: map[string]any{}}); err == nil {
		t.Fatal("expected mediaType error")
	}
}
