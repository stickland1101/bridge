// 2026-12-15 spawn 即 cancelled 剩余缺口回归测试（5245/bbba6d4 之后）。
//
// bbba6d4 已把凭据面两步（cred-refresh/capability）改走 handleStepError，
// 但 runner/IO 建起来之前与两个终局分支仍裸 return：
//   - runAcp 早期门（配置加载/env 收集/capability-only 校验/pin 解析）
//     直接 return 1，不写任务记录、无 error_code，codeg 只剩 EOF 空壳；
//   - noTargets 终局只 endTask 空码、不 surfaceFatal，冷启动窗口未答的
//     initialize/session/new 收不到错误帧；
//   - runTargets 尾部「所有远端均不可用」同理。
//
// 本文件证明：这三处终局都带原因码落盘（tasks.jsonl），noTargets 还把
// 错误帧回给未答的握手请求；退出码与 fatal 文案、本地回退、defer 排队
// 语义保持不变（已修路径不改语义）。
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/dispatch"
	"github.com/stickland1101/bridge/internal/tasklog"
)

func spawnDiagRunner(t *testing.T, out *bytes.Buffer) (*acpRunner, *[]tasklog.Record) {
	t.Helper()
	var recs []tasklog.Record
	r := &acpRunner{
		f:          &acpFlags{noLocalFallback: true},
		cfg:        &acpConfig{trace: "t-spawn0128", agent: "pi", remoteCwd: "/work/x", localCwd: "/tmp"},
		startedAt:  time.Now(),
		errTail:    tasklog.NewTail(4096),
		logf:       func(string, ...any) {},
		appendTask: func(rec tasklog.Record) { recs = append(recs, rec) },
	}
	r.rawOutWriter = out
	return r, &recs
}

