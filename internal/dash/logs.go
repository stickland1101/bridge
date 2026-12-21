package dash

// 日志查看：显式配置的日志源 + 启动时自动发现 + 反向读尾部。
//
// 为什么还要自动发现：dash 常跑在容器里（HOME=/home/bridge），日志却可能挂在
// 宿主别的路径下，或者 logsources.json 是从旧机器带过来的 /home/<olduser>/...
// 只认配置会出现“面板有日志页、四个来源全缺失”。发现只扫服务端指定的根目录，
// 且只收普通 *.log（不跟软链），不会扩大成任意文件读取。
//
// 安全约束：
//   - 只读显式配置路径或发现根目录下的普通 *.log；
//   - 反向分块读尾部，避免大文件全量载入；
//   - 单行截断且反向读取时保留字节有界，防止超长单行撑爆内存/响应。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const maxLineBytes = 8 << 10 // 单行最多 8KB

// maxLineKeep 是反向读取时允许单行在内存中保留的字节数。
// 末行没有换行符时，若把整行攒进 leftover，一个超大单行日志就能让面板
// 分配同等大小的内存。多留 1 字节是为了让 clipLine 能识别“确实被截断”。
const maxLineKeep = maxLineBytes + 1

// LogSource 是一个日志源。Auto 表示它由扫描发现，不在配置文件里。
type LogSource struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Auto bool   `json:"auto,omitempty"`
}

// LogSourceInfo 是下发给前端的来源视图（带可用性与新鲜度）。
type LogSourceInfo struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	ConfigPath string `json:"config_path,omitempty"` // HOME 回退前的原始配置路径
	Origin     string `json:"origin"`                // config | auto
	Status     string `json:"status"`                // ok | missing | not_file
	Size       int64  `json:"size"`
	MTime      int64  `json:"mtime"`
	AgeS       int64  `json:"age_s"` // 距上次写入秒数；缺失为 -1
}

// LogMeta 是单次读取的来源元数据。
type LogMeta struct {
	Source string `json:"source"`
	Path   string `json:"path"`
	Origin string `json:"origin"`
	Size   int64  `json:"size"`
	MTime  int64  `json:"mtime"`
}

type logSourcesFile struct {
	Sources  []LogSource `json:"sources"`
	Disabled []string    `json:"disabled,omitempty"` // 被显式删除的自动发现路径
}

// defaultLogSources 是没有配置文件时的候选清单；不存在的项也保留，
// 让运维一眼看到“本该在哪”。真正有内容的来源由发现逻辑补进列表。
func defaultLogSources(home string) []LogSource {
	if home == "" {
		return nil
	}
	state := filepath.Join(home, ".local", "state", "bridge")
	return []LogSource{
		{Name: "dash", Path: filepath.Join(state, "dash.log")},
		{Name: "shim", Path: filepath.Join(state, "shim.log")},
		{Name: "claude-shim", Path: filepath.Join(state, "claude-shim.log")},
		{Name: "relay", Path: filepath.Join(state, "mcp-relay.log")},
		{Name: "reaper", Path: filepath.Join(state, "reaper.log")},
		{Name: "watchdog", Path: filepath.Join(home, ".unified-agent", "watchdog.log")},
		{Name: "dash-update", Path: filepath.Join(home, ".local", "state", "bridge-dash-live", "update.log")},
		{Name: "deploy", Path: filepath.Join(home, "bridge-deploy", "deploy.log")},
	}
}

// LogStore 管理日志源配置与发现结果。
type LogStore struct {
	path  string
	home  string
	roots []string

	mu   sync.Mutex
	file logSourcesFile
	auto []LogSource
}

