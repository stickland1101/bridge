package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// snapshotTreeBytes 统计 session-git 根下所有文件的表观字节数。
func snapshotTreeBytes(t *testing.T, root string) int64 {
	t.Helper()
	var total int64
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		total += info.Size()
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return total
}

// TestSessionGitSnapshotDedupZstdDiskDelta 是 fail-first 夹具：重复写入同一
// 快照时，磁盘增量必须低于未去重基线（一份完整快照 JSON）的 10%。
func TestSessionGitSnapshotDedupZstdDiskDelta(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_SESSION_GIT_SNAPSHOT_DEDUP_ZSTD", "on")

	trace, sid := "tr-dedup-zstd", "sid-dedup-zstd"
	snap := &gitSnapshot{
		Head:   "0123456789abcdef0123456789abcdef01234567",
		Branch: "lane/test",
		Dirty:  true,
		Diff:   strings.Repeat("+ repeated diff line for dedup fixture\n", 2048),
		At:     1700000000,
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, ".local", "state", "bridge", "session-git")

	writeGitSnapshot(trace, sid, snap)
	first := snapshotTreeBytes(t, root)
	if first <= 0 {
		t.Fatalf("第一次快照未落盘: root=%s", root)
	}

	writeGitSnapshot(trace, sid, snap)
	second := snapshotTreeBytes(t, root)
	delta := second - first
	t.Logf("DEDUP-DISK first=%d second=%d delta=%d raw_json=%d limit_10pct=%d", first, second, delta, len(raw), len(raw)/10)
	if delta*10 >= int64(len(raw)) {
		t.Fatalf("重复快照磁盘增量=%d 未低于未去重基线 %d 的 10%% (first=%d second=%d)",
			delta, len(raw), first, second)
	}

	loaded, path := latestControlPlaneSnapshot(trace, sid)
	if loaded == nil || loaded.Head != snap.Head || loaded.Diff != snap.Diff {
		t.Fatalf("读回失败 path=%s loaded=%+v", path, loaded)
	}

	var objects []string
	objectsDir := filepath.Join(root, sid, "objects")
	_ = filepath.WalkDir(objectsDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			objects = append(objects, p)
		}
		return nil
	})
	if len(objects) != 1 {
		t.Fatalf("去重对象数=%d want 1: %v", len(objects), objects)
	}
	zraw, err := os.ReadFile(objects[0])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(zraw, []byte{0x28, 0xb5, 0x2f, 0xfd}) {
		t.Fatalf("对象不是 zstd 帧: % x", zraw[:4])
	}
	if len(zraw) >= len(raw) {
		t.Fatalf("zstd 未变小: stored=%d raw=%d", len(zraw), len(raw))
	}
}

// TestSessionGitSnapshotDedupZstdDefaultOff 锁定默认关闭：未设置 env 时仍是
// 旧明文 JSON 路径，不产生 objects/ 目录。
func TestSessionGitSnapshotDedupZstdDefaultOff(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_SESSION_GIT_SNAPSHOT_DEDUP_ZSTD", "")

	trace, sid := "tr-dedup-off", "sid-dedup-off"
	writeGitSnapshot(trace, sid, &gitSnapshot{Head: "abc1234", At: 1700000001})

	root := filepath.Join(home, ".local", "state", "bridge", "session-git")
	raw, err := os.ReadFile(filepath.Join(root, trace+".json"))
	if err != nil {
		t.Fatalf("latest 未落盘: %v", err)
	}
	if bytes.HasPrefix(raw, []byte{0x28, 0xb5, 0x2f, 0xfd}) {
		t.Fatalf("默认关闭却写了 zstd: % x", raw[:4])
	}
	if !json.Valid(raw) || !strings.Contains(string(raw), `"head"`) {
		t.Fatalf("默认关闭应为明文快照 JSON: %s", raw)
	}
	if _, err := os.Stat(filepath.Join(root, sid, "objects")); !os.IsNotExist(err) {
		t.Fatalf("默认关闭不应创建 objects/: err=%v", err)
	}
}