func TestNoTargetsTerminalSurfacesAndRecordsCode(t *testing.T) {
	var out bytes.Buffer
	r, recs := spawnDiagRunner(t, &out)
	r.cold = newColdStart(r, coldStartConfig{initBudget: time.Hour, readyBudget: 2 * time.Hour})
	r.cold.observeClientLine([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	r.cold.observeClientLine([]byte(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/work/x"}}`))

	code, msg := r.noTargets("colab-a: down")
	if code != 1 || !strings.Contains(msg, "无可用远端后端") {
		t.Fatalf("退出码/文案应保持原样，got %d/%q", code, msg)
	}
	found := false
	for _, rec := range *recs {
		if rec.Phase == "end" && rec.ErrorCode == "no_available_backend" && rec.Error == msg {
			found = true
		}
	}
	if !found {
		t.Fatalf("noTargets 终局任务记录应带 no_available_backend 且 Error 为原文案: %+v", *recs)
	}
	frames := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(frames) != 2 {
		t.Fatalf("未答的 initialize/session/new 应各收到一条错误帧（非静默 EOF），got %d: %q", len(frames), out.String())
	}
	for i, fr := range frames {
		var m struct {
			ID    json.RawMessage `json:"id"`
			Error struct {
				Code int `json:"code"`
				Data struct {
					ErrorCode string `json:"error_code"`
				} `json:"data"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(fr), &m); err != nil {
			t.Fatalf("帧 %d 不是合法单行 JSON: %v (%q)", i, err, fr)
		}
		if m.Error.Code != -32000 || m.Error.Data.ErrorCode != "no_available_backend" {
			t.Fatalf("帧 %d 分类不对: %s", i, fr)
		}
		if want := []string{"1", "2"}[i]; string(m.ID) != want {
			t.Fatalf("帧 %d id 应按请求序为 %s，got %s", i, want, m.ID)
		}
	}
}

func TestNoTargetsInDeferredModeDoesNotSurface(t *testing.T) {
	var out bytes.Buffer
	r, recs := spawnDiagRunner(t, &out)
	r.dh = newDeferredHandshake()

	code, msg := r.noTargets("colab-a: down")
	if code != 1 || !strings.Contains(msg, "无可用远端后端") {
		t.Fatalf("defer 模式退出码/文案应保持原样，got %d/%q", code, msg)
	}
	if out.Len() != 0 {
		t.Fatalf("defer 模式不得提前 surfaceFatal（预算耗尽由 queueExhausted 回错误），got %q", out.String())
	}
	found := false
	for _, rec := range *recs {
		if rec.Phase == "end" && rec.ErrorCode == "no_available_backend" {
			found = true
		}
	}
	if !found {
		t.Fatalf("defer 模式终局记录仍应带 error_code: %+v", *recs)
	}
}

func TestRecordEarlySpawnFailureWritesTaskRecord(t *testing.T) {
	dir := t.TempDir()
	tasks := filepath.Join(dir, "tasks.jsonl")
	f := &acpFlags{tasksFlag: tasks, traceFlag: "t-early0128", adapter: "/remote/pi", cwd: "/work/x"}
	rec := recordEarlySpawnFailure(f, nil, "config_load_failed", 1, errors.New("加载配置 /missing/backends.json: boom"))
	if rec.Phase != "end" || rec.ErrorCode != "config_load_failed" || rec.ExitCode != 1 || rec.Trace != "t-early0128" {
		t.Fatalf("早期门记录字段不对: %+v", rec)
	}
	recs, err := tasklog.Read(tasks, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].ErrorCode != "config_load_failed" || !strings.Contains(recs[0].Error, "boom") {
		t.Fatalf("tasks.jsonl 应有一条带码终局记录: %+v", recs)
	}

	// tasks=off 时不落盘、不 panic，仍返回带码记录（stderr 行由 helper 打）。
	fOff := &acpFlags{tasksFlag: "off", traceFlag: "t-early-off", adapter: "/remote/pi"}
	recOff := recordEarlySpawnFailure(fOff, nil, "env_collect_failed", 1, errors.New("读取 env 失败"))
	if recOff.ErrorCode != "env_collect_failed" || recOff.Trace != "t-early-off" {
		t.Fatalf("off 时记录仍应带码: %+v", recOff)
	}
	if _, err := os.Stat(filepath.Join(dir, "off")); !os.IsNotExist(err) {
		t.Fatalf("tasks=off 不应写出文件，stat err=%v", err)
	}
}

// checkStartupDispatch 重复派发拒绝（exit 2）：ledger duplicate 行之外
// tasks.jsonl 也应有带 dispatch_duplicate 码的终局记录。
func TestCheckStartupDispatchDuplicateRecordsTasklog(t *testing.T) {
	dir := t.TempDir()
	ledger := filepath.Join(dir, "dispatches.jsonl")
	t.Setenv("BRIDGE_DISPATCH_LEDGER", ledger)
	t.Setenv("BRIDGE_DISPATCH_RECEIPTS", filepath.Join(dir, "receipts.jsonl"))
	tasks := filepath.Join(dir, "tasks.jsonl")
	cfg := &acpConfig{trace: "t-dup0128", agent: "pi", remoteCwd: "/work/x", tasksPath: tasks}
	if _, err := dispatch.Claim(ledger, dispatch.ClaimRequest{
		DispatchID: "gap-dup0128", Agent: "pi", WorkingDir: "/work/x",
		ExternalID: "ext-1", PromptSHA256: dispatch.PromptSHA256("do it"), Trace: "trace-other",
	}); err != nil {
		t.Fatal(err)
	}
	if done, code := checkStartupDispatch(cfg, "gap-dup0128", false); !done || code != 2 {
		t.Fatalf("重复派发应拒绝 exit 2，got done=%v code=%d", done, code)
	}
	recs, err := tasklog.Read(tasks, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, rec := range recs {
		if rec.Phase == "end" && rec.ErrorCode == "dispatch_duplicate" && rec.ExitCode == 2 && rec.DispatchID == "gap-dup0128" {
			found = true
		}
	}
	if !found {
		t.Fatalf("tasks.jsonl 应有 dispatch_duplicate 终局记录: %+v", recs)
	}
}

// runAcp 早期门集成：配置加载失败 / env 文件失败 / capability-only 非法 /
// pin 非法，每条都应在 tasks.jsonl 留带码终局记录，退出码与文案不变。
func TestRunAcpEarlyGatesRecordErrorCodes(t *testing.T) {
	isolateAcpFlagsEnv(t)
	t.Setenv("BRIDGE_DISPATCH_ID", "")
	dir := t.TempDir()
	goodCfg := writeBackends(t, []map[string]any{
		{"name": "colab", "url": "http://127.0.0.1:1", "kind": "colab", "priority": 100, "session": true, "exec": true},
	})

	cases := []struct {
		name    string
		args    []string
		env     map[string]string
		wantMsg string
		wantErr string
	}{
		{
			name:    "config-load",
			args:    []string{"-config", filepath.Join(dir, "missing.json")},
			wantMsg: "加载配置",
			wantErr: "config_load_failed",
		},
		{
			name:    "env-collect",
			args:    []string{"-config", goodCfg, "-env-from", filepath.Join(dir, "missing.env")},
			wantMsg: "读取",
			wantErr: "env_collect_failed",
		},
		{
			name:    "capability-only",
			args:    []string{"-config", goodCfg, "-env-from", "", "-settings", ""},
			env:     map[string]string{envCredCapabilityOnly: "maybe"},
			wantMsg: envCredCapabilityOnly,
			wantErr: "capability_only_invalid",
		},
		{
			name:    "pin-options",
			args:    []string{"-config", goodCfg, "-env-from", "", "-settings", "", "-pin-mode", "bogus"},
			wantMsg: "pin-mode",
			wantErr: "pin_options_invalid",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			tasks := filepath.Join(dir, "tasks-"+tc.name+".jsonl")
			args := append([]string{
				"-backend", "colab", "-adapter", "/work/x",
				"-tasks", tasks, "-trace", "t-gate-" + tc.name,
			}, tc.args...)
			f, err := parseAcpFlags(args)
			if err != nil {
				t.Fatal(err)
			}
			code, fatalMsg := runAcp(f)
			if code != 1 || !strings.Contains(fatalMsg, tc.wantMsg) {
				t.Fatalf("早期门退出码/文案应保持原样，got %d/%q", code, fatalMsg)
			}
			recs, err := tasklog.Read(tasks, 0)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, rec := range recs {
				if rec.Phase == "end" && rec.ErrorCode == tc.wantErr && rec.Trace == "t-gate-"+tc.name && rec.ExitCode == 1 {
					found = true
				}
			}
			if !found {
				t.Fatalf("tasks.jsonl 应有 %s 带码终局记录: %+v", tc.wantErr, recs)
			}
		})
	}
}
