package main

import (
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/client"
	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/tasklog"
)

func TestSetTaskTarget(t *testing.T) {
	rec := &tasklog.Record{}
	setTaskTarget(rec, preflight.Target{
		Backend: client.Backend{Name: "colab"}, Reason: "colab ready", RemainingS: 120,
	})
	if rec.Backend != "colab" || rec.Mode != "remote" || rec.LeaseRemainingS != 120 {
		t.Fatalf("record = %+v", rec)
	}
	local := &tasklog.Record{}
	setTaskTarget(local, preflight.Target{
		Backend: client.Backend{Name: "local", Local: true}, Reason: "local",
	})
	if local.Mode != "local" {
		t.Fatalf("local mode = %q", local.Mode)
	}
}

func TestCodeOr1(t *testing.T) {
	if codeOr1(0) != 1 || codeOr1(7) != 7 {
		t.Fatalf("codeOr1 语义错误: %d %d", codeOr1(0), codeOr1(7))
	}
}

// TestTransientExecFailureClass 区分"等一下就好"和"重试无用"。
// 2026-11-23：workspace 属主抖动让执行端 chdir EACCES，os/exec 报成
// `fork/exec /bin/sh: permission denied`；这条错误必须归到可重试。
func TestTransientExecFailureClass(t *testing.T) {
	transient := []string{
		"fork/exec /bin/sh: permission denied",
		"chdir /work/bridge: permission denied",
		"resource temporarily unavailable",
		"fork/exec /usr/bin/env: too many open files",
		"write /work/x: no space left on device",
		"text file busy",
		"device or resource busy",
	}
	for _, s := range transient {
		if !transientExecFailure(s) {
			t.Errorf("应判为暂时性失败：%q", s)
		}
	}
	permanent := []string{
		"exec: \"no-such-bin\": executable file not found in $PATH",
		"chdir /work/nope: no such file or directory",
		"unknown flag: --bogus",
		"",
	}
	for _, s := range permanent {
		if transientExecFailure(s) {
			t.Errorf("不应判为暂时性失败：%q", s)
		}
	}
}

func TestStartRetryDelay(t *testing.T) {
	want := []time.Duration{
		500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second,
		8 * time.Second, 15 * time.Second, 15 * time.Second,
	}
	for i, w := range want {
		if got := startRetryDelay(i); got != w {
			t.Errorf("startRetryDelay(%d)=%s，期望 %s", i, got, w)
		}
	}
	// 位移不能溢出成负数。
	if got := startRetryDelay(40); got != 15*time.Second {
		t.Errorf("startRetryDelay(40)=%s，期望 15s", got)
	}
}
