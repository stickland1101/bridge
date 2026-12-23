package sessionclient

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestToolArtifactStoreRoundTripDedupeAndAuthz(t *testing.T) {
	root := t.TempDir()
	now := time.Unix(1700000000, 0)
	st := newToolArtifactStore(root, "s1", time.Hour, func() time.Time { return now })
	data := []byte(strings.Repeat("artifact payload ", 100))
	id, path, err := st.put(data, "bash", "exec", "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if len(id) != 64 || !strings.HasSuffix(path, id+".bin") {
		t.Fatalf("id/path 不对：id=%q path=%q", id, path)
	}
	got, meta, err := st.get(id)
	if err != nil || string(got) != string(data) {
		t.Fatalf("取回失败：err=%v len=%d", err, len(got))
	}
	if meta.SessionID != "s1" || meta.TotalBytes != len(data) {
		t.Fatalf("metadata 不对：%+v", meta)
	}
	// 同 hash 再去重：索引/正文都保留，内容不变。
	if id2, _, err := st.put(data, "bash", "exec", "text/plain"); err != nil || id2 != id {
		t.Fatalf("去重失败：id2=%q err=%v", id2, err)
	}

	// 把同一份 artifact 复制进 s2 目录，但 metadata 仍写 s1：按会话拒绝。
	st2 := newToolArtifactStore(root, "s2", time.Hour, func() time.Time { return now })
	if err := os.MkdirAll(st2.sessionDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, ext := range []string{".bin", ".json"} {
		b, err := os.ReadFile(filepath.Join(st.sessionDir(), id+ext))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(st2.sessionDir(), id+ext), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := st2.get(id); !errors.Is(err, ErrArtifactSession) {
		t.Fatalf("跨会话错误=%v, want ErrArtifactSession", err)
	}

	// 篡改正文：sha256 校验必须拒绝。
	if err := os.WriteFile(path, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.get(id); !errors.Is(err, ErrArtifactHash) {
		t.Fatalf("篡改错误=%v, want ErrArtifactHash", err)
	}
}

func TestToolArtifactStoreTTLAndPrune(t *testing.T) {
	root := t.TempDir()
	now := time.Unix(1700000000, 0)
	st := newToolArtifactStore(root, "s1", time.Hour, func() time.Time { return now })
	id, path, err := st.put([]byte("expire me"), "read", "read", "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Hour)
	if _, _, err := st.get(id); !errors.Is(err, ErrArtifactExpired) {
		t.Fatalf("过期错误=%v, want ErrArtifactExpired", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("过期正文未删除：%v", err)
	}

	// TTL=0 表示不按时间清理。
	st0 := newToolArtifactStore(root, "s1", 0, func() time.Time { return now })
	id2, _, err := st0.put([]byte("keep forever"), "read", "read", "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(1000 * time.Hour)
	if _, _, err := st0.get(id2); err != nil {
		t.Fatalf("TTL=0 不应过期：%v", err)
	}
	if removed := st0.prune(); removed != 0 {
		t.Fatalf("TTL=0 prune 删除 %d 条", removed)
	}
}

func TestToolCapMetricsKnownAndLine(t *testing.T) {
	m := newToolCapMetrics(true)
	m.record("exec", 1000, 200, true, 0, 0)
	m.stored("exec")
	m.fetched("exec")
	st := m.Snapshot()["exec"]
	if !st.Known || st.BytesBefore != 1000 || st.BytesAfter != 200 || st.Truncated != 1 ||
		st.ArtifactStored != 1 || st.ArtifactFetched != 1 {
		t.Fatalf("指标快照不对：%+v", st)
	}
	if line := m.line(); !strings.Contains(line, "class=exec") || !strings.Contains(line, "truncated_count=1") {
		t.Fatalf("指标行不对：%q", line)
	}
	m.setEnabled(false)
	if st := m.Snapshot()["exec"]; st.Known {
		t.Fatalf("关闭后应 UNKNOWN：%+v", st)
	}
	if line := m.line(); !strings.Contains(line, "known=false") {
		t.Fatalf("关闭后指标行应报告 UNKNOWN：%q", line)
	}
}
