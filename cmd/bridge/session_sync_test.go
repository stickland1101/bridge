package main

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/piauth"
	"github.com/stickland1101/bridge/internal/server"
	"github.com/stickland1101/bridge/internal/sessionfile"
)

func testSessionEnv(t *testing.T) (cwd, remoteRoot string, c *client.Client) {
	t.Helper()
	home := t.TempDir()
	remoteRoot = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")
	t.Setenv("BRIDGE_REMOTE_SESSION_DIR", remoteRoot)

	cwd = filepath.Join(t.TempDir(), "project")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	token := "test-token-0123456789"
	srv := httptest.NewServer(server.New(server.Config{
		Token:        token,
		AllowedRoots: []string{remoteRoot},
		MaxJobs:      2,
	}).Handler())
	t.Cleanup(srv.Close)
	return cwd, remoteRoot, client.New(client.Backend{Name: "test", URL: srv.URL, Token: token})
}

func writeLocalSession(t *testing.T, cwd, id, cwdInHeader string, body string) (path string, data []byte) {
	t.Helper()
	path = filepath.Join(sessionfile.DefaultDir(cwd), "2026-01-01T00-00-00-000Z_"+id+".jsonl")
	data = []byte(`{"type":"session","id":"` + id + `","cwd":"` + cwdInHeader + `","version":3}` + "\n" + body)
	if err := sessionfile.WriteLocal(path, data); err != nil {
		t.Fatal(err)
	}
	return path, data
}

