package a2aserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// FileSessionStore persists contextId -> ACP session bindings as one JSON
// object on disk. Writes are atomic (temp file + fsync + rename), so a process
// restart or crash cannot leave a half-written index. The file is 0600 because
// it contains runtime/session identifiers.
type FileSessionStore struct {
	path     string
	mu       sync.RWMutex
	bindings map[string]SessionBinding
}

var _ SessionStore = (*FileSessionStore)(nil)

// NewFileSessionStore opens path, creating it (and its parent directory) when
// absent. A corrupt/truncated file is a hard error: silently starting with an
// empty index would orphan live ACP sessions.
func NewFileSessionStore(path string) (*FileSessionStore, error) {
	if path == "" {
		return nil, errors.New("a2aserver: FileSessionStore requires a path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("a2aserver: session store dir: %w", err)
	}
	s := &FileSessionStore{path: path, bindings: make(map[string]SessionBinding)}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("a2aserver: read session store: %w", err)
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &s.bindings); err != nil {
			return nil, fmt.Errorf("a2aserver: decode session store %q: %w", path, err)
		}
	}
	if s.bindings == nil {
		s.bindings = make(map[string]SessionBinding)
	}
	return s, nil
}

// Get implements SessionStore.
func (s *FileSessionStore) Get(_ context.Context, contextID string) (SessionBinding, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, ok := s.bindings[contextID]
	return b, ok, nil
}

// Put implements SessionStore and persists the full index atomically.
func (s *FileSessionStore) Put(_ context.Context, binding SessionBinding) error {
	if binding.ContextID == "" {
		return errors.New("a2aserver: session binding needs a context id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bindings[binding.ContextID] = binding
	raw, err := json.MarshalIndent(s.bindings, "", "  ")
	if err != nil {
		return fmt.Errorf("a2aserver: encode session store: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".sessions-*")
	if err != nil {
		return fmt.Errorf("a2aserver: session temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("a2aserver: session temp chmod: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("a2aserver: session temp write: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("a2aserver: session temp sync: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("a2aserver: session temp close: %w", err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("a2aserver: session store rename: %w", err)
	}
	return nil
}

// Path returns the backing file path (for diagnostics; never contains the
// binding values).
func (s *FileSessionStore) Path() string { return s.path }
