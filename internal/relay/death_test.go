package relay

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/stickland1101/bridge/internal/execstate"
	"github.com/stickland1101/bridge/internal/tunnel"
)

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// 分类规则表：计划内（relay 主动关 / 正常关闭帧）不标死，其余一律异常。
func TestClassifyDisconnect(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		closedBy string
		wantKind string
		wantSub  string
	}{
		{"relay 停 group", errors.New("1006 abnormal closure"), "group-disabled", DisconnectPlanned, "group-disabled"},
		{"后端被删", io.EOF, "backend-removed", DisconnectPlanned, "backend-removed"},
		{"同名顶替", io.ErrUnexpectedEOF, "replaced", DisconnectPlanned, "replaced"},
		{"进程退出", &websocket.CloseError{Code: 1006}, "relay-close", DisconnectPlanned, "relay-close"},
		{"本端 Close", tunnel.ErrClosed, "", DisconnectPlanned, "relay closed"},
		{"对端 1000", &websocket.CloseError{Code: websocket.CloseNormalClosure}, "", DisconnectPlanned, "1000"},
		{"对端 1001", &websocket.CloseError{Code: websocket.CloseGoingAway}, "", DisconnectPlanned, "1001"},
		{"对端无状态帧", &websocket.CloseError{Code: websocket.CloseNoStatusReceived}, "", DisconnectPlanned, "without status"},
		{"1006", &websocket.CloseError{Code: websocket.CloseAbnormalClosure}, "", DisconnectAbnormal, "1006"},
		{"协议错误 1008", &websocket.CloseError{Code: websocket.ClosePolicyViolation}, "", DisconnectAbnormal, "1008"},
		{"unexpected EOF", io.ErrUnexpectedEOF, "", DisconnectAbnormal, "EOF"},
		{"裸 EOF", io.EOF, "", DisconnectAbnormal, "EOF"},
		{"读超时", timeoutErr{}, "", DisconnectAbnormal, "timeout"},
		{"连接重置", errors.New("read tcp 10.0.0.1:443: connection reset by peer"), "", DisconnectAbnormal, "connection reset"},
		{"broken pipe", errors.New("write tcp: broken pipe"), "", DisconnectAbnormal, "broken pipe"},
		{"未知错误", errors.New("something odd"), "", DisconnectAbnormal, "something odd"},
		{"无错误", nil, "", DisconnectAbnormal, "unknown"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			kind, reason := classifyDisconnect(c.err, c.closedBy)
			if kind != c.wantKind {
				t.Fatalf("kind=%s，期望 %s（reason=%s）", kind, c.wantKind, reason)
			}
			if !strings.Contains(reason, c.wantSub) {
				t.Fatalf("reason=%q 应包含 %q", reason, c.wantSub)
			}
		})
	}
}

// waitLog 等日志里出现 sub（最多 3s）。
func waitLog(t *testing.T, f *fixture, sub string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if f.logs.find(sub) != "" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待日志 %q 超时：\n%s", sub, f.logs.dump())
}

