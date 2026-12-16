package sched

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const warmTestDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// newWarmTestPool 返回一个把 checkout 根指向 t.TempDir() 的池，避免测试依
// 赖真实 /work。
func newWarmTestPool(t *testing.T) (*WarmPool, string) {
	t.Helper()
	root := t.TempDir()
	p := NewWarmPool()
	p.WorkRoot = root
	return p, root
}

// warmTestCheckout 在 root 下造一个最小可探测的 git checkout。
func warmTestCheckout(t *testing.T, root, name string) WarmCheckout {
	t.Helper()
	dir := filepath.Join(root, name)
	gitDir := filepath.Join(dir, ".git")
	if err := os.MkdirAll(filepath.Join(gitDir, "refs", "heads"), 0o755); err != nil {
		t.Fatal(err)
	}
	const branch = "beta"
	head := strings.Repeat("a", 40)
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/"+branch+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "refs", "heads", branch), []byte(head+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return WarmCheckout{Path: dir, Branch: branch, Head: head}
}

func warmTask(id string) WarmTask {
	return WarmTask{ID: id, Reset: true}
}

func TestWarmPoolStateTransitionsAndResetGate(t *testing.T) {
	p, root := newWarmTestPool(t)
	t0 := time.Unix(1_800_000_000, 0)

	slot, err := p.AddPreheat("slot-a", "colab-a", "lease-a", warmTestCheckout(t, root, "slot-a"), t0)
	if err != nil {
		t.Fatal(err)
	}
	if slot.State != WarmPoolPreheat || slot.PreheatedAt != t0.Unix() {
		t.Fatalf("AddPreheat=%+v", slot)
	}

	// 预热中不能派发。
	if _, err := p.Acquire(warmTask("task-a"), t0.Add(time.Second)); !errors.Is(err, ErrWarmNotReady) {
		t.Fatalf("preheat 阶段应返回 ErrWarmNotReady，得到 %v", err)
	}

	slot, err = p.CompletePreheat("slot-a", t0.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if slot.State != WarmPoolReady {
		t.Fatalf("CompletePreheat state=%s", slot.State)
	}

	slot, err = p.Acquire(warmTask("task-a"), t0.Add(3*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if slot.State != WarmPoolBusy || slot.CurrentTask != "task-a" || slot.AcquireCount != 1 || slot.Generation != 0 {
		t.Fatalf("首次 Acquire=%+v", slot)
	}

	// 唯一槽位 busy，不能同时接第二个任务。
	if _, err := p.Acquire(warmTask("task-b"), t0.Add(4*time.Second)); !errors.Is(err, ErrWarmNoReadySlot) {
		t.Fatalf("busy 槽位应返回 ErrWarmNoReadySlot，得到 %v", err)
	}

	// 释放时任务归属必须一致，错的任务不能把槽位推入 resetting。
	if _, err := p.Release("slot-a", "task-b", t0.Add(5*time.Second)); !errors.Is(err, ErrWarmTaskMismatch) {
		t.Fatalf("错误任务释放应返回 ErrWarmTaskMismatch，得到 %v", err)
	}
	if s, _ := p.Slot("slot-a"); s.State != WarmPoolBusy || s.CurrentTask != "task-a" {
		t.Fatalf("错误释放不应改变槽位: %+v", s)
	}

	slot, err = p.Release("slot-a", "task-a", t0.Add(6*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if slot.State != WarmPoolResetting || slot.CurrentTask != "" || slot.LastTask != "task-a" || slot.ResettingSince != t0.Add(6*time.Second).Unix() {
		t.Fatalf("Release=%+v", slot)
	}

	// 复用门禁核心：reset 未完成时，Acquire/CanDispatch 都必须拒绝。
	if err := p.CanDispatch(warmTask("task-b")); !errors.Is(err, ErrWarmResetIncomplete) {
		t.Fatalf("reset 未完成 CanDispatch 应拒绝，得到 %v", err)
	}
	if _, err := p.Acquire(warmTask("task-b"), t0.Add(7*time.Second)); !errors.Is(err, ErrWarmResetIncomplete) {
		t.Fatalf("reset 未完成 Acquire 应返回 ErrWarmResetIncomplete，得到 %v", err)
	}
	if s, _ := p.Slot("slot-a"); s.State != WarmPoolResetting || s.CurrentTask != "" {
		t.Fatalf("被门禁拒绝后槽位不应变化: %+v", s)
	}

	// 只有 CompleteReset 能回到 ready 并推进代次。
	slot, err = p.CompleteReset("slot-a", t0.Add(8*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if slot.State != WarmPoolReady || slot.Generation != 1 || slot.ResetCount != 1 ||
		slot.LastResetAt != t0.Add(8*time.Second).Unix() || slot.ResettingSince != 0 {
		t.Fatalf("CompleteReset=%+v", slot)
	}

	slot, err = p.Acquire(warmTask("task-b"), t0.Add(9*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if slot.State != WarmPoolBusy || slot.CurrentTask != "task-b" || slot.AcquireCount != 2 || slot.Generation != 1 {
		t.Fatalf("reset 后复用 Acquire=%+v", slot)
	}
}

func TestWarmPoolInvalidationAndEviction(t *testing.T) {
	p, root := newWarmTestPool(t)
	t0 := time.Unix(1_800_001_000, 0)
	for _, id := range []string{"slot-b", "slot-a"} {
		if _, err := p.AddPreheat(id, "colab-"+id, "lease-"+id, warmTestCheckout(t, root, id), t0); err != nil {
			t.Fatal(err)
		}
		if _, err := p.CompletePreheat(id, t0.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
	}

	// 两个 ready 槽位时按 ID 稳定选 slot-a。
	slot, err := p.Acquire(warmTask("task-a"), t0.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if slot.ID != "slot-a" {
		t.Fatalf("应稳定选择 slot-a，得到 %s", slot.ID)
	}
	if _, err := p.Release("slot-a", "task-a", t0.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}

	// slot-b 失效后不再可选；slot-a 仍在 resetting，主因仍是 reset 未完成。
	inv, err := p.Invalidate("slot-b", "probe failed", t0.Add(4*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if inv.State != WarmPoolInvalid || inv.InvalidReason != "probe failed" || inv.InvalidatedAt != t0.Add(4*time.Second).Unix() {
		t.Fatalf("Invalidate=%+v", inv)
	}
	if _, err := p.Acquire(warmTask("task-b"), t0.Add(5*time.Second)); !errors.Is(err, ErrWarmResetIncomplete) {
		t.Fatalf("resetting 优先级应高于 invalid，得到 %v", err)
	}

	// reset 失败也可直接失效；invalid 槽位不能通过 CompleteReset 复活。
	if _, err := p.Invalidate("slot-a", "reset failed", t0.Add(6*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.CompleteReset("slot-a", t0.Add(7*time.Second)); !errors.Is(err, ErrWarmInvalidTransition) {
		t.Fatalf("invalid 槽位 CompleteReset 应报非法流转，得到 %v", err)
	}
	if _, err := p.Acquire(warmTask("task-b"), t0.Add(8*time.Second)); !errors.Is(err, ErrWarmNoReadySlot) {
		t.Fatalf("无效/重置槽位均不可派发，得到 %v", err)
	}

	// 失效驱逐：返回被驱逐快照并从池中移除（按 ID 排序），重复驱逐为空。
	evicted := p.EvictInvalid()
	if len(evicted) != 2 || evicted[0].ID != "slot-a" || evicted[1].ID != "slot-b" {
		t.Fatalf("EvictInvalid=%+v", evicted)
	}
	if evicted[0].InvalidReason != "reset failed" || evicted[1].InvalidReason != "probe failed" {
		t.Fatalf("驱逐快照应保留失效原因: %+v", evicted)
	}
	if got := p.Snapshot(); len(got) != 0 {
		t.Fatalf("驱逐后池应为空: %+v", got)
	}
	if got := p.EvictInvalid(); len(got) != 0 {
		t.Fatalf("重复 EvictInvalid 应为空: %+v", got)
	}
}

func TestWarmTaskResetAndHermeticInputValidation(t *testing.T) {
	if err := (WarmTask{}).Validate(); !errors.Is(err, ErrWarmTaskIDRequired) {
		t.Fatalf("空 id 应失败，得到 %v", err)
	}
	if err := (WarmTask{ID: "t"}).Validate(); !errors.Is(err, ErrWarmResetRequired) {
		t.Fatalf("未声明 reset 应失败，得到 %v", err)
	}
	if err := (WarmTask{ID: "t", Reset: true, Hermetic: true}).Validate(); !errors.Is(err, ErrWarmHermeticInputsMissing) {
		t.Fatalf("hermetic 未声明 inputs（nil）应失败，得到 %v", err)
	}
	if err := (WarmTask{ID: "t", Reset: true, Hermetic: true, Inputs: []WarmInput{}}).Validate(); err != nil {
		t.Fatalf("hermetic 显式空 inputs 声明应通过: %v", err)
	}
	if err := (WarmTask{ID: "t", Reset: true}).Validate(); err != nil {
		t.Fatalf("非 hermetic 最小任务应通过: %v", err)
	}

	digest := warmTestDigest
	valid := WarmTask{ID: "t", Reset: true, Hermetic: true, Inputs: []WarmInput{{
		Path: "/work/in/data.bin", SHA256: "sha256:" + strings.ToUpper(digest), ReadOnly: true,
	}}}
	if err := valid.Validate(); err != nil {
		t.Fatalf("合法 hermetic 任务应通过: %v", err)
	}

	cases := []struct {
		name string
		task WarmTask
		want error
	}{
		{
			name: "missing sha256",
			task: WarmTask{ID: "t", Reset: true, Hermetic: true, Inputs: []WarmInput{{Path: "in/a"}}},
			want: ErrWarmHermeticInputInvalid,
		},
		{
			name: "bad sha256",
			task: WarmTask{ID: "t", Reset: true, Hermetic: true, Inputs: []WarmInput{{Path: "in/a", SHA256: "deadbeef"}}},
			want: ErrWarmHermeticInputInvalid,
		},
		{
			name: "traversal path",
			task: WarmTask{ID: "t", Reset: true, Hermetic: true, Inputs: []WarmInput{{Path: "in/../secret", SHA256: digest}}},
			want: ErrWarmHermeticInputInvalid,
		},
		{
			name: "duplicate canonical path",
			task: WarmTask{ID: "t", Reset: true, Hermetic: true, Inputs: []WarmInput{
				{Path: "/work/in/a", SHA256: digest},
				{Path: "/work/in//a", SHA256: digest},
			}},
			want: ErrWarmHermeticInputInvalid,
		},
		{
			name: "empty path",
			task: WarmTask{ID: "t", Reset: true, Hermetic: true, Inputs: []WarmInput{{Path: " ", SHA256: digest}}},
			want: ErrWarmHermeticInputInvalid,
		},
		{
			name: "non-hermetic declared invalid path still rejected",
			task: WarmTask{ID: "t", Reset: true, Inputs: []WarmInput{{Path: "../x"}}},
			want: ErrWarmHermeticInputInvalid,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.task.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}

	if err := CheckHermeticInputs(valid, []string{"/work/in/data.bin", "/work/in/./data.bin"}); err != nil {
		t.Fatalf("已声明输入应通过: %v", err)
	}
	if err := CheckHermeticInputs(valid, []string{"/work/in/other.bin"}); !errors.Is(err, ErrWarmHermeticInputUndeclared) {
		t.Fatalf("未声明输入应被拒绝，得到 %v", err)
	}
	if err := CheckHermeticInputs(valid, []string{"/work/in/../etc/passwd"}); !errors.Is(err, ErrWarmHermeticInputInvalid) {
		t.Fatalf("运行期越界输入应被拒绝，得到 %v", err)
	}
	if err := CheckHermeticInputs(WarmTask{ID: "plain", Reset: true}, []string{"/any/host/path"}); err != nil {
		t.Fatalf("非 hermetic 任务不应限制观察输入: %v", err)
	}
}

func TestWarmPoolRejectsInvalidTransitions(t *testing.T) {
	p, root := newWarmTestPool(t)
	t0 := time.Unix(1_800_002_000, 0)
	if _, err := p.AddPreheat(" ", "", "", WarmCheckout{}, t0); !errors.Is(err, ErrWarmInvalidTransition) {
		t.Fatalf("空 slot id 应拒绝: %v", err)
	}
	if _, err := p.AddPreheat("slot-a", "b", "l", warmTestCheckout(t, root, "slot-a"), t0); err != nil {
		t.Fatal(err)
	}
	if _, err := p.AddPreheat("slot-a", "b", "l", warmTestCheckout(t, root, "slot-a"), t0); !errors.Is(err, ErrWarmSlotExists) {
		t.Fatalf("重复 slot id 应拒绝: %v", err)
	}
	if _, err := p.CompleteReset("slot-a", t0); !errors.Is(err, ErrWarmInvalidTransition) {
		t.Fatalf("preheat 不能直接 CompleteReset: %v", err)
	}
	if _, err := p.Release("slot-a", "task", t0); !errors.Is(err, ErrWarmInvalidTransition) {
		t.Fatalf("preheat 不能 Release: %v", err)
	}
	if _, err := p.CompletePreheat("slot-a", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := p.CompletePreheat("slot-a", t0); !errors.Is(err, ErrWarmInvalidTransition) {
		t.Fatalf("ready 不能再 CompletePreheat: %v", err)
	}
	if _, err := p.CompleteReset("slot-a", t0); !errors.Is(err, ErrWarmInvalidTransition) {
		t.Fatalf("ready 不能直接 CompleteReset: %v", err)
	}
	if _, err := p.CompletePreheat("missing", t0); !errors.Is(err, ErrWarmSlotNotFound) {
		t.Fatalf("未知槽位应报 ErrWarmSlotNotFound: %v", err)
	}
	if _, err := NewWarmPool().CompletePreheat("missing", t0); !errors.Is(err, ErrWarmSlotNotFound) {
		t.Fatalf("空池未知槽位应报 ErrWarmSlotNotFound: %v", err)
	}
}

func TestWarmPoolConcurrentAcquireSingleWinner(t *testing.T) {
	p, root := newWarmTestPool(t)
	t0 := time.Unix(1_800_003_000, 0)
	if _, err := p.AddPreheat("slot-a", "b", "l", warmTestCheckout(t, root, "slot-a"), t0); err != nil {
		t.Fatal(err)
	}
	if _, err := p.CompletePreheat("slot-a", t0); err != nil {
		t.Fatal(err)
	}

	const n = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	winners, blocked := 0, 0
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := p.Acquire(warmTask("task-"+string(rune('a'+i))), t0)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				winners++
			case errors.Is(err, ErrWarmNoReadySlot):
				blocked++
			default:
				t.Errorf("unexpected err: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if winners != 1 || blocked != n-1 {
		t.Fatalf("并发 Acquire 应只有一个赢家: winners=%d blocked=%d", winners, blocked)
	}
	if s, _ := p.Slot("slot-a"); s.State != WarmPoolBusy || s.AcquireCount != 1 {
		t.Fatalf("并发后槽位状态异常: %+v", s)
	}
}

func TestManagerDispatchWarmTaskGate(t *testing.T) {
	t0 := time.Unix(1_800_004_000, 0)
	taskA := WarmTask{
		ID: "task-a", Reset: true, Hermetic: true,
		Inputs: []WarmInput{{Path: "in/a.txt", SHA256: warmTestDigest}},
	}
	taskB := WarmTask{ID: "task-b", Reset: true}

	m := &Manager{Policy: testPolicy()}
	if _, err := m.DispatchWarmTask(taskA, []string{"in/a.txt"}, t0); !errors.Is(err, ErrWarmPoolUnavailable) {
		t.Fatalf("未配置 WarmPool 应显式拒绝，得到 %v", err)
	}

	pool, warmRoot := newWarmTestPool(t)
	m.WarmPool = pool
	if _, err := m.WarmPool.AddPreheat("slot-a", "colab-a", "lease-a", warmTestCheckout(t, warmRoot, "slot-a"), t0); err != nil {
		t.Fatal(err)
	}
	if _, err := m.WarmPool.CompletePreheat("slot-a", t0); err != nil {
		t.Fatal(err)
	}

	// 未声明的 hermetic 输入在 Acquire 之前就被拒绝，槽位保持 ready。
	if _, err := m.DispatchWarmTask(taskA, []string{"in/secret.txt"}, t0); !errors.Is(err, ErrWarmHermeticInputUndeclared) {
		t.Fatalf("未声明输入应被拒绝，得到 %v", err)
	}
	if s, _ := m.WarmPool.Slot("slot-a"); s.State != WarmPoolReady {
		t.Fatalf("输入门禁失败不应占用槽位: %+v", s)
	}

	if s, err := m.DispatchWarmTask(taskA, []string{"in/a.txt"}, t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	} else if s.State != WarmPoolBusy || s.CurrentTask != "task-a" {
		t.Fatalf("派发后状态异常: %+v", s)
	}
	if _, err := m.WarmPool.Release("slot-a", "task-a", t0.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.DispatchWarmTask(taskB, nil, t0.Add(3*time.Second)); !errors.Is(err, ErrWarmResetIncomplete) {
		t.Fatalf("reset 未完成时派发应被门禁拒绝，得到 %v", err)
	}
	if _, err := m.WarmPool.CompleteReset("slot-a", t0.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	if s, err := m.DispatchWarmTask(taskB, nil, t0.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	} else if s.State != WarmPoolBusy || s.Generation != 1 {
		t.Fatalf("reset 后派发状态异常: %+v", s)
	}
}
