package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestClaudeTranscriptLocal：按 sid 扫文件名判断，不依赖 cwd 的目录编码。
func TestClaudeTranscriptLocal(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", root)

	sid := "0ec0225a-10a9-a937"
	if claudeTranscriptLocal(sid) {
		t.Fatal("空目录应判为不存在")
	}

	// 目录编码故意用与真实规则不同的一种：只要 <sid>.jsonl 在，
	// 就说明本地有这条会话的上下文（这正是 resume 需要的）。
	dir := filepath.Join(root, "projects", "-tmp-some_weird.path")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, sid+".jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !claudeTranscriptLocal(sid) {
		t.Fatal("存在 <sid>.jsonl 时应判为存在")
	}
	if claudeTranscriptLocal("other-sid") {
		t.Fatal("不同 sid 不应互相命中")
	}
	if claudeTranscriptLocal("") {
		t.Fatal("空 sid 必须为 false")
	}
}
