package main

// MIGRATION-EXHAUSTED-TERMINAL3 acceptance fixture.
//
// P0 池塌根治续（7604 terminal2 21:36 migration_exhausted colab-h trace 4380da6f
// wall 10m58，payload 未推送）：迁移耗尽（租约名额/墙钟预算）曾经直接走
// terminal fatal，下游记成 cancelled/auth_required 并杀会话。
// 新契约：只要挂起窗口还可用，耗尽必须挂起（suspend）并保持可 resume；
// 新租约出现后自动 session/load 续跑原会话，绝不输出终局错误帧/end。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/preflight"
	"github.com/stickland1101/bridge/internal/sched"
)

func TestMigrationExhaustedSuspendsAndResumesInsteadOfTerminalCancelled(t *testing.T) {
	t.Setenv("BRIDGE_SESSION_MIGRATE", "1")
	t.Setenv("BRIDGE_ABNORMAL_CLOSE_RETRIES", "0")
	t.Setenv("BRIDGE_SESSION_MIGRATE_BUDGET", "300ms")
	t.Setenv("BRIDGE_SESSION_SUSPEND_TTL", "2h")
	t.Setenv("BRIDGE_SESSION_MIGRATE_RECHECK", "30ms")
	t.Setenv("BRIDGE_SESSION_NOALT_HEARTBEAT", "100ms")
	t.Setenv("BRIDGE_SESSION_MIGRATE_LEASES", "1")
	t.Setenv("BRIDGE_MIGRATION_ALERT_THRESHOLD", "1")
	t.Setenv("BRIDGE_MIGRATION_ALERT_WINDOW", "5m")
	t.Setenv("BRIDGE_SESSION_GIT_INTERVAL", "1ms")
	t.Setenv("BRIDGE_CHECKPOINT_PUSH_INTERVAL", "1ms")
	stateDir := t.TempDir()
	t.Setenv("BRIDGE_STATE_DIR", stateDir)

	fx := newNoAltFixture(t, "t-exhaust3")
	fx.r.envPairs = append(fx.r.envPairs, "BRIDGE_PRESERVE_DIRS="+fx.remote)
	// Keep isolation discovery inside this fixture: the local fake executor
	// runs the discovery script against the real host /work, where unrelated
	// recently-touched repos (e.g. concurrent lanes) would otherwise be
	// captured into the snapshot and break the checkpoint expectation.
	fx.r.startedAt = time.Now().Add(time.Hour)
	failTarget := migrateTargetFixture("colab-e", sched.ColabLease{Status: "active"}, failingBackend(t))
	// lease-b 出现以 MIGRATE-EXHAUSTED-SUSPEND 事件为门, 不用 800ms 墙钟:
	// 全量负载下 checkpoint/git 阶段耗时不定, 墙钟门会让 lease-b 在挂起
	// 前/后随机出现, restored=0 flake (run 52677581826, 本地诊断 1/30)。
	fx.start(func(preflight.Options) []preflight.Target {
		if !fx.lg.has("MIGRATE-EXHAUSTED-SUSPEND") {
			return []preflight.Target{failTarget}
		}
		return []preflight.Target{fx.leaseB.target}
	})
	fx.beginSession(t)

	// Checkpoint continuation: leave dirty + untracked work in the source
	// checkout, run the real sync/checkpoint push path, then simulate the old
	// lease disappearing by replacing its workspace with a clean clone of the
	// same origin before the replacement lease arrives.
	if err := os.WriteFile(filepath.Join(fx.remote, "README.checkout.md"), []byte("checkpoint-dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fx.remote, "ckpt-note.txt"), []byte("checkpoint-untracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	syncer := fx.r.currentSyncer()
	if syncer == nil {
		t.Fatal("没有同步器")
	}
	syncer.syncOnce("checkpoint-acceptance")
	if !fx.lg.waitFor(t, "SESSION-CHECKPOINT-PUSH", 10*time.Second) {
		t.Fatalf("dirty 工作区应推送 checkpoint: logs=%v", fx.lg.snapshot())
	}
	// 事件门: wip checkpoint ref 的 tree 必须已含 dirty 文件, 才许杀 lease-a
	// 并换干净克隆; 否则恢复路径只能 restored=0 (竞态, 非产品回归)。
	ckptDeadline := time.Now().Add(10 * time.Second)
	for {
		tree := runGitT(t, fx.remote+"-origin.git", "ls-tree", "-r", "--name-only", "refs/heads/wip/t-exhaust3")
		readme := runGitT(t, fx.remote+"-origin.git", "show", "refs/heads/wip/t-exhaust3:README.checkout.md")
		if strings.Contains(tree, "ckpt-note.txt") && strings.Contains(readme, "checkpoint-dirty") {
			break
		}
		if time.Now().After(ckptDeadline) {
			t.Fatalf("checkpoint ref 未捕获 dirty 态: tree=%q logs=%v", tree, fx.lg.snapshot())
		}
		syncer.syncOnce("checkpoint-acceptance")
		time.Sleep(20 * time.Millisecond)
	}
	// The replacement lease receives a workspace push from the control-plane
	// localCwd before recovery; point it at an empty dir so that push cannot
	// mask/replace the source checkout, leaving only bridge metadata alongside
	// the clean clone. Checkpoint recovery must still apply dirty state there.
	fx.r.cfg.localCwd = t.TempDir()
	cleanRemote := fx.remote + "-clean"
	root := filepath.Dir(fx.remote)
	runGitT(t, root, "clone", "-q", fx.remote+"-origin.git", cleanRemote)
	fx.leaseA.kill()
	if err := os.RemoveAll(fx.remote); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(cleanRemote, fx.remote); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) && !fx.lg.has("MIGRATE-EXHAUSTED-SUSPEND") {
		select {
		case <-fx.done:
			code, fatal := fx.result()
			t.Fatalf("迁移耗尽被终结为 terminal（下游 cancelled/auth_required）: code=%d fatal=%q out=%s logs=%v",
				code, fatal, fx.out.String(), fx.lg.snapshot())
		default:
			time.Sleep(20 * time.Millisecond)
		}
	}
	if !fx.lg.has("MIGRATE-EXHAUSTED-SUSPEND") {
		t.Fatalf("租约名额耗尽后应进入挂起而不是终局: logs=%v", fx.lg.snapshot())
	}
	// ALERT在SUSPEND日志后同步发出但跨goroutine可见性有竞态: 等事件不查瞬时态
	if !fx.lg.waitFor(t, "MIGRATE-SAME-CAUSE-ALERT", 10*time.Second) {
		t.Fatalf("同因耗尽应触发计数告警（threshold=1）: logs=%v", fx.lg.snapshot())
	}
	// Simulate loss of the control-plane snapshot after the source lease is
	// gone: only the remote checkpoint ref survives, so recovery must use the
	// checkpoint branch when the replacement lease appears.
	syncer.mu.Lock()
	syncer.lastGit = nil
	syncer.mu.Unlock()
	if dir, err := sessionGitDirPath(); err != nil {
		t.Fatal(err)
	} else if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if !fx.lg.waitFor(t, "MIGRATE-TAKEOVER-OK", 20*time.Second) {
		t.Fatalf("新租约出现后应自动 resume 原会话: logs=%v", fx.lg.snapshot())
	}
	if !fx.lg.has("MIGRATE-PRESERVE-CHECKPOINT") || !fx.lg.has("restored=1") {
		t.Fatalf("恢复路径应应用远端 checkpoint 续跑 dirty 态: logs=%v", fx.lg.snapshot())
	}
	if got, err := os.ReadFile(filepath.Join(fx.remote, "README.checkout.md")); err != nil || string(got) != "checkpoint-dirty\n" {
		t.Fatalf("checkpoint 恢复的 tracked 改动不对: err=%v content=%q", err, got)
	}
	if got, err := os.ReadFile(filepath.Join(fx.remote, "ckpt-note.txt")); err != nil || string(got) != "checkpoint-untracked\n" {
		t.Fatalf("checkpoint 恢复的 untracked 文件不对: err=%v content=%q", err, got)
	}
	rawOut := fx.out.String()
	if strings.Contains(rawOut, "auth_required") || strings.Contains(rawOut, "会话中断") {
		t.Fatalf("耗尽挂起/resume 路径不得回终局错误帧: %s", rawOut)
	}
	fx.write(t, `{"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"sid-int","prompt":[{"type":"text","text":"two"}]}}`)
	if !fx.out.waitFor(t, "from-home-lease-b", 20*time.Second) {
		t.Fatalf("恢复后应在 lease-b 继续输出: %s | %v", fx.out.String(), fx.lg.snapshot())
	}
	fx.stop(t)
	if code, fatal := fx.result(); fatal != "" || code != 0 {
		t.Fatalf("恢复路径不应以 fatal 结束: code=%d fatal=%q", code, fatal)
	}
	for _, rec := range readTaskPhases(t, fx.tasksPath) {
		if rec["phase"] == "end" {
			t.Fatalf("耗尽挂起路径不得写终局 end 记录: %+v", rec)
		}
	}
}
