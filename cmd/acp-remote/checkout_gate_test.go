package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/pathrewrite"
	"github.com/stickland1101/bridge/internal/sched"
)

// checkoutGateClient 是就绪门单测用的 workspaceSyncClient：
// Exec 按脚本常量分流（探测 / origin 可达性 / 推送后 ls 核对），
// 其余能力用最小实现。
type checkoutGateClient struct {
	probeOut  string
	reachable bool
	originOut string
	pushed    int
	probedDir string
	files     map[string][]byte
}

func (f *checkoutGateClient) Stat(context.Context, string) (client.StatResp, error) {
	return client.StatResp{}, nil
}

func (f *checkoutGateClient) GetFile(_ context.Context, p string) ([]byte, error) {
	if f.files != nil {
		if b, ok := f.files[p]; ok {
			return b, nil
		}
	}
	return nil, fmt.Errorf("%w: %s", client.ErrNotFound, p)
}

func (f *checkoutGateClient) PutFile(_ context.Context, dir, name string, data []byte, _ int64) error {
	if f.files == nil {
		f.files = map[string][]byte{}
	}
	f.files[path.Join(dir, name)] = append([]byte(nil), data...)
	return nil
}

func (f *checkoutGateClient) PushDirStream(context.Context, string, string, int64) (int64, error) {
	f.pushed++
	return 123, nil
}

func (f *checkoutGateClient) Exec(_ context.Context, req client.ExecReq, onEvent func(client.Event)) (int, error) {
	script := ""
	if len(req.Argv) >= 3 {
		script = req.Argv[2]
	}
	switch script {
	case checkoutProbeScript:
		if len(req.Argv) >= 5 {
			f.probedDir = req.Argv[4]
		}
		if onEvent != nil && f.probeOut != "" {
			onEvent(client.Event{T: "out", D: base64.StdEncoding.EncodeToString([]byte(f.probeOut))})
		}
		return 0, nil
	case checkoutOriginReachableScript:
		if f.originOut != "" {
			if onEvent != nil {
				onEvent(client.Event{T: "out", D: base64.StdEncoding.EncodeToString([]byte(f.originOut))})
			}
			return 0, nil
		}
		if f.reachable {
			return 0, nil
		}
		return 1, nil
	default:
		// verifyRemoteWorkspace 的 ls -A 核对。
		if onEvent != nil {
			onEvent(client.Event{T: "out", D: base64.StdEncoding.EncodeToString([]byte("go.mod\n.bridge-workspace-manifest.json\n"))})
		}
		return 0, nil
	}
}

func checkoutGateRunner(t *testing.T, local, remote string, st *sched.ColabRuntimeState) *acpRunner {
	t.Helper()
	return &acpRunner{
		f:    &acpFlags{},
		cfg:  &acpConfig{localCwd: local, remoteCwd: remote, trace: "t-checkout-gate"},
		mgr:  &sched.Manager{Colab: st},
		logf: t.Logf,
	}
}

func checkoutGateState(t *testing.T) *sched.ColabRuntimeState {
	t.Helper()
	dir := t.TempDir()
	return &sched.ColabRuntimeState{
		HealthPath: filepath.Join(dir, "colab-health.json"),
		Health:     map[string]sched.ColabHealth{},
	}
}

// 就绪租约正常放置：探测全绿时不重推，且旧的隔离标记被就绪探测清除。
func TestCheckoutGateAllowsReadyLease(t *testing.T) {
	local := writeWorkspace(t, map[string]string{"go.mod": "module x\n"})
	remote := "/work/ready"
	st := checkoutGateState(t)
	if err := st.QuarantineCheckout("colab-a", remote, "旧隔离", time.Now()); err != nil {
		t.Fatal(err)
	}
	fc := &checkoutGateClient{
		probeOut:  "exists=1\ngitdir=1\nhead=1\norigin=https://example.test/bridge.git\n",
		reachable: true,
	}
	r := checkoutGateRunner(t, local, remote, st)
	if err := r.ensureCheckoutReady(context.Background(), fc, "colab-a", remote); err != nil {
		t.Fatalf("就绪租约应放行：%v", err)
	}
	if fc.pushed != 0 {
		t.Fatalf("就绪租约不应重推，pushed=%d", fc.pushed)
	}
	st.Reload()
	if h := st.Health["colab-a"]; h.CheckoutQuarantined {
		t.Fatalf("就绪探测后应清隔离：%+v", h)
	}
}

// 空工作区（缺 .git 且没有条目）降级放行，不重推也不隔离健康租约。
func TestCheckoutGateAllowsEmptyWorkspace(t *testing.T) {
	local := writeWorkspace(t, map[string]string{"go.mod": "module x\n"})
	remote := "/work/empty"
	st := checkoutGateState(t)
	fc := &checkoutGateClient{probeOut: "exists=1\n"}
	r := checkoutGateRunner(t, local, remote, st)
	if err := r.ensureCheckoutReady(context.Background(), fc, "colab-a", remote); err != nil {
		t.Fatalf("空工作区应放行：%v", err)
	}
	if fc.pushed != 0 {
		t.Fatalf("空工作区不应重推，pushed=%d", fc.pushed)
	}
	st.Reload()
	if h := st.Health["colab-a"]; h.CheckoutQuarantined {
		t.Fatalf("空工作区不应隔离健康租约：%+v", h)
	}
}

