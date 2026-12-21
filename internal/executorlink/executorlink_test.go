package executorlink

import (
	"context"
	"errors"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeExec 是测试用 Executor：Run 行为由字段决定。
type fakeExec struct {
	run func(ctx context.Context, t Target) error
}

func (f fakeExec) Run(ctx context.Context, t Target) error { return f.run(ctx, t) }

func fixedRand(seed int64) *rand.Rand { return rand.New(rand.NewSource(seed)) }

func TestLoadEmptyIsIdleValid(t *testing.T) {
	c, err := Load(strings.NewReader(""))
	if err != nil {
		t.Fatalf("空配置应合法: %v", err)
	}
	if len(c.Targets) != 0 {
		t.Fatalf("空配置不应有目标，得到 %d", len(c.Targets))
	}
	if c.Version != SupportedVersion {
		t.Fatalf("version 应 normalize 到 %d，得到 %d", SupportedVersion, c.Version)
	}
}

func TestLoadValidNormalizesDefaults(t *testing.T) {
	yml := `
version: 1
targets:
  - name: a
    host: 10.0.0.1
    forwards:
      - remote_port: 18991
        local_port: 18990
`
	c, err := Load(strings.NewReader(yml))
	if err != nil {
		t.Fatalf("合法配置解析失败: %v", err)
	}
	if len(c.Targets) != 1 {
		t.Fatalf("应有 1 个目标，得到 %d", len(c.Targets))
	}
	tg := c.Targets[0]
	if tg.Port != DefaultSSHPort || tg.User != DefaultSSHUser {
		t.Fatalf("port/user 未 normalize: %+v", tg)
	}
	if len(tg.Forwards) != 1 {
		t.Fatalf("应有 1 条转发，得到 %d", len(tg.Forwards))
	}
	f := tg.Forwards[0]
	if f.RemoteBind != "127.0.0.1" || f.LocalBind != "127.0.0.1" {
		t.Fatalf("转发 bind 未 normalize: %+v", f)
	}
}

func TestValidateRejects(t *testing.T) {
	cases := map[string]string{
		"未知版本":     "version: 2\ntargets: []\n",
		"缺 name":    "version: 1\ntargets:\n  - host: h\n",
		"重复 name":   "version: 1\ntargets:\n  - name: x\n    host: a\n  - name: x\n    host: b\n",
		"缺 host":    "version: 1\ntargets:\n  - name: x\n",
		"端口越界":     "version: 1\ntargets:\n  - name: x\n    host: h\n    forwards:\n      - remote_port: 70000\n        local_port: 1\n",
		"镜像相对路径":   "version: 1\ntargets:\n  - name: x\n    host: h\n    path_mirrors:\n      - src: work\n        dst: /home/x\n",
		"镜像目标相对路径": "version: 1\ntargets:\n  - name: x\n    host: h\n    path_mirrors:\n      - src: /work\n        dst: home/x\n",
	}
	for name, yml := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(strings.NewReader(yml)); err == nil {
				t.Fatalf("应报错但通过了")
			}
		})
	}
}

// TestLoadRejectsUnknownFields 验证严格解码：含未知字段的配置必须报错（fail-closed），
// 不得静默忽略；错误信息需指明未知字段名。
func TestLoadRejectsUnknownFields(t *testing.T) {
	cases := map[string]struct {
		yml   string
		field string
	}{
		"顶层未知字段": {
			yml:   "version: 1\ntargets: []\nbogus_top: true\n",
			field: "bogus_top",
		},
		"目标未知字段": {
			yml:   "version: 1\ntargets:\n  - name: x\n    host: 127.0.0.1\n    bogus_field: 123\n",
			field: "bogus_field",
		},
		"转发未知字段": {
			yml:   "version: 1\ntargets:\n  - name: x\n    host: h\n    forwards:\n      - remote_port: 1\n        local_port: 2\n        bogus_fwd: 1\n",
			field: "bogus_fwd",
		},
		"镜像未知字段": {
			yml:   "version: 1\ntargets:\n  - name: x\n    host: h\n    path_mirrors:\n      - src: /a\n        dst: /b\n        bogus_mirror: 1\n",
			field: "bogus_mirror",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Load(strings.NewReader(tc.yml))
			if err == nil {
				t.Fatalf("含未知字段 %q 的配置应报错，却通过了", tc.field)
			}
			if !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("错误信息应指明未知字段 %q，得到: %v", tc.field, err)
			}
		})
	}
}

