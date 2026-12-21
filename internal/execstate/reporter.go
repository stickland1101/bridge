package execstate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
)

// Reporter 是 relay 侧的写入端：异常断开时 MarkDead（事件 + 死亡标记），
// 重新注册成功时 ClearDead。relay 每个进程一个（多个 group 共用），
// 内部用 flock 与其它写入者（宿主上的运维脚本）串行化。
type Reporter struct {
	EventsPath string // 权威事件流
	MirrorPath string // 镜像事件流（可为空：关闭镜像）
	DeadPath   string // 死亡标记文件

	MaxBytes  int64 // 事件流超过它轮转；<=0 取 DefaultMaxBytes
	KeepLines int   // 轮转后保留行数；<=0 取 DefaultKeep

	Logf func(format string, args ...any)
}

// Options 是 NewReporter 的参数；空字段取默认值。
type Options struct {
	EventsPath string
	MirrorPath string
	DeadPath   string
	MaxBytes   int64
	KeepLines  int
	Logf       func(format string, args ...any)
}

// NewReporter 用默认路径构造写入端。
func NewReporter(opt Options) *Reporter {
	r := &Reporter{
		EventsPath: opt.EventsPath,
		MirrorPath: opt.MirrorPath,
		DeadPath:   opt.DeadPath,
		MaxBytes:   opt.MaxBytes,
		KeepLines:  opt.KeepLines,
		Logf:       opt.Logf,
	}
	if r.EventsPath == "" {
		r.EventsPath = DefaultEventsPath()
	}
	if r.DeadPath == "" {
		r.DeadPath = DefaultDeadPath()
	}
	if r.MaxBytes <= 0 {
		r.MaxBytes = DefaultMaxBytes
	}
	if r.KeepLines <= 0 {
		r.KeepLines = DefaultKeep
	}
	if r.Logf == nil {
		r.Logf = func(string, ...any) {}
	}
	return r
}

// MarkDead 记一次异常死亡：追加一行事件，并把该执行端写进死亡标记文件。
//
// 顺序：先事件后标记。事件是 append-only 的不可变历史（消费者可据此做
// 告警/短路），标记是当前状态（消费者可据此停绑）。标记写失败时事件仍在，
// 消费者最坏退回探活；反过来则会“有标记没事件”，排障时看不出发生过什么。
func (r *Reporter) MarkDead(name string, at time.Time, reason string, uptime time.Duration) error {
	if r == nil || name == "" {
		return nil
	}
	if at.IsZero() {
		at = time.Now()
	}
	if uptime < 0 {
		uptime = 0
	}
	ev := Event{
		Name:       name,
		DeadAt:     at.UTC().Format(time.RFC3339),
		DeadAtUnix: at.Unix(),
		Reason:     reason,
		UptimeS:    int64(uptime / time.Second),
	}
	line, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	if err := appendLine(r.EventsPath, line, r.MaxBytes, r.KeepLines); err != nil {
		return fmt.Errorf("写事件文件 %s: %w", r.EventsPath, err)
	}
	if r.MirrorPath != "" && !sameFile(r.EventsPath, r.MirrorPath) {
		// 镜像尽力而为：relay 容器里 config 目录是 ro，写不进去是预期情况，
		// 只记一次日志（不阻塞、不回滚权威写入）。
		if err := appendLine(r.MirrorPath, line, r.MaxBytes, r.KeepLines); err != nil {
			r.Logf("DEATH-SIGNAL mirror %s 不可写（忽略，权威路径 %s 已写）：%v",
				r.MirrorPath, r.EventsPath, err)
		}
	}
	if err := r.updateDead(name, ev); err != nil {
		return fmt.Errorf("写死亡标记 %s: %w", r.DeadPath, err)
	}
	return nil
}

// ClearDead 清除死亡标记（执行端重新注册成功时调用）。返回之前是否存在标记，
// 便于调用方只在状态真的翻转时打日志。
func (r *Reporter) ClearDead(name string) (bool, error) {
	if r == nil || name == "" || r.DeadPath == "" {
		return false, nil
	}
	existed := false
	err := withLock(r.DeadPath, func() error {
		f, err := loadDeadFile(r.DeadPath)
		if err != nil {
			return err
		}
		if _, ok := f.Executors[name]; !ok {
			return errNoWrite
		}
		delete(f.Executors, name)
		existed = true
		return writeDeadFile(r.DeadPath, f)
	})
	if errors.Is(err, errNoWrite) {
		return false, nil // 没有标记：不是错误
	}
	if err != nil {
		return existed, err
	}
	return existed, nil
}

