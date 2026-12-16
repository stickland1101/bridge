package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/credbroker"
	"github.com/stickland1101/bridge/internal/sched"
)

// checkoutGateClient 是就绪门单测用的 workspaceSyncClient：
// Exec 按脚本常量分流（探测 / origin 可达性 / 推送后 ls 核对），
// 其余能力用最小实现。
type checkoutGateClient struct {
	probeOut  string
	reachable bool
	pushed    int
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
		if onEvent != nil && f.probeOut != "" {
			onEvent(client.Event{T: "out", D: base64.StdEncoding.EncodeToString([]byte(f.probeOut))})
		}
		return 0, nil
	case checkoutOriginReachableScript:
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

// 空仓租约被隔离：先重推一次修复，仍缺 .git 就写隔离标记并拒绝绑定。
func TestCheckoutGateQuarantinesEmptyLease(t *testing.T) {
	local := writeWorkspace(t, map[string]string{"go.mod": "module x\n"})
	remote := "/work/empty"
	st := checkoutGateState(t)
	fc := &checkoutGateClient{probeOut: "exists=1\n"}
	r := checkoutGateRunner(t, local, remote, st)
	err := r.ensureCheckoutReady(context.Background(), fc, "colab-a", remote)
	if !errors.Is(err, errCheckoutQuarantined) {
		t.Fatalf("空仓租约应返回隔离错误，got %v", err)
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
// A signed placement's probe must name the private env file, not put the
// token in argv or depend on the executor's maintenance credentials.
func TestPlacementCheckoutUsesUploadedEnv(t *testing.T) {
	ctx := context.Background()
	const broker = "https://broker.example"
	const token = "cbt_fixture_checkout_token"
	repo := "owner/newapi.git"
	remote := "/work/newapi"
	fixture := &placementCheckoutFixture{t: t, token: token, checkoutGateClient: checkoutGateClient{
		probeOut: "exists=1\ngitdir=1\nhead=1\norigin=https://github.com/owner/newapi.git\n",
	}}
	r := checkoutGateRunner(t, "/tmp", remote, checkoutGateState(t))
	pairs := credbroker.DispatchEnv(token, broker, "lane", "cap-a", time.Now().Add(time.Minute), time.Now().Add(time.Hour), "lease-a")
	file, err := uploadPlacementEnv(ctx, fixture, "cap-a", pairs)
	if err != nil {
		t.Fatal(err)
	}
	cred := checkoutCredential{file: file, repo: repo, broker: broker}
	if err := r.ensureCheckoutReadyFor(ctx, fixture, "worker", remote, cred); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fixture.events, []string{"upload", "chmod", "checkout", "origin"}) || fixture.files[file] == nil {
		t.Fatalf("checkout did not use the placement file in order; got %v", fixture.events)
	}
	fixture.probeOut = "exists=1\ngitdir=1\nhead=1\norigin=https://github.com/owner/bridge.git\n"
	fixture.events = nil
	if err := r.ensureCheckoutReadyFor(ctx, fixture, "worker", remote, cred); !errors.Is(err, errCheckoutQuarantined) {
		t.Fatalf("different checkout was not refused: %v", err)
	}
	if slices.Contains(fixture.events, "origin") {
		t.Fatal("probed a different repository")
	}
	if err := cleanupPlacementEnv(fixture, file); err != nil || fixture.files[file] != nil {
		t.Fatalf("failed placement left env file: %v", err)
	}
}

type placementCheckoutFixture struct {
	checkoutGateClient
	t      *testing.T
	token  string
	events []string
}

func (f *placementCheckoutFixture) PutFile(ctx context.Context, dir, name string, data []byte, mode int64) error {
	if mode != 0o600 || !strings.Contains(string(data), f.token) {
		f.t.Fatal("placement upload lacks private mode or credential")
	}
	f.events = append(f.events, "upload")
	return f.checkoutGateClient.PutFile(ctx, dir, name, data, mode)
}

func (f *placementCheckoutFixture) Exec(ctx context.Context, req client.ExecReq, onEvent func(client.Event)) (int, error) {
	if len(req.Argv) < 6 || req.Argv[3] != "acp-env" || f.files[req.Argv[4]] == nil || strings.Contains(strings.Join(req.Argv, " "), f.token) || req.Env[credbroker.EnvCredToken] != "" {
		f.t.Fatal("probe is not using the private placement file")
	}
	switch req.Argv[5] {
	case "/bin/chmod":
		f.events = append(f.events, "chmod")
	case "/bin/rm":
		f.events = append(f.events, "remove")
		delete(f.files, req.Argv[4])
	case "/bin/sh":
		req.Argv = req.Argv[5:]
		switch req.Argv[2] {
		case checkoutProbeScript:
			f.events = append(f.events, "checkout")
			return f.checkoutGateClient.Exec(ctx, req, onEvent)
		case placementOriginProbeScript:
			f.events = append(f.events, "origin")
		default:
			f.t.Fatal("unexpected checkout script")
		}
	default:
		f.t.Fatal("unexpected placement command")
	}
	return 0, nil
}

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
