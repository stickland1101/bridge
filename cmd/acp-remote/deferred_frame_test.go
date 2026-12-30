package main

// ROOTFIX-DEFERFRAME：延迟握手应答帧必须是单行合法 JSON（NDJSON）。
//
// 缺陷（部署 acp-remote 0.1.21 后探针 conv 2255 实证）：
//  1. saveInitializeProfile 用 json.MarshalIndent 写缓存 -> 缓存文件是
//     多行缩进 JSON；
//  2. loadInitializeProfile 读回的 json.RawMessage 保留换行/缩进；
//  3. jsonRPCResult 字符串拼接把 RawMessage 原样嵌进应答帧；
//  4. writeUpstream 写出多行 -> codeg 的 NDJSON 逐行解析对续行报
//     Parse error(-32700)，initialize 应答永远不被识别 -> 60s 超时 ->
//     cancelled + external_id=NULL 的空壳。
//
// 既有 deferred 测试把输出缓冲整体读回做子串断言，从不按行解析，所以没拦住。
// 这里所有断言都走「逐行 json.Unmarshal」，并显式要求帧内无换行。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/preflight"
)

// ndjsonFrames 把输出缓冲按 NDJSON 拆帧，并断言每一行都是合法 JSON 对象。
//
// 这正是 codeg 侧的读法：任何一行不合法都会被回 -32700 Parse error。
func ndjsonFrames(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for i, line := range strings.Split(raw, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("第 %d 行不是合法 JSON（codeg NDJSON 会报 -32700）: %v\n行内容: %q\n完整输出:\n%s",
				i+1, err, line, raw)
		}
		out = append(out, obj)
	}
	return out
}

// waitForRespFrame 轮询输出直到出现 id 匹配的完整应答帧 (事件等待,
// 不赌固定 sleep/任意换行结尾: 终局 notice 帧也以换行结尾且含
// sessionId 子串, 任意换行结尾会把 notice 当应答快照)。
func waitForRespFrame(t *testing.T, s *streamSink, id float64, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		raw := s.String()
		for _, line := range strings.Split(raw, "\n") {
			var obj map[string]any
			if json.Unmarshal([]byte(line), &obj) == nil {
				if got, ok := obj["id"].(float64); ok && got == id {
					return raw
				}
			}
		}
		if time.Now().After(deadline) {
			return raw
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// findResp 在第 n 帧里按 id 找应答。
func findResp(frames []map[string]any, id float64) map[string]any {
	for _, f := range frames {
	if got, ok := f["id"].(float64); ok && got == id {
		return f
	}
	}
	return nil
}

const indentedInitializeCacheTemplate = `{
 "version": 1,
 "profiles": {
  "KEY|pi": {
   "protocolVersion": 1,
   "agentCapabilities": {
    "loadSession": true,
    "promptCapabilities": {
     "embeddedContext": false,
     "image": true
    }
   },
   "agentInfo": {
    "name": "pi",
    "version": "0.1.21"
   }
  }
 }
}
`

// writeIndentedInitializeCache 盘上放一份缩进格式的缓存，返回它的 key。
//
// key 与 initializeProfileKey() 同形：adapter 的 filepath.Base + "|" + agent。
func writeIndentedInitializeCache(t *testing.T, adapterBase string) (path, key string) {
	t.Helper()
	path = acpInitializeCachePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
	t.Fatal(err)
	}
	body := strings.Replace(indentedInitializeCacheTemplate, "KEY", adapterBase, 1)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
	t.Fatal(err)
	}
	return path, adapterBase + "|pi"
}