// Dead 返回当前标记快照（relay 启动时用来恢复内存态：进程重启不能把
// 还活着的执行端当成死的，也不能把死掉的洗白）。
func (r *Reporter) Dead() map[string]Mark {
	if r == nil || r.DeadPath == "" {
		return nil
	}
	f, err := loadDeadFile(r.DeadPath)
	if err != nil {
		return nil
	}
	return f.Executors
}

// updateDead 在 flock 下 read-modify-write 死亡标记文件（原子替换）。
func (r *Reporter) updateDead(name string, ev Event) error {
	if r.DeadPath == "" {
		return nil
	}
	return withLock(r.DeadPath, func() error {
		f, err := loadDeadFile(r.DeadPath)
		if err != nil {
			return err
		}
		f.Executors[name] = Mark{
			DeadAt:     ev.DeadAt,
			DeadAtUnix: ev.DeadAtUnix,
			Reason:     ev.Reason,
			UptimeS:    ev.UptimeS,
		}
		return writeDeadFile(r.DeadPath, f)
	})
}

// —— 文件原语 ——

var errNoWrite = fmt.Errorf("no write")

func loadDeadFile(path string) (*deadFile, error) {
	f := &deadFile{Version: 1, Executors: map[string]Mark{}}
	if err := readJSON(path, f); err != nil {
		if os.IsNotExist(err) {
			return f, nil
		}
		// 损坏：调用方（relay）应保留现状而不是按空文件覆盖——但这里是
		// 写入路径，覆盖会把排障线索丢掉。明确报错，让调用方记日志。
		return nil, err
	}
	if f.Executors == nil {
		f.Executors = map[string]Mark{}
	}
	return f, nil
}

func writeDeadFile(path string, f *deadFile) error {
	f.Version = 1
	f.Updated = time.Now().Unix()
	return writeJSONAtomic(path, f)
}

// appendLine 以 O_APPEND 追加一行（自带换行），随后按大小轮转。
// flock 与轮转写回互斥，多进程并发写不会互相截断。
func appendLine(path string, line []byte, maxBytes int64, keepLines int) error {
	if path == "" {
		return fmt.Errorf("路径为空")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return withLock(path, func() error {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return err
		}
		if _, err := f.Write(append(line, '\n')); err != nil {
			f.Close()
			return err
		}
		if err := f.Sync(); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		if maxBytes <= 0 {
			return nil
		}
		st, err := os.Stat(path)
		if err != nil || st.Size() <= maxBytes {
			return nil
		}
		return rotate(path, keepLines)
	})
}

// rotate 把文件截断成最近 keepLines 行（原子替换，保留 0644）。
// 选“保留最近 N 行”而不是按字节切：按字节切会把一行 JSON 砍成两半，
// 消费者解析失败；行数上限对 append-only 事件流足够（够回溯最近的死亡）。
func rotate(path string, keepLines int) error {
	if keepLines <= 0 {
		keepLines = DefaultKeep
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := bytes.Split(raw, []byte("\n"))
	// 末尾换行会留下一个空元素：丢弃它，避免把它算进保留行数。
	if n := len(lines); n > 0 && len(lines[n-1]) == 0 {
		lines = lines[:n-1]
	}
	if len(lines) > keepLines {
		lines = lines[len(lines)-keepLines:]
	}
	var buf bytes.Buffer
	for _, l := range lines {
		if len(l) == 0 {
			continue
		}
		buf.Write(l)
		buf.WriteByte('\n')
	}
	return writeRawAtomic(path, buf.Bytes())
}

// withLock 在 path+".lock" 上取排他 flock 后执行 fn（跨进程串行化）。
func withLock(path string, fn func() error) error {
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := fslock.Lock(lock, true); err != nil {
		return err
	}
	defer fslock.Unlock(lock)
	return fn()
}

func readJSON(path string, v any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	return json.Unmarshal(raw, v)
}

func writeJSONAtomic(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeRawAtomic(path, append(raw, '\n'))
}

func writeRawAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".execstate-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

func sameFile(a, b string) bool {
	if a == b {
		return true
	}
	aa, err1 := filepath.Abs(a)
	bb, err2 := filepath.Abs(b)
	return err1 == nil && err2 == nil && aa == bb
}
