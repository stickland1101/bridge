package dash

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// deviceStateStore 持久化“隐藏设备”集合。隐藏只影响面板显示，不参与调度，
// 也不动策略/token；文件 0600，缺失时按空白状态启动。
type deviceStateStore struct {
	path string

	mu   sync.Mutex
	data deviceStateFile
}

type deviceStateFile struct {
	Version int              `json:"version"`
	Hidden  map[string]int64 `json:"hidden,omitempty"` // name -> 隐藏时间
}

func newDeviceStateStore(path string) *deviceStateStore {
	s := &deviceStateStore{path: path, data: deviceStateFile{Version: 1, Hidden: map[string]int64{}}}
	s.load()
	return s
}

func (s *deviceStateStore) load() {
	if s == nil || s.path == "" {
		return
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var f deviceStateFile
	if json.Unmarshal(raw, &f) != nil {
		return
	}
	if f.Hidden == nil {
		f.Hidden = map[string]int64{}
	}
	f.Version = 1
	s.mu.Lock()
	s.data = f
	s.mu.Unlock()
}

func (s *deviceStateStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *deviceStateStore) setHidden(name string, hidden bool) error {
	if s == nil {
		return fmt.Errorf("设备状态存储未启用")
	}
	name = trimName(name)
	if name == "" {
		return fmt.Errorf("设备名为空")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data.Hidden == nil {
		s.data.Hidden = map[string]int64{}
	}
	if hidden {
		s.data.Hidden[name] = time.Now().Unix()
	} else {
		delete(s.data.Hidden, name)
	}
	return s.saveLocked()
}

func (s *deviceStateStore) hiddenNames() map[string]bool {
	out := map[string]bool{}
	if s == nil {
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for n := range s.data.Hidden {
		out[n] = true
	}
	return out
}

func (s *deviceStateStore) forget(name string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.data.Hidden[name]; !ok {
		return
	}
	delete(s.data.Hidden, name)
	_ = s.saveLocked()
}

func (s *deviceStateStore) list() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.data.Hidden))
	for n := range s.data.Hidden {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