// NewLogStore 加载配置，并从 home 与 extraRoots 自动发现现有日志。
// 配置文件不存在不算错误：容器根文件系统可能只读，配置只作为显式白名单。
func NewLogStore(path, home string, extraRoots ...string) (*LogStore, error) {
	s := &LogStore{path: path, home: home, roots: normalizeRoots(home, extraRoots)}
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(b, &s.file); err != nil {
			return nil, fmt.Errorf("解析日志源配置: %w", err)
		}
	case os.IsNotExist(err):
		// 只在内存里给候选清单，不落盘：容器里保存的可能是容器内路径，
		// 回到宿主看会误导；真正发现到的文件本来就会动态出现。
		s.file.Sources = defaultLogSources(home)
	default:
		return nil, fmt.Errorf("读日志源配置: %w", err)
	}
	s.discoverLocked()
	return s, nil
}

// List 返回全部来源（配置 + 自动发现）及其可用性。
func (s *LogStore) List() []LogSourceInfo {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.discoverLocked()
	entries := s.effectiveLocked()
	now := time.Now()
	out := make([]LogSourceInfo, 0, len(entries))
	for _, e := range entries {
		info := LogSourceInfo{
			Name: e.Name, Path: e.Path, Origin: "config", Status: "missing", AgeS: -1,
		}
		if e.Auto {
			info.Origin = "auto"
		}
		if e.configPath != "" && e.configPath != e.Path {
			info.ConfigPath = e.configPath
		}
		fi, err := os.Stat(e.Path)
		switch {
		case err == nil && fi.Mode().IsRegular():
			info.Status = "ok"
			info.Size = fi.Size()
			info.MTime = fi.ModTime().Unix()
			info.AgeS = int64(now.Sub(fi.ModTime()).Seconds())
			if info.AgeS < 0 {
				info.AgeS = 0
			}
		case err == nil:
			info.Status = "not_file"
		}
		out = append(out, info)
	}
	return out
}

