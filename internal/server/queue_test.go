package server

import (
	"context"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/proto"
)

func TestWaitSessionSlotImmediateWhenFree(t *testing.T) {
	srv := New(Config{MaxJobs: 4, AllowSession: true})
	if err := srv.waitSessionSlot(context.Background(), nil); err != nil {
		t.Fatalf("空闲时应立即拿到槽位: %v", err)
	}
	srv.releaseSession()
}

func TestWaitSessionSlotNoQueue(t *testing.T) {
	srv := New(Config{MaxJobs: 1, MaxSessions: 1, AllowSession: true})
	if err := srv.waitSessionSlot(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if err := srv.waitSessionSlot(context.Background(), nil); err == nil {
		srv.releaseSession()
		t.Fatal("占满且无排队应立即失败")
	}
	srv.releaseSession()
}

func TestWaitSessionSlotQueuesUntilFreed(t *testing.T) {
	srv := New(Config{MaxJobs: 1, MaxSessions: 1, AllowSession: true, SessionQueueWait: 3 * time.Second})
	if err := srv.waitSessionSlot(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(400 * time.Millisecond)
		srv.releaseSession()
	}()
	queued := 0
	start := time.Now()
	if err := srv.waitSessionSlot(context.Background(), func(pos int) {
		queued++
		if pos < 1 {
			t.Errorf("排队位置应从 1 开始, got %d", pos)
		}
	}); err != nil {
		t.Fatalf("排队后应拿到槽位: %v", err)
	}
	defer srv.releaseSession()
	if queued == 0 || time.Since(start) < 200*time.Millisecond {
		t.Fatalf("排队行为异常: queued=%d elapsed=%s", queued, time.Since(start))
	}
}

func TestWaitSessionSlotQueueTimeout(t *testing.T) {
	srv := New(Config{MaxJobs: 1, MaxSessions: 1, AllowSession: true, SessionQueueWait: 200 * time.Millisecond})
	if err := srv.waitSessionSlot(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	defer srv.releaseSession()
	start := time.Now()
	if err := srv.waitSessionSlot(context.Background(), nil); err == nil {
		srv.releaseSession()
		t.Fatal("排队超时应失败")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("排队超时未及时返回")
	}
}

func TestWaitSessionSlotContextCancel(t *testing.T) {
	srv := New(Config{MaxJobs: 1, MaxSessions: 1, AllowSession: true, SessionQueueWait: 10 * time.Second})
	if err := srv.waitSessionSlot(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	defer srv.releaseSession()
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	if err := srv.waitSessionSlot(ctx, nil); err != context.Canceled {
		t.Fatalf("应返回 context.Canceled, got %v", err)
	}
}

// 端到端：真实 WS 会话占满槽位后，第三条连接应收到 queued 反馈并在槽位释放后建连成功。
func TestSessionQueueEndToEnd(t *testing.T) {
	root := t.TempDir()
	ts, _ := newResumableTestServer(t, Config{
		MaxJobs: 2, MaxSessions: 1, AllowSession: true, AllowedRoots: []string{root},
		SessionQueueWait: 5 * time.Second,
	})

	// 占满唯一槽位。
	c1 := dialSession(t, ts, root, "sleep", "2")
	waitSessions(t, ts, 1)

	// 第二条连接：走旧 handleSession（不带 resume），应收到 queued Welcome 帧。
	u := "ws" + ts.URL[len("http"):] + "/v1/session?cwd=" + url.QueryEscape(root) +
		"&arg=" + url.QueryEscape("echo") + "&arg=" + url.QueryEscape("DEQUEUED")
	h := websocketHeaders(t, u, strconv.FormatInt(time.Now().Unix(), 10))
	conn, _, err := websocket.DefaultDialer.Dial(u, h)
	if err != nil {
		t.Fatalf("排队连接 dial 失败: %v", err)
	}
	defer conn.Close()

	sawQueued := false
	gotOutput := ""
	_ = conn.SetReadDeadline(time.Now().Add(6 * time.Second))
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		f, _ := proto.Parse(data)
		switch f.Type {
		case proto.TypeWelcome:
			if w, e := proto.ParseWelcome(f.Data); e == nil && strings.HasPrefix(w.Reason, "queued") {
				sawQueued = true
			}
		case proto.TypeStdout:
			gotOutput += string(f.Data)
		case proto.TypeExit:
			goto done
		}
	}
done:
	if !sawQueued {
		t.Fatal("槽位满时 client 应收到 queued 反馈")
	}
	if !strings.Contains(gotOutput, "DEQUEUED") {
		t.Fatalf("排队后应成功建连并拿到输出, got %q", gotOutput)
	}
	_ = c1
}
