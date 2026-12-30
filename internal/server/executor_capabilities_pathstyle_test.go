package server

import (
	"runtime"
	"slices"
	"testing"
)

// relay-multi-3 caller 接线：executor 能力声明必须带 path_style，
// 控制面按声明渲染逻辑路径，不从 OS 猜。
func TestExecutorCapabilitiesDeclarePathStyle(t *testing.T) {
	s := &Server{}
	caps := s.executorCapabilities()
	want := "path_style:posix"
	if runtime.GOOS == "windows" {
		want = "path_style:windows"
	}
	if !slices.Contains(caps, want) {
		t.Fatalf("capabilities %v missing %q", caps, want)
	}
	for _, base := range []string{"exec", "fs"} {
		if !slices.Contains(caps, base) {
			t.Fatalf("capabilities %v missing %q", caps, base)
		}
	}
	if !slices.IsSorted(caps) {
		t.Fatalf("capabilities not sorted: %v", caps)
	}
}
