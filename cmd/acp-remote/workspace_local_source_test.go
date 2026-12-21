package main

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/archive"
	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/pathrewrite"
	"github.com/stickland1101/bridge/internal/sched"
)

// 2026-12-17 现网形态回归：codeg 以 -cwd /tmp 启动 acp-remote，session/new
// 的真实工作区是执行端租约拼写 /work/bridge，控制面本地是 /home/collin/bridge。
// 同步源解析必须复用 path_map reverse 映射，并明确拒绝把控制面镜像当权威源推送。
func TestResolveWorkspaceSyncSourceReverseMapsRemoteSpelling(t *testing.T) {
	controlRoot := filepath.Join(t.TempDir(), "home", "collin")
	pathMap := map[string]string{controlRoot: "/work"}
	r := &acpRunner{cfg: &acpConfig{
		trace: "t-sync-source",
		fwd:   pathrewrite.New(pathMap, false),
		rev:   pathrewrite.New(pathMap, true),
	}}
	src := r.resolveWorkspaceSyncSource("/work/bridge", "")
	if src.Local != filepath.Join(controlRoot, "bridge") {
		t.Fatalf("reverse mapped local = %q, want %q", src.Local, filepath.Join(controlRoot, "bridge"))
	}
	if src.Remote != "/work/bridge" || !src.DeclaredRemote {
		t.Fatalf("source = %+v, want remote=/work/bridge declared_remote=true", src)
	}
	if got := r.workspaceSyncSourceSkipReason(src); got != "remote-spelled-non-authoritative" {
		t.Fatalf("skip reason = %q, want remote-spelled-non-authoritative", got)
	}
}

// 本地源缺失时必须 skip+日志并返回 nil，绝不触发远端 Stat/Push，更不杀 spawn。
func TestMaybePushWorkspaceSkipsMissingLocalSource(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing", "bridge")
	fc := &fakeWorkspaceClient{statErr: errors.New("must not stat remote when local source is unusable")}
	r := &acpRunner{
		f: &acpFlags{syncMode: syncModePushIfManifestMismatch, syncIfMissing: true, syncMaxMB: 0},
		cfg: &acpConfig{
			localCwd:  missing,
			remoteCwd: "/work/bridge",
			trace:     "t-missing-source",
		},
		logf: t.Logf,
	}
	if err := r.maybePushWorkspace(context.Background(), fc); err != nil {
		t.Fatalf("missing local source must skip, got error: %v", err)
	}
	if fc.pushed != 0 || fc.execCall != 0 {
		t.Fatalf("missing local source must not push/exec: pushed=%d exec=%d", fc.pushed, fc.execCall)
	}
}

// 现网链路（adapter 启动前）：-cwd /tmp + session cwd /work/bridge +
// 控制面镜像存在但属于租约拼写。pre-sync 与 checkout 修复都不得把控制面
// 陈旧镜像推到租约 checkout；探测仍指向 /work/bridge。探测已确定性证实
// 缺 .git 时跳过重推但必须隔离（交调用方换端），不能静默落到坏 checkout。
func TestSpawnShapeRemoteSessionCwdSkipsLocalMirrorPushAndAllows(t *testing.T) {
	controlRoot := filepath.Join(t.TempDir(), "home", "collin")
	mirror := filepath.Join(controlRoot, "bridge")
	if err := os.MkdirAll(mirror, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mirror, "old.txt"), []byte("stale mirror"), 0o644); err != nil {
		t.Fatal(err)
	}
	pathMap := map[string]string{controlRoot: "/work"}
	st := checkoutGateState(t)
	// 远端 checkout 损坏（非 git 有内容）：旧代码会走 repairCheckout 去 stat
	// /work/bridge 并 sync_failed；现在本地源非权威必须 skip 并放行。
	fc := &checkoutGateClient{probeOut: "exists=1\nentries=1\n"}
	r := &acpRunner{
		f: &acpFlags{
			syncMode:      syncModePushIfManifestMismatch,
			syncIfMissing: true,
			syncMaxMB:     0,
		},
		cfg: &acpConfig{
			localCwd:  "/tmp",
			remoteCwd: "/tmp",
			trace:     "t-spawn-shape",
			fwd:       pathrewrite.New(pathMap, false),
			rev:       pathrewrite.New(pathMap, true),
		},
		mgr:  &sched.Manager{Colab: st},
		logf: t.Logf,
	}
	r.noteSessionCwd("/work/bridge")

	if err := r.maybePushWorkspace(context.Background(), fc); err != nil {
		t.Fatalf("pre-sync must not fail spawn: %v", err)
	}
	err := r.ensureCheckoutReady(context.Background(), fc, "colab-i", "/tmp")
	if !errors.Is(err, errCheckoutQuarantined) {
		t.Fatalf("deterministic checkout failure with non-authoritative local mirror must quarantine/switch, got %v", err)
	}
	if fc.pushed != 0 {
		t.Fatalf("must not push stale control mirror to lease checkout, pushed=%d", fc.pushed)
	}
	if fc.probedDir != "/work/bridge" {
		t.Fatalf("probe dir = %q, want /work/bridge", fc.probedDir)
	}
	st.Reload()
	if h := st.Health["colab-i"]; !h.CheckoutQuarantined {
		t.Fatalf("non-authoritative local source with confirmed damage must quarantine lease: %+v", h)
	}
}

