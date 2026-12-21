package sessionclient

// ROOTFIX-L3FIX4：接管期间的 stdout 行重组。
//
// 执行端按 32KB 读 adapter 的 stdout，每块一帧发回来；帧边界与 NDJSON 行
// 边界无关。conv 1857 的 session/load 响应正好跨在帧边界上，旧实现把每帧
// 当一行返回：前半段 JSON 解析失败被丢弃，后半段又不以换行结尾，于是
// awaitACPResult 白等 120s 直到 i/o timeout —— 迁移因此换租约、降级、
// 最后把错误抛回 codeg 变成 cancelled。

import (
	"bytes"
	"strings"
	"testing"
)

// TestTakeoverIOReassemblesSplitLine 响应行被切成任意多帧时都要拼回一整行。
func TestTakeoverIOReassemblesSplitLine(t *testing.T) {
	resp := `{"jsonrpc":"2.0","id":"bridge-migrate-load","result":{"sessionId":"sid-1"}}` + "\n"
	for _, cut := range []int{1, 2, 7, 20, len(resp) - 2} {
		t.Run("cut="+itoa(cut), func(t *testing.T) {
			tio := &takeoverIO{}
			var got []byte
			var ok bool
			for _, chunk := range splitEvery(resp, cut) {
				tio.appendData([]byte(chunk))
				if line, has := tio.takeLine(); has {
					got, ok = line, true
				}
			}
			if !ok {
				t.Fatalf("跨帧的半行没有拼回完整行（cut=%d）", cut)
			}
			if string(got) != strings.TrimSuffix(resp, "\n") {
				t.Fatalf("行内容不对：%q", got)
			}
			if rest := string(tio.buf); rest != "" {
				t.Fatalf("缓冲应清空，剩 %q", rest)
			}
		})
	}
}

// TestTakeoverIOMultipleLinesOneFrame 一帧里塞多行时要逐行交出，不能合并/丢弃。
func TestTakeoverIOMultipleLinesOneFrame(t *testing.T) {
	tio := &takeoverIO{}
	tio.appendData([]byte(`{"id":1}` + "\n" + `{"id":2}` + "\n" + `{"id":3}` + "\n"))
	for _, want := range []string{`{"id":1}`, `{"id":2}`, `{"id":3}`} {
		line, ok := tio.takeLine()
		if !ok {
			t.Fatalf("应能取出 %s", want)
		}
		if string(line) != want {
			t.Fatalf("line = %q, want %q", line, want)
		}
	}
	if _, ok := tio.takeLine(); ok {
		t.Fatal("不应再有多余行")
	}
}

// TestTakeoverIOBlankLinesSkipped 空行/CRLF 不能被当成报文交给调用方。
func TestTakeoverIOBlankLinesSkipped(t *testing.T) {
	tio := &takeoverIO{}
	tio.appendData([]byte("\r\n\n  \n" + `{"id":9}` + "\r\n"))
	if line, ok := tio.takeLine(); !ok || string(line) != `{"id":9}` {
		t.Fatalf("应跳过空行拿到 {\"id\":9}，实得 %q ok=%v", line, ok)
	}
}

// TestTakeoverIOOversizeLineBounded 异常对端（永不换行）不能把内存吃满。
func TestTakeoverIOOversizeLineBounded(t *testing.T) {
	tio := &takeoverIO{}
	chunk := bytes.Repeat([]byte("x"), 64<<10)
	for i := 0; i < 200; i++ { // 12.8MB，远超单行上限
		tio.appendData(chunk)
	}
	if len(tio.buf) > takeoverMaxLine {
		t.Fatalf("行缓冲应被限制在 %d 以内，实得 %d", takeoverMaxLine, len(tio.buf))
	}
}

func splitEvery(s string, n int) []string {
	if n <= 0 {
		return []string{s}
	}
	var out []string
	for len(s) > n {
		out = append(out, s[:n])
		s = s[n:]
	}
	if s != "" {
		out = append(out, s)
	}
	return out
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}
