package main

// Executor heartbeat telemetry (phase 1 shadow): one long-lived stream per
// executor, one writer process per bridge.db. The consumer records state but
// never switches routing reads or stops production dispatch.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/execbeat"
	"github.com/stickland1101/bridge/internal/execmodel"
	"github.com/stickland1101/bridge/internal/fslock"
)

type heartbeatIngestOptions struct {
	dbPath     string
	executors  []string
	names      []string
	token      string
	cfg        execmodel.Config
	frameLimit int
	duration   time.Duration
	logf       func(string, ...any)
}

func executorToken(envName, file string) string {
	if file != "" {
		if raw, err := os.ReadFile(file); err == nil {
			return strings.TrimSpace(string(raw))
		}
	}
	if envName != "" {
		return strings.TrimSpace(os.Getenv(envName))
	}
	return ""
}

func splitCSV(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// runExecutorHeartbeat 消费 1..N 条执行端遥测长连并写入状态表。
// 返回进程退出码：0=正常停止，1=有执行端没达到帧数/写锁冲突。
func runExecutorHeartbeat(opts heartbeatIngestOptions) int {
	logf := opts.logf
	if logf == nil {
		logf = func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) }
	}
	if len(opts.executors) == 0 {
		logf("executor-heartbeat: -executors required")
		return 2
	}
	if opts.token == "" {
		logf("executor-heartbeat: executor token required (-token-env/-token-file)")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if opts.duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opts.duration)
		defer cancel()
	}

	sink := execbeat.Sink(execbeat.NoopSink{})
	var store *bridgedb.Store
	var lock *os.File
	if strings.TrimSpace(opts.dbPath) == "" {
		logf("executor-heartbeat: no bridge.db configured; running without persistence (state is empty on restart)")
	} else {
		var err error
		store, err = bridgedb.Open(ctx, bridgedb.Options{Path: opts.dbPath, Version: Version})
		if err != nil {
			// 缺 DB/不可写不是遥测的致命错误：继续收帧但只留内存状态。
			logf("executor-heartbeat: bridge.db unavailable (%v); continuing without persistence", err)
			store = nil
		} else {
			defer store.Close()
			lockPath := opts.dbPath + ".heartbeat.lock"
			lock, err = os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				logf("executor-heartbeat: open writer lock %s: %v", lockPath, err)
				return 1
			}
			defer lock.Close()
			ok, err := fslock.TryLock(lock, true)
			if err != nil || !ok {
				// 单写者：第二个 ingest 进程绝不能同时写状态表。
				logf("executor-heartbeat: another writer holds %s (err=%v)", lockPath, err)
				return 1
			}
			defer fslock.Unlock(lock)
			sink = store
		}
	}

	var (
		wg      sync.WaitGroup
		counts  = make([]int64, len(opts.executors))
		hardErr int32
	)
	for i, rawURL := range opts.executors {
		name := ""
		if i < len(opts.names) {
			name = opts.names[i]
		}
		wg.Add(1)
		go func(i int, rawURL, name string) {
			defer wg.Done()
			childCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			cs := &countingSink{Sink: sink, limit: int64(opts.frameLimit), cancel: cancel, n: &counts[i]}
			backoff := time.Second
			for {
				start := time.Now()
				err := execbeat.New(execbeat.Options{
					URL: rawURL, Token: opts.token, Name: name,
					Config: opts.cfg,
					Logf:   func(f string, a ...any) { logf("executor-heartbeat[%s]: "+f, append([]any{rawURL}, a...)...) },
				}).Run(childCtx, cs)
				if childCtx.Err() != nil {
					return
				}
				if time.Since(start) >= time.Minute {
					backoff = time.Second
				}
				logf("executor-heartbeat[%s]: %v; reconnecting in %s", rawURL, err, backoff)
				timer := time.NewTimer(backoff)
				select {
				case <-childCtx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
				if backoff < 30*time.Second {
					backoff *= 2
					if backoff > 30*time.Second {
						backoff = 30 * time.Second
					}
				}
			}
		}(i, rawURL, name)
	}
	wg.Wait()
	if opts.frameLimit > 0 {
		for i, n := range counts {
			if atomic.LoadInt64(&n) < int64(opts.frameLimit) {
				logf("executor-heartbeat[%s]: only %d/%d frames before stop", opts.executors[i], atomic.LoadInt64(&n), opts.frameLimit)
				atomic.StoreInt32(&hardErr, 1)
			}
		}
	}
	if atomic.LoadInt32(&hardErr) != 0 {
		return 1
	}
	return 0
}