// TestSessionGitSnapshotDedupZstdShadowLogsRealLine 验证 shadow 只观测：
// 落盘仍是旧明文，但真实 runner 日志里出现带字节账的 SESSION-GIT-DEDUP-SHADOW 行。
func TestSessionGitSnapshotDedupZstdShadowLogsRealLine(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_SESSION_GIT_SNAPSHOT_DEDUP_ZSTD", "shadow")

	trace, sid := "tr-dedup-shadow", "sid-dedup-shadow"
	lg := &logRecorder{}
	r := &acpRunner{cfg: &acpConfig{trace: trace}, logf: lg.logf}
	s := &sessionSyncer{r: r, sid: sid}
	s.recordGitSnapshot(&gitSnapshot{
		Head:  "abcdef0123456789abcdef0123456789abcdef01",
		Dirty: true,
		Diff:  strings.Repeat("+ shadow diff line\n", 1024),
		At:    1700000002,
	}, "test", "remote-executor")

	root := filepath.Join(home, ".local", "state", "bridge", "session-git")
	raw, err := os.ReadFile(filepath.Join(root, trace+".json"))
	if err != nil {
		t.Fatalf("latest 未落盘: %v", err)
	}
	if bytes.HasPrefix(raw, []byte{0x28, 0xb5, 0x2f, 0xfd}) || !json.Valid(raw) {
		head := raw
		if len(head) > 8 {
			head = head[:8]
		}
		t.Fatalf("shadow 不应改变落盘格式: % q", head)
	}
	if _, err := os.Stat(filepath.Join(root, sid, "objects")); !os.IsNotExist(err) {
		t.Fatalf("shadow 不应写 objects/: err=%v", err)
	}
	if !lg.has("SESSION-GIT-DEDUP-SHADOW") {
		t.Fatalf("缺少 shadow 真日志行: %v", lg.snapshot())
	}
	var line string
	for _, l := range lg.snapshot() {
		if strings.Contains(l, "SESSION-GIT-DEDUP-SHADOW") {
			line = l
		}
	}
	t.Logf("SHADOW-LINE %s", line)
	for _, field := range []string{
		"raw_bytes=", "zstd_bytes=", "legacy_write_bytes=", "projected_write_bytes=",
		"saved_bytes=", "saved_pct=", "dedup_hit=",
	} {
		if !strings.Contains(line, field) {
			t.Fatalf("shadow 行缺 %s: %s", field, line)
		}
	}
}

// TestSessionGitSnapshotDedupZstdRestoreRoundTrip 走新格式的真实关键路径：
// 抓取 -> dedup/zstd 落盘 -> 读回解压 -> 源租约消失后用快照恢复 dirty 态。
func TestSessionGitSnapshotDedupZstdRestoreRoundTrip(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "lane-v3-restore")
	initSnapshotRepo(t, src)
	head := runGitT(t, src, "rev-parse", "HEAD")
	cleanClone := filepath.Join(root, "clean-clone")
	runGitT(t, root, "clone", "-q", src, cleanClone)

	writeTestFile(t, filepath.Join(src, "a.txt"), "base\nv3-restored\n")
	writeTestFile(t, filepath.Join(src, "newdir", "new.txt"), "v3 untracked\n")

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BRIDGE_SESSION_GIT_SNAPSHOT_DEDUP_ZSTD", "on")
	trace, sid := "tr-v3-restore", "sid-v3-restore"
	ex := b64SnapshotExec{inner: &localSnapshotExec{}}
	snap, err := captureRemoteGitSnapshot(context.Background(), ex, trace, sid, []string{src}, time.Now().Add(24*time.Hour))
	if err != nil || snap == nil {
		t.Fatalf("capture: %v", err)
	}
	writeGitSnapshot(trace, sid, snap)
	loaded, snapPath := latestControlPlaneSnapshot(trace, sid)
	if loaded == nil || loaded.Head != head {
		t.Fatalf("v3 快照读回失败: %+v path=%s", loaded, snapPath)
	}

	if err := os.RemoveAll(src); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(cleanClone, src); err != nil {
		t.Fatal(err)
	}
	res, err := restoreGitSnapshotIsolation(context.Background(), &localIsoTarget{}, loaded, trace, snapPath)
	if err != nil {
		t.Fatalf("restore err=%v res=%+v", err, res)
	}
	if len(res.Restored) != 1 || res.Restored[0] != src {
		t.Fatalf("restored=%v note=%s", res.Restored, res.Note)
	}
	gotA, _ := os.ReadFile(filepath.Join(src, "a.txt"))
	if string(gotA) != "base\nv3-restored\n" {
		t.Fatalf("a.txt 未恢复: %q", gotA)
	}
	gotNew, _ := os.ReadFile(filepath.Join(src, "newdir", "new.txt"))
	if string(gotNew) != "v3 untracked\n" {
		t.Fatalf("未跟踪文件未恢复: %q", gotNew)
	}
}
