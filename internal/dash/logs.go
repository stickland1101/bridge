package dash

// 日志查看：配置化的日志源清单 + 反向读尾部。
//
// 安全约束：
//   - 只能读 logsources.json 里显式列出的路径（白名单），杜绝任意文件读取；
//   - 反向分块读尾部，避免大文件全量载入；
//   - 单行截断，防止超长行撑爆响应。

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const maxLineBytes = 8 << 10 // 单行最多 8KB

// LogSource 是一个日志源。
type LogSource struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type logSourcesFile struct {
	Sources []LogSource `json:"sources"`
}

// defaultLogSources 是首次运行时自动生成的默认源（存在与否由探测决定，前端只显示有数据的）。
func defaultLogSources(home string) []LogSource {
	return []LogSource{
		{Name: "shim", Path: filepath.Join(home, ".local/state/bridge/shim.log")},
		{Name: "watchdog", Path: filepath.Join(home, ".unified-agent/watchdog.log")},
		{Name: "dash-update", Path: filepath.Join(home, ".local/state/bridge-dash-live/update.log")},
		{Name: "deploy", Path: filepath.Join(home, "bridge-deploy/deploy.log")},
	}
}

// LogStore 管理日志源配置。
type LogStore struct {
	path string
	mu   sync.RWMutex
	file logSourcesFile
}

// NewLogStore 加载（或首次生成）日志源配置。
func NewLogStore(path, home string) (*LogStore, error) {
	s := &LogStore{path: path}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			s.file.Sources = defaultLogSources(home)
			_ = s.saveLocked()
			return s, nil
		}
		return nil, fmt.Errorf("读日志源配置: %w", err)
	}
	if err := json.Unmarshal(b, &s.file); err != nil {
		return nil, fmt.Errorf("解析日志源配置: %w", err)
	}
	return s, nil
}

// List 返回日志源及其可用性。
func (s *LogStore) List() []map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]map[string]any, 0, len(s.file.Sources))
	for _, src := range s.file.Sources {
		st := "missing"
		var size int64
		if fi, err := os.Stat(src.Path); err == nil {
			st = "ok"
			size = fi.Size()
		}
		out = append(out, map[string]any{
			"name": src.Name, "path": src.Path, "status": st, "size": size,
		})
	}
	return out
}

// Read 反向读取指定源的尾部 n 行。只允许读白名单内的路径。
func (s *LogStore) Read(name string, n int) ([]string, error) {
	if n <= 0 {
		n = 200
	}
	if n > 2000 {
		n = 2000
	}
	s.mu.RLock()
	var path string
	found := false
	for _, src := range s.file.Sources {
		if src.Name == name {
			path, found = src.Path, true
			break
		}
	}
	s.mu.RUnlock()
	if !found {
		return nil, fmt.Errorf("未知日志源: %s", name)
	}
	return readTailLines(path, n)
}

// Add 新增日志源（name 唯一）。
func (s *LogStore) Add(name, path string) error {
	if s == nil || s.path == "" {
		return fmt.Errorf("未启用日志源配置")
	}
	name = strings.TrimSpace(name)
	path = strings.TrimSpace(path)
	if name == "" || path == "" {
		return fmt.Errorf("name 和 path 不能为空")
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("path 必须是绝对路径")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, src := range s.file.Sources {
		if src.Name == name {
			return fmt.Errorf("日志源已存在: %s", name)
		}
	}
	s.file.Sources = append(s.file.Sources, LogSource{Name: name, Path: path})
	return s.saveLocked()
}

// Remove 删除日志源。
func (s *LogStore) Remove(name string) error {
	if s == nil || s.path == "" {
		return fmt.Errorf("未启用日志源配置")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.file.Sources[:0]
	for _, src := range s.file.Sources {
		if src.Name != name {
			out = append(out, src)
		}
	}
	s.file.Sources = out
	return s.saveLocked()
}

func (s *LogStore) saveLocked() error {
	b, err := json.MarshalIndent(s.file, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// readTailLines 高效读取文件尾部 n 行（反向分块），返回正序的行。
// 单行超过 maxLineBytes 会被截断。
func readTailLines(path string, n int) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := fi.Size()
	if size == 0 {
		return []string{}, nil
	}

	const chunk = 64 << 10
	var lines []string
	var leftover []byte
	var pos = size
	buf := make([]byte, chunk)

	for pos > 0 && len(lines) < n {
		read := int64(chunk)
		if pos < read {
			read = pos
		}
		pos -= read
		if _, err := f.Seek(pos, io.SeekStart); err != nil {
			return nil, err
		}
		got, err := f.Read(buf[:read])
		if err != nil && err != io.EOF {
			return nil, err
		}
		block := append([]byte(nil), buf[:got]...)
		block = append(block, leftover...)
		leftover = nil

		// 从后往前按换行切分。
		for len(block) > 0 {
			i := strings.LastIndexByte(string(block), '\n')
			if i < 0 {
				leftover = block // 半行留到下一块
				break
			}
			line := block[i+1:]
			block = block[:i]
			if len(line) > 0 {
				lines = append([]string{clipLine(string(line))}, lines...)
				if len(lines) >= n {
					break
				}
			}
		}
	}
	// leftover 是文件开头那半行。
	if len(leftover) > 0 && len(lines) < n {
		lines = append([]string{clipLine(string(leftover))}, lines...)
	}
	// 只需最后 n 行。
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines, nil
}

func clipLine(s string) string {
	s = strings.TrimRight(s, "\r")
	if len(s) > maxLineBytes {
		s = s[:maxLineBytes] + "…(截断)"
	}
	return s
}

// scanFirstLine 读取文件首行（供测试/诊断用）。
func scanFirstLine(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	ln, err := r.ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	return strings.TrimRight(ln, "\r\n"), nil
}
