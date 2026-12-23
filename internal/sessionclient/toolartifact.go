package sessionclient

// 工具结果全文 artifact：按 sha256 内容寻址，按会话作用域取回。
//
// 落点：<BRIDGE_ACP_TOOL_SPOOL_DIR 或 BRIDGE_SESSION_TMP>/<session>/artifacts/
// 结构：
//
//	<sha256>.bin   原始全文（0600，未压缩；与既有 transcript artifact 的
//	               sha256 内容寻址约定一致，取回无需解码）
//	<sha256>.json  元数据索引（artifact_id/session/tool/mime/bytes/created/ttl）
//
// 同一 hash 只写一次（原子 rename，已存在且大小一致则直接复用）。
// 保留期：默认 24h（BRIDGE_ACP_TOOL_ARTIFACT_TTL 可调，0 表示不按 TTL 清理，
// 随会话临时目录/租约一起删除）。取回时校验 metadata 的 session_id 与
// 调用方会话一致，再逐字节校验 sha256；跨会话一律拒绝。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	artifactStoreVersion = 1
	artifactSubdir       = "artifacts"
	defaultArtifactTTL   = 24 * time.Hour
)

var (
	ErrArtifactNotFound = errors.New("tool artifact not found")
	ErrArtifactSession  = errors.New("tool artifact session mismatch")
	ErrArtifactHash     = errors.New("tool artifact hash mismatch")
	ErrArtifactExpired  = errors.New("tool artifact expired")

	artifactIDRe = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// toolArtifactMeta 是索引里的元数据；不含任何工具结果正文。
type toolArtifactMeta struct {
	Version    int    `json:"version"`
	ArtifactID string `json:"artifact_id"`
	SHA256     string `json:"sha256"`
	SessionID  string `json:"session_id"`
	Tool       string `json:"tool,omitempty"`
	ToolClass  string `json:"tool_class,omitempty"`
	MIME       string `json:"mime,omitempty"`
	TotalBytes int    `json:"total_bytes"`
	CreatedAt  int64  `json:"created_at"`
	TTLSeconds int64  `json:"ttl_seconds"`
}

// toolArtifactStore 是一个会话的 artifact 视图。dir 是各会话共享的根，
// sessionID 决定子目录与取回作用域。
type toolArtifactStore struct {
	dir       string
	sessionID string
	ttl       time.Duration
	now       func() time.Time
	metrics   *toolCapMetrics
}

func newToolArtifactStore(dir, sessionID string, ttl time.Duration, now func() time.Time) *toolArtifactStore {
	if now == nil {
		now = time.Now
	}
	return &toolArtifactStore{dir: dir, sessionID: safeSessionDir(sessionID), ttl: ttl, now: now}
}

// safeSessionDir 把会话 id 限制成单个安全路径分量。
func safeSessionDir(id string) string {
	id = strings.TrimSpace(id)
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), ".")
	if out == "" || strings.Contains(out, "..") {
		return "unknown-session"
	}
	if len(out) > 96 {
		out = out[:96]
	}
	return out
}

func (s *toolArtifactStore) sessionDir() string {
	return filepath.Join(s.dir, s.sessionID, artifactSubdir)
}