// Stats 返回配置源/自动发现源的数量，供启动日志与诊断使用。
func (s *LogStore) Stats() (configured, auto int) {
	if s == nil {
		return 0, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.discoverLocked()
	return len(s.file.Sources), len(s.auto)
}

// Read 反向读取指定源的尾部 n 行。只允许读白名单/发现根目录内的文件。
func (s *LogStore) Read(name string, n int) ([]string, error) {
	lines, _, err := s.ReadDetail(name, n)
	return lines, err
}

// ReadDetail 与 Read 相同，同时返回来源元数据（路径、大小、修改时间）。
func (s *LogStore) ReadDetail(name string, n int) ([]string, LogMeta, error) {
	if n <= 0 {
		n = 200
	}
	if n > 2000 {
		n = 2000
	}
	if s == nil {
		return nil, LogMeta{Source: name}, fmt.Errorf("日志功能未启用")
	}
	s.mu.Lock()
	s.discoverLocked()
	entries := s.effectiveLocked()
	var entry sourceEntry
	found := false
	for _, e := range entries {
		if e.Name == name {
			entry, found = e, true
			break
		}
	}
	s.mu.Unlock()
	if !found {
		return nil, LogMeta{Source: name}, fmt.Errorf("未知日志源: %s", name)
	}

	meta := LogMeta{Source: entry.Name, Path: entry.Path, Origin: "config"}
	if entry.Auto {
		meta.Origin = "auto"
	}
	if fi, err := os.Stat(entry.Path); err == nil {
		meta.Size = fi.Size()
		meta.MTime = fi.ModTime().Unix()
	}
	lines, err := readTailLines(entry.Path, n)
	if err != nil {
		return nil, meta, err
	}
	return lines, meta, nil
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
	for _, src := range s.auto {
		if src.Name == name {
			return fmt.Errorf("日志源已存在（自动发现）: %s；如需指定路径请换个名称", name)
		}
	}
	old := append([]LogSource(nil), s.file.Sources...)
	s.file.Sources = append(s.file.Sources, LogSource{Name: name, Path: path})
	if err := s.saveLocked(); err != nil {
		s.file.Sources = old
		return err
	}
	return nil
}

// Remove 删除日志源。自动发现的来源记入 disabled，避免下次启动又冒出来。
func (s *LogStore) Remove(name string) error {
	if s == nil || s.path == "" {
		return fmt.Errorf("未启用日志源配置")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	oldSources := append([]LogSource(nil), s.file.Sources...)
	oldDisabled := append([]string(nil), s.file.Disabled...)
	oldAuto := append([]LogSource(nil), s.auto...)

	removed := false
	out := make([]LogSource, 0, len(s.file.Sources))
	for _, src := range s.file.Sources {
		if src.Name == name {
			removed = true
			continue
		}
		out = append(out, src)
	}
	s.file.Sources = out
	if !removed {
		for _, src := range s.auto {
			if src.Name == name {
				removed = true
				s.file.Disabled = appendUnique(s.file.Disabled, src.Path)
				break
			}
		}
	}
	if !removed {
		return fmt.Errorf("未知日志源: %s", name)
	}
	if err := s.saveLocked(); err != nil {
		s.file.Sources, s.file.Disabled, s.auto = oldSources, oldDisabled, oldAuto
		return err
	}
	s.discoverLocked()
	return nil
}

func (s *LogStore) saveLocked() error {
	if s.path == "" {
		return fmt.Errorf("未配置日志源文件")
	}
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

// sourceEntry 是列表里的一项：配置源额外记住原始路径（用于展示回退前的值）。
type sourceEntry struct {
	LogSource
	configPath string
}

// effectiveLocked 合并配置源与自动发现源；返回顺序稳定，配置源优先。
func (s *LogStore) effectiveLocked() []sourceEntry {
	configuredPath := make(map[string]bool, len(s.file.Sources))
	out := make([]sourceEntry, 0, len(s.file.Sources)+len(s.auto))
	for _, src := range s.file.Sources {
		resolved := s.resolveConfigured(src.Path)
		out = append(out, sourceEntry{
			LogSource:  LogSource{Name: src.Name, Path: resolved},
			configPath: src.Path,
		})
		configuredPath[filepath.Clean(resolved)] = true
	}
	for _, src := range s.auto {
		if configuredPath[filepath.Clean(src.Path)] {
			continue // 同一文件已由显式配置覆盖，避免下拉框出现两项
		}
		out = append(out, sourceEntry{LogSource: src})
	}
	return out
}

// resolveConfigured 在配置路径不存在时尝试把旧 HOME 前缀换成当前 HOME。
// 典型场景：宿主上生成的 /home/collin/... 被直接带进 HOME=/home/bridge 的容器。
func (s *LogStore) resolveConfigured(path string) string {
	if path == "" {
		return path
	}
	if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
		return path
	}
	if mapped, ok := remapHomePath(path, s.home); ok {
		if fi, err := os.Stat(mapped); err == nil && fi.Mode().IsRegular() {
			return mapped
		}
	}
	return path
}

// remapHomePath 把 /home/<user>/rest、/Users/<user>/rest、/root/rest
// 重写成 <home>/rest。调用方只在目标确实存在时才采用，避免误映射。
func remapHomePath(path, home string) (string, bool) {
	home = strings.TrimSpace(home)
	if home == "" || !filepath.IsAbs(path) {
		return "", false
	}
	sep := string(filepath.Separator)
	parts := strings.Split(strings.TrimPrefix(filepath.Clean(path), sep), sep)
	var rest []string
	switch {
	case len(parts) >= 3 && (parts[0] == "home" || parts[0] == "Users"):
		rest = parts[2:]
	case len(parts) >= 2 && parts[0] == "root":
		rest = parts[1:]
	default:
		return "", false
	}
	if len(rest) == 0 {
		return "", false
	}
	return filepath.Join(append([]string{home}, rest...)...), true
}

// normalizeRoots 合并显式根目录与 home 下的常见日志目录，去重后保持顺序。
func normalizeRoots(home string, extra []string) []string {
	cand := append([]string(nil), extra...)
	if home != "" {
		cand = append(cand,
			filepath.Join(home, ".local", "state", "bridge"),
			filepath.Join(home, ".local", "state", "bridge-dash-live"),
			filepath.Join(home, ".unified-agent"),
			filepath.Join(home, "bridge-deploy"),
			filepath.Join(home, ".config", "bridge"),
		)
	}
	seen := make(map[string]bool, len(cand))
	out := make([]string, 0, len(cand))
	for _, root := range cand {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		if !filepath.IsAbs(root) {
			if home == "" {
				continue
			}
			root = filepath.Join(home, root)
		}
		root = filepath.Clean(root)
		if seen[root] {
			continue
		}
		seen[root] = true
		out = append(out, root)
	}
	return out
}

// discoverLocked 扫描发现根目录：只收普通 *.log，不跟软链，配置/已删除的跳过。
func (s *LogStore) discoverLocked() {
	s.auto = nil
	disabled := make(map[string]bool, len(s.file.Disabled))
	for _, p := range s.file.Disabled {
		disabled[filepath.Clean(p)] = true
	}
	configuredName := make(map[string]bool, len(s.file.Sources))
	configuredPath := make(map[string]bool, len(s.file.Sources))
	for _, src := range s.file.Sources {
		configuredName[src.Name] = true
		configuredPath[filepath.Clean(s.resolveConfigured(src.Path))] = true
	}

	used := make(map[string]bool)
	for _, root := range s.roots {
		ents, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		names := make([]string, 0, len(ents))
		for _, ent := range ents {
			names = append(names, ent.Name())
		}
		sort.Strings(names) // 目录返回顺序不保证稳定，面板下拉框要可复现
		for _, base := range names {
			if !strings.HasSuffix(strings.ToLower(base), ".log") {
				continue
			}
			path := filepath.Join(root, base)
			fi, err := os.Lstat(path)
			if err != nil || !fi.Mode().IsRegular() {
				continue // 跳过软链/目录：发现只扩大白名单到真实普通文件
			}
			if configuredPath[filepath.Clean(path)] || disabled[filepath.Clean(path)] {
				continue
			}
			name := strings.TrimSuffix(base, filepath.Ext(base))
			if name == "" {
				continue
			}
			if configuredName[name] || used[name] {
				name = filepath.Base(root) + "/" + name
			}
			if used[name] {
				continue
			}
			used[name] = true
			s.auto = append(s.auto, LogSource{Name: name, Path: path, Auto: true})
		}
	}
}

func appendUnique(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

// readTailLines 高效读取文件尾部 n 行（反向分块），返回正序的行。
// 单行超过 maxLineBytes 会被截断；反向读取时只保留该行靠后的 maxLineKeep
// 字节，因此无论是超长行在块内还是跨块，内存都有界，且展示的是最近的内容。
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

		// 从后往前按换行切分。这里必须用 bytes.LastIndexByte：先转 string
		// 再 LastIndex 会让每一行都复制一遍剩余块，大日志是 O(n²)。
		for len(block) > 0 {
			i := bytes.LastIndexByte(block, '\n')
			if i < 0 {
				// 半行留到下一块。只保留靠后的 maxLineKeep 字节：更早的
				// 内容会被 clipLine 截掉，再攒着只会放大内存占用。
				if len(block) > maxLineKeep {
					block = block[len(block)-maxLineKeep:]
				}
				leftover = block
				break
			}
			line := block[i+1:]
			block = block[:i]
			if len(line) > 0 {
				lines = append(lines, clipLine(string(line)))
				if len(lines) >= n {
					break
				}
			}
		}
	}
	// leftover 是文件开头那半行。
	if len(leftover) > 0 && len(lines) < n {
		lines = append(lines, clipLine(string(leftover)))
	}
	// lines 目前是“从新到旧”，反转成正序返回。
	if len(lines) > n {
		lines = lines[:n]
	}
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	return lines, nil
}

func clipLine(s string) string {
	s = strings.TrimRight(s, "\r")
	if len(s) > maxLineBytes {
		// 反向读取只能可靠保留尾部，所以超长行展示最近 maxLineBytes 字节。
		// 标记放前面，表示开头被省略。
		s = "…(截断)" + s[len(s)-maxLineBytes:]
	}
	return s
}
