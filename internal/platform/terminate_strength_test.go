package platform

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"testing"
	"time"
)

// 变异强度补强：TerminateTree 全分支（ctx 取消/Term 错误分类/Kill
// 错误/宽限边界/poll 默认值），对应 green-gate mutation lived 点。

type scriptPM struct {
	aliveSeq []bool // Alive 依次返回值，耗尽后保持末值
	idx      int
	signals  []Signal
	termErr  error
	killErr  error
	killDies bool
	dead     bool
}

func (f *scriptPM) ApplyChildAttrs(*exec.Cmd, bool) {}
func (f *scriptPM) IsTerminal(*os.File) bool        { return false }
func (f *scriptPM) Alive(int) bool {
	if f.dead {
		return false
	}
	if f.idx < len(f.aliveSeq) {
		v := f.aliveSeq[f.idx]
		f.idx++
		return v
	}
	return f.aliveSeq[len(f.aliveSeq)-1]
}
func (f *scriptPM) Signal(_ int, sig Signal, _ bool) error {
	f.signals = append(f.signals, sig)
	if sig == SignalTerm {
		return f.termErr
	}
	if f.killDies {
		f.dead = true
	}
	return f.killErr
}

func TestTerminateTreeBranches(t *testing.T) {
	noSleep := func(time.Duration) {}
	// ctx 已取消：跳过宽限直接 Kill（sleep 不应被调用）
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	slept := 0
	pm := &scriptPM{aliveSeq: []bool{true}, killDies: true}
	err := TerminateTree(ctx, pm, 4242, time.Hour, time.Second, func(time.Duration) { slept++ })
	if err != nil || slept != 0 || !reflect.DeepEqual(pm.signals, []Signal{SignalTerm, SignalKill}) {
		t.Errorf("ctx cancel: err=%v slept=%d signals=%v", err, slept, pm.signals)
	}
	// 宽限内第 2 次 poll 后死亡：不发 Kill，sleep 恰 2 次
	pm = &scriptPM{aliveSeq: []bool{true, true, true, false}}
	slept = 0
	err = TerminateTree(context.Background(), pm, 4242, time.Second, 100*time.Millisecond, func(d time.Duration) {
		slept++
		if d != 100*time.Millisecond {
			t.Errorf("sleep=%v want poll", d)
		}
	})
	if err != nil || slept != 2 || !reflect.DeepEqual(pm.signals, []Signal{SignalTerm}) {
		t.Errorf("dies in grace: err=%v slept=%d signals=%v", err, slept, pm.signals)
	}
	// grace=0：不等待直接 Kill
	pm = &scriptPM{aliveSeq: []bool{true}, killDies: true}
	slept = 0
	if err = TerminateTree(context.Background(), pm, 4242, 0, time.Second, func(time.Duration) { slept++ }); err != nil || slept != 0 {
		t.Errorf("grace0: err=%v slept=%d", err, slept)
	}
	// poll<=0 取默认 50ms
	pm = &scriptPM{aliveSeq: []bool{true, true, false}}
	var gotPoll time.Duration
	if err = TerminateTree(context.Background(), pm, 4242, time.Second, 0, func(d time.Duration) { gotPoll = d }); err != nil || gotPoll != 50*time.Millisecond {
		t.Errorf("poll default: err=%v poll=%v", err, gotPoll)
	}
	// Term 普通错误且进程已死：目标达成，不发 Kill
	pm = &scriptPM{aliveSeq: []bool{true, false}, termErr: errors.New("boom")}
	if err = TerminateTree(context.Background(), pm, 4242, time.Second, time.Second, noSleep); err != nil ||
		!reflect.DeepEqual(pm.signals, []Signal{SignalTerm}) {
		t.Errorf("term err dead: err=%v signals=%v", err, pm.signals)
	}
	// Term 普通错误且仍存活：继续 Kill
	pm = &scriptPM{aliveSeq: []bool{true}, termErr: errors.New("boom"), killDies: true}
	if err = TerminateTree(context.Background(), pm, 4242, time.Second, time.Second, noSleep); err != nil ||
		!reflect.DeepEqual(pm.signals, []Signal{SignalTerm, SignalKill}) {
		t.Errorf("term err alive: err=%v signals=%v", err, pm.signals)
	}
	// Term 不支持且已死：仍走 Kill 路径后验孤儿（不支持≠已达成）
	pm = &scriptPM{aliveSeq: []bool{true, false, false}, termErr: ErrUnsupportedSignal}
	if err = TerminateTree(context.Background(), pm, 4242, time.Second, time.Second, noSleep); err != nil {
		t.Errorf("term unsupported dead: err=%v signals=%v", err, pm.signals)
	}
	// Kill 报错且仍存活：包装错误（非孤儿哨兵）
	killErr := errors.New("kill denied")
	pm = &scriptPM{aliveSeq: []bool{true}, killErr: killErr}
	err = TerminateTree(context.Background(), pm, 4242, 0, time.Second, noSleep)
	if !errors.Is(err, killErr) || errors.Is(err, ErrOrphanRemains) {
		t.Errorf("kill err alive: err=%v", err)
	}
	// Kill 报错但进程已死：成功
	pm = &scriptPM{aliveSeq: []bool{true, false, false}, killErr: killErr}
	if err = TerminateTree(context.Background(), pm, 4242, 0, time.Second, noSleep); err != nil {
		t.Errorf("kill err dead: err=%v", err)
	}
	// pid 边界：0 与负数拒绝且不发信号
	for _, pid := range []int{0, -3} {
		pm = &scriptPM{aliveSeq: []bool{true}}
		if err = TerminateTree(context.Background(), pm, pid, time.Second, time.Second, noSleep); err == nil || len(pm.signals) != 0 {
			t.Errorf("pid=%d err=%v signals=%v", pid, err, pm.signals)
		}
	}
	// sleep=nil 用真实 sleep（短宽限不挂死）
	pm = &scriptPM{aliveSeq: []bool{true}, killDies: true}
	if err = TerminateTree(context.Background(), pm, 4242, time.Millisecond, time.Millisecond, nil); err != nil {
		t.Errorf("nil sleep: err=%v", err)
	}
}
