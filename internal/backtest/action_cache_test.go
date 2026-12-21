package backtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock() *testClock {
	return &testClock{now: time.Unix(1700000000, 0)}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func baseInput() ActionInput {
	return ActionInput{
		Action:         "backtest.check",
		CodeTree:       "tree-aaaa",
		Params:         json.RawMessage(`{"b":2,"a":1}`),
		DataVersion:    "data-v1",
		EnvFingerprint: "env-v1",
	}
}

func okExecutor(counter *int64) ActionExecutor {
	return func(ctx context.Context, in NormalizedActionInput) (json.RawMessage, error) {
		if counter != nil {
			atomic.AddInt64(counter, 1)
		}
		return json.RawMessage(fmt.Sprintf(`{"action":%q,"ok":true}`, in.Action)), nil
	}
}

func entryFiles(t *testing.T, dir string) []string {
	t.Helper()
	des, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, de := range des {
		if !de.IsDir() && strings.HasSuffix(de.Name(), actionCacheFileExt) {
			out = append(out, de.Name())
		}
	}
	return out
}

func TestActionInputDigestCanonicalAndRequiredFields(t *testing.T) {
	a := baseInput()
	b := baseInput()
	b.Params = json.RawMessage(" { \"a\" : 1, \"b\" : 2 } ")
	da, err := a.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if len(da) != 64 {
		t.Fatalf("digest length = %d, want 64 hex chars", len(da))
	}
	db, err := b.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if da != db {
		t.Fatalf("参数 key 顺序/空白不应改变 digest: %s != %s", da, db)
	}
	_, norm, err := DigestActionInput(a)
	if err != nil {
		t.Fatal(err)
	}
	if string(norm.Params) != `{"a":1,"b":2}` {
		t.Fatalf("规范化 params = %s", norm.Params)
	}

	// 空参数按 {} 处理且稳定。
	empty1 := baseInput()
	empty1.Params = nil
	empty2 := baseInput()
	empty2.Params = json.RawMessage("  ")
	d1, err := empty1.Digest()
	if err != nil {
		t.Fatal(err)
	}
	d2, err := empty2.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if d1 != d2 {
		t.Fatalf("空参数与空白参数 digest 不一致")
	}

	// 缺失必填字段必须 fail-closed。
	cases := []struct {
		name string
		mod  func(*ActionInput)
	}{
		{"action", func(in *ActionInput) { in.Action = " " }},
		{"code_tree", func(in *ActionInput) { in.CodeTree = "" }},
		{"data_version", func(in *ActionInput) { in.DataVersion = "" }},
		{"env_fingerprint", func(in *ActionInput) { in.EnvFingerprint = "" }},
	}
	for _, tc := range cases {
		in := baseInput()
		tc.mod(&in)
		if _, _, err := DigestActionInput(in); err == nil {
			t.Fatalf("%s 缺失时应报错", tc.name)
		}
	}

	bad := baseInput()
	bad.Params = json.RawMessage(`{"a":`)
	if _, _, err := DigestActionInput(bad); err == nil {
		t.Fatal("非法 params JSON 应报错")
	}
}

func TestActionCacheHitReusesResultAndAnnotatesSourceDigest(t *testing.T) {
	dir := t.TempDir()
	clock := newTestClock()
	c, err := OpenActionCache(ActionCacheOptions{Dir: dir, Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	var calls int64
	in := baseInput()
	first, err := c.Run(context.Background(), in, okExecutor(&calls))
	if err != nil {
		t.Fatal(err)
	}
	if first.CacheHit {
		t.Fatalf("首次调用不应命中缓存: %+v", first)
	}
	if !first.Cached {
		t.Fatalf("首次调用结果应已写入缓存")
	}
	if first.Digest == "" || first.SourceDigest != first.Digest {
		t.Fatalf("来源 digest 标注错误: %+v", first)
	}
	if atomic.LoadInt64(&calls) != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	if len(entryFiles(t, dir)) != 1 {
		t.Fatalf("缓存条目数 = %d, want 1", len(entryFiles(t, dir)))
	}

	// 等价参数（key 顺序/空白不同）应命中同一条目并复用结果。
	same := in
	same.Params = json.RawMessage(`{ "a": 1, "b": 2 }`)
	clock.Advance(time.Minute)
	second, err := c.Run(context.Background(), same, okExecutor(&calls))
	if err != nil {
		t.Fatal(err)
	}
	if !second.CacheHit {
		t.Fatalf("第二次调用应命中缓存: %+v", second)
	}
	if !second.Cached {
		t.Fatalf("命中结果 Cached 应为 true")
	}
	if second.SourceDigest != first.Digest || second.Digest != first.Digest {
		t.Fatalf("命中来源 digest 不匹配: first=%s second=%+v", first.Digest, second)
	}
	if string(second.Result) != string(first.Result) {
		t.Fatalf("命中结果不一致: %s != %s", second.Result, first.Result)
	}
	if atomic.LoadInt64(&calls) != 1 {
		t.Fatalf("命中后不应再次执行，calls = %d", calls)
	}

	// Lookup 也应命中并带来源 digest。
	got, ok, err := c.Lookup(in)
	if err != nil || !ok {
		t.Fatalf("Lookup: ok=%v err=%v", ok, err)
	}
	if !got.CacheHit || got.SourceDigest != first.Digest {
		t.Fatalf("Lookup 结果 = %+v", got)
	}

	// 落盘条目自身包含 digest/source_digest/input/result。
	raw, err := os.ReadFile(filepath.Join(dir, first.Digest+actionCacheFileExt))
	if err != nil {
		t.Fatal(err)
	}
	var entry ActionCacheEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		t.Fatal(err)
	}
	if entry.Digest != first.Digest || entry.SourceDigest != first.Digest {
		t.Fatalf("落盘条目 digest 标注错误: %+v", entry)
	}
	if entry.Input.Action != in.Action || entry.Input.CodeTree != in.CodeTree ||
		entry.Input.DataVersion != in.DataVersion || entry.Input.EnvFingerprint != in.EnvFingerprint {
		t.Fatalf("落盘条目 input 不一致: %+v", entry.Input)
	}
}

func TestActionCacheInvalidationMatrix(t *testing.T) {
	dir := t.TempDir()
	clock := newTestClock()
	c, err := OpenActionCache(ActionCacheOptions{Dir: dir, Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	var calls int64
	base := baseInput()
	baseRes, err := c.Run(context.Background(), base, okExecutor(&calls))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{baseRes.Digest: "base"}

	mutations := []struct {
		name string
		mod  func(*ActionInput)
	}{
		{"action 变化", func(in *ActionInput) { in.Action = "backtest.gate" }},
		{"代码树变化", func(in *ActionInput) { in.CodeTree = "tree-bbbb" }},
		{"参数值变化", func(in *ActionInput) { in.Params = json.RawMessage(`{"a":1,"b":3}`) }},
		{"新增参数", func(in *ActionInput) { in.Params = json.RawMessage(`{"a":1,"b":2,"c":0}`) }},
		{"数据版本变化", func(in *ActionInput) { in.DataVersion = "data-v2" }},
		{"环境指纹变化", func(in *ActionInput) { in.EnvFingerprint = "env-v2" }},
	}
	for i, m := range mutations {
		in := baseInput()
		m.mod(&in)
		clock.Advance(time.Duration(i+1) * time.Second)
		res, err := c.Run(context.Background(), in, okExecutor(&calls))
		if err != nil {
			t.Fatalf("%s: %v", m.name, err)
		}
		if res.CacheHit {
			t.Fatalf("%s 后仍命中旧缓存: %+v", m.name, res)
		}
		if res.Digest == baseRes.Digest {
			t.Fatalf("%s 后 digest 未变化: %s", m.name, res.Digest)
		}
		if prev, dup := seen[res.Digest]; dup {
			t.Fatalf("%s 与 %s digest 碰撞: %s", m.name, prev, res.Digest)
		}
		seen[res.Digest] = m.name
	}
	if got, want := atomic.LoadInt64(&calls), int64(1+len(mutations)); got != want {
		t.Fatalf("calls = %d, want %d（每次输入变化都必须失效重跑）", got, want)
	}

	// 原始输入仍能命中旧条目（没有被误删）。
	clock.Advance(time.Minute)
	hit, err := c.Run(context.Background(), base, okExecutor(&calls))
	if err != nil {
		t.Fatal(err)
	}
	if !hit.CacheHit || hit.Digest != baseRes.Digest {
		t.Fatalf("原始输入应仍命中: %+v", hit)
	}
	if atomic.LoadInt64(&calls) != int64(1+len(mutations)) {
		t.Fatalf("原始输入命中不应再执行")
	}
}

func TestActionCacheCorruptOrTamperedEntryIsMiss(t *testing.T) {
	dir := t.TempDir()
	clock := newTestClock()
	c, err := OpenActionCache(ActionCacheOptions{Dir: dir, Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	var calls int64
	in := baseInput()
	first, err := c.Run(context.Background(), in, okExecutor(&calls))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, first.Digest+actionCacheFileExt)

	// 条目损坏 -> 未命中，重新执行并修复。
	if err := os.WriteFile(path, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	second, err := c.Run(context.Background(), in, okExecutor(&calls))
	if err != nil {
		t.Fatal(err)
	}
	if second.CacheHit {
		t.Fatalf("损坏条目不应命中")
	}
	if atomic.LoadInt64(&calls) != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
	if _, ok, err := c.Lookup(in); err != nil || !ok {
		t.Fatalf("修复后应可命中: ok=%v err=%v", ok, err)
	}

	// 条目 input 与 digest 不匹配（篡改）-> 未命中，重新执行。
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var entry ActionCacheEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		t.Fatal(err)
	}
	entry.Input.DataVersion = "data-tampered"
	tampered, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	third, err := c.Run(context.Background(), in, okExecutor(&calls))
	if err != nil {
		t.Fatal(err)
	}
	if third.CacheHit {
		t.Fatalf("篡改条目不应命中")
	}
	if atomic.LoadInt64(&calls) != 3 {
		t.Fatalf("calls = %d, want 3", calls)
	}
}

func TestActionCacheExecutorErrorOrInvalidResultNotCached(t *testing.T) {
	dir := t.TempDir()
	c, err := OpenActionCache(ActionCacheOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	in := baseInput()
	wantErr := errors.New("boom")
	_, err = c.Run(context.Background(), in, func(context.Context, NormalizedActionInput) (json.RawMessage, error) {
		return nil, wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want wrap %v", err, wantErr)
	}
	if files := entryFiles(t, dir); len(files) != 0 {
		t.Fatalf("执行失败不应写缓存，got %v", files)
	}
	_, err = c.Run(context.Background(), in, func(context.Context, NormalizedActionInput) (json.RawMessage, error) {
		return json.RawMessage(`{bad`), nil
	})
	if err == nil {
		t.Fatal("非法 JSON 结果应报错")
	}
	if files := entryFiles(t, dir); len(files) != 0 {
		t.Fatalf("非法结果不应写缓存，got %v", files)
	}

	calls := int64(0)
	res, err := c.Run(context.Background(), in, okExecutor(&calls))
	if err != nil {
		t.Fatal(err)
	}
	if res.CacheHit || !res.Cached {
		t.Fatalf("失败后成功执行应正常落盘: %+v", res)
	}
}

func TestActionCacheConcurrentSameKeyExecutesOnce(t *testing.T) {
	dir := t.TempDir()
	c, err := OpenActionCache(ActionCacheOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	in := baseInput()
	var calls int64
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	exec := func(ctx context.Context, norm NormalizedActionInput) (json.RawMessage, error) {
		atomic.AddInt64(&calls, 1)
		once.Do(func() { close(started) })
		<-release
		return json.RawMessage(`{"ok":true}`), nil
	}

	const n = 16
	results := make([]*ActionRunResult, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = c.Run(context.Background(), in, exec)
		}(i)
	}
	<-started
	// 给其他 goroutine 一点时间加入 in-flight 等待。
	time.Sleep(30 * time.Millisecond)
	close(release)
	wg.Wait()

	if got := atomic.LoadInt64(&calls); got != 1 {
		t.Fatalf("并发相同 digest 执行次数 = %d, want 1", got)
	}
	misses := 0
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("goroutine %d: %v", i, errs[i])
		}
		if results[i] == nil || results[i].Digest == "" || results[i].SourceDigest != results[i].Digest {
			t.Fatalf("goroutine %d 结果缺少来源 digest: %+v", i, results[i])
		}
		if !results[i].CacheHit {
			misses++
		}
	}
	if misses != 1 {
		t.Fatalf("未命中执行者数量 = %d, want 1", misses)
	}
	if len(entryFiles(t, dir)) != 1 {
		t.Fatalf("缓存条目数 = %d, want 1", len(entryFiles(t, dir)))
	}
}

func TestActionCacheConcurrentDifferentKeysAndTwoInstances(t *testing.T) {
	dir := t.TempDir()
	c1, err := OpenActionCache(ActionCacheOptions{Dir: dir, MaxEntries: 100, MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	c2, err := OpenActionCache(ActionCacheOptions{Dir: dir, MaxEntries: 100, MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	// 两个 Cache 实例模拟跨进程并发写不同 key。
	const n = 12
	var calls int64
	var wg sync.WaitGroup
	errCh := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			in := baseInput()
			in.DataVersion = fmt.Sprintf("data-%02d", i)
			c := c1
			if i%2 == 1 {
				c = c2
			}
			res, err := c.Run(context.Background(), in, okExecutor(&calls))
			if err != nil {
				errCh <- err
				return
			}
			if res.Digest == "" || res.SourceDigest != res.Digest {
				errCh <- fmt.Errorf("结果缺少来源 digest: %+v", res)
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if got := atomic.LoadInt64(&calls); got != n {
		t.Fatalf("calls = %d, want %d", got, n)
	}
	files := entryFiles(t, dir)
	if len(files) != n {
		t.Fatalf("缓存条目数 = %d, want %d", len(files), n)
	}
	for _, name := range files {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		var e ActionCacheEntry
		if err := json.Unmarshal(raw, &e); err != nil {
			t.Fatalf("并发写产生损坏条目 %s: %v", name, err)
		}
		if e.Digest+actionCacheFileExt != name || e.SourceDigest != e.Digest {
			t.Fatalf("条目元数据不一致 %s: %+v", name, e)
		}
	}

	// 跨实例同 key 并发：逐 key 文件锁保证只有一个真正执行。
	sameDir := t.TempDir()
	a, err := OpenActionCache(ActionCacheOptions{Dir: sameDir})
	if err != nil {
		t.Fatal(err)
	}
	b, err := OpenActionCache(ActionCacheOptions{Dir: sameDir})
	if err != nil {
		t.Fatal(err)
	}
	var sameCalls int64
	start := make(chan struct{})
	var wg2 sync.WaitGroup
	errCh2 := make(chan error, 2)
	for _, cache := range []*ActionCache{a, b} {
		wg2.Add(1)
		go func(cache *ActionCache) {
			defer wg2.Done()
			<-start
			_, err := cache.Run(context.Background(), baseInput(), okExecutor(&sameCalls))
			if err != nil {
				errCh2 <- err
			}
		}(cache)
	}
	close(start)
	wg2.Wait()
	close(errCh2)
	for err := range errCh2 {
		t.Fatal(err)
	}
	if got := atomic.LoadInt64(&sameCalls); got != 1 {
		t.Fatalf("跨实例同 key 执行次数 = %d, want 1", got)
	}
}

func TestActionCacheEvictionLRUByCount(t *testing.T) {
	dir := t.TempDir()
	clock := newTestClock()
	c, err := OpenActionCache(ActionCacheOptions{Dir: dir, MaxEntries: 2, MaxBytes: 1 << 20, Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	var calls int64
	run := func(tag string) string {
		t.Helper()
		in := baseInput()
		in.DataVersion = tag
		res, err := c.Run(context.Background(), in, okExecutor(&calls))
		if err != nil {
			t.Fatal(err)
		}
		return res.Digest
	}

	clock.Advance(time.Second)
	a := run("A")
	clock.Advance(time.Second)
	b := run("B")
	if files := entryFiles(t, dir); len(files) != 2 {
		t.Fatalf("条目数 = %d, want 2", len(files))
	}

	// 命中 A，刷新 A 的访问时间（mtime），使 B 成为最旧。
	clock.Advance(time.Second)
	inA := baseInput()
	inA.DataVersion = "A"
	if res, err := c.Run(context.Background(), inA, okExecutor(&calls)); err != nil || !res.CacheHit {
		t.Fatalf("A 应命中: res=%+v err=%v", res, err)
	}

	// 写入 C 超条目上限，应淘汰最旧的 B，保留 A 和 C。
	clock.Advance(time.Second)
	d := run("C")
	if _, err := os.Stat(filepath.Join(dir, a+actionCacheFileExt)); err != nil {
		t.Fatalf("A 应保留: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, b+actionCacheFileExt)); !os.IsNotExist(err) {
		t.Fatalf("B 应被淘汰, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, d+actionCacheFileExt)); err != nil {
		t.Fatalf("C 应保留: %v", err)
	}
	if files := entryFiles(t, dir); len(files) != 2 {
		t.Fatalf("淘汰后条目数 = %d, want 2", len(files))
	}
}

func TestActionCacheEvictionByBytesAndOversizeNotCached(t *testing.T) {
	// 先测一个条目的大小，再据此设置字节上限。
	probeDir := t.TempDir()
	probe, err := OpenActionCache(ActionCacheOptions{Dir: probeDir, MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	inProbe := baseInput()
	inProbe.DataVersion = "data-01"
	res, err := probe.Run(context.Background(), inProbe, func(context.Context, NormalizedActionInput) (json.RawMessage, error) {
		return json.RawMessage(`{"payload":"` + strings.Repeat("x", 300) + `"}`), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(probeDir, res.Digest+actionCacheFileExt))
	if err != nil {
		t.Fatal(err)
	}
	entrySize := info.Size()

	dir := t.TempDir()
	clock := newTestClock()
	// 上限允许 2 条、不允许 3 条。
	maxBytes := entrySize*2 + entrySize/2
	c, err := OpenActionCache(ActionCacheOptions{Dir: dir, MaxEntries: 100, MaxBytes: maxBytes, Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(context.Context, NormalizedActionInput) (json.RawMessage, error) {
		return json.RawMessage(`{"payload":"` + strings.Repeat("x", 300) + `"}`), nil
	}
	digests := make([]string, 3)
	for i := 0; i < 3; i++ {
		clock.Advance(time.Second)
		in := baseInput()
		in.DataVersion = fmt.Sprintf("data-%02d", i+1)
		r, err := c.Run(context.Background(), in, exec)
		if err != nil {
			t.Fatal(err)
		}
		if !r.Cached {
			t.Fatalf("第 %d 条应可缓存", i+1)
		}
		digests[i] = r.Digest
	}
	if _, err := os.Stat(filepath.Join(dir, digests[0]+actionCacheFileExt)); !os.IsNotExist(err) {
		t.Fatalf("字节淘汰应删除最旧条目, err=%v", err)
	}
	for _, d := range digests[1:] {
		if _, err := os.Stat(filepath.Join(dir, d+actionCacheFileExt)); err != nil {
			t.Fatalf("条目 %s 应保留: %v", d, err)
		}
	}
	var total int64
	files := entryFiles(t, dir)
	for _, name := range files {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		total += fi.Size()
	}
	if len(files) != 2 || total > maxBytes {
		t.Fatalf("容量超限: files=%d total=%d max=%d", len(files), total, maxBytes)
	}

	// 单条目大于总上限：仍返回结果，但不落盘。
	smallDir := t.TempDir()
	small, err := OpenActionCache(ActionCacheOptions{Dir: smallDir, MaxBytes: 64})
	if err != nil {
		t.Fatal(err)
	}
	oversize, err := small.Run(context.Background(), baseInput(), exec)
	if err != nil {
		t.Fatal(err)
	}
	if oversize.Cached {
		t.Fatalf("超大条目不应落盘")
	}
	if files := entryFiles(t, smallDir); len(files) != 0 {
		t.Fatalf("超大条目写入后目录应为空: %v", files)
	}
}

func TestActionCacheOpenShrinksExistingDir(t *testing.T) {
	dir := t.TempDir()
	clock := newTestClock()
	c, err := OpenActionCache(ActionCacheOptions{Dir: dir, MaxEntries: 10, Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		clock.Advance(time.Second)
		in := baseInput()
		in.DataVersion = fmt.Sprintf("old-%d", i)
		if _, err := c.Run(context.Background(), in, okExecutor(nil)); err != nil {
			t.Fatal(err)
		}
	}
	if len(entryFiles(t, dir)) != 4 {
		t.Fatalf("准备数据失败")
	}
	orphan := filepath.Join(dir, ".tmp-orphan-crash")
	if err := os.WriteFile(orphan, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	c2, err := OpenActionCache(ActionCacheOptions{Dir: dir, MaxEntries: 2, Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	if c2.MaxEntries() != 2 {
		t.Fatalf("MaxEntries = %d", c2.MaxEntries())
	}
	if files := entryFiles(t, dir); len(files) != 2 {
		t.Fatalf("重新打开后应收缩到 2 条，got %d", len(files))
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("崩溃遗留临时文件应被清理, stat err=%v", err)
	}
}