func TestPrepareSessionPushesAndPullBack(t *testing.T) {
	cwd, _, c := testSessionEnv(t)
	remoteCwd := "/work/project"
	localPath, localData := writeLocalSession(t, cwd, "sess-1", cwd, `{"type":"message","id":"m1","content":"hi"}`+"\n")

	plan := sessionfile.Plan{Kind: sessionfile.KindPath, LocalPath: localPath, ExpectedID: "sess-1", HasLocal: true}
	res := prepareSession(context.Background(), c, plan, cwd, remoteCwd, sessionfile.RemoteSessionsRoot(), &logger{})
	if res.abandon || res.remotePath == "" {
		t.Fatalf("prepare failed: %+v", res)
	}
	remotePath := res.remotePath
	wantPath := filepath.Join(sessionfile.RemoteSessionsRoot(), sessionfile.EncodeCwd(remoteCwd), filepath.Base(localPath))
	if remotePath != wantPath {
		t.Fatalf("remote=%q want %q", remotePath, wantPath)
	}
	got, err := c.GetFile(context.Background(), remotePath)
	if err != nil {
		t.Fatal(err)
	}
	h, ok := sessionfile.ReadHeader(got)
	if !ok || h.Cwd != remoteCwd || h.ID != "sess-1" {
		t.Fatalf("remote header=%+v ok=%v", h, ok)
	}
	if !strings.Contains(string(got), `"content":"hi"`) {
		t.Fatalf("remote body=%s", got)
	}

	// 模拟执行端追加了一轮消息；finish 应拉回并保留本地 cwd。
	appendRemote := append(got, []byte(`{"type":"message","id":"m2","content":"remote"}`+"\n")...)
	if err := sessionfile.WriteLocal(remotePath, appendRemote); err != nil {
		t.Fatal(err)
	}
	finishSession(context.Background(), c, plan, cwd, remoteCwd, remotePath, &logger{})
	local, err := os.ReadFile(localPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(local) <= len(localData) || !strings.Contains(string(local), `"content":"remote"`) {
		t.Fatalf("local not pulled: %s", local)
	}
	if h, _ := sessionfile.ReadHeader(local); h.Cwd != cwd {
		t.Fatalf("local header cwd=%q", h.Cwd)
	}
}

// 执行端显式 PI_CODING_AGENT_SESSION_DIR（Colab 的 /tmp/.pi/agent/sessions）
// 时 pi 直接写扁平文件，不再按 cwd 分组。prepareSession 必须按扁平路径拉回，
// finishSession 也必须从同一路径回收；否则会话永远到不了控制面。
func TestPrepareSessionPullsFlatRemoteLayout(t *testing.T) {
	cwd, remoteRoot, c := testSessionEnv(t)
	remoteCwd := "/work/project"
	name := "2026-01-01T00-00-00-000Z_flat.jsonl"
	flat := filepath.Join(remoteRoot, name)
	data := []byte(`{"type":"session","id":"flat","cwd":"` + remoteCwd + `","version":3}` + "\n" +
		`{"type":"message","id":"m1","content":"from-flat"}` + "\n")
	if err := sessionfile.WriteLocal(flat, data); err != nil {
		t.Fatal(err)
	}

	// 控制面上没有这份文件：HasLocal=false，只能按 --session 的远端路径恢复。
	localPath := filepath.Join(sessionfile.DefaultDir(cwd), name)
	plan := sessionfile.Plan{
		Kind:       sessionfile.KindPath,
		Original:   flat,
		LocalPath:  localPath,
		ExpectedID: "",
		HasLocal:   false,
	}
	if got := plan.RemotePathFrom(remoteRoot, remoteCwd); got != flat {
		t.Fatalf("remote path=%q want flat %q", got, flat)
	}
	res := prepareSession(context.Background(), c, plan, cwd, remoteCwd, remoteRoot, &logger{})
	if res.abandon || res.remotePath != flat {
		t.Fatalf("prepare=%+v want remote=%q", res, flat)
	}
	local, err := os.ReadFile(localPath)
	if err != nil {
		t.Fatalf("flat remote was not pulled: %v", err)
	}
	if !strings.Contains(string(local), "from-flat") {
		t.Fatalf("pulled content=%s", local)
	}
	if h, _ := sessionfile.ReadHeader(local); h.Cwd != cwd {
		t.Fatalf("local header cwd=%q want %q", h.Cwd, cwd)
	}

	// 会话结束时执行端又追加了一轮：finishSession 仍按扁平路径回收。
	appended := append(append([]byte(nil), data...), []byte(`{"type":"message","id":"m2","content":"after"}`+"\n")...)
	if err := sessionfile.WriteLocal(flat, appended); err != nil {
		t.Fatal(err)
	}
	finishSession(context.Background(), c, plan, cwd, remoteCwd, res.remotePath, &logger{})
	local, _ = os.ReadFile(localPath)
	if !strings.Contains(string(local), "after") {
		t.Fatalf("flat remote append was not pulled: %s", local)
	}
}

func TestPrepareSessionPrefersNewerRemote(t *testing.T) {
	cwd, _, c := testSessionEnv(t)
	remoteCwd := "/work/project"
	localPath, _ := writeLocalSession(t, cwd, "sess-2", cwd, `{"type":"message","id":"m1"}`+"\n")
	plan := sessionfile.Plan{Kind: sessionfile.KindPath, LocalPath: localPath, ExpectedID: "sess-2", HasLocal: true}
	remotePath := plan.RemotePath(remoteCwd)
	newer := []byte(`{"type":"session","id":"sess-2","cwd":"` + remoteCwd + `"}` + "\n" +
		`{"type":"message","id":"m1"}` + "\n" +
		`{"type":"message","id":"m2","content":"from-remote"}` + "\n")
	if err := sessionfile.WriteLocal(remotePath, newer); err != nil {
		t.Fatal(err)
	}
	if res := prepareSession(context.Background(), c, plan, cwd, remoteCwd, sessionfile.RemoteSessionsRoot(), &logger{}); res.abandon || res.remotePath == "" {
		t.Fatalf("prepare failed: %+v", res)
	}
	local, _ := os.ReadFile(localPath)
	if !strings.Contains(string(local), "from-remote") {
		t.Fatalf("newer remote was not pulled: %s", local)
	}
}

func TestFinishNewSessionAndIDMismatch(t *testing.T) {
	cwd, _, c := testSessionEnv(t)
	remoteCwd := "/work/project"
	remotePath := filepath.Join(sessionfile.RemoteSessionsRoot(), sessionfile.EncodeCwd(remoteCwd), "2026-01-01T00-00-00-000Z_new.jsonl")
	data := []byte(`{"type":"session","id":"new","cwd":"` + remoteCwd + `"}` + "\n" + `{"type":"message","id":"m1"}` + "\n")
	if err := sessionfile.WriteLocal(remotePath, data); err != nil {
		t.Fatal(err)
	}
	plan := sessionfile.Plan{Kind: sessionfile.KindNew, LocalDir: sessionfile.DefaultDir(cwd)}
	finishSession(context.Background(), c, plan, cwd, remoteCwd, remotePath, &logger{})
	target := filepath.Join(plan.LocalDir, filepath.Base(remotePath))
	local, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if h, _ := sessionfile.ReadHeader(local); h.Cwd != cwd {
		t.Fatalf("local header cwd=%q", h.Cwd)
	}

	// 执行端文件 id 变了：不能覆盖已有本地历史。
	localPath, before := writeLocalSession(t, cwd, "expected", cwd, `{"type":"message","id":"old"}`+"\n")
	badPlan := sessionfile.Plan{Kind: sessionfile.KindPath, LocalPath: localPath, ExpectedID: "expected", HasLocal: true}
	badRemote := filepath.Join(sessionfile.RemoteSessionsRoot(), sessionfile.EncodeCwd(remoteCwd), filepath.Base(localPath))
	bad := []byte(`{"type":"session","id":"other","cwd":"` + remoteCwd + `"}` + "\n")
	if err := sessionfile.WriteLocal(badRemote, bad); err != nil {
		t.Fatal(err)
	}
	finishSession(context.Background(), c, badPlan, cwd, remoteCwd, badRemote, &logger{})
	after, _ := os.ReadFile(localPath)
	if string(after) != string(before) {
		t.Fatalf("local history was overwritten: %s", after)
	}
}

func TestTrackerSeesSessionFile(t *testing.T) {
	var tr sessionfile.Tracker
	tr.Observe([]byte(`{"type":"response","command":"get_state","success":true,"data":{"sess`))
	tr.Observe([]byte(`ionId":"abc","sessionFile":"/tmp/.pi/agent/sessions/x.jsonl"}}` + "\n"))
	if tr.Path() != "/tmp/.pi/agent/sessions/x.jsonl" || tr.ID() != "abc" {
		t.Fatalf("path=%q id=%q", tr.Path(), tr.ID())
	}
}

// 断线重连后：执行端在断开期间追加的内容应被 reconcile 合并回本地。
func TestReconcileIncrementalPullsRemoteAppend(t *testing.T) {
	cwd, _, c := testSessionEnv(t)
	remoteCwd := "/work/project"
	localPath, _ := writeLocalSession(t, cwd, "sess-r", cwd, `{"type":"message","id":"m1"}`+"\n")
	plan := sessionfile.Plan{Kind: sessionfile.KindPath, LocalPath: localPath, ExpectedID: "sess-r", HasLocal: true}
	remotePath := plan.RemotePath(remoteCwd)
	// 远端 = 本地前缀 + 断开期间追加的两条。
	remote := []byte(`{"type":"session","id":"sess-r","cwd":"` + remoteCwd + `"}` + "\n" +
		`{"type":"message","id":"m1"}` + "\n" +
		`{"type":"message","id":"m2","content":"while-disconnected"}` + "\n")
	if err := sessionfile.WriteLocal(remotePath, remote); err != nil {
		t.Fatal(err)
	}
	reconcileSessionIncremental(context.Background(), c, plan, cwd, remoteCwd, remotePath, &logger{})
	local, _ := os.ReadFile(localPath)
	if !strings.Contains(string(local), "while-disconnected") {
		t.Fatalf("远端追加未合并回本地: %s", local)
	}
	if h, _ := sessionfile.ReadHeader(local); h.Cwd != cwd {
		t.Fatalf("本地 header cwd 应保留本地值: %q", h.Cwd)
	}
}

// 真分叉：两侧各自追加不同内容，reconcile 应保留两者并写 .conflict。
func TestReconcileIncrementalDivergenceKeepsConflict(t *testing.T) {
	cwd, _, c := testSessionEnv(t)
	remoteCwd := "/work/project"
	localPath, _ := writeLocalSession(t, cwd, "sess-d", cwd, `{"type":"message","id":"m1"}`+"\n")
	plan := sessionfile.Plan{Kind: sessionfile.KindPath, LocalPath: localPath, ExpectedID: "sess-d", HasLocal: true}
	remotePath := plan.RemotePath(remoteCwd)
	remote := []byte(`{"type":"session","id":"sess-d","cwd":"` + remoteCwd + `"}` + "\n" +
		`{"type":"message","id":"m1"}` + "\n" +
		`{"type":"message","id":"remote-only"}` + "\n")
	if err := sessionfile.WriteLocal(remotePath, remote); err != nil {
		t.Fatal(err)
	}
	// 本地也追加一条不同的（模拟双端并发写）。
	localNow, _ := os.ReadFile(localPath)
	localNow = append(localNow, []byte(`{"type":"message","id":"local-only"}`+"\n")...)
	if err := sessionfile.WriteLocal(localPath, localNow); err != nil {
		t.Fatal(err)
	}
	reconcileSessionIncremental(context.Background(), c, plan, cwd, remoteCwd, remotePath, &logger{})
	merged, _ := os.ReadFile(localPath)
	if !strings.Contains(string(merged), "local-only") || !strings.Contains(string(merged), "remote-only") {
		t.Fatalf("分叉合并应保留两侧: %s", merged)
	}
	conflict, err := os.ReadFile(localPath + ".conflict")
	if err != nil || !strings.Contains(string(conflict), "diverged") {
		t.Fatalf("应写 .conflict 告警: err=%v content=%s", err, conflict)
	}
}

// 本地文件尾部被写了一半（进程被杀）：推送前必须截断到最后一条完整行，
// 否则 pi 加载它时会以 code=1 退出，进而把整轮对话变成空回复。
func TestPrepareSessionRepairsTruncatedLocal(t *testing.T) {
	cwd, _, c := testSessionEnv(t)
	remoteCwd := "/work/project"
	localPath, _ := writeLocalSession(t, cwd, "sess-trunc", cwd, `{"type":"message","id":"m1","content":"hi"}`+"\n")
	f, err := os.OpenFile(localPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"type":"message","id":"m2","content":"写了一半`); err != nil {
		t.Fatal(err)
	}
	f.Close()

	plan := sessionfile.Plan{Kind: sessionfile.KindPath, LocalPath: localPath, ExpectedID: "sess-trunc", HasLocal: true}
	res := prepareSession(context.Background(), c, plan, cwd, remoteCwd, sessionfile.RemoteSessionsRoot(), &logger{})
	if res.abandon || res.remotePath == "" {
		t.Fatalf("prepare failed: %+v", res)
	}
	remote, err := c.GetFile(context.Background(), res.remotePath)
	if err != nil {
		t.Fatal(err)
	}
	if !sessionfile.Usable(remote) {
		t.Fatalf("pushed an unusable session file: %q", remote)
	}
	if strings.Contains(string(remote), "写了一半") {
		t.Fatalf("truncated tail was pushed: %q", remote)
	}
	if !strings.Contains(string(remote), `"content":"hi"`) {
		t.Fatalf("complete lines were lost: %q", remote)
	}
	local, err := os.ReadFile(localPath)
	if err != nil {
		t.Fatal(err)
	}
	if !sessionfile.Usable(local) || strings.Contains(string(local), "写了一半") {
		t.Fatalf("local file was not repaired: %q", local)
	}
}

// 两侧都不可用（有内容但没有合法 header）：必须放弃恢复会话，并把残骸挪走，
// 否则下次 --continue 还会选中它，形成「坏文件→崩溃→又生成坏文件」的循环。
// 注意：文件根本不存在（或 0 字节）不算损坏——把路径交给 pi 让它就地新建即可。
func TestPrepareSessionAbandonsAndQuarantines(t *testing.T) {
	cwd, _, c := testSessionEnv(t)
	remoteCwd := "/work/project"
	localPath := filepath.Join(sessionfile.DefaultDir(cwd), "2026-01-01T00-00-00-000Z_sess-dead.jsonl")
	if err := sessionfile.WriteLocal(localPath, []byte(`{"type":"message","id":"m1"}`+"\n"+"半截损坏内容")); err != nil {
		t.Fatal(err)
	}
	plan := sessionfile.Plan{Kind: sessionfile.KindPath, LocalPath: localPath, ExpectedID: "", HasLocal: true}
	res := prepareSession(context.Background(), c, plan, cwd, remoteCwd, sessionfile.RemoteSessionsRoot(), &logger{})
	if !res.abandon {
		t.Fatalf("expected abandon, got %+v", res)
	}
	if _, err := os.Stat(localPath); !os.IsNotExist(err) {
		t.Fatalf("broken session file was not quarantined: %v", err)
	}
	if _, err := os.Stat(sessionfile.DefaultDir(cwd)); err == nil {
		ents, _ := os.ReadDir(sessionfile.DefaultDir(cwd))
		for _, e := range ents {
			if strings.HasSuffix(e.Name(), ".jsonl") {
				t.Fatalf("sessions dir still holds a broken file: %s", e.Name())
			}
		}
	}
}

// 文件不存在时保持原行为：路径照常传给 pi，由它就地新建。
func TestPrepareSessionKeepsPathWhenNothingExists(t *testing.T) {
	cwd, _, c := testSessionEnv(t)
	remoteCwd := "/work/project"
	localPath := filepath.Join(sessionfile.DefaultDir(cwd), "2026-01-01T00-00-00-000Z_sess-new.jsonl")
	if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
		t.Fatal(err)
	}
	plan := sessionfile.Plan{Kind: sessionfile.KindPath, LocalPath: localPath, HasLocal: false}
	res := prepareSession(context.Background(), c, plan, cwd, remoteCwd, sessionfile.RemoteSessionsRoot(), &logger{})
	if res.abandon || res.remotePath == "" {
		t.Fatalf("should keep remote path, got %+v", res)
	}
}

