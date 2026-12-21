package main

import (
	"flag"
	"testing"
)

// TestNormalizeBoolFlags 覆盖 `-session true -read-only false` 这种写法：
// Go 的 flag 包会把 true 当位置参数，把它后面的旗标全部丢掉，
// 结果是「配了 -read-only 却不生效」。解析前必须先纠正。
func TestNormalizeBoolFlags(t *testing.T) {
	got := normalizeBoolFlags([]string{"-connect", "ws://relay:1/v1/tunnel/register", "-session", "true", "-read-only", "false", "-max-jobs", "7"})
	want := []string{"-connect", "ws://relay:1/v1/tunnel/register", "-session=true", "-read-only=false", "-max-jobs", "7"}
	if len(got) != len(want) {
		t.Fatalf("normalizeBoolFlags = %v，期望 %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 个参数 = %q，期望 %q（全部: %v）", i, got[i], want[i], got)
		}
	}

	// 已经是 = 形式、以及布尔旗标后面跟的不是 true/false 时，不能被改坏。
	keep := []string{"-session=true", "-read-only", "-max-jobs", "4"}
	got = normalizeBoolFlags(keep)
	for i := range keep {
		if got[i] != keep[i] {
			t.Fatalf("不该改动: %v", got)
		}
	}
}

// TestServeArgsParseBoolWithSpace 用 flag 包本身验证：归一化之后，
// true 后面的旗标不会再被当成位置参数吞掉。
func TestServeArgsParseBoolWithSpace(t *testing.T) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	session := fs.Bool("session", true, "")
	readOnly := fs.Bool("read-only", false, "")
	maxJobs := fs.Int("max-jobs", 4, "")
	if err := fs.Parse(normalizeBoolFlags([]string{"-session", "false", "-read-only", "true", "-max-jobs", "9"})); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if *session || !*readOnly || *maxJobs != 9 {
		t.Fatalf("session=%v readOnly=%v maxJobs=%d，说明 true/false 之后的旗标被吞了", *session, *readOnly, *maxJobs)
	}
	if fs.NArg() != 0 {
		t.Fatalf("残留位置参数 %v", fs.Args())
	}
}
