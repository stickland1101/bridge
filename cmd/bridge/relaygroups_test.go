package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// TestPureJSONLifecycleLogfRealRegisterLine 是复验 3723 Item 5 的回归单测：
// 生产接线（relaygroups 多 group 与单 relay 路径共用 pureJSONLifecycleLogf）
// 输出的注册行必须行首即 { 的纯 JSON，不得带标准 log 时间戳前缀或
// relay[<id>] 前缀；否则 dash logparse（plug-ui）行首 { 结构化路径不命中，
// 落到 legacy 文本解析误判 inferred/colab。
//
// 样本行取 relay 注册成功的真实发射形态（internal/relay logLifecycle）：
// provider/backend=prized、kind=resident、event=register、ts 为 Unix 秒。
// dash 侧同步核对口径在断言中复刻其判定前提（plug-ui parseLogLine 的 JSON
// 路径）：行首 {、JSON 可解、provider 非空 → finishLogEntry 不设 inferred。
// 真解析器本体在 plug-ui 分支（不在本基线），其实测核对记录于 contract-fix
// 报告（临时探针喂入、未提交、未改其代码）。
func TestPureJSONLifecycleLogfRealRegisterLine(t *testing.T) {
	const realRegisterLine = `{"ts":1796523600,"level":"info","provider":"prized","backend":"prized","kind":"resident","event":"register","msg":"tunnel registered from 127.0.0.1:42328 mux=v2"}`
	var buf bytes.Buffer
	f := pureJSONLifecycleLogf(&buf)
	f(realRegisterLine)
	got := buf.String()
	if got != realRegisterLine+"\n" {
		t.Fatalf("输出行应为纯 JSON 原样 + 换行，得到 %q", got)
	}
	line := strings.TrimRight(got, "\n")
	if !strings.HasPrefix(line, "{") {
		t.Fatalf("行首应为 {（dash 结构化 JSON 路径前提），得到 %q", line)
	}
	if strings.Contains(line, "relay[") {
		t.Fatalf("不应带 relay[<id>] 前缀: %q", line)
	}
	// 标准 log 时间戳前缀形态（2009/01/23 01:23:23 ）不得出现于行首。
	if len(line) > 20 && line[4] == '/' && line[7] == '/' {
		t.Fatalf("不应带标准 log 时间戳前缀: %q", line)
	}
	var row map[string]any
	if err := json.Unmarshal([]byte(line), &row); err != nil {
		t.Fatalf("应为可解析单行 JSON: %v (%q)", err, line)
	}
	for k, want := range map[string]any{
		"level": "info", "provider": "prized", "backend": "prized",
		"kind": "resident", "event": "register",
	} {
		if row[k] != want {
			t.Fatalf("字段 %s=%v want %v（行 %v）", k, row[k], want, row)
		}
	}
	if ts, ok := row["ts"].(float64); !ok || ts != 1796523600 {
		t.Fatalf("ts 应为 Unix 秒 number 1796523600，得到 %v (%T)", row["ts"], row["ts"])
	}
	// dash 判定复刻：provider 非空 → 精确归属，不走 inferred 兜底。
	if row["provider"] == "" || row["provider"] == "colab" {
		t.Fatalf("真实注册行应判 provider=prized 而非 inferred/colab: %v", row)
	}
	// 行内 % 等字符按字面输出（Print 而非 Printf 的回归护栏）。
	buf.Reset()
	tricky := `{"ts":1796523600,"level":"info","provider":"prized","backend":"prized","kind":"resident","event":"health","msg":"100% dropped %s %d"}`
	f(tricky)
	if buf.String() != tricky+"\n" {
		t.Fatalf("含 %% 的行应原样输出，得到 %q", buf.String())
	}
}
