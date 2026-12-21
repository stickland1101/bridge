// Package backtest 的回测 action 输入 digest 缓存（一期）。
//
// 设计目标：
//   - 缓存键完全由回测 action 的输入决定：schema 版本 + action 名 +
//     代码树 digest + 规范化参数 + 数据版本 + 环境指纹。
//   - 命中时复用结果，并在结果上标注来源 digest；未命中时执行 action 并落盘。
//   - 任一输入变化（包括参数值、代码树、数据版本、环境指纹）都会产生新的
//     digest，从而必然失效；损坏或不匹配的缓存条目按未命中处理。
//   - 写入使用「临时文件 + rename」，跨进程更新使用 fslock；同进程相同 digest
//     的并发未命中通过 in-flight 合并只执行一次；跨进程同 digest 用逐 key
//     文件锁串行化并二次检查缓存。
//   - 缓存目录有条目数上限和字节数上限，超限时按最近访问时间（文件 mtime，
//     命中时更新）做 LRU 淘汰。
//
// 本包只提供缓存/执行语义，不修改部署配置；后续可被 backtest.check/gate/post
// 等 action 直接复用（Action 字段可填 task class 或 action 名称）。
package backtest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
)

const (
	// ActionInputSchemaVersion 参与 digest 计算；变更 schema 即全量失效。
	ActionInputSchemaVersion = "backtest-action-input/v1"
	// ActionCacheEntryVersion 是落盘条目格式版本。
	ActionCacheEntryVersion = "backtest-action-cache-entry/v1"

	// DefaultActionCacheMaxEntries: 0 = unlimited default.
	DefaultActionCacheMaxEntries = 0
	// DefaultActionCacheMaxBytes: 0 = unlimited default.
	DefaultActionCacheMaxBytes int64 = 0

	actionCacheFileExt = ".json"
)

// ActionInput 是一次回测 action 的完整输入。
//
// CodeTree / DataVersion / EnvFingerprint 由调用方提供规范化标识（通常是
// sha256 hex 或版本号）；Params 可以是任意合法 JSON（空值视为 {}）。
type ActionInput struct {
	Action         string          `json:"action"`
	CodeTree       string          `json:"code_tree"`
	Params         json.RawMessage `json:"params"`
	DataVersion    string          `json:"data_version"`
	EnvFingerprint string          `json:"env_fingerprint"`
}

// NormalizedActionInput 是参与 digest 计算的规范化输入。
type NormalizedActionInput struct {
	SchemaVersion  string          `json:"schema_version"`
	Action         string          `json:"action"`
	CodeTree       string          `json:"code_tree"`
	Params         json.RawMessage `json:"params"`
	DataVersion    string          `json:"data_version"`
	EnvFingerprint string          `json:"env_fingerprint"`
}

// ActionCacheEntry 是缓存目录中单个 <digest>.json 的内容。
type ActionCacheEntry struct {
	Version      string                `json:"version"`
	Digest       string                `json:"digest"`
	SourceDigest string                `json:"source_digest"`
	Input        NormalizedActionInput `json:"input"`
	Result       json.RawMessage       `json:"result"`
	CreatedAtMS  int64                 `json:"created_at_ms"`
}

// ActionRunResult 是 Run / Lookup 的返回值。
//
// SourceDigest 始终等于输入 digest，用于标明结果来源的缓存条目。
// CacheHit 表示本次调用没有真实执行 action（命中已有缓存或复用了在途结果）。
// Cached 表示结果当前已驻留在缓存目录中。
type ActionRunResult struct {
	Digest       string          `json:"digest"`
	SourceDigest string          `json:"source_digest"`
	CacheHit     bool            `json:"cache_hit"`
	Cached       bool            `json:"cached"`
	Result       json.RawMessage `json:"result"`
}

// ActionExecutor 在缓存未命中时执行 action；返回值必须是合法 JSON。
type ActionExecutor func(ctx context.Context, in NormalizedActionInput) (json.RawMessage, error)

