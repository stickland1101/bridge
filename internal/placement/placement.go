// Package placement 维护"会话在哪里运行"的放置规则。
//
// 一条规则把某个会话（优先按 pi 会话 id，其次按工作目录）钉到某个后端，
// 或者钉到 local（绝不分流到执行端）。规则由面板拖拽写入，由 shim 在每次
// 启动/接续会话时读取。
//
// 边界要说清楚：放置**不会迁移正在运行的进程**——进程状态搬不走。它决定的是
// "下一次接续/新建这个会话时在哪跑"。已经在跑的那条会话要换地方，需要先结束、
// 再由客户端重新接续。
package placement

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// BackendLocal 表示"在控制面本地运行，不分流"。
const BackendLocal = "local"

// Pin 是一条放置规则。
type Pin struct {
	Backend   string `json:"backend"`
	UpdatedAt int64  `json:"updated_at"`
	Note      string `json:"note,omitempty"`
}

type fileFormat struct {
	Pins map[string]Pin `json:"pins"`
}

// Store 是规则存储。所有写操作都是"整文件临时文件 + rename"，崩溃最多丢最后一次修改。
type Store struct {
	path string
	mu   sync.Mutex
	pins map[string]Pin
}

// DefaultPath 返回默认配置文件路径（BRIDGE_PLACEMENT 可覆盖）。
func DefaultPath() string {
	if v := os.Getenv("BRIDGE_PLACEMENT"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "/etc/bridge/placement.json"
	}
	return filepath.Join(home, ".config", "bridge", "placement.json")
}

// Load 读取规则文件。文件不存在视为空表（不是错误）。
func Load(path string) (*Store, error) {
	s := &Store{path: path, pins: map[string]Pin{}}
	if path == "" {
		return s, nil
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	var f fileFormat
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &f); err != nil {
			return s, fmt.Errorf("解析 %s: %w", path, err)
		}
	}
	for k, v := range f.Pins {
		if k != "" && v.Backend != "" {
			s.pins[k] = v
		}
	}
	return s, nil
}

// Reload 从磁盘重新读取规则。面板每隔几秒调用一次，这样 CLI 或手工编辑
// 之后的改动也能在页面上看到。
func (s *Store) Reload() error {
	if s == nil || s.path == "" {
		return nil
	}
	fresh, err := Load(s.path)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.pins = fresh.pins
	s.mu.Unlock()
	return nil
}

// KeySession 返回会话级规则键。
func KeySession(id string) string { return "sid:" + id }

// KeyCwd 返回目录级规则键（新会话还没有 pi 会话 id 时使用）。
func KeyCwd(cwd string) string {
	if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}
	return "cwd:" + filepath.Clean(cwd)
}

// Lookup 按"会话 id 优先、工作目录其次"查规则。
func (s *Store) Lookup(piID, cwd string) (key string, pin Pin, ok bool) {
	if s == nil {
		return "", Pin{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if piID != "" {
		if p, found := s.pins[KeySession(piID)]; found {
			return KeySession(piID), p, true
		}
	}
	if cwd != "" {
		if p, found := s.pins[KeyCwd(cwd)]; found {
			return KeyCwd(cwd), p, true
		}
	}
	return "", Pin{}, false
}

// Set 写入一条规则。
func (s *Store) Set(key, backend, note string) error {
	key = strings.TrimSpace(key)
	backend = strings.TrimSpace(backend)
	if key == "" {
		return fmt.Errorf("缺少会话键")
	}
	if backend == "" {
		return fmt.Errorf("缺少目标后端")
	}
	if !strings.HasPrefix(key, "sid:") && !strings.HasPrefix(key, "cwd:") {
		return fmt.Errorf("会话键格式应为 sid:<id> 或 cwd:<path>")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pins[key] = Pin{Backend: backend, UpdatedAt: time.Now().Unix(), Note: note}
	return s.saveLocked()
}

// Delete 删除一条规则（回到默认选路）。
func (s *Store) Delete(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pins, key)
	return s.saveLocked()
}

// All 返回规则快照。
func (s *Store) All() map[string]Pin {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]Pin, len(s.pins))
	for k, v := range s.pins {
		out[k] = v
	}
	return out
}

// List 返回按 key 排序的规则列表（面板展示与测试用）。
func (s *Store) List() []struct {
	Key string
	Pin
} {
	all := s.All()
	keys := make([]string, 0, len(all))
	for k := range all {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]struct {
		Key string
		Pin
	}, 0, len(keys))
	for _, k := range keys {
		out = append(out, struct {
			Key string
			Pin
		}{k, all[k]})
	}
	return out
}

func (s *Store) saveLocked() error {
	if s.path == "" {
		return fmt.Errorf("未配置放置规则文件路径")
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(fileFormat{Pins: s.pins}, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".placement-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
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
	return os.Rename(name, s.path)
}