// 有内容但缺 .git 是非 git 工作区（已证实损坏）：先重推一次修复，仍坏
// 才写隔离标记并拒绝绑定。
func TestCheckoutGateQuarantinesDamagedNonGitDirectory(t *testing.T) {
	local := writeWorkspace(t, map[string]string{"go.mod": "module x\n"})
	remote := "/work/not-git"
	st := checkoutGateState(t)
	fc := &checkoutGateClient{probeOut: "exists=1\nentries=1\n"}
	r := checkoutGateRunner(t, local, remote, st)
	err := r.ensureCheckoutReady(context.Background(), fc, "colab-a", remote)
	if !errors.Is(err, errCheckoutQuarantined) {
		t.Fatalf("损坏的非 git 工作区应返回隔离错误，got %v", err)
	}
	if fc.pushed != 1 {
		t.Fatalf("隔离前应重推一次修复，pushed=%d", fc.pushed)
	}
	st.Reload()
	h, ok := st.Health["colab-a"]
	if !ok || !h.CheckoutQuarantined {
		t.Fatalf("应写入隔离标记：ok=%v health=%+v", ok, h)
	}
	if h.CheckoutPath != remote {
		t.Fatalf("隔离应记录路径 %q，got %q", remote, h.CheckoutPath)
	}
	if !strings.Contains(h.CheckoutReason, ".git") {
		t.Fatalf("隔离原因应说明缺 .git，got %q", h.CheckoutReason)
	}
}

// origin 不可达同样隔离，且原因要能区分。
func TestCheckoutGateQuarantinesUnreachableOrigin(t *testing.T) {
	local := writeWorkspace(t, map[string]string{"go.mod": "module x\n"})
	remote := "/work/unreachable"
	st := checkoutGateState(t)
	fc := &checkoutGateClient{
		probeOut:  "exists=1\ngitdir=1\nhead=1\norigin=https://example.test/bridge.git\n",
		reachable: false,
	}
	r := checkoutGateRunner(t, local, remote, st)
	if err := r.ensureCheckoutReady(context.Background(), fc, "colab-a", remote); !errors.Is(err, errCheckoutQuarantined) {
		t.Fatalf("origin 不可达应隔离，got %v", err)
	}
	st.Reload()
	if h := st.Health["colab-a"]; !strings.Contains(h.CheckoutReason, "不可达") {
		t.Fatalf("原因应说明 origin 不可达：%+v", h)
	}
}

// 失败原文必须可分型：DNS/404/空载是真损坏并隔离；缺凭据/缺 insteadOf/
// 403 是预探测无 capability 的 UNKNOWN，放行但日志仍保留分型和脱敏原文。
func TestCheckoutGateOriginFailureKeepsClassAndRawDetail(t *testing.T) {
	baseProbe := "exists=1\ngitdir=1\nhead=1\norigin=https://code.example/stickland1101/newapi.git\n"
	effective := "effective=https://code.example/v1/cred/v1/git/git/github/stickland1101/newapi.git\n"
	cases := []struct {
		name       string
		originOut  string
		want       []string
		forbid     string
		quarantine bool
	}{
		{
			name: "dns",
			originOut: "probe_rc=128\nrefs=0\n" + effective +
				"err=fatal: unable to access 'https://code.example/x': Could not resolve host: code.example\n",
			want:       []string{"DNS 解析失败", "Could not resolve host"},
			quarantine: true,
		},
		{
			name: "403",
			originOut: "probe_rc=128\nrefs=0\n" + effective +
				"err=fatal: unable to access 'https://code.example/x': The requested URL returned error: 403\n",
			want: []string{"HTTP 403", "returned error: 403"},
		},
		{
			name: "404",
			originOut: "probe_rc=128\nrefs=0\n" + effective +
				"err=fatal: unable to access 'https://code.example/x': The requested URL returned error: 404\n",
			want:       []string{"HTTP 404", "returned error: 404"},
			quarantine: true,
		},
		{
			name: "no insteadOf",
			originOut: "probe_rc=128\nrefs=0\n" +
				"effective=https://code.example/stickland1101/newapi.git\n" +
				"err=fatal: could not read Username for 'https://code.example': terminal prompts disabled\n",
			want: []string{"缺 insteadOf 改写", "could not read Username"},
		},
		{
			name:       "empty",
			originOut:  "probe_rc=0\nrefs=0\n" + effective,
			want:       []string{"空载", "0 refs"},
			quarantine: true,
		},
		{
			name: "redacts userinfo",
			originOut: "probe_rc=128\nrefs=0\n" + effective +
				"err=fatal: unable to access 'https://user:secret@code.example/x': error 403\n",
			want:   []string{"HTTP 403", "<redacted>@code.example"},
			forbid: "secret",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			local := writeWorkspace(t, map[string]string{"go.mod": "module x\n"})
			remote := "/work/newapi"
			st := checkoutGateState(t)
			fc := &checkoutGateClient{probeOut: baseProbe, originOut: tc.originOut}
			r, logs := checkoutGateLogRunner(t, local, remote, st)
			err := r.ensureCheckoutReady(context.Background(), fc, "colab-a", remote)
			st.Reload()
			h := st.Health["colab-a"]
			got := strings.Join(*logs, "\n")
			if tc.quarantine {
				if !errors.Is(err, errCheckoutQuarantined) {
					t.Fatalf("分型失败应隔离，got %v", err)
				}
				if !h.CheckoutQuarantined {
					t.Fatalf("应写隔离标记：%+v", h)
				}
				got = h.CheckoutReason
			} else {
				if err != nil {
					t.Fatalf("UNKNOWN 分型应放行，got %v", err)
				}
				if h.CheckoutQuarantined {
					t.Fatalf("UNKNOWN 分型不得隔离：%+v", h)
				}
			}
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Fatalf("分型证据缺 %q: %q", want, got)
				}
			}
			if tc.forbid != "" && strings.Contains(got, tc.forbid) {
				t.Fatalf("分型证据泄漏 %q: %q", tc.forbid, got)
			}
		})
	}
}