// countingSink 在收到 frameLimit 帧后取消该执行端的上下文（smoke/一次性
// 采集用），不影响其他执行端。
type countingSink struct {
	execbeat.Sink
	limit  int64
	cancel context.CancelFunc
	n      *int64
	once   sync.Once
}

func (c *countingSink) UpsertExecutorHeartbeat(ctx context.Context, rec bridgedb.ExecutorHeartbeatRecord) error {
	err := c.Sink.UpsertExecutorHeartbeat(ctx, rec)
	if err == nil && c.limit > 0 && atomic.AddInt64(c.n, 1) >= c.limit {
		c.once.Do(c.cancel)
	}
	return err
}

// listExecutorHeartbeats 打印状态表。文件不存在时是空态而不是错误。
func listExecutorHeartbeats(dbPath string, jsonOut bool) int {
	empty := func() int {
		if jsonOut {
			fmt.Println("[]")
		} else {
			fmt.Printf("no executor heartbeat rows (db missing: %s)\n", dbPath)
		}
		return 0
	}
	if strings.TrimSpace(dbPath) == "" {
		return empty()
	}
	if _, err := os.Stat(dbPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return empty()
		}
		fmt.Fprintf(os.Stderr, "executor-heartbeat-list: stat %s: %v\n", dbPath, err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, ReadOnly: true, NoRegister: true})
	if err != nil {
		fmt.Fprintf(os.Stderr, "executor-heartbeat-list: open %s: %v\n", dbPath, err)
		return 1
	}
	defer s.Close()
	rows, err := s.ListExecutorHeartbeats(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "executor-heartbeat-list: %v\n", err)
		return 1
	}
	if jsonOut {
		if rows == nil {
			rows = []bridgedb.ExecutorHeartbeatRecord{}
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rows); err != nil {
			fmt.Fprintf(os.Stderr, "executor-heartbeat-list: encode: %v\n", err)
			return 1
		}
		return 0
	}
	if len(rows) == 0 {
		fmt.Println("no executor heartbeat rows")
		return 0
	}
	nowMS := time.Now().UnixMilli()
	for _, r := range rows {
		d := r.Descriptor
		age := "-"
		if r.LastFrameAtMS > 0 {
			age = (time.Duration(nowMS-r.LastFrameAtMS) * time.Millisecond).Truncate(time.Second).String()
		}
		lease := "-"
		if !d.Lease.Empty() {
			lease = fmt.Sprintf("%s/%s", d.Lease.Kind, d.Lease.ID)
			if d.Lease.ExpiresAtMS > 0 {
				lease += fmt.Sprintf("(expires %s)", time.UnixMilli(d.Lease.ExpiresAtMS).Format(time.RFC3339))
			}
		}
		fmt.Printf("%-24s %-8s %-16s src=%-9s lease=%-24s cores=%s mem=%s/%s load=%s sessions=%s last_frame_age=%s updated=%s\n",
			d.Name, r.State, r.Reason, d.Source, lease,
			fmtPtrInt(d.CPUCores), fmtPtrInt64(d.MemAvailMB), fmtPtrInt64(d.MemTotalMB),
			fmtPtrFloat(d.Load1), fmtPtrInt64(d.Sessions), age,
			time.UnixMilli(r.UpdatedAtMS).Format(time.RFC3339))
	}
	return 0
}

func fmtPtrInt(v *int) string {
	if v == nil {
		return "-"
	}
	return fmt.Sprint(*v)
}

func fmtPtrInt64(v *int64) string {
	if v == nil {
		return "-"
	}
	return fmt.Sprint(*v)
}

func fmtPtrFloat(v *float64) string {
	if v == nil {
		return "-"
	}
	return fmt.Sprintf("%.2f", *v)
}
