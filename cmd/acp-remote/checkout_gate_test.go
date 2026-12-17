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
	reachable bool
	pushed    int
	files     map[string][]byte
	probed    string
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
		if len(req.Argv) >= 4 {
			f.probed = req.Argv[3]
		}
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

// 空工作区缺 .git：先重推一次修复，仍缺 .git 就明确降级放行，不隔离健康租约。
func TestCheckoutGateDegradesEmptyLeaseWithoutQuarantine(t *testing.T) {
	local := writeWorkspace(t, map[string]string{"go.mod": "module x\n"})
	remote := "/work/empty"
	st := checkoutGateState(t)
	fc := &checkoutGateClient{probeOut: "exists=1\n"}
	r := checkoutGateRunner(t, local, remote, st)
	var logs []string
	r.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	if err := r.ensureCheckoutReady(context.Background(), fc, "colab-a", remote); err != nil {
		t.Fatalf("空工作区缺 .git 应降级放行，got %v", err)
	}
	if fc.pushed != 1 {
		t.Fatalf("降级前应尝试重推一次修复，pushed=%d", fc.pushed)
	}
	st.Reload()
	if h, ok := st.Health["colab-a"]; ok && h.CheckoutQuarantined {
		t.Fatalf("缺 .git 不应隔离健康租约：%+v", h)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "DISPATCH-CHECKOUT-DEGRADED") {
		t.Fatalf("降级应有明确日志：%v", logs)
	}
}

// origin 不可达也降级放行，不隔离健康租约。
func TestCheckoutGateDegradesUnreachableOrigin(t *testing.T) {
	local := writeWorkspace(t, map[string]string{"go.mod": "module x\n"})
	remote := "/work/unreachable"
	st := checkoutGateState(t)
	fc := &checkoutGateClient{
		probeOut:  "exists=1\ngitdir=1\nhead=1\norigin=https://example.test/bridge.git\n",
		reachable: false,
	}
	r := checkoutGateRunner(t, local, remote, st)
	if err := r.ensureCheckoutReady(context.Background(), fc, "colab-a", remote); err != nil {
		t.Fatalf("origin 不可达应降级放行，got %v", err)
	}
	st.Reload()
	if h, ok := st.Health["colab-a"]; ok && h.CheckoutQuarantined {
		t.Fatalf("origin 不可达不应隔离健康租约：%+v", h)
	}
}

// 已证实损坏（有 .git 但 HEAD 无效）且路径正确时才隔离。
func TestCheckoutGateQuarantinesConfirmedCorruptRepo(t *testing.T) {
	local := writeWorkspace(t, map[string]string{"go.mod": "module x\n"})
	remote := "/work/corrupt"
	st := checkoutGateState(t)
	fc := &checkoutGateClient{probeOut: "exists=1\ngitdir=1\n"}
	r := checkoutGateRunner(t, local, remote, st)
	err := r.ensureCheckoutReady(context.Background(), fc, "colab-a", remote)
	if !errors.Is(err, errCheckoutQuarantined) {
		t.Fatalf("已证实损坏的 checkout 应隔离，got %v", err)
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
	if !strings.Contains(h.CheckoutReason, "HEAD") {
		t.Fatalf("隔离原因应说明 HEAD 无效，got %q", h.CheckoutReason)
	}
}

// (i) -cwd /tmp 永不探测/隔离；session cwd 经 path_map 映到真实远端路径；
// 历史遗留的 /tmp 隔离在启动/派发时被丢弃自愈。
func TestCheckoutGateSkipsUnsafeCwdAndUsesSessionCwd(t *testing.T) {
	rules := map[string]string{"/home/collin": "/work"}
	got, skip := mapCheckoutGatePath("/home/collin/bridge", rules)
	if skip != "" || got != "/work/bridge" {
		t.Fatalf("session cwd 应映射到 /work/bridge，got %q skip=%q", got, skip)
	}
	if _, skip := mapCheckoutGatePath("", rules); skip == "" {
		t.Fatal("session cwd 缺失时应跳过门")
	}
	if _, skip := mapCheckoutGatePath("/tmp", rules); skip == "" {
		t.Fatal("session cwd=/tmp 是 unsafe-root，应跳过门")
	}

	st := checkoutGateState(t)
	now := time.Now()
	if err := st.QuarantineCheckout("colab-a", "/tmp", "缺 .git", now); err != nil {
		t.Fatal(err)
	}
	fc := &checkoutGateClient{probeOut: "exists=1\n"}
	r := checkoutGateRunner(t, "/tmp", "/tmp", st)
	r.noteSessionCwd("/home/collin/bridge")
	if err := r.ensureCheckoutReady(context.Background(), fc, "colab-a", "/tmp"); err != nil {
		t.Fatalf("unsafe-root 路径应跳过门，got %v", err)
	}
	if fc.probed != "" || fc.pushed != 0 {
		t.Fatalf("绝不探测/重推 /tmp：probed=%q pushed=%d", fc.probed, fc.pushed)
	}
	st.Reload()
	if h := st.Health["colab-a"]; h.CheckoutQuarantined {
		t.Fatalf("遗留 /tmp 隔离应被丢弃自愈：%+v", h)
	}
}

// (E) 任何失败退出都必须留下带原因的 end 记录，不能只有 start。
func TestEnsureTaskEndedWritesFailureReason(t *testing.T) {
	r, tasksFile := testRunner(t, nil)
	r.ensureTaskEnded(1, "checkout 门失败：租约耗尽")
	recs := readTaskPhases(t, tasksFile)
	if len(recs) < 2 {
		t.Fatalf("应有 start + end 记录，got %d", len(recs))
	}
	last := recs[len(recs)-1]
	if last["phase"] != "end" {
		t.Fatalf("最后一条应为 end：%v", last)
	}
	if !strings.Contains(toStr(last["error"]), "租约耗尽") {
		t.Fatalf("end 记录应包含失败原因：%v", last)
	}
	if toStr(last["error_code"]) != "exit_without_end" {
		t.Fatalf("end 记录应带 error_code：%v", last)
	}
	// 已写过 end 的不重复追加。
	before := len(recs)
	r.ensureTaskEnded(1, "again")
	if got := len(readTaskPhases(t, tasksFile)); got != before {
		t.Fatalf("已有 end 不应重复写：before=%d after=%d", before, got)
	}
}