// TestLoadValidStillPassesUnderStrict 验证严格模式不拒绝既有合法配置（含全部已知字段）。
func TestLoadValidStillPassesUnderStrict(t *testing.T) {
	yml := `
version: 1
targets:
  - name: a
    host: 10.0.0.1
    port: 22
    user: root
    forwards:
      - remote_port: 18991
        local_port: 18990
    path_mirrors:
      - src: /work
        dst: /home/collin
`
	if _, err := Load(strings.NewReader(yml)); err != nil {
		t.Fatalf("合法配置在严格模式下应仍通过: %v", err)
	}
}

func TestEmptyTargetsIdleHealthy(t *testing.T) {
	r := New(Config{Version: SupportedVersion}, Options{
		BaseBackoff: time.Millisecond,
		MaxBackoff:  time.Millisecond,
		Rand:        fixedRand(1),
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()

	// 空目标应空转（不退出），且 Status 为空。
	select {
	case err := <-done:
		t.Fatalf("空目标不应退出，却返回 %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if st := r.Status(); len(st) != 0 {
		t.Fatalf("空目标 Status 应为空，得到 %+v", st)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("取消后应返回 nil，得到 %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("取消后 Run 未返回")
	}
}

// TestPerTargetIsolation 验证单目标失败只影响自己：bad 反复退避重连，
// good 稳定 running，二者互不拖累。
func TestPerTargetIsolation(t *testing.T) {
	cfg := Config{
		Version: SupportedVersion,
		Targets: []Target{
			{Name: "bad", Host: "h1", Port: 22, User: "root"},
			{Name: "good", Host: "h2", Port: 22, User: "root"},
		},
	}
	var mu sync.Mutex
	badRuns := 0
	r := New(cfg, Options{
		BaseBackoff: 2 * time.Millisecond,
		MaxBackoff:  8 * time.Millisecond,
		StableFor:   time.Hour, // 不触发清零，退避持续增长
		Rand:        fixedRand(7),
		NewExecutor: func(t Target) Executor {
			if t.Name == "bad" {
				return fakeExec{run: func(ctx context.Context, t Target) error {
					mu.Lock()
					badRuns++
					mu.Unlock()
					return errors.New("boom") // 立即失败
				}}
			}
			// good：阻塞到 ctx 取消，模拟稳定链路。
			return fakeExec{run: func(ctx context.Context, t Target) error {
				<-ctx.Done()
				return ctx.Err()
			}}
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()

	// 让 bad 退避重连若干次。
	time.Sleep(60 * time.Millisecond)

	st := map[string]TargetStatus{}
	for _, s := range r.Status() {
		st[s.Name] = s
	}
	if got := st["good"].State; got != StateRunning && got != StateStarting {
		t.Fatalf("good 应稳定，得到 %s", got)
	}
	if st["bad"].State != StateBackoff {
		t.Fatalf("bad 应处于退避，得到 %s", st["bad"].State)
	}
	if st["bad"].Attempts < 2 {
		t.Fatalf("bad 应已重连多次，attempts=%d", st["bad"].Attempts)
	}
	mu.Lock()
	br := badRuns
	mu.Unlock()
	if br < 2 {
		t.Fatalf("bad executor 应被多次调用，实际 %d", br)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("取消后 Run 未返回")
	}
}

// TestBackoffGrowsAndCaps 验证 full-jitter 退避：早期 < base 的幂边界内、
// 上限不超过 cap。
func TestBackoffGrowsAndCaps(t *testing.T) {
	r := New(Config{Version: SupportedVersion}, Options{
		BaseBackoff: 100 * time.Millisecond,
		MaxBackoff:  400 * time.Millisecond,
		Rand:        fixedRand(3),
	})
	r.attempt["x"] = 0
	d0, a0 := r.nextBackoff("x")
	if a0 != 0 {
		t.Fatalf("attempt 应为 0，得到 %d", a0)
	}
	if d0 < 0 || d0 > 100*time.Millisecond {
		t.Fatalf("首次退避应在 [0,100ms]，得到 %v", d0)
	}
	// 高 attempt：上限封顶在 cap。
	r.attempt["x"] = 20
	dn, _ := r.nextBackoff("x")
	if dn > 400*time.Millisecond {
		t.Fatalf("退避不应超过 cap，得到 %v", dn)
	}
}

func TestTunnelArgs(t *testing.T) {
	tg := Target{
		Name: "a", Host: "executor", Port: 2222, User: "deploy",
		Forwards: []Forward{
			{RemotePort: 18991, LocalPort: 18990},
			{RemoteBind: "0.0.0.0", RemotePort: 18996, LocalBind: "127.0.0.1", LocalPort: 18995},
		},
	}
	args := TunnelArgs(tg, "/etc/known_hosts")
	got := strings.Join(args, " ")
	wantParts := []string{
		"-N",
		"StrictHostKeyChecking=yes",
		"UserKnownHostsFile=/etc/known_hosts",
		"-p", "2222",
		"-R127.0.0.1:18991:127.0.0.1:18990",
		"-R0.0.0.0:18996:127.0.0.1:18995",
		"deploy@executor",
	}
	for _, w := range wantParts {
		if !strings.Contains(got, w) {
			t.Fatalf("TunnelArgs 缺少 %q，得到: %s", w, got)
		}
	}
}

func TestMirrorArgsAndScript(t *testing.T) {
	tg := Target{Name: "a", Host: "h", Port: 22, User: "root"}
	m := PathMirror{Src: "/work", Dst: "/home/collin"}
	args := MirrorArgs(tg, "", m)
	got := strings.Join(args, " ")
	for _, w := range []string{"bash", "-s", "--", "/work", "/home/collin", "root@h", "BatchMode=yes"} {
		if !strings.Contains(got, w) {
			t.Fatalf("MirrorArgs 缺少 %q，得到: %s", w, got)
		}
	}
	// 默认脚本参数化、不含写死主机。
	script := MirrorScript(m)
	if !strings.Contains(script, "nsenter") || strings.Contains(script, "8.219.203.228") {
		t.Fatalf("默认镜像脚本异常: %q", script)
	}
	// 自定义 Command 优先。
	m2 := PathMirror{Src: "/a", Dst: "/b", Command: "echo custom"}
	if MirrorScript(m2) != "echo custom" {
		t.Fatalf("自定义 Command 未优先")
	}
}

func TestStatusSortedByName(t *testing.T) {
	cfg := Config{Version: SupportedVersion, Targets: []Target{
		{Name: "c", Host: "h", Port: 22, User: "root"},
		{Name: "a", Host: "h", Port: 22, User: "root"},
		{Name: "b", Host: "h", Port: 22, User: "root"},
	}}
	r := New(cfg, Options{Rand: fixedRand(1)})
	st := r.Status()
	if len(st) != 3 || st[0].Name != "a" || st[1].Name != "b" || st[2].Name != "c" {
		t.Fatalf("Status 未按 name 排序: %+v", st)
	}
	for _, s := range st {
		if s.State != StateIdle {
			t.Fatalf("未运行时应为 idle，得到 %s", s.State)
		}
	}
}