// 红/绿核心：缩进多行缓存的 profile 触发 deferred initialize，
// 写出的帧必须单行、可逐行解析，且 result 与缓存语义等价。
func TestDeferredInitializeFrameIsSingleLineNDJSON(t *testing.T) {
	t.Setenv("BRIDGE_DISPATCH_WAIT", "30s") // 排队预算不是本测对象; 900ms 在全量负载下会先过期写终局帧污染快照 (flake)
	adapter := deferredAdapterScript(t, t.TempDir())
	fx := newDeferredFixture(t, adapter, func(int, preflight.Target) []preflight.Target {
	return nil // 一直排队：握手只能靠本地应答
	})
	t.Cleanup(func() { _ = fx.inW.Close() })
	// fixture 会重设 HOME（缓存路径 = $HOME/.local/state/bridge/acp-initialize.json），
	// 所以缓存必须在 fixture 之后才写。
	cachePath, key := writeIndentedInitializeCache(t, filepath.Base(adapter))

	fx.write(t, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	if !fx.out.waitFor(t, `"agentCapabilities"`, 5*time.Second) {
	t.Fatalf("排队期 initialize 应立即应答: %s | %v", fx.out.String(), fx.lg.lines)
	}
	// 等整帧（以换行结尾）落盘，再按行解析。
	raw := waitForRespFrame(t, fx.out, 1, 5*time.Second)

	// 断言 1：帧内不许有换行——writeUpstream 只追加一个 '\n' 作行尾。
	if strings.Count(raw, "\n") != 1 {
	t.Fatalf("initialize 应答必须是单行（实测 %d 个换行，这说明 profile 的多行缩进被原样写进了帧）:\n%s",
		strings.Count(raw, "\n"), raw)
	}
	// 断言 2：逐行解析成功。
	frames := ndjsonFrames(t, raw)
	resp := findResp(frames, 1)
	if resp == nil {
	t.Fatalf("没有 id=1 的应答帧: %s", raw)
	}
	if resp["jsonrpc"] != "2.0" {
	t.Fatalf("jsonrpc 字段错: %+v", resp)
	}
	if _, bad := resp["error"]; bad {
	t.Fatalf("initialize 不该回错误: %+v", resp)
	}
	// 断言 3：result 与缓存 profile 语义等价。
	var want map[string]any
	var cache initializeProfileFile
	rawCache, err := os.ReadFile(cachePath)
	if err != nil {
	t.Fatal(err)
	}
	if err := json.Unmarshal(rawCache, &cache); err != nil {
	t.Fatal(err)
	}
	if err := json.Unmarshal(cache.Profiles[key], &want); err != nil {
	t.Fatal(err)
	}
	gotResult, ok := resp["result"].(map[string]any)
	if !ok {
	t.Fatalf("result 不是对象: %+v", resp)
	}
	if !jsonSemanticallyEqual(t, gotResult, want) {
	t.Fatalf("应答 result 与缓存 profile 不等价:\n got=%v\nwant=%v", gotResult, want)
	}
}

// session/new 的本地应答同样必须单行可解析。
func TestDeferredSessionNewFrameIsSingleLineNDJSON(t *testing.T) {
	t.Setenv("BRIDGE_DISPATCH_WAIT", "30s") // 排队预算不是本测对象; 900ms 在全量负载下会先过期写终局帧污染快照 (flake)
	adapter := deferredAdapterScript(t, t.TempDir())
	fx := newDeferredFixture(t, adapter, func(int, preflight.Target) []preflight.Target {
	return nil
	})
	t.Cleanup(func() { _ = fx.inW.Close() })
	writeIndentedInitializeCache(t, filepath.Base(adapter))

	fx.write(t, `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"`+fx.remote+`","mcpServers":[]}}`)
	if !fx.out.waitFor(t, `"sessionId"`, 5*time.Second) {
	t.Fatalf("排队期 session/new 应立即应答: %s | %v", fx.out.String(), fx.lg.lines)
	}
	raw := waitForRespFrame(t, fx.out, 2, 5*time.Second)
	frames := ndjsonFrames(t, raw)
	resp := findResp(frames, 2)
	if resp == nil {
	t.Fatalf("没有 id=2 的应答帧: %s", raw)
	}
	res, _ := resp["result"].(map[string]any)
	sid, _ := res["sessionId"].(string)
	if !strings.HasPrefix(sid, "acp-") {
	t.Fatalf("sessionId 应是延迟生成的 acp- sid: %+v | %v", resp, fx.lg.lines)
	}
}

// 纯函数层：jsonRPCResult 对任意（含多行）输入都必须产出单行紧凑帧。
func TestJSONRPCResultCompactsRawMessages(t *testing.T) {
	indented := json.RawMessage("{\n  \"protocolVersion\": 1,\n  \"agentCapabilities\": {\n    \"loadSession\": true\n  }\n}")
	out := jsonRPCResult(json.RawMessage(" \n1\n "), indented)
	if strings.ContainsAny(string(out), "\r\n") {
	t.Fatalf("应答帧里不许有换行: %q", out)
	}
	var msg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  struct {
		ProtocolVersion   int `json:"protocolVersion"`
		AgentCapabilities struct {
			LoadSession bool `json:"loadSession"`
		} `json:"agentCapabilities"`
	} `json:"result"`
	}
	if err := json.Unmarshal(out, &msg); err != nil {
	t.Fatalf("帧不是合法 JSON: %v\n%s", err, out)
	}
	if string(msg.ID) != "1" {
	t.Fatalf("id 应被紧凑化为 1: %q", msg.ID)
	}
	if msg.Result.ProtocolVersion != 1 || !msg.Result.AgentCapabilities.LoadSession {
	t.Fatalf("result 语义丢失: %+v", msg.Result)
	}
}

