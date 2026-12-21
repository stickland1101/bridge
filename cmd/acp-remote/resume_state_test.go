package main

// HIB-WAKE-FIX：跨进程恢复凭据 + session/load 唤醒门的回归。
//
// 最关键的验收等价用例是 TestPrepareSessionLoadPushesPiCodeword：
// 控制面里有一条带 CODEWORD 的 Pi 会话，adapter 没有真正 attach（模拟
// acp_disconnect 杀掉进程后新起），session/load 前必须把这条会话文件推到
// 执行端；测试解包实际上传的 tar.gz，确认 codeword 真的在文件里。

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/proto"
	"github.com/stickland1101/bridge/internal/sessionfile"
)

func TestResumeStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := newResumeStore(dir)
	rec := resumeRecord{
		SID: "01a235ec-aaaa", Backend: "colab",
		ExecutorSessionID: "exec-9", ResumeToken: "secret-token", LastSeen: 88,
		RemoteCwd: "/work/x",
	}
	if err := s.save(rec); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, err := s.load("01a235ec-aaaa")
	if err != nil || got == nil {
		t.Fatalf("load: %v rec=%+v", err, got)
	}
	if got.ExecutorSessionID != "exec-9" || got.ResumeToken != "secret-token" || got.LastSeen != 88 {
		t.Fatalf("凭据不一致: %+v", got)
	}
	// 文件名必须是 hash，不能把 sessionId 直接当路径。
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 || strings.Contains(ents[0].Name(), rec.SID) {
		t.Fatalf("状态文件名不应包含 sid: %v", ents)
	}
	if _, err := s.load("other-sid"); err != nil {
		t.Fatalf("其它 sid 读到同目录文件应报错而不是误用: %v", err)
	}
}

func TestPersistResumeStateDebouncesAndLoads(t *testing.T) {
	dir := t.TempDir()
	r := &acpRunner{
		cfg:         &acpConfig{agent: "pi", remoteCwd: "/work/x"},
		resumeStore: newResumeStore(dir),
		resumeSID:   "sid-1",
		logf:        func(string, ...any) {},
	}
	r.dispatchExternalID = "sid-1"
	wel := &proto.Welcome{SessionID: "exec-1", ResumeToken: "tok-1", Head: 7, Resumed: true}
	r.persistResumeState(wel)
	r.persistResumeState(wel) // 同一凭据只落盘一次
	rec, err := r.resumeStore.load("sid-1")
	if err != nil || rec == nil {
		t.Fatalf("load: %v rec=%+v", err, rec)
	}
	if rec.ExecutorSessionID != "exec-1" || rec.ResumeToken != "tok-1" || rec.LastSeen != 7 {
		t.Fatalf("持久化内容不对: %+v", rec)
	}
	got, err := r.loadResumeState()
	if err != nil || got == nil || got.ResumeToken != "tok-1" {
		t.Fatalf("loadResumeState: %v %+v", err, got)
	}
}

func TestParseSessionLoad(t *testing.T) {
	p, ok := parseSessionLoad([]byte(`{"jsonrpc":"2.0","id":3,"method":"session/load","params":{"sessionId":"s-1","cwd":"/work/x"}}`))
	if !ok || p.SID != "s-1" || p.Cwd != "/work/x" || string(p.ID) != "3" {
		t.Fatalf("解析 session/load 失败: ok=%v %+v id=%s", ok, p, p.ID)
	}
	if _, ok := parseSessionLoad([]byte(`{"method":"session/new"}`)); ok {
		t.Fatal("session/new 不应被当成 session/load")
	}
}

