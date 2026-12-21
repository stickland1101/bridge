package dash

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// 趋势落盘：面板重启（改配置、升级二进制、机器重启）之后曲线不该从头再来。
//
// 存储形态选 JSONL 而非现成数据库：
//   - 追加是 O(1)，崩溃最多丢最后一行；
//   - 出问题时可以直接 tail/grep，不需要工具链；
//   - 项目本身零第三方依赖，不想为了 90 个点引进 SQLite。
//
// 文件超过 maxHistoryBytes 时用内存里的样本重写一遍，避免无限增长。

const maxHistoryBytes = 4 << 20

// histRecord 是磁盘上的一行。字段名与 Sample 的 json tag 一致，方便直接喂给前端。
type histRecord struct {
	Name string `json:"name"`
	Sample
}

type historyStore struct {
	path  string
	bytes int64
	mu    sync.Mutex
	err   string
}

func newHistoryStore(path string) *historyStore {
	return &historyStore{path: path}
}

// load 读取历史并回调每一条（调用方负责裁剪到自己的环大小）。
// 文件不存在不算错误：第一次运行本来就没有。
func (h *historyStore) load(fn func(name string, s Sample)) {
	if h == nil || h.path == "" {
		return
	}
	f, err := os.Open(h.path)
	if err != nil {
		if !os.IsNotExist(err) {
			h.mu.Lock()
			h.err = err.Error()
			h.mu.Unlock()
		}
		return
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 256<<10)
	var n int64
	for sc.Scan() {
		line := sc.Bytes()
		n += int64(len(line)) + 1
		var rec histRecord
		if err := json.Unmarshal(line, &rec); err != nil || rec.Name == "" {
			continue // 半行/损坏行直接跳过：历史是锦上添花，不该阻止面板启动
		}
		fn(rec.Name, rec.Sample)
	}
	h.mu.Lock()
	h.bytes = n
	h.mu.Unlock()
}

// append 追加一条（必要时先压缩）。写失败只记录不报错：
// 磁盘满不应该让监控页面挂掉。
func (h *historyStore) append(name string, s Sample) {
	if h == nil || h.path == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()

	line, err := json.Marshal(histRecord{Name: name, Sample: s})
	if err != nil {
		h.err = err.Error()
		return
	}
	if err := os.MkdirAll(filepath.Dir(h.path), 0o755); err != nil {
		h.err = err.Error()
		return
	}
	f, err := os.OpenFile(h.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		h.err = err.Error()
		return
	}
	n, err := f.Write(append(line, '\n'))
	f.Close()
	if err != nil {
		h.err = err.Error()
		return
	}
	h.bytes += int64(n)
}

// shouldCompact 告知调用方是否该重写文件。
func (h *historyStore) shouldCompact() bool {
	if h == nil || h.path == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.bytes > maxHistoryBytes
}

// compact 用给定的快照重写整个文件（只保留环里的点）。
func (h *historyStore) compact(hist map[string][]Sample) {
	if h == nil || h.path == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()

	tmp := h.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		h.err = err.Error()
		return
	}
	w := bufio.NewWriter(f)
	var written int64
	for name, samples := range hist {
		for _, s := range samples {
			line, err := json.Marshal(histRecord{Name: name, Sample: s})
			if err != nil {
				continue
			}
			k, _ := w.Write(append(line, '\n'))
			written += int64(k)
		}
	}
	if err := w.Flush(); err != nil {
		f.Close()
		os.Remove(tmp)
		h.err = fmt.Sprintf("compact flush: %v", err)
		return
	}
	f.Close()
	if err := os.Rename(tmp, h.path); err != nil {
		os.Remove(tmp)
		h.err = err.Error()
		return
	}
	h.bytes = written
}

func (h *historyStore) errText() string {
	if h == nil {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.err
}
