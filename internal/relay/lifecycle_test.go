package relay

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/tunnel"
)

// TestLifecycleRegisterAndDisconnectLines 注册成功发 register 事件行、
// 断开（此处客户端 abrupt 关闭，按异常分类）发 health/error 行，二者都是
// schema 同形 JSON 且不污染旧文本日志的计数断言（msg 避开子串）。
func TestLifecycleRegisterAndDisconnectLines(t *testing.T) {
	var mu sync.Mutex
	var life []string
	rs := New(Config{
		Token:         testToken,
		Backends:      []string{"prized"},
		RegisterPaths: []string{"/v1/tunnel/register-prized"},
		Provider:      "prized",
		LifecycleLogf: func(line string) {
			mu.Lock()
			defer mu.Unlock()
			life = append(life, line)
		},
	})
	reg := httptest.NewServer(rs.Handler())
	t.Cleanup(reg.Close)
	t.Cleanup(rs.Close)
	url := "ws" + strings.TrimPrefix(reg.URL, "http") + "/v1/tunnel/register-prized"
	m, err := Dial(context.Background(), url, "prized", testToken, fastPingOptions())
	if err != nil {
		t.Fatalf("执行端注册失败：%v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	find := func(event string) map[string]any {
		for time.Now().Before(deadline) {
			mu.Lock()
			for _, line := range life {
				var row map[string]any
				if json.Unmarshal([]byte(line), &row) == nil && row["event"] == event {
					mu.Unlock()
					return row
				}
			}
			mu.Unlock()
			time.Sleep(10 * time.Millisecond)
		}
		return nil
	}
	row := find("register")
	if row == nil {
		t.Fatalf("未见 register 生命周期行: %v", life)
	}
	for k, want := range map[string]any{
		"level": "info", "provider": "prized", "backend": "prized", "kind": "resident",
	} {
		if row[k] != want {
			t.Fatalf("字段 %s=%v want %v（行 %v）", k, row[k], want, row)
		}
	}
	if _, ok := row["ts"]; !ok {
		t.Fatalf("缺 ts: %v", row)
	}
	// ts 为 Unix 秒 int64（JSON number），三发射面契约一致（Item 6）。
	if ts, ok := row["ts"].(float64); !ok || ts <= 0 {
		t.Fatalf("ts 应为正数 Unix 秒（number）: %v (%T)", row["ts"], row["ts"])
	}
	m.Close()
	hrow := find("health")
	if hrow == nil {
		t.Fatalf("未见 health 断开行: %v", life)
	}
	if hrow["backend"] != "prized" || hrow["level"] != "error" {
		// 客户端直接 Close 隧道：relay 侧按 abnormal 断开分类 → health/error。
		t.Fatalf("异常断开应 health/error: %v", hrow)
	}
	// 未声明的后端名注册被拒时发 error 行。
	_, err = Dial(context.Background(), url, "nope", testToken, tunnel.Options{})
	if err == nil {
		t.Fatal("未白名单后端应注册失败")
	}
	deadline = time.Now().Add(3 * time.Second)
	erow := find("error")
	if erow == nil || erow["backend"] != "nope" || erow["level"] != "error" {
		t.Fatalf("拒绝应发 error 行: %v", erow)
	}
}

// TestLogLifecycleKindMapping GroupKind → kind 归一 + 回落 Logf 通道。
func TestLogLifecycleKindMapping(t *testing.T) {
	var got []string
	rs := New(Config{Token: testToken, GroupKind: "kaggle", Provider: "kaggle",
		LifecycleLogf: func(line string) { got = append(got, line) }})
	rs.logLifecycle("health", "error", "kb", "x")
	if len(got) != 1 {
		t.Fatalf("应 1 行: %v", got)
	}
	var row map[string]any
	if err := json.Unmarshal([]byte(got[0]), &row); err != nil {
		t.Fatal(err)
	}
	if row["kind"] != "leased" || row["provider"] != "kaggle" || row["event"] != "health" {
		t.Fatalf("归一错: %v", row)
	}
	// 未设 LifecycleLogf 时回落 Logf。
	var fb []string
	rs2 := New(Config{Token: testToken, Logf: func(f string, a ...any) { fb = append(fb, f) }})
	rs2.logLifecycle("info", "info", "agent", "y")
	if len(fb) != 1 || fb[0] != "%s" {
		t.Fatalf("应回落 Logf: %v", fb)
	}
}
