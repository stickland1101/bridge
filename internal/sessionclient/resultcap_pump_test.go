package sessionclient

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/server"
)

// 端到端冒烟：真实 pump + 执行端 server 跑 cat，回传的大工具结果必须在
// 隧道前被截断并落盘；连续 usage_update 必须降频；其余行不丢。
func TestPumpCapsToolResultEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("BRIDGE_SESSION_TMP", tmp)
	t.Setenv("BRIDGE_ACP_TOOL_RESULT_MAX_BYTES", "4096")

	h := newHarness(t, server.Config{})
	in := NewInput(8 << 20)
	var script strings.Builder
	big := strings.Repeat("B", 200<<10)
	script.WriteString(toolResultLine("tc-e2e", big))
	for i := 1; i <= 100; i++ {
		script.WriteString(usageLine(i, 1000))
	}
	go in.Feed(strings.NewReader(script.String()))

	var out syncBuf
	var lg logSink
	res := Run(context.Background(), h.config(false, []string{"cat"}, in, &out, &lg))
	if !res.Exited || res.Code != 0 {
		t.Fatalf("应正常退出：%+v\n%s", res, lg.dump())
	}

	got := out.String()
	if len(got) >= script.Len()/2 {
		t.Fatalf("回传未瘦身：in=%d out=%d", script.Len(), len(got))
	}
	if !strings.Contains(got, "bridge truncated") {
		t.Fatalf("缺少截断摘要：%.300q", got)
	}
	if n := strings.Count(got, `"usage_update"`); n < 1 || n > 2 {
		t.Fatalf("usage_update 应降频到 1-2 条（首条+末条），got %d", n)
	}
	if !strings.Contains(got, `"tool_call_update"`) {
		t.Fatal("工具结果行本身不应被丢")
	}

	var spooled []string
	if err := filepath.WalkDir(tmp, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			spooled = append(spooled, p)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(spooled) == 0 {
		t.Fatalf("原文未落盘到 %s", tmp)
	}
	raw, err := os.ReadFile(spooled[0])
	if err != nil || !strings.Contains(string(raw), big) {
		t.Fatalf("落盘原文不可回取：err=%v len=%d", err, len(raw))
	}
	// 落盘摘要里的路径必须真实存在。
	var upd struct {
		Params struct {
			Update map[string]json.RawMessage `json:"update"`
		} `json:"params"`
	}
	line := strings.SplitN(got, "\n", 2)[0]
	if err := json.Unmarshal([]byte(line), &upd); err == nil {
		if itemsRaw, ok := upd.Params.Update["content"]; ok {
			var items []map[string]any
			_ = json.Unmarshal(itemsRaw, &items)
			if len(items) > 0 {
				if inner, _ := items[0]["content"].(map[string]any); inner != nil {
					if txt, _ := inner["text"].(string); txt != "" {
						if p := spoolPathFrom(t, txt); p != "" {
							if _, err := os.Stat(p); err != nil {
								t.Fatalf("摘要中的 spool 路径不可达：%v", err)
							}
							var env map[string]any
							if err := json.Unmarshal([]byte(txt), &env); err == nil {
								id, _ := env["artifact_id"].(string)
								// <root>/<pump>/s1/artifacts/<id>.bin -> root=<pump>
								root := filepath.Dir(filepath.Dir(filepath.Dir(p)))
								full, err := fetchToolArtifact(root, "s1", id)
								if err != nil || string(full) != big {
									t.Fatalf("pump artifact 取回失败：err=%v len=%d", err, len(full))
								}
								if _, err := fetchToolArtifact(root, "s2", id); err == nil {
									t.Fatal("pump artifact 跨会话取回应被拒绝")
								}
							}
						}
					}
				}
			}
		}
	}
}
