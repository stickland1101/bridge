package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"testing"

	"github.com/stickland1101/bridge/internal/archive"
	"github.com/stickland1101/bridge/internal/client"
)

// fakeWorkspaceClient 实现 workspaceSyncClient，用于不经过 HTTP 的预同步单测。
type fakeWorkspaceClient struct {
	stat     client.StatResp
	statErr  error
	files    map[string][]byte
	getErr   error
	pushed   int
	pushErr  error
	execCall int
	execOut  string
	execCode int
	execErr  error
}

func (f *fakeWorkspaceClient) Stat(context.Context, string) (client.StatResp, error) {
	if f.statErr != nil {
		return client.StatResp{}, f.statErr
	}
	return f.stat, nil
}

func (f *fakeWorkspaceClient) GetFile(_ context.Context, p string) ([]byte, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	b, ok := f.files[p]
	if !ok {
		return nil, fmt.Errorf("%w: %s", client.ErrNotFound, p)
	}
	return b, nil
}

func (f *fakeWorkspaceClient) PutFile(_ context.Context, dir, name string, data []byte, _ int64) error {
	if f.files == nil {
		f.files = map[string][]byte{}
	}
	f.files[path.Join(dir, name)] = data
	return nil
}

func (f *fakeWorkspaceClient) PushDirStream(context.Context, string, string, int64) (int64, error) {
	f.pushed++
	if f.pushErr != nil {
		return 0, f.pushErr
	}
	return 123, nil
}

func (f *fakeWorkspaceClient) Exec(_ context.Context, _ client.ExecReq, onEvent func(client.Event)) (int, error) {
	f.execCall++
	if f.execErr != nil {
		return -1, f.execErr
	}
	if onEvent != nil && f.execOut != "" {
		onEvent(client.Event{T: "out", D: base64.StdEncoding.EncodeToString([]byte(f.execOut))})
	}
	return f.execCode, nil
}

func writeWorkspace(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func manifestJSON(t *testing.T, root string) []byte {
	t.Helper()
	m, err := buildLocalWorkspaceManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func workspaceTestRunner(local, remote string) *acpRunner {
	return &acpRunner{
		f:   &acpFlags{syncMode: "none", syncIfMissing: true, syncMaxMB: 64},
		cfg: &acpConfig{localCwd: local, remoteCwd: remote, trace: "t-manifest"},
	}
}

// ① 远端目录非空，但 manifest 与本地不一致 → 仍触发同步。
func TestMaybePushWorkspacePushesOnManifestMismatch(t *testing.T) {
	local := writeWorkspace(t, map[string]string{"go.mod": "module x\n", "src/a.go": "package a\n"})
	stale := writeWorkspace(t, map[string]string{"go.mod": "old\n"})
	remote := "/work/presync-demo"
	fc := &fakeWorkspaceClient{
		stat:    client.StatResp{Exists: true, IsDir: true, Entries: 4},
		files:   map[string][]byte{path.Join(remote, archive.WorkspaceManifestFile): manifestJSON(t, stale)},
		execOut: "go.mod\nsrc\n.bridge-workspace-manifest.json\n",
	}
	r := workspaceTestRunner(local, remote)

	need, _, reason, err := workspaceNeedsSync(context.Background(), fc, local, remote)
	if err != nil {
		t.Fatal(err)
	}
	if !need || reason == "" {
		t.Fatalf("manifest 不一致应判定需要同步，need=%v reason=%q", need, reason)
	}
	if err := r.maybePushWorkspace(context.Background(), fc); err != nil {
		t.Fatal(err)
	}
	if fc.pushed != 1 {
		t.Fatalf("应推送 1 次，实际 %d", fc.pushed)
	}
	if fc.execCall != 1 {
		t.Fatalf("推送后应在远端 ls 核对，exec 调用 %d", fc.execCall)
	}
	if _, ok := fc.files[path.Join(remote, archive.WorkspaceManifestFile)]; !ok {
		t.Fatal("推送后应写回远端 manifest")
	}
}

// ② manifest 相符时跳过同步。
func TestMaybePushWorkspaceSkipsOnManifestMatch(t *testing.T) {
	local := writeWorkspace(t, map[string]string{"go.mod": "module x\n", "src/a.go": "package a\n"})
	remote := "/work/presync-demo"
	fc := &fakeWorkspaceClient{
		stat:  client.StatResp{Exists: true, IsDir: true, Entries: 3},
		files: map[string][]byte{path.Join(remote, archive.WorkspaceManifestFile): manifestJSON(t, local)},
	}
	r := workspaceTestRunner(local, remote)

	need, _, reason, err := workspaceNeedsSync(context.Background(), fc, local, remote)
	if err != nil {
		t.Fatal(err)
	}
	if need {
		t.Fatalf("manifest 一致不应同步，reason=%q", reason)
	}
	if err := r.maybePushWorkspace(context.Background(), fc); err != nil {
		t.Fatal(err)
	}
	if fc.pushed != 0 || fc.execCall != 0 {
		t.Fatalf("一致时应跳过推送与核对，pushed=%d exec=%d", fc.pushed, fc.execCall)
	}
}

// ③ 旧执行端没有远端 manifest：非空目录也要重推。
func TestMaybePushWorkspacePushesWhenManifestMissing(t *testing.T) {
	local := writeWorkspace(t, map[string]string{"go.mod": "module x\n"})
	remote := "/work/presync-demo"
	fc := &fakeWorkspaceClient{
		stat:    client.StatResp{Exists: true, IsDir: true, Entries: 2},
		files:   map[string][]byte{},
		execOut: "go.mod\n",
	}
	r := workspaceTestRunner(local, remote)

	need, _, _, err := workspaceNeedsSync(context.Background(), fc, local, remote)
	if err != nil {
		t.Fatal(err)
	}
	if !need {
		t.Fatal("缺少远端 manifest 应判定需要同步")
	}
	if err := r.maybePushWorkspace(context.Background(), fc); err != nil {
		t.Fatal(err)
	}
	if fc.pushed != 1 {
		t.Fatalf("应推送 1 次，实际 %d", fc.pushed)
	}
}

// 远端 ls 为空时报错：推送后不能拿空工作区起会话。
func TestVerifyRemoteWorkspaceRejectsEmptyListing(t *testing.T) {
	remote := "/work/presync-demo"
	fc := &fakeWorkspaceClient{execOut: "  \n"}
	if err := verifyRemoteWorkspace(context.Background(), fc, remote, nil); err == nil {
		t.Fatal("空 ls 应报错")
	}
}