func readDeadFile(t *testing.T, path string) map[string]execstate.Mark {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var f struct {
		Executors map[string]execstate.Mark `json:"executors"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("死亡标记不是 JSON: %v\n%s", err, raw)
	}
	return f.Executors
}

// 端到端：执行端异常断开（TCP 直接消失，复现 SIGTERM/1006）→ 事件流一行、
// 死亡标记一条、/v1/agents 的 dead 可见；重新注册 → 标记清除。
func TestAbnormalDisconnectMarksDeadAndReconnectClears(t *testing.T) {
	dir := t.TempDir()
	evPath := filepath.Join(dir, "state", "executor-events.jsonl")
	deadPath := filepath.Join(dir, "state", "executor-dead.json")
	rep := execstate.NewReporter(execstate.Options{
		EventsPath: evPath,
		MirrorPath: filepath.Join(dir, "config", "executor-events.jsonl"),
		DeadPath:   deadPath,
	})

	f := newFixture(t, Config{DeathSink: rep})
	m := f.executor(echoHandler())
	if code, body := f.get("/ping"); code != 200 || body != "pong" {
		t.Fatalf("注册后应可转发，得到 %d %q", code, body)
	}

	// 执行端进程被杀/网络断：直接撕掉隧道（不发关闭帧）。
	// 验收口径：断开到死亡信号落盘要秒级，不能退回分钟级。
	start := time.Now()
	m.Close()
	f.waitAgents(0)
	waitLog(t, f, "DEATH-SIGNAL name=agent dead_at=")
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("断开到死亡信号耗时 %s，应 << 1s（历史问题：约 4 分钟）", elapsed)
	}

	if n := f.logs.count("DISCONNECT name=agent"); n != 1 {
		t.Fatalf("原 DISCONNECT 日志行必须保留且仍只记一次，实际 %d 行：\n%s", n, f.logs.dump())
	}
	if line := f.logs.find("DISCONNECT name=agent"); !strings.Contains(line, "空载，后端暂停挂载") {
		t.Fatalf("DISCONNECT 行格式变了（监控依赖它）：%q", line)
	}
	if line := f.logs.find("DISCONNECT-CLASS"); !strings.Contains(line, "kind=abnormal") {
		t.Fatalf("应记录异常分类：%q", line)
	}

	lines, err := os.ReadFile(evPath)
	if err != nil || strings.TrimSpace(string(lines)) == "" {
		t.Fatalf("异常断开必须写事件：err=%v content=%q", err, lines)
	}
	var ev execstate.Event
	if err := json.Unmarshal([]byte(strings.Split(strings.TrimSpace(string(lines)), "\n")[0]), &ev); err != nil {
		t.Fatalf("事件行不是 JSON: %v", err)
	}
	if ev.Name != "agent" || ev.Reason == "" || ev.DeadAt == "" {
		t.Fatalf("事件字段不完整：%+v", ev)
	}
	marks := readDeadFile(t, deadPath)
	if _, ok := marks["agent"]; !ok {
		t.Fatalf("死亡标记里没有 agent：%+v", marks)
	}
	if dead := f.rs.DeadExecutors(); len(dead) != 1 || dead[0].Name != "agent" {
		t.Fatalf("内存态死亡列表不对：%+v", dead)
	}

	// 重新注册（同一执行端重连）→ 清标记，恢复调度。
	m2 := f.executor(echoHandler())
	t.Cleanup(m2.Close)
	waitLog(t, f, "DEATH-SIGNAL name=agent cleared")
	if marks := readDeadFile(t, deadPath); len(marks) != 0 {
		t.Fatalf("重连后标记未清除：%+v", marks)
	}
	if dead := f.rs.DeadExecutors(); len(dead) != 0 {
		t.Fatalf("重连后内存态仍有死亡记录：%+v", dead)
	}
	if code, body := f.get("/ping"); code != 200 || body != "pong" {
		t.Fatalf("重连后应恢复转发，得到 %d %q", code, body)
	}
}

// 计划内关闭（运维停 group）不产生死亡信号：否则一次停 group 会把所有
// 执行端标死，sched 停绑直到它们重新注册——比原问题更大的故障。
func TestPlannedDisconnectDoesNotMarkDead(t *testing.T) {
	dir := t.TempDir()
	evPath := filepath.Join(dir, "executor-events.jsonl")
	deadPath := filepath.Join(dir, "executor-dead.json")
	rep := execstate.NewReporter(execstate.Options{
		EventsPath: evPath, MirrorPath: "", DeadPath: deadPath,
	})
	f := newFixture(t, Config{DeathSink: rep})
	f.executor(echoHandler())

	f.rs.SetEnabled(false)
	f.waitAgents(0)
	waitLog(t, f, "kind=planned")

	if _, err := os.Stat(evPath); err == nil {
		raw, _ := os.ReadFile(evPath)
		if len(strings.TrimSpace(string(raw))) > 0 {
			t.Fatalf("计划内关闭不应写事件：%s", raw)
		}
	}
	if marks := readDeadFile(t, deadPath); len(marks) != 0 {
		t.Fatalf("计划内关闭不应标死：%+v", marks)
	}
	if dead := f.rs.DeadExecutors(); len(dead) != 0 {
		t.Fatalf("计划内关闭不应进内存死亡列表：%+v", dead)
	}
	if line := f.logs.find("DISCONNECT name=agent"); !strings.Contains(line, "空载，后端暂停挂载") {
		t.Fatalf("DISCONNECT 行仍必须保留：%q", line)
	}
}

// 同名重连顶替旧隧道也属于计划内关闭：不能把刚连上的执行端标死。
func TestReplacedTunnelDoesNotMarkDead(t *testing.T) {
	dir := t.TempDir()
	rep := execstate.NewReporter(execstate.Options{
		EventsPath: filepath.Join(dir, "events.jsonl"),
		MirrorPath: "", DeadPath: filepath.Join(dir, "dead.json"),
	})
	f := newFixture(t, Config{DeathSink: rep})
	f.executor(echoHandler())
	f.executor(echoHandler()) // 第二条同名隧道顶替第一条
	waitLog(t, f, "REGISTER-REPLACED")
	waitLog(t, f, "DISCONNECT-CLASS name=agent kind=planned")
	// 被顶替的旧隧道断开时 kind=planned，不应有 DEATH-SIGNAL。
	if line := f.logs.find("DEATH-SIGNAL name=agent"); line != "" && !strings.Contains(line, "cleared") {
		t.Fatalf("顶替不应标死：%q", line)
	}
	if dead := f.rs.DeadExecutors(); len(dead) != 0 {
		t.Fatalf("顶替后内存态不应有死亡记录：%+v", dead)
	}
}

func TestDeadExecutorsInAgentsEndpoint(t *testing.T) {
	dir := t.TempDir()
	rep := execstate.NewReporter(execstate.Options{
		EventsPath: filepath.Join(dir, "events.jsonl"),
		MirrorPath: "", DeadPath: filepath.Join(dir, "dead.json"),
	})
	f := newFixture(t, Config{DeathSink: rep})
	m := f.executor(echoHandler())
	m.Close()
	f.waitAgents(0)
	waitLog(t, f, "DEATH-SIGNAL name=agent dead_at=")

	// 直接调 handler 需要构造请求；用 Server.DeadExecutors（handler 数据源）即可，
	// 同时确认 JSON 可序列化（dead 是附加字段，老看门狗忽略）。
	dead := f.rs.DeadExecutors()
	if len(dead) != 1 || dead[0].Name != "agent" {
		t.Fatalf("dead=%+v", dead)
	}
	if dead[0].DeadAt == "" || dead[0].Reason == "" {
		t.Fatalf("dead 字段不完整：%+v", dead[0])
	}
	if _, err := json.Marshal(map[string]any{"agents": f.rs.Agents(), "dead": dead}); err != nil {
		t.Fatal(err)
	}
}