// 无可用执行端连接时，session/load 必须快速显式失败，而不是等到超时后
// 静默新建会话。
func TestPrepareSessionLoadNoClientFailsExplicitly(t *testing.T) {
	old := resumeClientWait
	resumeClientWait = 20 * time.Millisecond
	defer func() { resumeClientWait = old }()
	r := &acpRunner{
		cfg:  &acpConfig{agent: "pi", localCwd: t.TempDir(), remoteCwd: "/work/x"},
		logf: func(string, ...any) {},
	}
	drop, msg := r.prepareSessionLoad([]byte(`{"id":1,"method":"session/load","params":{"sessionId":"s-1"}}`))
	if !drop || !strings.Contains(msg, "执行端连接未就绪") {
		t.Fatalf("应显式拒绝: drop=%v msg=%q", drop, msg)
	}
	var buf bytes.Buffer
	r.rawOutWriter = &buf
	r.rejectRequest([]byte(`{"id":1,"method":"session/load"}`), -32010, msg)
	var reply struct {
		ID    json.RawMessage `json:"id"`
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(buf.Bytes(), &reply); err != nil {
		t.Fatalf("错误回包不是合法 JSON: %v %q", err, buf.String())
	}
	if string(reply.ID) != "1" || reply.Error.Code != -32010 || !strings.Contains(reply.Error.Message, "resume_unavailable") {
		t.Fatalf("错误回包不对: %+v %s", reply, buf.String())
	}
}

type fakeExecServer struct {
	srv     *httptest.Server
	mu      sync.Mutex
	puts    [][]byte
	putHang bool
}

func newFakeExecServer(t *testing.T) *fakeExecServer {
	t.Helper()
	f := &fakeExecServer{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/health":
			_ = json.NewEncoder(w).Encode(client.Health{OK: true, PiSessionDir: "/remote/.pi/agent/sessions"})
		case r.URL.Path == "/v1/exec":
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write([]byte("{\"t\":\"exit\",\"code\":0}\n"))
		case r.URL.Path == "/v1/fs/put":
			body, _ := io.ReadAll(r.Body)
			f.mu.Lock()
			f.puts = append(f.puts, body)
			hang := f.putHang
			f.mu.Unlock()
			if hang {
				select {
				case <-r.Context().Done():
				case <-time.After(2 * time.Second):
				}
				return
			}
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeExecServer) client() *client.Client {
	return client.New(client.Backend{Name: "fake", URL: f.srv.URL})
}

func (f *fakeExecServer) pushedFiles(t *testing.T) []string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, body := range f.puts {
		gz, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			t.Fatalf("上传内容不是 gzip: %v", err)
		}
		tr := tar.NewReader(gz)
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("解 tar: %v", err)
			}
			data, _ := io.ReadAll(tr)
			out = append(out, hdr.Name+"\n"+string(data))
		}
	}
	return out
}

// HIB-WAKE-FIX 验收等价：session/load 之前，带 CODEWORD 的 Pi 上下文必须
// 被推到执行端 sessions 根；推到了才允许把 load 转发给 adapter。
func TestPrepareSessionLoadPushesPiCodeword(t *testing.T) {
	fake := newFakeExecServer(t)
	localCwd := t.TempDir()
	sid := "01a235ec-c0de"
	local := filepath.Join(localCwd, "sessions", "1700_"+sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		t.Fatal(err)
	}
	codeword := "ORCHID-7788"
	data := append(sessionfile.HeaderLine(sid, localCwd, time.Now()),
		[]byte(`{"type":"message","role":"user","content":"CODEWORD `+codeword+`"}`+"\n")...)
	if err := os.WriteFile(local, data, 0o600); err != nil {
		t.Fatal(err)
	}
	r := &acpRunner{
		cfg: &acpConfig{
			agent: "pi", localCwd: localCwd, remoteCwd: "/work/x", trace: "t1",
		},
		logf: func(string, ...any) {},
	}
	r.activeClient.Store(fake.client())
	r.syncer = &sessionSyncer{
		r: r, sid: sid, localPath: local,
		puller: &sessionfile.Puller{LocalPath: local, LocalCwd: localCwd, MaxBytes: 32 << 20},
	}
	drop, msg := r.prepareSessionLoad([]byte(`{"id":7,"method":"session/load","params":{"sessionId":"` + sid + `","cwd":"/work/x"}}`))
	if drop {
		t.Fatalf("有会话文件时不应拒绝: %s", msg)
	}
	files := fake.pushedFiles(t)
	if len(files) == 0 {
		t.Fatal("没有向执行端推送会话文件")
	}
	found := false
	for _, f := range files {
		body := f
		if i := strings.IndexByte(body, '\n'); i >= 0 {
			body = body[i+1:]
		}
		if strings.Contains(body, codeword) && sessionfile.HeaderID([]byte(body)) == sid {
			found = true
		}
	}
	if !found {
		t.Fatalf("推上去的会话文件里没有 codeword/正确 header: %q", files)
	}
}