// ActionCacheOptions 配置缓存目录与容量上限。
type ActionCacheOptions struct {
	Dir        string
	MaxEntries int
	MaxBytes   int64
	Now        func() time.Time
}

// ActionCache 是输入 digest 缓存。可被多个 goroutine 并发使用。
type ActionCache struct {
	dir        string
	maxEntries int
	maxBytes   int64
	now        func() time.Time

	mu       sync.Mutex
	inflight map[string]*actionInflight
}

type actionInflight struct {
	done chan struct{}
	res  *ActionRunResult
	err  error
}

// DefaultActionCacheDir 返回默认缓存目录：
// BRIDGE_BACKTEST_CACHE_DIR > BRIDGE_STATE_DIR/backtest-action-cache >
// ~/.local/state/bridge/backtest-action-cache。
func DefaultActionCacheDir() string {
	if v := strings.TrimSpace(os.Getenv("BRIDGE_BACKTEST_CACHE_DIR")); v != "" {
		return v
	}
	if d := strings.TrimSpace(os.Getenv("BRIDGE_STATE_DIR")); d != "" {
		return filepath.Join(d, "backtest-action-cache")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(os.TempDir(), "bridge-backtest-action-cache")
	}
	return filepath.Join(home, ".local", "state", "bridge", "backtest-action-cache")
}

// NormalizeActionInput 校验并规范化输入；缺失必填字段或参数不是合法 JSON 时报错。
func NormalizeActionInput(in ActionInput) (NormalizedActionInput, error) {
	norm := NormalizedActionInput{
		SchemaVersion:  ActionInputSchemaVersion,
		Action:         strings.TrimSpace(in.Action),
		CodeTree:       strings.TrimSpace(in.CodeTree),
		DataVersion:    strings.TrimSpace(in.DataVersion),
		EnvFingerprint: strings.TrimSpace(in.EnvFingerprint),
	}
	var missing []string
	if norm.Action == "" {
		missing = append(missing, "action")
	}
	if norm.CodeTree == "" {
		missing = append(missing, "code_tree")
	}
	if norm.DataVersion == "" {
		missing = append(missing, "data_version")
	}
	if norm.EnvFingerprint == "" {
		missing = append(missing, "env_fingerprint")
	}
	if len(missing) > 0 {
		return NormalizedActionInput{}, fmt.Errorf("backtest: 输入缺少必填字段: %s", strings.Join(missing, ", "))
	}
	params, err := canonicalJSON(in.Params, true)
	if err != nil {
		return NormalizedActionInput{}, fmt.Errorf("backtest: params 非法: %w", err)
	}
	norm.Params = params
	return norm, nil
}

// DigestActionInput 返回规范化输入的 SHA-256 hex digest 以及规范化输入本身。
func DigestActionInput(in ActionInput) (string, NormalizedActionInput, error) {
	norm, err := NormalizeActionInput(in)
	if err != nil {
		return "", NormalizedActionInput{}, err
	}
	digest, err := digestNormalized(norm)
	if err != nil {
		return "", NormalizedActionInput{}, err
	}
	return digest, norm, nil
}

// Digest 是便捷方法：只返回 digest。
func (in ActionInput) Digest() (string, error) {
	d, _, err := DigestActionInput(in)
	return d, err
}

func digestNormalized(norm NormalizedActionInput) (string, error) {
	// 再规范化一次，保证存盘条目校验与调用方计算使用同一口径。
	params, err := canonicalJSON(norm.Params, true)
	if err != nil {
		return "", fmt.Errorf("backtest: params 非法: %w", err)
	}
	clean := norm
	clean.SchemaVersion = ActionInputSchemaVersion
	clean.Action = strings.TrimSpace(clean.Action)
	clean.CodeTree = strings.TrimSpace(clean.CodeTree)
	clean.DataVersion = strings.TrimSpace(clean.DataVersion)
	clean.EnvFingerprint = strings.TrimSpace(clean.EnvFingerprint)
	clean.Params = params
	b, err := json.Marshal(clean)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func canonicalJSON(raw json.RawMessage, emptyAsObject bool) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		if emptyAsObject {
			return json.RawMessage(`{}`), nil
		}
		return nil, errors.New("JSON 为空")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errors.New("包含多余 JSON 值")
		}
		return nil, fmt.Errorf("尾随内容非法: %w", err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(out), nil
}

