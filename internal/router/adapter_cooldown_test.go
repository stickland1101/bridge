package router

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
)

// TestIsTransientDisconnect：只有 ws 1006 类瞬断被归类为瞬断。
func TestIsTransientDisconnect(t *testing.T) {
	transient := []string{
		// Wave 3/4 的真实错误文本（tasks.jsonl）。
		"ws read: websocket: close 1006 (abnormal closure): unexpected EOF",
		"websocket: close 1006 (abnormal closure)",
		"close 1006",
		"unexpected EOF",
		"read: unexpected EOF",
	}
	for _, s := range transient {
		if !IsTransientDisconnect(s) {
			t.Errorf("应判为瞬断：%q", s)
		}
	}
	hard := []string{
		"403 Forbidden: path outside allowed roots: /opt/bridge/pi-acp-pkg/dist/index.js",
		"http 503: no available candidate",
		"connection refused",
		"health check failed",
		"insufficient memory",
		"lease lost: probe_failed_4x",
		"",
		"EOF", // 单独的 EOF 不是 ws 1006 的特征文本，不放宽
	}
	for _, s := range hard {
		if IsTransientDisconnect(s) {
			t.Errorf("不应判为瞬断：%q", s)
		}
	}
}

// TestNoteFailureTransientDoesNotCount：瞬断不计入阈值、只给短冷却；
// 403 类硬错误仍计数，达阈值后进入 300s 长冷却。
func TestNoteFailureTransientDoesNotCount(t *testing.T) {
	now := time.Now()
	rt := &Router{cfg: Config{FailureThreshold: 2, FailureCooldownS: 300, TransientCooldownS: 30}}
	ws1006 := "ws read: websocket: close 1006 (abnormal closure): unexpected EOF"

	rt.noteFailureLocked("colab", ws1006, now)
	rt.noteFailureLocked("colab", ws1006, now)
	fs := rt.failures["colab"]
	if fs.count != 0 {
		t.Fatalf("两次 1006 后计数应为 0，得到 %d", fs.count)
	}
	if fs.cooldownUntil.IsZero() || fs.cooldownUntil.Sub(now) > 31*time.Second {
		t.Fatalf("两次 1006 后应只有约 30s 短冷却，得到 %v", fs.cooldownUntil.Sub(now))
	}

	// 一次硬错误只计数、不冷却；第二次硬错误达阈值，进入 300s 长冷却。
	rt.noteFailureLocked("colab", "403 Forbidden: path outside allowed roots: /x", now)
	if fs = rt.failures["colab"]; fs.count != 1 {
		t.Fatalf("一次 403 后计数应为 1，得到 %d", fs.count)
	}
	rt.noteFailureLocked("colab", "403 Forbidden: path outside allowed roots: /x", now)
	fs = rt.failures["colab"]
	if fs.count != 2 {
		t.Fatalf("两次 403 后计数应为 2，得到 %d", fs.count)
	}
	if got := fs.cooldownUntil.Sub(now); got < 299*time.Second || got > 301*time.Second {
		t.Fatalf("两次 403 后应进入约 300s 长冷却，得到 %v", got)
	}
}