// put 写入一份全文并返回 artifact_id（即 sha256）、路径与原始字节数。
// 已存在同 hash 文件时去重，不再写。
func (s *toolArtifactStore) put(data []byte, tool, class, mime string) (id, path string, err error) {
	sum := sha256.Sum256(data)
	id = hex.EncodeToString(sum[:])
	dir := s.sessionDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return id, "", err
	}
	path = filepath.Join(dir, id+".bin")
	metaPath := filepath.Join(dir, id+".json")
	haveBin := false
	if st, statErr := os.Stat(path); statErr == nil && st.Size() == int64(len(data)) {
		haveBin = true
	}
	if !haveBin {
		tmp, err := os.CreateTemp(dir, ".artifact-*.tmp")
		if err != nil {
			return id, "", err
		}
		tmpName := tmp.Name()
		defer os.Remove(tmpName)
		if err := tmp.Chmod(0o600); err != nil {
			tmp.Close()
			return id, "", err
		}
		if _, err := tmp.Write(data); err != nil {
			tmp.Close()
			return id, "", err
		}
		if err := tmp.Sync(); err != nil {
			tmp.Close()
			return id, "", err
		}
		if err := tmp.Close(); err != nil {
			return id, "", err
		}
		if err := os.Rename(tmpName, path); err != nil {
			return id, "", err
		}
	}
	// 正文已在但索引缺失（上次写 meta 失败）时补写索引，避免永远取不回。
	if _, err := os.Stat(metaPath); err == nil {
		return id, path, nil
	}
	meta := toolArtifactMeta{
		Version: artifactStoreVersion, ArtifactID: id, SHA256: id,
		SessionID: s.sessionID, Tool: tool, ToolClass: class, MIME: mime,
		TotalBytes: len(data), CreatedAt: s.now().Unix(),
		TTLSeconds: int64(s.ttl / time.Second),
	}
	mb, err := json.Marshal(meta)
	if err != nil {
		return id, path, err
	}
	mtmp, err := os.CreateTemp(dir, ".artifact-meta-*.tmp")
	if err != nil {
		return id, path, err
	}
	mtmpName := mtmp.Name()
	defer os.Remove(mtmpName)
	if err := mtmp.Chmod(0o600); err != nil {
		mtmp.Close()
		return id, path, err
	}
	if _, err := mtmp.Write(append(mb, '\n')); err != nil {
		mtmp.Close()
		return id, path, err
	}
	if err := mtmp.Close(); err != nil {
		return id, path, err
	}
	if err := os.Rename(mtmpName, metaPath); err != nil {
		return id, path, err
	}
	return id, path, nil
}

// get 按 artifact_id 取回全文；调用方的 session 必须与索引里的 session 一致。
func (s *toolArtifactStore) get(id string) ([]byte, toolArtifactMeta, error) {
	var meta toolArtifactMeta
	if !artifactIDRe.MatchString(id) {
		return nil, meta, ErrArtifactNotFound
	}
	dir := s.sessionDir()
	raw, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, meta, ErrArtifactNotFound
		}
		return nil, meta, err
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, meta, fmt.Errorf("tool artifact metadata: %w", err)
	}
	if meta.SessionID != s.sessionID {
		return nil, meta, ErrArtifactSession
	}
	if meta.SHA256 != id || meta.ArtifactID != id {
		return nil, meta, ErrArtifactHash
	}
	if s.ttl > 0 && meta.CreatedAt > 0 {
		if s.now().Sub(time.Unix(meta.CreatedAt, 0)) > s.ttl {
			_ = os.Remove(filepath.Join(dir, id+".bin"))
			_ = os.Remove(filepath.Join(dir, id+".json"))
			return nil, meta, ErrArtifactExpired
		}
	}
	payload, err := os.ReadFile(filepath.Join(dir, id+".bin"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, meta, ErrArtifactNotFound
		}
		return nil, meta, err
	}
	sum := sha256.Sum256(payload)
	if hex.EncodeToString(sum[:]) != id {
		return nil, meta, ErrArtifactHash
	}
	if s.metrics != nil {
		s.metrics.fetched(meta.ToolClass)
	}
	return payload, meta, nil
}

// prune 删除本会话里超过 TTL 的 artifact（索引与正文）。返回删除条数。
func (s *toolArtifactStore) prune() int {
	if s.ttl <= 0 {
		return 0
	}
	dir := s.sessionDir()
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	cutoff := s.now().Add(-s.ttl)
	removed := 0
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var meta toolArtifactMeta
		if json.Unmarshal(raw, &meta) != nil || meta.CreatedAt == 0 {
			continue
		}
		if time.Unix(meta.CreatedAt, 0).Before(cutoff) {
			id := strings.TrimSuffix(name, ".json")
			if err := os.Remove(filepath.Join(dir, id+".bin")); err == nil || os.IsNotExist(err) {
				removed++
			}
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
	return removed
}

// --- 计数：按工具类聚合，未启用时必须是 UNKNOWN 而不是 0 ---

type toolCapClassStats struct {
	BytesBefore     atomic.Int64
	BytesAfter      atomic.Int64
	Truncated       atomic.Int64
	ArtifactStored  atomic.Int64
	ArtifactFailed  atomic.Int64
	ArtifactFetched atomic.Int64
}

// ToolCapStats 是某一工具类的可读快照；Known=false 表示未启用/无数据，
// 消费方应显示 UNKNOWN，不能当 0。
type ToolCapStats struct {
	Class           string `json:"class"`
	Known           bool   `json:"known"`
	BytesBefore     int64  `json:"bytes_before"`
	BytesAfter      int64  `json:"bytes_after"`
	Truncated       int64  `json:"truncated_count"`
	ArtifactStored  int64  `json:"artifact_stored"`
	ArtifactFailed  int64  `json:"artifact_failed"`
	ArtifactFetched int64  `json:"artifact_fetched"`
}

type toolCapMetrics struct {
	enabled atomic.Bool
	mu      sync.Mutex
	classes map[string]*toolCapClassStats
}

func newToolCapMetrics(enabled bool) *toolCapMetrics {
	m := &toolCapMetrics{classes: map[string]*toolCapClassStats{}}
	m.enabled.Store(enabled)
	return m
}

func (m *toolCapMetrics) class(name string) *toolCapClassStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.classes[name]
	if st == nil {
		st = &toolCapClassStats{}
		m.classes[name] = st
	}
	return st
}