// OpenActionCache 打开（并在需要时创建）缓存目录。
func OpenActionCache(opts ActionCacheOptions) (*ActionCache, error) {
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		dir = DefaultActionCacheDir()
	}
	dir = filepath.Clean(dir)
	maxEntries := opts.MaxEntries
	if maxEntries == 0 {
		maxEntries = DefaultActionCacheMaxEntries
	}
	if maxEntries < 0 {
		return nil, fmt.Errorf("backtest: max_entries 不能为负: %d", maxEntries)
	}
	maxBytes := opts.MaxBytes
	if maxBytes == 0 {
		maxBytes = DefaultActionCacheMaxBytes
	}
	if maxBytes < 0 {
		return nil, fmt.Errorf("backtest: max_bytes 不能为负: %d", maxBytes)
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(dir, "locks"), 0o700); err != nil {
		return nil, err
	}
	c := &ActionCache{
		dir:        dir,
		maxEntries: maxEntries,
		maxBytes:   maxBytes,
		now:        now,
		inflight:   make(map[string]*actionInflight),
	}
	// 若打开时目录已超过新上限，立即按 LRU 收敛。
	if err := c.withGlobalLock(func() error { return c.evictLocked("") }); err != nil {
		return nil, err
	}
	return c, nil
}

// Dir 返回缓存目录。
func (c *ActionCache) Dir() string { return c.dir }

// MaxEntries / MaxBytes 返回当前容量配置。
func (c *ActionCache) MaxEntries() int { return c.maxEntries }
func (c *ActionCache) MaxBytes() int64 { return c.maxBytes }

// Lookup 只查缓存，不执行 action。
func (c *ActionCache) Lookup(in ActionInput) (*ActionRunResult, bool, error) {
	norm, err := NormalizeActionInput(in)
	if err != nil {
		return nil, false, err
	}
	digest, err := digestNormalized(norm)
	if err != nil {
		return nil, false, err
	}
	return c.lookupNormalized(digest, norm)
}

func (c *ActionCache) lookupNormalized(digest string, want NormalizedActionInput) (*ActionRunResult, bool, error) {
	e, ok, err := c.readEntry(digest, want)
	if err != nil || !ok {
		return nil, false, err
	}
	now := c.now()
	_ = os.Chtimes(c.entryPath(digest), now, now)
	return &ActionRunResult{
		Digest:       digest,
		SourceDigest: digest,
		CacheHit:     true,
		Cached:       true,
		Result:       cloneRaw(e.Result),
	}, true, nil
}