// TestFailureCooldownByErrorType：走 Candidates 的端到端行为。
// 两次 1006 失败后短冷却（1s）一过即可重新探测；两次 403 失败后
// 300s 内不再探测。
func TestFailureCooldownByErrorType(t *testing.T) {
	newFlaky := func(body string, hits *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			http.Error(w, body, http.StatusServiceUnavailable)
		}))
	}
	ctx := context.Background()

	// 瞬断：每次失败只冷却 transient_cooldown_s；两次瞬断之间隔开短冷却，
	// 第三次调用仍能重新探测（旧逻辑：第二次失败即进入 300s 长冷却，
	// 第三次调用会被跳过，hits 停在 6（去抖后每次失败判定探 3 次）。
	var hits1006 atomic.Int32
	srv1006 := newFlaky("ws read: websocket: close 1006 (abnormal closure): unexpected EOF", &hits1006)
	t.Cleanup(srv1006.Close)
	rt := loadRouter(t, map[string]any{
		"backends": []map[string]any{
			{"name": "colab", "url": srv1006.URL, "priority": 50, "session": true, "exec": true},
		},
		"health_ttl_s": 30, "failure_threshold": 2, "failure_cooldown_s": 300,
		"transient_cooldown_s": 1, "health_debounce_interval_ms": 1,
	})
	rt.Candidates(ctx, true) // 第 1 次 1006 → 短冷却 1s
	if hits1006.Load() != 3 {
		t.Fatalf("第 1 次调用应探测 3 次（去抖），hits=%d", hits1006.Load())
	}
	rt.Candidates(ctx, true) // 短冷却期内应跳过探测
	if hits1006.Load() != 3 {
		t.Fatalf("短冷却期内应跳过探测，hits=%d", hits1006.Load())
	}
	time.Sleep(1200 * time.Millisecond)
	rt.Candidates(ctx, true) // 短冷却到期，第 2 次 1006 → 仍只给短冷却
	if hits1006.Load() != 6 {
		t.Fatalf("短冷却到期后应恢复探测，hits=%d", hits1006.Load())
	}
	time.Sleep(1200 * time.Millisecond)
	rt.Candidates(ctx, true) // 两次瞬断后仍无长冷却，应继续探测
	if hits1006.Load() != 9 {
		t.Fatalf("两次 1006 后不应进入 300s 长冷却，hits=%d", hits1006.Load())
	}

	// 硬错误：两次失败后 300s 内不再探测。
	var hits403 atomic.Int32
	srv403 := newFlaky("403 Forbidden: path outside allowed roots: /opt/bridge/x", &hits403)
	t.Cleanup(srv403.Close)
	rt2 := loadRouter(t, map[string]any{
		"backends": []map[string]any{
			{"name": "colab", "url": srv403.URL, "priority": 50, "session": true, "exec": true},
		},
		"health_ttl_s": 30, "failure_threshold": 2, "failure_cooldown_s": 300,
		"transient_cooldown_s": 1, "health_debounce_interval_ms": 1,
	})
	rt2.Candidates(ctx, true) // 第 1 次 403
	rt2.Candidates(ctx, true) // 第 2 次 403 → 进入 300s 冷却
	rt2.Candidates(ctx, true) // 冷却期内应跳过探测
	if hits403.Load() != 6 {
		t.Fatalf("长冷却期内应跳过探测，hits=%d", hits403.Load())
	}
}

// TestAdapterFits：adapter 在 roots 内放行、在外拒绝。
// 用 Colab 的真实 roots（executor-colab.json：/work,/tmp,/content）与
// trace a2d919bf 的真实 adapter 路径做回归。
func TestAdapterFits(t *testing.T) {
	rt := &Router{cfg: Config{AllowedRoots: map[string][]string{
		"colab": {"/work", "/tmp", "/content"},
	}}}
	colab := client.Backend{Name: "colab"}

	allow := []string{
		"/work/pi-acp-pkg.mjs", // 方案 A 的新 adapter
		"/work",                // 根目录本身
		"/work/",               // /work/ 与 /work 等价
		"/work/../work/x",      // 清洗后仍在根内
		"/tmp/ie-verify/abc/x",
		"/content/drive/file",
	}
	for _, p := range allow {
		if !rt.adapterFits(colab, p) {
			t.Errorf("应在 roots 内放行：%q", p)
		}
	}
	deny := []string{
		"/opt/bridge/pi-acp-pkg/dist/index.js", // a2d919bf：Colab 上 403 的路径
		"/opt/bridge/pi-acp-pkg.mjs",
		"/workx/evil", // 字符串前缀陷阱：/workx 不是 /work 之下
		"/etc/passwd",
		"/",
		"index.js",            // 相对路径：无法对应远端根目录
		"work/pi-acp-pkg.mjs", // 相对路径
	}
	for _, p := range deny {
		if rt.adapterFits(colab, p) {
			t.Errorf("应在 roots 外拒绝：%q", p)
		}
	}

	// Adapter 为空（调用方未提供）与后端未配置 roots 时 fail-open，
	// 保持旧行为，服务端 resolvePath 仍是最终防线。
	if !rt.adapterFits(colab, "") {
		t.Error("Adapter 为空时应放行（fail-open）")
	}
	agent := client.Backend{Name: "agent"} // 未配置 roots
	if !rt.adapterFits(agent, "/opt/bridge/pi-acp-pkg/dist/index.js") {
		t.Error("未配置 roots 的后端应放行（fail-open）")
	}
	// 根写成 /work/（带尾斜杠）与 /work 等价。
	rt2 := &Router{cfg: Config{AllowedRoots: map[string][]string{
		"colab": {"/work/"},
	}}}
	if !rt2.adapterFits(colab, "/work/x") || !rt2.adapterFits(colab, "/work") {
		t.Error("roots 里的 /work/ 应与 /work 等价")
	}
}