// 坏帧不得写出：非法 result/id 时返回 nil（调用方 writeUpstream 会跳过）。
func TestJSONRPCResultNeverEmitsBrokenFrame(t *testing.T) {
	if got := jsonRPCResult(json.RawMessage("1"), json.RawMessage(`{"a":`)); got != nil {
	t.Fatalf("非法 result 不该产出帧: %q", got)
	}
	if got := jsonRPCResult(json.RawMessage(`{oops`), json.RawMessage(`{"a":1}`)); got != nil {
	t.Fatalf("非法 id 不该产出帧: %q", got)
	}
}

// profile 缓存双保险：保存时必须写紧凑形式（文件内不许有多行缩进），
// 加载时必须再紧凑化（兼容已经存在的缩进缓存文件）。
func TestInitializeProfileCacheRoundTripsCompact(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", filepath.Join(home, "sessions"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))
	adapter := filepath.Join(t.TempDir(), "deferred-adapter.sh")
	if err := os.WriteFile(adapter, []byte("#!/bin/sh\n"), 0o755); err != nil {
	t.Fatal(err)
	}
	r := &acpRunner{
	f:   &acpFlags{adapter: adapter},
	cfg: &acpConfig{trace: "t-deferframe", agent: "pi"},
	logf: func(string, ...any) {
	},
	}
	line := []byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"promptCapabilities":{"embeddedContext":false}}}}`)
	r.rememberInitializeProfile(line)

	raw, err := os.ReadFile(acpInitializeCachePath())
	if err != nil {
	t.Fatalf("应写出缓存文件: %v", err)
	}
	if strings.Count(string(raw), "\n") != 1 { // 只允许结尾换行
	t.Fatalf("保存的缓存应是一行紧凑 JSON（多行缩进是本次缺陷的来源）:\n%s", raw)
	}
	var f initializeProfileFile
	if err := json.Unmarshal(raw, &f); err != nil {
	t.Fatalf("缓存文件不合法: %v", err)
	}
	if strings.ContainsAny(string(f.Profiles[r.initializeProfileKey()]), "\n") {
	t.Fatalf("缓存里的 profile 应是紧凑的: %q", f.Profiles[r.initializeProfileKey()])
	}
	// 加载回来后也必须是紧凑的。
	if prof := loadInitializeProfile(r.initializeProfileKey()); strings.ContainsAny(string(prof), "\r\n") {
	t.Fatalf("加载的 profile 应已紧凑化: %q", prof)
	}

	// 兼容旧缓存：缩进格式（当前控制面形状）加载后必须已是单行。
	_, key := writeIndentedInitializeCache(t, "deferred-adapter.sh")
	prof := loadInitializeProfile(key)
	if len(prof) == 0 {
	t.Fatal("应能读出缩进格式的旧缓存")
	}
	if strings.ContainsAny(string(prof), "\r\n") {
	t.Fatalf("缩进旧缓存加载后必须紧凑化: %q", prof)
	}
}

// jsonSemanticallyEqual 用重编码比较两份 JSON 的语义（忽略键序/空白）。
func jsonSemanticallyEqual(t *testing.T, a, b any) bool {
	t.Helper()
	ea, err := json.Marshal(a)
	if err != nil {
	t.Fatal(err)
	}
	eb, err := json.Marshal(b)
	if err != nil {
	t.Fatal(err)
	}
	var na, nb any
	if err := json.Unmarshal(ea, &na); err != nil {
	t.Fatal(err)
	}
	if err := json.Unmarshal(eb, &nb); err != nil {
	t.Fatal(err)
	}
	x, _ := json.Marshal(na)
	y, _ := json.Marshal(nb)
	return string(x) == string(y)
}
