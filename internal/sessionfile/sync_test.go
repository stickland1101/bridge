package sessionfile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeRemote 是一个按 offset 提供追加写文件的 RemoteReader，
// 记录每次请求的 offset，便于断言"只传新增行"。
type fakeRemote struct {
	data      []byte
	offsets   []int64
	supported bool
	failNext  error
}

func (f *fakeRemote) ReadFrom(_ context.Context, _ string, off int64) ([]byte, bool, error) {
	f.offsets = append(f.offsets, off)
	if f.failNext != nil {
		err := f.failNext
		f.failNext = nil
		return nil, f.supported, err
	}
	if !f.supported {
		return nil, false, nil
	}
	if off >= int64(len(f.data)) {
		return nil, true, nil
	}
	return append([]byte(nil), f.data[off:]...), true, nil
}

func (f *fakeRemote) ReadAll(_ context.Context, _ string) ([]byte, error) {
	return append([]byte(nil), f.data...), nil
}

func appendLine(data []byte, line string) []byte {
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}
	return append(append(data, []byte(line)...), '\n')
}

const testHeader = `{"type":"session","id":"sid-1","cwd":"/work/demo"}`

// 增量同步：cursor 推进、只传新增字节、MergeJSONL 合并（远端更长 -> 写回本地）。
func TestPullerIncrementalSyncAdvancesCursor(t *testing.T) {
	dir := t.TempDir()
	local := filepath.Join(dir, "sessions", "sid-1.jsonl")
	p := &Puller{LocalPath: local, LocalCwd: "/home/u/demo"}
	rr := &fakeRemote{supported: true}
	rr.data = appendLine([]byte(testHeader), `{"type":"turn_start","id":1}`)

	res, err := p.Pull(context.Background(), rr, "/tmp/.pi/agent/sessions/x/sid-1.jsonl")
	if err != nil {
		t.Fatalf("首轮 Pull: %v", err)
	}
	if !res.Wrote || res.Lines != 2 {
		t.Fatalf("首轮应写回 2 行，得到 wrote=%v lines=%d action=%s", res.Wrote, res.Lines, res.Action)
	}
	if res.NewBytes == 0 || res.Offset != int64(len(rr.data)) {
		t.Fatalf("首轮 new=%d offset=%d want=%d", res.NewBytes, res.Offset, len(rr.data))
	}
	got, _ := os.ReadFile(local)
	if !strings.Contains(string(got), `"cwd":"/home/u/demo"`) {
		t.Fatalf("写回本地时 header cwd 应改写为控制面 cwd：%s", got)
	}

	// 空转：没有新行时不再请求新字节、不重写文件。
	res, err = p.Pull(context.Background(), rr, "/tmp/.pi/agent/sessions/x/sid-1.jsonl")
	if err != nil || res.Wrote || res.NewBytes != 0 {
		t.Fatalf("空转应 no-op：res=%+v err=%v", res, err)
	}

	// 远端追加两行：第二轮只从旧 offset 往后取。
	rr.data = appendLine(rr.data, `{"type":"message","id":2}`)
	rr.data = appendLine(rr.data, `{"type":"turn_end","id":3}`)
	res, err = p.Pull(context.Background(), rr, "/tmp/.pi/agent/sessions/x/sid-1.jsonl")
	if err != nil {
		t.Fatalf("增量 Pull: %v", err)
	}
	if res.NewBytes != len(`{"type":"message","id":2}`)+len(`{"type":"turn_end","id":3}`)+2 {
		t.Fatalf("只应传新增行，new=%d", res.NewBytes)
	}
	if !res.Wrote || res.Lines != 4 || res.Action != MergeRemoteNewer {
		t.Fatalf("增量合并结论：%+v", res)
	}
	got, _ = os.ReadFile(local)
	if LineCount(got) != 4 {
		t.Fatalf("本地应有 4 行：%s", got)
	}
	wantOff := int64(len(testHeader)) + int64(len(`{"type":"turn_start","id":1}`)) + 2
	if len(rr.offsets) < 3 || rr.offsets[1] != wantOff {
		t.Fatalf("第二轮 offset 应从上次末尾继续（want=%d）：%v", wantOff, rr.offsets)
	}
	if res.Cursor.Lines != 4 || res.Cursor.Hash == "" {
		t.Fatalf("cursor 应为 4 行 + hash：%+v", res.Cursor)
	}
}

// 半行（pi 正在写）不落盘，下一轮补齐后再合并。
func TestPullerWaitsForCompleteLine(t *testing.T) {
	dir := t.TempDir()
	local := filepath.Join(dir, "sid-1.jsonl")
	p := &Puller{LocalPath: local, LocalCwd: "/work/demo"}
	rr := &fakeRemote{supported: true}
	// 第二行只写了一半（没有换行）：只能消费到第一行末尾。
	rr.data = []byte(testHeader + "\n" + `{"type":"turn_start"`)

	res, err := p.Pull(context.Background(), rr, "/r/sid-1.jsonl")
	if err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if res.Lines != 1 || !res.Wrote {
		t.Fatalf("只应写完整的第一行：%+v", res)
	}
	if p.Offset() != int64(len(testHeader))+1 {
		t.Fatalf("offset 应停在完整行边界：%d", p.Offset())
	}

	rr.data = append(rr.data, []byte(`,"id":1}`+"\n")...)
	res, err = p.Pull(context.Background(), rr, "/r/sid-1.jsonl")
	if err != nil {
		t.Fatalf("补齐后 Pull: %v", err)
	}
	if !res.Wrote || res.Lines != 2 {
		t.Fatalf("补齐后应写 2 行：%+v", res)
	}
}

