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
	"github.com/stickland1101/bridge/internal/sched"
)

// checkoutGateClient 是就绪门单测用的 workspaceSyncClient：
// Exec 按脚本常量分流（探测 / origin 可达性 / 推送后 ls 核对），
// 其余能力用最小实现。
type checkoutGateClient struct {
	probeOut  string
	probeErr  error
	probeCode int
	// If set, the second local probe fails after the repair.
	recheckErr error
	probes     int
	reachable  bool
	originErr  error
	originRuns int
	pushed     int
	files      map[string][]byte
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
		f.probes++
		if f.probes > 1 && f.recheckErr != nil {
			return -1, f.recheckErr
		}
		if onEvent != nil && f.probeOut != "" {
			onEvent(client.Event{T: "out", D: base64.StdEncoding.EncodeToString([]byte(f.probeOut))})
		}
		return f.probeCode, f.probeErr
	case checkoutOriginReachableScript:
		f.originRuns++
		if f.originErr != nil {
			return -1, f.originErr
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
		probeOut:  "ready\n",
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
	fc := &checkoutGateClient{probeOut: "missing-git\n"}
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

func TestCheckoutGateDoesNotQuarantineInconclusiveProbe(t *testing.T) {
	for _, tc := range []struct {
		name   string
		client checkoutGateClient
		pushes int
	}{
		{name: "legacy origin auth/network failure", client: checkoutGateClient{probeOut: "ready\n"}},
		{name: "origin transport error", client: checkoutGateClient{probeOut: "ready\n", originErr: context.DeadlineExceeded}},
		{name: "exec transport error", client: checkoutGateClient{probeErr: context.DeadlineExceeded}},
		{name: "failed script", client: checkoutGateClient{probeCode: 3}},
		{name: "empty probe", client: checkoutGateClient{}},
		{name: "credential rejection", client: checkoutGateClient{probeErr: errors.New("503: cred_spawn_rejected: refresh_backoff")}},
		{name: "inconclusive after repair", client: checkoutGateClient{probeOut: "missing-git\n", recheckErr: context.DeadlineExceeded}, pushes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := writeWorkspace(t, map[string]string{"go.mod": "module x\n"})
			remote := "/work/checkout"
			st := checkoutGateState(t)
			r := checkoutGateRunner(t, local, remote, st)
			err := r.ensureCheckoutReady(context.Background(), &tc.client, "colab-a", remote)
			if err == nil || errors.Is(err, errCheckoutQuarantined) || tc.client.pushed != tc.pushes {
				t.Fatalf("expected retry, not quarantine: err=%v pushes=%d", err, tc.client.pushed)
			}
			st.Reload()
			if st.Health["colab-a"].CheckoutQuarantined {
				t.Fatal("inconclusive probe persisted quarantine")
			}
		})
	}
}

func TestCheckoutGateDoesNotProbePrivateOriginBeforeMint(t *testing.T) {
	fc := &checkoutGateClient{probeOut: "ready\n"}
	r := checkoutGateRunner(t, t.TempDir(), "/work/checkout", checkoutGateState(t))
	r.credDispatch = &credDispatchIssuer{}
	if err := r.ensureCheckoutReady(context.Background(), fc, "colab-a", "/work/checkout"); err != nil || fc.originRuns != 0 || fc.pushed != 0 {
		t.Fatalf("structurally ready checkout must pass without network or repair: err=%v origin=%d pushes=%d", err, fc.originRuns, fc.pushed)
	}
}