func (m *toolCapMetrics) record(class string, before, after int, truncated bool, stored, failed int) {
	if m == nil {
		return
	}
	st := m.class(class)
	st.BytesBefore.Add(int64(before))
	st.BytesAfter.Add(int64(after))
	if truncated {
		st.Truncated.Add(1)
	}
	if stored > 0 {
		st.ArtifactStored.Add(int64(stored))
	}
	if failed > 0 {
		st.ArtifactFailed.Add(int64(failed))
	}
}

func (m *toolCapMetrics) setEnabled(v bool) {
	if m != nil {
		m.enabled.Store(v)
	}
}

func (m *toolCapMetrics) fetched(class string) {
	if m == nil {
		return
	}
	m.class(class).ArtifactFetched.Add(1)
}

func (m *toolCapMetrics) stored(class string) {
	if m == nil {
		return
	}
	m.class(class).ArtifactStored.Add(1)
}

func (m *toolCapMetrics) failed(class string) {
	if m == nil {
		return
	}
	m.class(class).ArtifactFailed.Add(1)
}

// Snapshot 返回按类聚合的计数；未启用时 Known=false（UNKNOWN）。
func (m *toolCapMetrics) Snapshot() map[string]ToolCapStats {
	out := map[string]ToolCapStats{}
	if m == nil {
		return out
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	enabled := m.enabled.Load()
	for name, st := range m.classes {
		out[name] = ToolCapStats{
			Class: name, Known: enabled,
			BytesBefore: st.BytesBefore.Load(), BytesAfter: st.BytesAfter.Load(),
			Truncated: st.Truncated.Load(), ArtifactStored: st.ArtifactStored.Load(),
			ArtifactFailed: st.ArtifactFailed.Load(), ArtifactFetched: st.ArtifactFetched.Load(),
		}
	}
	return out
}

func (m *toolCapMetrics) line() string {
	if m == nil {
		return ""
	}
	if !m.enabled.Load() {
		return "TOOL-RESULT-CAP metrics known=false"
	}
	snap := m.Snapshot()
	if len(snap) == 0 {
		return ""
	}
	names := make([]string, 0, len(snap))
	for n := range snap {
		names = append(names, n)
	}
	// 固定顺序，日志可 diff。
	for i := 0; i < len(names); i++ {
		for j := i + 1; j < len(names); j++ {
			if names[j] < names[i] {
				names[i], names[j] = names[j], names[i]
			}
		}
	}
	var b strings.Builder
	b.WriteString("TOOL-RESULT-CAP metrics")
	for _, n := range names {
		s := snap[n]
		fmt.Fprintf(&b, " class=%s bytes_before=%d bytes_after=%d truncated_count=%d artifact_stored=%d artifact_failed=%d artifact_fetched=%d",
			n, s.BytesBefore, s.BytesAfter, s.Truncated, s.ArtifactStored, s.ArtifactFailed, s.ArtifactFetched)
	}
	return b.String()
}

// artifactTTLFromEnv 解析保留期；非法值回落默认，0 表示只随会话目录清理。
func artifactTTLFromEnv() time.Duration {
	v := strings.TrimSpace(os.Getenv("BRIDGE_ACP_TOOL_ARTIFACT_TTL"))
	if v == "" {
		return defaultArtifactTTL
	}
	if v == "0" {
		return 0
	}
	if d, err := time.ParseDuration(v); err == nil && d >= 0 {
		return d
	}
	if n, err := strconv.Atoi(v); err == nil && n >= 0 {
		return time.Duration(n) * time.Second
	}
	return defaultArtifactTTL
}
