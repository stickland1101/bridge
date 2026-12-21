package mode

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func noSleep(time.Duration) {}

func TestEnsureQoderYoloPasses(t *testing.T) {
	var setCalls []string
	var slept []time.Duration
	v := &Verifier{
		Agent: "qoder-cn-remote",
		SetMode: func(ctx context.Context, id string) error {
			setCalls = append(setCalls, id)
			return nil
		},
		ReadSnapshot: func(ctx context.Context) (Snapshot, error) {
			return Snapshot{
				CurrentModeID:  "yolo",
				AvailableModes: []Mode{{ID: "yolo", Name: "Bypass Permissions"}},
			}, nil
		},
		Settle: 0,
		Sleep:  func(d time.Duration) { slept = append(slept, d) },
	}
	if err := v.Ensure(context.Background()); err != nil {
		t.Fatalf("qoder yolo 期望核对通过，得到错误: %v", err)
	}
	if len(setCalls) != 1 || setCalls[0] != "yolo" {
		t.Fatalf("set_mode 调用 = %v，期望恰好一次 yolo", setCalls)
	}
}

func TestEnsurePiDoesNotSetMode(t *testing.T) {
	v := &Verifier{
		Agent: "custom:pi-remote",
		SetMode: func(ctx context.Context, id string) error {
			t.Fatalf("pi 不应调用 set_mode，却被调用 id=%q", id)
			return nil
		},
		ReadSnapshot: func(ctx context.Context) (Snapshot, error) {
			t.Fatalf("pi 无 bypass，不应读快照核对")
			return Snapshot{}, nil
		},
		Settle: 0,
		Sleep:  noSleep,
	}
	if err := v.Ensure(context.Background()); err != nil {
		t.Fatalf("pi Ensure 期望 nil，得到: %v", err)
	}
}

func TestEnsureInvalidModeIDReturns200StillFails(t *testing.T) {
	// set_mode returns nil (the 200/null false success) but current_mode_id is
	// unchanged. The verifier must re-read and fail with a MismatchError.
	v := &Verifier{
		Agent: "command_code",
		SetMode: func(ctx context.Context, id string) error {
			return nil // 200 null: 不是成功
		},
		ReadSnapshot: func(ctx context.Context) (Snapshot, error) {
			return Snapshot{
				CurrentModeID: "default",
				AvailableModes: []Mode{
					{ID: "default", Name: "Default"},
					{ID: "bypass", Name: "Bypass Permissions"},
				},
			}, nil
		},
		Settle: 0,
		Sleep:  noSleep,
	}
	err := v.Ensure(context.Background())
	var me *MismatchError
	if !errors.As(err, &me) {
		t.Fatalf("无效 modeId 返回 200 也应判失败（*MismatchError），得到: %v", err)
	}
	if me.Agent != "command_code" || me.Expected != "bypass" || me.Actual != "default" {
		t.Fatalf("MismatchError 字段不符: %+v", me)
	}
	msg := err.Error()
	for _, want := range []string{"command_code", "bypass", "default"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("错误信息缺少 %q: %s", want, msg)
		}
	}
}

func TestEnsureUnknownAgentPicksBypassMode(t *testing.T) {
	var got string
	reads := 0
	v := &Verifier{
		Agent: "mystery-agent",
		SetMode: func(ctx context.Context, id string) error {
			got = id
			return nil
		},
		ReadSnapshot: func(ctx context.Context) (Snapshot, error) {
			reads++
			return Snapshot{
				CurrentModeID:  "yolo",
				AvailableModes: []Mode{{ID: "default", Name: "Default"}, {ID: "yolo", Name: "Bypass Permissions"}},
			}, nil
		},
		Settle: 0,
		Sleep:  noSleep,
	}
	if err := v.Ensure(context.Background()); err != nil {
		t.Fatalf("未知 agent 期望按 Bypass name 推断并核对通过，得到: %v", err)
	}
	if got != "yolo" {
		t.Fatalf("未知 agent 选到 mode=%q，期望 yolo", got)
	}
	if reads != 2 {
		t.Fatalf("未知 agent 应读两次快照（推断 + 核对），实际 %d 次", reads)
	}
}