// 旧执行端没有单文件端点：整份拉一次，之后仍按 offset 增量。
func TestPullerFallsBackToFullRead(t *testing.T) {
	dir := t.TempDir()
	local := filepath.Join(dir, "sid-1.jsonl")
	p := &Puller{LocalPath: local, LocalCwd: "/work/demo"}
	rr := &fakeRemote{supported: false}
	rr.data = []byte(testHeader + "\n")

	res, err := p.Pull(context.Background(), rr, "/r/sid-1.jsonl")
	if err != nil || !res.Wrote || res.Lines != 1 {
		t.Fatalf("整份回落：%+v err=%v", res, err)
	}
	rr.data = append(rr.data, []byte(`{"type":"turn_end","id":1}`+"\n")...)
	rr.supported = true
	res, err = p.Pull(context.Background(), rr, "/r/sid-1.jsonl")
	if err != nil || !res.Wrote || res.Lines != 2 {
		t.Fatalf("回到增量：%+v err=%v", res, err)
	}
	if res.NewBytes != len(`{"type":"turn_end","id":1}`)+1 {
		t.Fatalf("增量只传新行：%d", res.NewBytes)
	}
}

// 不同 session id 的文件绝不合并（否则控制面会话仓会被别的会话污染）。
func TestPullerRefusesForeignSession(t *testing.T) {
	dir := t.TempDir()
	local := filepath.Join(dir, "sid-1.jsonl")
	if err := WriteLocal(local, []byte(`{"type":"session","id":"sid-1","cwd":"/work/demo"}`+"\n")); err != nil {
		t.Fatal(err)
	}
	p := &Puller{LocalPath: local, LocalCwd: "/work/demo"}
	rr := &fakeRemote{supported: true}
	rr.data = []byte(`{"type":"session","id":"other","cwd":"/work/demo"}` + "\n")
	res, err := p.Pull(context.Background(), rr, "/r/other.jsonl")
	if err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if res.Action != MergeConflict || res.Wrote {
		t.Fatalf("应判冲突且不写：%+v", res)
	}
	got, _ := os.ReadFile(local)
	if !strings.Contains(string(got), `"id":"sid-1"`) {
		t.Fatalf("本地文件被污染：%s", got)
	}
}

// 读失败只返回错误，不推进 cursor（下个周期重试）。
func TestPullerReadErrorKeepsCursor(t *testing.T) {
	dir := t.TempDir()
	p := &Puller{LocalPath: filepath.Join(dir, "sid-1.jsonl"), LocalCwd: "/work/demo"}
	rr := &fakeRemote{supported: true, data: []byte(testHeader + "\n")}
	rr.failNext = errors.New("boom")
	if _, err := p.Pull(context.Background(), rr, "/r/sid-1.jsonl"); err == nil {
		t.Fatal("应返回读错误")
	}
	if p.Offset() != 0 {
		t.Fatalf("失败不该推进 offset：%d", p.Offset())
	}
	if _, err := p.Pull(context.Background(), rr, "/r/sid-1.jsonl"); err != nil {
		t.Fatalf("重试应成功：%v", err)
	}
}

// ForPush：迁移时把控制面会话文件写回远端，header cwd 改成远端 cwd。
func TestPullerForPushUsesLocalAndRewritesCwd(t *testing.T) {
	dir := t.TempDir()
	local := filepath.Join(dir, "sid-1.jsonl")
	if err := WriteLocal(local, []byte(testHeader+"\n"+`{"type":"turn_end","id":1}`+"\n")); err != nil {
		t.Fatal(err)
	}
	p := &Puller{LocalPath: local, LocalCwd: "/home/u/demo"}
	data, ok := p.ForPush("/work/demo")
	if !ok {
		t.Fatal("ForPush 应可用")
	}
	if !strings.Contains(string(data), `"cwd":"/work/demo"`) {
		t.Fatalf("远端 cwd 未改写：%s", data)
	}
	if LineCount(data) != 2 {
		t.Fatalf("行数应保持：%s", data)
	}
	if _, ok := (&Puller{LocalPath: filepath.Join(dir, "missing.jsonl")}).ForPush("/work/demo"); ok {
		t.Fatal("没有内容时 ForPush 应为 false")
	}
}

// 远端运行时换了 sessions 根（-child-home 变化）时按 health 给的根算路径。
func TestRemotePathFromHealthRoot(t *testing.T) {
	plan := Plan{Kind: KindNew, LocalPath: "/home/u/.pi/agent/sessions/--work-demo--/2026_x_sid-1.jsonl"}
	got := plan.RemotePathFrom("/tmp/.pi/agent/sessions", "/work/demo")
	want := "/tmp/.pi/agent/sessions/--work-demo--/2026_x_sid-1.jsonl"
	if got != want {
		t.Fatalf("RemotePathFrom = %q want %q", got, want)
	}
}