// Run 以输入 digest 为键执行 action：
//   - 命中：直接复用缓存结果，CacheHit=true，SourceDigest=digest；
//   - 未命中：执行 executor；成功后写缓存再返回，CacheHit=false。
//   - executor 出错或结果不是合法 JSON 时不写缓存。
//   - 单个条目超过 MaxBytes 时不落盘（Cached=false），但仍返回执行结果。
func (c *ActionCache) Run(ctx context.Context, in ActionInput, exec ActionExecutor) (*ActionRunResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if exec == nil {
		return nil, errors.New("backtest: ActionExecutor 不能为空")
	}
	norm, err := NormalizeActionInput(in)
	if err != nil {
		return nil, err
	}
	digest, err := digestNormalized(norm)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	c.mu.Lock()
	if call, ok := c.inflight[digest]; ok {
		c.mu.Unlock()
		select {
		case <-call.done:
			res := cloneRunResult(call.res)
			if call.err == nil && res != nil {
				// 复用了在途执行结果，没有再执行一次 action。
				res.CacheHit = true
			}
			return res, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &actionInflight{done: make(chan struct{})}
	c.inflight[digest] = call
	c.mu.Unlock()

	res, runErr := c.runOnce(ctx, norm, digest, exec)

	c.mu.Lock()
	call.res, call.err = res, runErr
	delete(c.inflight, digest)
	close(call.done)
	c.mu.Unlock()

	return cloneRunResult(res), runErr
}

func (c *ActionCache) runOnce(ctx context.Context, norm NormalizedActionInput, digest string, exec ActionExecutor) (*ActionRunResult, error) {
	if res, ok, err := c.lookupNormalized(digest, norm); err != nil {
		return nil, err
	} else if ok {
		return res, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var out *ActionRunResult
	err := withFileLock(c.keyLockPath(digest), func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		// 拿到逐 key 跨进程锁后二次检查：另一个进程可能已写入。
		if res, ok, err := c.lookupNormalized(digest, norm); err != nil {
			return err
		} else if ok {
			out = res
			return nil
		}
		raw, err := exec(ctx, norm)
		if err != nil {
			return fmt.Errorf("backtest action %q 执行失败: %w", norm.Action, err)
		}
		result, err := canonicalJSON(raw, false)
		if err != nil {
			return fmt.Errorf("backtest action %q 结果不是合法 JSON: %w", norm.Action, err)
		}
		now := c.now()
		e := ActionCacheEntry{
			Version:      ActionCacheEntryVersion,
			Digest:       digest,
			SourceDigest: digest,
			Input:        norm,
			Result:       cloneRaw(result),
			CreatedAtMS:  now.UnixMilli(),
		}
		encoded, err := json.Marshal(e)
		if err != nil {
			return err
		}
		cached := c.maxBytes <= 0 || int64(len(encoded)) <= c.maxBytes
		if cached {
			if err := c.writeEntryLocked(digest, encoded, now); err != nil {
				return err
			}
		}
		out = &ActionRunResult{
			Digest:       digest,
			SourceDigest: digest,
			CacheHit:     false,
			Cached:       cached,
			Result:       cloneRaw(result),
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (c *ActionCache) readEntry(digest string, want NormalizedActionInput) (*ActionCacheEntry, bool, error) {
	path := c.entryPath(digest)
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	var e ActionCacheEntry
	if err := json.Unmarshal(raw, &e); err != nil {
		// 损坏条目按未命中处理，下次执行后覆盖修复。
		return nil, false, nil
	}
	if e.Version != ActionCacheEntryVersion || e.Digest != digest || e.SourceDigest != digest {
		return nil, false, nil
	}
	if !json.Valid(e.Result) {
		return nil, false, nil
	}
	recomputed, err := digestNormalized(e.Input)
	if err != nil || recomputed != digest {
		return nil, false, nil
	}
	if !sameNormalizedInput(e.Input, want) {
		return nil, false, nil
	}
	return &e, true, nil
}

func sameNormalizedInput(a, b NormalizedActionInput) bool {
	return a.SchemaVersion == b.SchemaVersion &&
		a.Action == b.Action &&
		a.CodeTree == b.CodeTree &&
		a.DataVersion == b.DataVersion &&
		a.EnvFingerprint == b.EnvFingerprint &&
		bytes.Equal(a.Params, b.Params)
}

func (c *ActionCache) writeEntryLocked(digest string, encoded []byte, now time.Time) error {
	return c.withGlobalLock(func() error {
		tmp, err := os.CreateTemp(c.dir, ".tmp-"+digest+"-*")
		if err != nil {
			return err
		}
		tmpName := tmp.Name()
		cleanup := func() {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
		if _, err := tmp.Write(encoded); err != nil {
			cleanup()
			return err
		}
		if err := tmp.Sync(); err != nil {
			cleanup()
			return err
		}
		if err := tmp.Close(); err != nil {
			_ = os.Remove(tmpName)
			return err
		}
		if err := os.Chtimes(tmpName, now, now); err != nil {
			_ = os.Remove(tmpName)
			return err
		}
		path := c.entryPath(digest)
		if err := os.Rename(tmpName, path); err != nil {
			_ = os.Remove(tmpName)
			return err
		}
		if d, err := os.Open(c.dir); err == nil {
			_ = d.Sync()
			_ = d.Close()
		}
		return c.evictLocked(path)
	})
}

type evictCandidate struct {
	path string
	size int64
	mod  time.Time
}

// evictLocked 在全局锁内按 LRU（mtime 最旧优先）淘汰，直到条目数和字节数
// 都不超过上限。keep 是刚写入的条目，本次淘汰不删除它。
func (c *ActionCache) evictLocked(keep string) error {
	des, err := os.ReadDir(c.dir)
	if err != nil {
		return err
	}
	var cands []evictCandidate
	var totalBytes int64
	for _, de := range des {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if strings.HasPrefix(name, ".tmp-") {
			// 写条目时持有全局锁；能在这里看到的临时文件都是崩溃遗留，
			// 不参与容量计数，直接清理以免绕过大小上限。
			_ = os.Remove(filepath.Join(c.dir, name))
			continue
		}
		if !isDigestFilename(name) {
			continue
		}
		path := filepath.Join(c.dir, name)
		info, err := de.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		cands = append(cands, evictCandidate{path: path, size: info.Size(), mod: info.ModTime()})
		totalBytes += info.Size()
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].mod.Equal(cands[j].mod) {
			if cands[i].path == keep {
				return false
			}
			if cands[j].path == keep {
				return true
			}
			return cands[i].path < cands[j].path
		}
		return cands[i].mod.Before(cands[j].mod)
	})
	count := len(cands)
	for _, cand := range cands {
		entriesOK := c.maxEntries <= 0 || count <= c.maxEntries
		bytesOK := c.maxBytes <= 0 || totalBytes <= c.maxBytes
		if entriesOK && bytesOK {
			break
		}
		if cand.path == keep {
			continue
		}
		if err := os.Remove(cand.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		count--
		totalBytes -= cand.size
	}
	return nil
}

func isDigestFilename(name string) bool {
	if !strings.HasSuffix(name, actionCacheFileExt) {
		return false
	}
	base := strings.TrimSuffix(name, actionCacheFileExt)
	if len(base) != sha256.Size*2 {
		return false
	}
	for _, r := range base {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

func (c *ActionCache) entryPath(digest string) string {
	return filepath.Join(c.dir, digest+actionCacheFileExt)
}

func (c *ActionCache) lockPath() string {
	return filepath.Join(c.dir, ".cache.lock")
}

func (c *ActionCache) keyLockPath(digest string) string {
	// 按 digest 前两位分片（最多 256 个锁文件），避免每个 digest 永久留下
	// 一个 lock 文件导致 inode 无界增长；同 digest 必然落在同一分片。
	return filepath.Join(c.dir, "locks", digest[:2]+".lock")
}

func (c *ActionCache) withGlobalLock(fn func() error) error {
	return withFileLock(c.lockPath(), fn)
}

func withFileLock(path string, fn func() error) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := fslock.Lock(f, true); err != nil {
		return err
	}
	defer func() { _ = fslock.Unlock(f) }()
	return fn()
}

func cloneRaw(raw json.RawMessage) json.RawMessage {
	if raw == nil {
		return nil
	}
	return append(json.RawMessage(nil), raw...)
}

func cloneRunResult(res *ActionRunResult) *ActionRunResult {
	if res == nil {
		return nil
	}
	cp := *res
	cp.Result = cloneRaw(res.Result)
	return &cp
}