// TestAdapterFitsSymlinkEscape：软链指向 roots 之外时拒绝，
// 指向 roots 之内时放行；软链环 fail-closed。
func TestAdapterFitsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	// root/link -> /etc（根外）：经由它访问的任何路径都必须拒绝。
	if err := os.Symlink("/etc", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	// root/alias -> root/real（根内）：经由它访问的路径放行。
	if err := os.Symlink(filepath.Join(root, "real"), filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	// root/loop -> 自身：软链环，无法确认安全，拒绝。
	if err := os.Symlink(filepath.Join(root, "loop"), filepath.Join(root, "loop")); err != nil {
		t.Fatal(err)
	}
	rt := &Router{cfg: Config{AllowedRoots: map[string][]string{
		"colab": {root},
	}}}
	b := client.Backend{Name: "colab"}

	if rt.adapterFits(b, filepath.Join(root, "link", "passwd")) {
		t.Error("软链越界到 /etc 的路径应拒绝")
	}
	if rt.adapterFits(b, filepath.Join(root, "link")) {
		t.Error("指向根外的软链本身应拒绝")
	}
	if !rt.adapterFits(b, filepath.Join(root, "alias", "f")) {
		t.Error("软链指向根内的路径应放行")
	}
	if !rt.adapterFits(b, filepath.Join(root, "real", "f")) {
		t.Error("根内普通路径应放行")
	}
	if rt.adapterFits(b, filepath.Join(root, "loop", "f")) {
		t.Error("软链环应拒绝（fail-closed）")
	}
}

// TestCandidatesAdapterFilter：CandidatesFor 在准入阶段过滤 adapter
// 不可达的后端（不消耗失败计数），下一个候选正常入选；
// 不提供 AdapterPath 时行为与改动前一致。
func TestCandidatesAdapterFilter(t *testing.T) {
	agentSrv := fakeHealth(t, map[string]any{"ok": true, "active": 0, "max_jobs": 4,
		"sessions": 0, "max_sessions": 6, "session": true})
	colabSrv := fakeHealth(t, map[string]any{"ok": true, "active": 0, "max_jobs": 4,
		"sessions": 0, "max_sessions": 2, "session": true})
	rt := loadRouter(t, map[string]any{
		"backends": []map[string]any{
			{"name": "agent", "url": agentSrv.URL, "priority": 100, "session": true, "exec": true},
			{"name": "colab", "url": colabSrv.URL, "priority": 50, "session": true, "exec": true},
		},
		"health_ttl_s": 30,
		"allowed_roots": map[string][]string{
			"colab": {"/work", "/tmp", "/content"},
		},
	})
	ctx := context.Background()

	// a2d919bf 的 adapter 只在 agent 的 roots 内（agent 未配置 roots，
	// fail-open），colab 应被滤掉，只剩 agent。
	got := names(rt.CandidatesFor(ctx, Request{NeedSession: true,
		AdapterPath: "/opt/bridge/pi-acp-pkg/dist/index.js"}))
	if strings.Join(got, ",") != "agent" {
		t.Fatalf("adapter 在 Colab roots 外时应只剩 agent，得到 %v", got)
	}
	// /work 下的 adapter 两边都可达，按 priority 排序。
	got = names(rt.CandidatesFor(ctx, Request{NeedSession: true,
		AdapterPath: "/work/pi-acp-pkg.mjs"}))
	if strings.Join(got, ",") != "agent,colab" {
		t.Fatalf("adapter 在 Colab roots 内时两者都应入选，得到 %v", got)
	}
	// 不传 adapter 时与改动前一致。
	got = names(rt.CandidatesFor(ctx, Request{NeedSession: true}))
	if strings.Join(got, ",") != "agent,colab" {
		t.Fatalf("不传 adapter 时两者都应入选，得到 %v", got)
	}
	// 被 adapter 过滤掉的后端不应消耗失败计数：随后不带 adapter 的
	// 请求仍能选中 colab（若计了失败，阈值 2 下两次过滤就会冷却它）。
	for i := 0; i < 3; i++ {
		got = names(rt.CandidatesFor(ctx, Request{NeedSession: true,
			AdapterPath: "/opt/bridge/pi-acp-pkg/dist/index.js"}))
	}
	got = names(rt.CandidatesFor(ctx, Request{NeedSession: true}))
	if strings.Join(got, ",") != "agent,colab" {
		t.Fatalf("adapter 过滤不应消耗失败计数，colab 应仍可选，得到 %v", got)
	}
}