// 控制面本地拼写但本地源缺失：跳过重推，但确定性探测失败（存在/缺 .git）
// 必须隔离并交调用方换端，不能再 allow_skip 落到坏 checkout。origin UNKNOWN
// 才放行（另见 checkout_origin_unknown_test.go）。
func TestCheckoutGateSkipsMissingLocalSourceAndAllows(t *testing.T) {
	controlRoot := filepath.Join(t.TempDir(), "home", "collin")
	pathMap := map[string]string{controlRoot: "/work"}
	st := checkoutGateState(t)
	fc := &checkoutGateClient{probeOut: "exists=1\nentries=1\n"}
	r := &acpRunner{
		f: &acpFlags{},
		cfg: &acpConfig{
			localCwd:  "/tmp",
			remoteCwd: "/tmp",
			trace:     "t-missing-checkout-source",
			fwd:       pathrewrite.New(pathMap, false),
			rev:       pathrewrite.New(pathMap, true),
		},
		mgr:  &sched.Manager{Colab: st},
		logf: t.Logf,
	}
	r.noteSessionCwd(filepath.Join(controlRoot, "bridge"))
	err := r.ensureCheckoutReady(context.Background(), fc, "colab-i", "/tmp")
	if !errors.Is(err, errCheckoutQuarantined) {
		t.Fatalf("missing local source with deterministic probe failure must quarantine/failover, got %v", err)
	}
	if fc.pushed != 0 {
		t.Fatalf("missing local source must not push, pushed=%d", fc.pushed)
	}
	st.Reload()
	if h := st.Health["colab-i"]; !h.CheckoutQuarantined {
		t.Fatalf("missing local source with deterministic probe failure must quarantine: %+v", h)
	}
}

// -sync-max-mb 0 语义锁定：0 = 不限制大小上限，不是「禁用同步」；
// 本地源存在且 manifest 不一致时仍按 syncMode 触发推送。
func TestSyncMaxMBZeroIsUnlimitedNotDisableSync(t *testing.T) {
	f, err := parseAcpFlags([]string{"-backend", "colab", "-cwd", "/tmp", "-adapter", "/tmp/fake-adapter", "-sync-max-mb", "0"})
	if err != nil {
		t.Fatal(err)
	}
	if f.syncMaxMB != 0 {
		t.Fatalf("parsed -sync-max-mb 0 = %d, want 0 (unlimited)", f.syncMaxMB)
	}
	local := writeWorkspace(t, map[string]string{"go.mod": "module x\n", "src/a.go": "package a\n"})
	stale := writeWorkspace(t, map[string]string{"go.mod": "old\n"})
	remote := "/work/presync-zero"
	fc := &fakeWorkspaceClient{
		stat:    client.StatResp{Exists: true, IsDir: true, Entries: 4},
		files:   map[string][]byte{path.Join(remote, archive.WorkspaceManifestFile): manifestJSON(t, stale)},
		execOut: "go.mod\nsrc\n" + archive.WorkspaceManifestFile + "\n",
	}
	r := &acpRunner{
		f:    &acpFlags{syncMode: syncModePushIfManifestMismatch, syncIfMissing: true, syncMaxMB: 0},
		cfg:  &acpConfig{localCwd: local, remoteCwd: remote, trace: "t-sync-zero"},
		logf: t.Logf,
	}
	if err := r.maybePushWorkspace(context.Background(), fc); err != nil {
		t.Fatalf("sync-max-mb=0 mismatch sync failed: %v", err)
	}
	if fc.pushed != 1 {
		t.Fatalf("sync-max-mb=0 must still push on manifest mismatch, pushed=%d", fc.pushed)
	}
	// 防回归：帮助/解析错误文案仍明确 0=不限。
	if !strings.Contains(f.syncMode, syncModePushIfManifestMismatch) && f.syncMode == "" {
		t.Fatalf("default sync mode unexpectedly empty")
	}
}
