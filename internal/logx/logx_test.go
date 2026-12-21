package logx

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

func TestNewJSONShape(t *testing.T) {
	var buf bytes.Buffer
	l := New(&buf, slog.LevelInfo)
	l.Info("bridge serve starting", "name", "agent", "max_jobs", 4)
	var row map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &row); err != nil {
		t.Fatalf("输出不是单行 JSON: %v\n%s", err, buf.String())
	}
	for _, k := range []string{"time", "level", "msg"} {
		if _, ok := row[k]; !ok {
			t.Errorf("JSON 行缺字段 %q: %s", k, buf.String())
		}
	}
	if row["level"] != "INFO" || row["msg"] != "bridge serve starting" {
		t.Errorf("level/msg 不对: %s", buf.String())
	}
	if row["name"] != "agent" || row["max_jobs"] != float64(4) {
		t.Errorf("结构化字段丢失: %s", buf.String())
	}
}

func TestLevelFiltering(t *testing.T) {
	var buf bytes.Buffer
	l := New(&buf, slog.LevelWarn)
	l.Info("should be dropped")
	l.Warn("should stay")
	if strings.Contains(buf.String(), "should be dropped") {
		t.Error("info 在 warn 级别下应被过滤")
	}
	if !strings.Contains(buf.String(), "should stay") {
		t.Error("warn 应输出")
	}
}

func TestLevelFromEnv(t *testing.T) {
	cases := map[string]slog.Level{
		"debug": slog.LevelDebug, "DEBUG": slog.LevelDebug,
		"info": slog.LevelInfo, "": slog.LevelInfo,
		"warn": slog.LevelWarn, "warning": slog.LevelWarn,
		"error": slog.LevelError, "verbose": slog.LevelInfo, "bogus": slog.LevelInfo,
	}
	for in, want := range cases {
		if got := LevelFromEnv(in); got != want {
			t.Errorf("LevelFromEnv(%q)=%v，应为 %v", in, got, want)
		}
	}
	if LevelValid("verbose") {
		t.Error("verbose 应判为非法级别")
	}
}

func TestInstallIdempotent(t *testing.T) {
	if Install() != Default() {
		t.Error("Install 与 Default 应返回同一实例")
	}
}