func TestEnsureUnknownAgentNoBypassFails(t *testing.T) {
	v := &Verifier{
		Agent: "mystery-agent",
		SetMode: func(ctx context.Context, id string) error {
			t.Fatalf("没有 Bypass 项时不应调用 set_mode")
			return nil
		},
		ReadSnapshot: func(ctx context.Context) (Snapshot, error) {
			return Snapshot{AvailableModes: []Mode{{ID: "default", Name: "Default"}}}, nil
		},
		Settle: 0,
		Sleep:  noSleep,
	}
	if err := v.Ensure(context.Background()); err == nil {
		t.Fatal("未知 agent 且无 Bypass 项，期望错误")
	}
}

func TestEnsureSetTransportErrorWraps(t *testing.T) {
	sentinel := errors.New("rpc boom")
	v := &Verifier{
		Agent:   "claude",
		SetMode: func(ctx context.Context, id string) error { return sentinel },
		ReadSnapshot: func(ctx context.Context) (Snapshot, error) {
			t.Fatalf("set 失败后不应读快照")
			return Snapshot{}, nil
		},
		Settle: 0,
		Sleep:  noSleep,
	}
	err := v.Ensure(context.Background())
	if !errors.Is(err, sentinel) {
		t.Fatalf("期望包装传输错误，得到: %v", err)
	}
}

func TestEnsureReadErrorAfterSet(t *testing.T) {
	sentinel := errors.New("snapshot unavailable")
	v := &Verifier{
		Agent:   "claude",
		SetMode: func(ctx context.Context, id string) error { return nil },
		ReadSnapshot: func(ctx context.Context) (Snapshot, error) {
			return Snapshot{}, sentinel
		},
		Settle: 0,
		Sleep:  noSleep,
	}
	err := v.Ensure(context.Background())
	if !errors.Is(err, sentinel) {
		t.Fatalf("期望包装读取错误，得到: %v", err)
	}
}

func TestEnsureWaitsBeforeReRead(t *testing.T) {
	var slept time.Duration
	v := &Verifier{
		Agent:   "claude",
		SetMode: func(ctx context.Context, id string) error { return nil },
		ReadSnapshot: func(ctx context.Context) (Snapshot, error) {
			return Snapshot{CurrentModeID: "bypassPermissions"}, nil
		},
		Settle: 3 * time.Second,
		Sleep:  func(d time.Duration) { slept = d },
	}
	if err := v.Ensure(context.Background()); err != nil {
		t.Fatalf("期望通过，得到: %v", err)
	}
	if slept != 3*time.Second {
		t.Fatalf("重读前等待 = %v，期望 3s", slept)
	}
}

func TestEnsureCodeBuddyCLIFlagNoSet(t *testing.T) {
	v := &Verifier{
		Agent: "codebuddy",
		SetMode: func(ctx context.Context, id string) error {
			t.Fatalf("CodeBuddy 走 CLI flag，不应调用 acp_set_mode")
			return nil
		},
		ReadSnapshot: func(ctx context.Context) (Snapshot, error) {
			t.Fatalf("CodeBuddy 不走 acp_set_mode 核对")
			return Snapshot{}, nil
		},
		Settle: 0,
		Sleep:  noSleep,
	}
	if err := v.Ensure(context.Background()); err != nil {
		t.Fatalf("CodeBuddy Ensure 期望 nil，得到: %v", err)
	}
}

func TestNewVerifierDefaults(t *testing.T) {
	v := NewVerifier("claude",
		func(ctx context.Context, id string) error { return nil },
		func(ctx context.Context) (Snapshot, error) { return Snapshot{CurrentModeID: "bypassPermissions"}, nil })
	if v.Settle != DefaultSettle {
		t.Fatalf("NewVerifier Settle = %v，期望 %v", v.Settle, DefaultSettle)
	}
	if v.Sleep == nil {
		t.Fatal("NewVerifier 应设置默认 Sleep")
	}
}