// 执行端文件没有合法 header（半写/非会话）：不能拉回覆盖本地历史。
func TestFinishSessionSkipsInvalidRemote(t *testing.T) {
	cwd, _, c := testSessionEnv(t)
	remoteCwd := "/work/project"
	localPath, before := writeLocalSession(t, cwd, "sess-keep", cwd, `{"type":"message","id":"m1"}`+"\n")
	plan := sessionfile.Plan{Kind: sessionfile.KindPath, LocalPath: localPath, ExpectedID: "sess-keep", HasLocal: true}
	remotePath := plan.RemotePath(remoteCwd)
	if err := sessionfile.WriteLocal(remotePath, []byte("not a session file\n")); err != nil {
		t.Fatal(err)
	}
	finishSession(context.Background(), c, plan, cwd, remoteCwd, remotePath, &logger{})
	after, _ := os.ReadFile(localPath)
	if string(after) != string(before) {
		t.Fatalf("invalid remote overwrote local history: %q", after)
	}
}

// 配置推送按内容判定，控制面改了 models.json 必须能覆盖执行端旧副本。
func TestEnsurePiAuthRepushesChangedContent(t *testing.T) {
	cwd, remoteRoot, c := testSessionEnv(t)
	_ = cwd
	t.Setenv("BRIDGE_REMOTE_AGENT_DIR", filepath.Join(remoteRoot, "agent"))
	agentDir := filepath.Join(os.Getenv("HOME"), ".pi", "agent")
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(body string) {
		if err := os.WriteFile(filepath.Join(agentDir, "models.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"v":1}`)
	piauth.Sync(context.Background(), c, filepath.Join(remoteRoot, "agent"), (&logger{}).Printf)
	remote := filepath.Join(remoteRoot, "agent", "models.json")
	if got, err := c.GetFile(context.Background(), remote); err != nil || string(got) != `{"v":1}` {
		t.Fatalf("first push failed: %q %v", got, err)
	}
	// 内容变了：必须覆盖执行端旧副本（旧实现只在「目录条目不足」时才推）。
	write(`{"v":2,"compat":true}`)
	piauth.Sync(context.Background(), c, filepath.Join(remoteRoot, "agent"), (&logger{}).Printf)
	if got, err := c.GetFile(context.Background(), remote); err != nil || string(got) != `{"v":2,"compat":true}` {
		t.Fatalf("changed content was not pushed: %q %v", got, err)
	}
	// settings.json also syncs: defaultModel picks the model for new sessions; skipping it drifts.
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte(`{"defaultModel":"hy4-flash-free"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	piauth.Sync(context.Background(), c, filepath.Join(remoteRoot, "agent"), (&logger{}).Printf)
	remoteSettings := filepath.Join(remoteRoot, "agent", "settings.json")
	// L4：piauth 会在缺 retry 块时补网关瞬断重试预算，比较时按同一条补丁路径。
	wantSettings, _ := piauth.WithGatewayRetrySettings([]byte(`{"defaultModel":"hy4-flash-free"}`))
	if got, err := c.GetFile(context.Background(), remoteSettings); err != nil || string(got) != string(wantSettings) {
		t.Fatalf("settings.json was not pushed: %q %v", got, err)
	}
}

// 会话 HOME 分区必须能被执行端上报，否则控制面看不见 tmpfs 写满。
func TestSysInfoReportsSessionHome(t *testing.T) {
	_, remoteRoot, c := testSessionEnv(t)
	si := c.SysInfo(context.Background())
	if !si.OK {
		t.Fatalf("sysinfo not ok: %s", si.ErrText)
	}
	if si.HomePath == "" || si.HomeTotal == 0 {
		t.Fatalf("missing home disk fields: %+v", si)
	}
	if si.HomeFree <= 0 {
		t.Fatalf("home free=%dMB total=%dMB", si.HomeFree, si.HomeTotal)
	}
	if ensureRemoteDisk(context.Background(), c, "test", "linux", remoteRoot, sessionfile.RemoteSessionsRoot(), &logger{}) != true {
		t.Fatal("space is fine, should not refuse")
	}
}