// 控制面没有这条会话文件时（会话被销毁/从未落盘），不能靠 ensureBootstrap
// 的空 header 混过去；必须显式 resume_context_missing。
func TestPrepareSessionLoadMissingContextFailsExplicitly(t *testing.T) {
	fake := newFakeExecServer(t)
	localCwd := t.TempDir()
	r := &acpRunner{
		cfg: &acpConfig{
			agent: "pi", localCwd: localCwd, remoteCwd: "/work/x", trace: "t2",
		},
		logf: func(string, ...any) {},
	}
	r.activeClient.Store(fake.client())
	sid := "gone-1"
	r.syncer = &sessionSyncer{
		r: r, sid: sid, localPath: filepath.Join(localCwd, "gone.jsonl"),
		puller: &sessionfile.Puller{LocalPath: filepath.Join(localCwd, "gone.jsonl"), LocalCwd: localCwd, MaxBytes: 32 << 20},
	}
	drop, msg := r.prepareSessionLoad([]byte(`{"id":8,"method":"session/load","params":{"sessionId":"` + sid + `"}}`))
	if !drop || !strings.Contains(msg, "resume_context_missing") {
		t.Fatalf("缺上下文应显式拒绝: drop=%v msg=%q", drop, msg)
	}
	if strings.Contains(msg, "CODEWORD") {
		t.Fatalf("错误信息不应包含用户内容: %q", msg)
	}
}

// 推送超时（执行端不响应）必须收敛成带原因的显式失败，不能无限等待。
func TestPrepareSessionLoadPushTimeoutFailsExplicitly(t *testing.T) {
	fake := newFakeExecServer(t)
	fake.putHang = true
	localCwd := t.TempDir()
	sid := "slow-1"
	local := filepath.Join(localCwd, "slow.jsonl")
	data := append(sessionfile.HeaderLine(sid, localCwd, time.Now()),
		[]byte(`{"type":"message","role":"user","content":"x"}`+"\n")...)
	if err := os.WriteFile(local, data, 0o600); err != nil {
		t.Fatal(err)
	}
	old := sessionLoadPushTimeout
	sessionLoadPushTimeout = 120 * time.Millisecond
	defer func() { sessionLoadPushTimeout = old }()
	r := &acpRunner{
		cfg: &acpConfig{
			agent: "pi", localCwd: localCwd, remoteCwd: "/work/x", trace: "t3",
		},
		logf: func(string, ...any) {},
	}
	r.activeClient.Store(fake.client())
	r.syncer = &sessionSyncer{
		r: r, sid: sid, localPath: local,
		puller: &sessionfile.Puller{LocalPath: local, LocalCwd: localCwd, MaxBytes: 32 << 20},
	}
	start := time.Now()
	drop, msg := r.prepareSessionLoad([]byte(`{"id":9,"method":"session/load","params":{"sessionId":"` + sid + `"}}`))
	if !drop || !strings.Contains(msg, "resume_unavailable") || !strings.Contains(msg, "context deadline exceeded") {
		t.Fatalf("超时应显式拒绝并带原因: drop=%v msg=%q", drop, msg)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("超时没有及时返回: %s", elapsed)
	}
}

var _ = context.Background