func TestCheckoutGateStructuredOriginReady(t *testing.T) {
	local := writeWorkspace(t, map[string]string{"go.mod": "module x\n"})
	remote := "/work/newapi"
	st := checkoutGateState(t)
	fc := &checkoutGateClient{
		probeOut:  "exists=1\ngitdir=1\nhead=1\ntarget=1\norigin=https://code.example/stickland1101/newapi.git\n",
		originOut: "probe_rc=0\nrefs=12\neffective=https://code.example/v1/cred/v1/git/git/github/stickland1101/newapi.git\n",
	}
	r := checkoutGateRunner(t, local, remote, st)
	if err := r.ensureCheckoutReady(context.Background(), fc, "colab-a", remote); err != nil {
		t.Fatalf("有 refs 的 origin 应放行：%v", err)
	}
	if fc.pushed != 0 {
		t.Fatalf("就绪探测不应重推，pushed=%d", fc.pushed)
	}
	st.Reload()
	if h := st.Health["colab-a"]; h.CheckoutQuarantined {
		t.Fatalf("就绪探测不应隔离：%+v", h)
	}
}

// (i) -cwd /tmp 不误检、不隔离：unsafe-root 直接跳过 checkout 门。
func TestCheckoutGateSkipsUnsafeRootCwd(t *testing.T) {
	st := checkoutGateState(t)
	fc := &checkoutGateClient{
		probeOut: "exists=1\nentries=1\n",
	}
	r := &acpRunner{
		f:   &acpFlags{},
		cfg: &acpConfig{localCwd: "/tmp", remoteCwd: "/tmp", trace: "t-checkout-skip"},
		mgr: &sched.Manager{Colab: st},
		logf: func(format string, args ...any) {
			t.Logf(format, args...)
		},
	}
	if err := r.ensureCheckoutReady(context.Background(), fc, "colab-a", "/tmp"); err != nil {
		t.Fatalf("-cwd /tmp 应跳过而不是报错：%v", err)
	}
	if fc.pushed != 0 || fc.probedDir != "" {
		t.Fatalf("unsafe-root 不应探测或重推：pushed=%d probedDir=%q", fc.pushed, fc.probedDir)
	}
	st.Reload()
	if h := st.Health["colab-a"]; h.CheckoutQuarantined {
		t.Fatalf("unsafe-root 不应 quarantine 健康租约：%+v", h)
	}
}

// session cwd 优先：进程 -cwd 是 /tmp 占位符时，用 session/new 声明的真实
// 工作区经 path_map 映射后的路径做探测。
func TestCheckoutGateUsesMappedSessionCwd(t *testing.T) {
	st := checkoutGateState(t)
	fc := &checkoutGateClient{
		probeOut:  "exists=1\ngitdir=1\nhead=1\norigin=https://example.test/bridge.git\nentries=1\n",
		reachable: true,
	}
	r := &acpRunner{
		f: &acpFlags{},
		cfg: &acpConfig{
			localCwd:  "/tmp",
			remoteCwd: "/tmp",
			fwd:       pathrewrite.New(map[string]string{"/work": "/remote"}, false),
			trace:     "t-checkout-session-cwd",
		},
		mgr:  &sched.Manager{Colab: st},
		logf: t.Logf,
	}
	r.noteSessionCwd("/work/bridge")
	if err := r.ensureCheckoutReady(context.Background(), fc, "colab-a", "/tmp"); err != nil {
		t.Fatalf("映射后的 session cwd 就绪应放行：%v", err)
	}
	if fc.probedDir != "/remote/bridge" {
		t.Fatalf("应探测映射后的 session cwd /remote/bridge，got %q", fc.probedDir)
	}
	st.Reload()
	if h := st.Health["colab-a"]; h.CheckoutQuarantined {
		t.Fatalf("就绪 session cwd 不应被隔离：%+v", h)
	}
}
