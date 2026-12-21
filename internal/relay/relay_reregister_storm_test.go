package relay

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

// setFastRetire 缩短 drain 轮询，避免单测每次等 200ms。
func setFastRetire(t *testing.T) {
	t.Helper()
	old := retirePollInterval
	retirePollInterval = 5 * time.Millisecond
	t.Cleanup(func() { retirePollInterval = old })
}

func holdHangs(t *testing.T, f *fixture, n int) []net.Conn {
	t.Helper()
	var held []net.Conn
	for i := 0; i < n; i++ {
		c, err := net.Dial("tcp", f.backend)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(c, "GET /hang HTTP/1.1\r\nHost: x\r\n\r\n")
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := c.Read(make([]byte, 64)); err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if len(f.rs.Agents()) == 1 && f.rs.Agents()[0].Streams == n {
			return held
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待 %d 条流挂上隧道超时：%v", n, f.rs.Agents())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// P0 回归：同名高频重注册（观测中 1s 一次、旧隧道 uptime 10s/2s/1s）
// 不得复位旧隧道上的健康流。新注册只接管新连接，旧流 drain 到零才关隧道。
func TestReregisterStormDoesNotKillHealthyStreams(t *testing.T) {
	setFastRetire(t)
	f := newFixture(t, Config{})
	f.executor(echoHandler())
	held := holdHangs(t, f, 2)
	defer func() {
		for _, c := range held {
			c.Close()
		}
	}()

	// 20 次同名重注册，模拟多注册方互顶；每次只隔 5ms。
	for i := 0; i < 20; i++ {
		f.executor(echoHandler())
		time.Sleep(5 * time.Millisecond)
	}

	if d := f.logs.count("RELAY-STREAM-DROP"); d != 0 {
		t.Fatalf("重注册风暴不应杀健康流，STREAM-DROP=%d\n%s", d, f.logs.dump())
	}
	// 中间那些 0 流的旧隧道会排空后被回收，允许 DISCONNECT；
	// 关键是持有 2 条流的首条隧道没被杀：REGISTER-REPLACED 记的是
	// old_streams=2 action=drain，且期间没有任何 STREAM-DROP。
	if n := len(f.rs.DeadExecutors()); n != 0 {
		t.Fatalf("健康隧道顶替不应标死执行端，dead=%d", n)
	}
	if line := f.logs.find("REGISTER-REPLACED"); !strings.Contains(line, "action=drain") {
		t.Fatalf("REGISTER-REPLACED 应标记 drain，实际 %q", line)
	}
	if code, body := f.get("/ping"); code != 200 || body != "pong" {
		t.Fatalf("风暴后新隧道应正常服务，得到 %d %q", code, body)
	}

	// 旧流释放后排空、关闭；这条路径也不该产生 STREAM-DROP。
	for _, c := range held {
		c.Close()
	}
	held = nil
	deadline := time.Now().Add(3 * time.Second)
	for {
		if f.logs.count("REGISTER-RETIRE") >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("旧隧道未在排空后回收\n%s", f.logs.dump())
		}
		time.Sleep(5 * time.Millisecond)
	}
	// 客户端释放 /hang 后执行端 http.Server 会用 RST 关那条已经结束的流，
	// 这会产生一条流级日志，但隧道已经排空关闭，不属于顶替杀流。
}

// 旧隧道真死了（对端关闭）时仍走顶替路径：不杀流（已经没有流），
// 并且新注册清掉异常死亡标记。
func TestReplaceDeadTunnelClearsDeath(t *testing.T) {
	setFastRetire(t)
	f := newFixture(t, Config{})
	m1 := f.executor(echoHandler())
	m1.Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if len(f.rs.Agents()) == 0 && len(f.rs.DeadExecutors()) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("旧隧道关闭未产生死亡标记：agents=%v dead=%v", f.rs.Agents(), f.rs.DeadExecutors())
		}
		time.Sleep(5 * time.Millisecond)
	}
	f.executor(echoHandler())
	deadline = time.Now().Add(3 * time.Second)
	for {
		if len(f.rs.DeadExecutors()) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("新注册应清掉死亡标记，dead=%v", f.rs.DeadExecutors())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if d := f.logs.count("RELAY-STREAM-DROP"); d != 0 {
		t.Fatalf("死隧道没有活流，顶替本身不应杀流，STREAM-DROP=%d\n%s", d, f.logs.dump())
	}
	if code, body := f.get("/ping"); code != 200 || body != "pong" {
		t.Fatalf("顶替死隧道后应正常服务，得到 %d %q", code, body)
	}
}

// colab-i 掉流回归：dash 每 5s 探活会在健康隧道上开/关大量短流，
// 执行端 http.Server 结束后用 RST 关流。这些是流级事件，不能升级成
// 隧道断开、执行端标死或连锁重连。
func TestShortLivedStreamsDoNotKillHealthyTunnel(t *testing.T) {
	setFastRetire(t)
	f := newFixture(t, Config{})
	f.executor(echoHandler())

	// 20 次短请求（相当于 dash 20 个采集点的探活）。
	for i := 0; i < 20; i++ {
		if code, body := f.get("/ping"); code != 200 || body != "pong" {
			t.Fatalf("第 %d 次探活失败：%d %q", i, code, body)
		}
	}
	if len(f.rs.Agents()) != 1 {
		t.Fatalf("短流复位后执行端应仍挂载：%v", f.rs.Agents())
	}
	if d := f.logs.count("DISCONNECT name=agent"); d != 0 {
		t.Fatalf("短流 RST 不应断开隧道：%d\n%s", d, f.logs.dump())
	}
	if n := len(f.rs.DeadExecutors()); n != 0 {
		t.Fatalf("短流 RST 不应标死执行端：dead=%v", n)
	}
}
