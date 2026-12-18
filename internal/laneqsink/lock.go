package laneqsink

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
)

type folderMapping struct {
	Project  string
	FolderID int
}

var workdirFolders = map[string]folderMapping{
	"/work/bridge":     {Project: "bridge", FolderID: 74},
	"/work/colab-lab":  {Project: "colab-lab", FolderID: 91},
	"/work/okx":        {Project: "okx", FolderID: 62},
	"/work/newapi":     {Project: "newapi", FolderID: 30},
	"/work/one-agent":  {Project: "one-agent", FolderID: 31},
	"/work/management": {Project: "management", FolderID: 153},
}

var errUnknownWorkdir = errors.New("laneqsink: unknown working_dir")

// MapWorkdir maps an allowlisted working directory to its project lock name
// and codeg folder id. Unknown paths are rejected, never guessed.
func MapWorkdir(workingDir string) (project string, folderID int, err error) {
	d := filepath.Clean(strings.TrimSpace(workingDir))
	if d == "." || d == "" {
		return "", 0, fmt.Errorf("%w: empty", errUnknownWorkdir)
	}
	m, ok := workdirFolders[d]
	if !ok {
		return "", 0, fmt.Errorf("%w: %s", errUnknownWorkdir, d)
	}
	return m.Project, m.FolderID, nil
}

// DefaultLockRoot is where the existing per-project dispatch-lock-<project>
// directories live. The sink reuses that exact lock protocol, never a second
// lock.
func DefaultLockRoot() string { return os.TempDir() }

func randomToken() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("pid-%d-%d", os.Getpid(), time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

type projectLockHandle struct {
	dir   string
	owner string
	token string
}

func projectLockDir(root, project string) string {
	return filepath.Join(root, "dispatch-lock-"+project)
}

func lockIsStale(dir string, ttl time.Duration) bool {
	now := time.Now()
	newest := time.Time{}
	if st, err := os.Stat(dir); err == nil {
		newest = st.ModTime()
	} else {
		return false
	}
	owner := filepath.Join(dir, "owner")
	if st, err := os.Stat(owner); err == nil && st.ModTime().After(newest) {
		newest = st.ModTime()
	}
	return ttl > 0 && now.Sub(newest) > ttl
}

// acquireProjectLock atomically creates dispatch-lock-<project>. It returns
// busy=true only for a live lock; a lock older than ttl is reclaimed once.
func acquireProjectLock(root, project, ownerLabel string, ttl time.Duration) (h *projectLockHandle, busy bool, staleReclaimed bool, err error) {
	if strings.TrimSpace(root) == "" {
		root = DefaultLockRoot()
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, false, false, err
	}
	dir := projectLockDir(root, project)
	token := randomToken()
	owner := filepath.Join(dir, "owner")
	ownerData := []byte(fmt.Sprintf("%s\ntoken=%s\npid=%d\nat=%s\n", ownerLabel, token, os.Getpid(), time.Now().UTC().Format(time.RFC3339Nano)))

	for attempt := 0; attempt < 3; attempt++ {
		err = os.Mkdir(dir, 0o700)
		if err == nil {
			if werr := os.WriteFile(owner, ownerData, 0o600); werr != nil {
				_ = os.RemoveAll(dir)
				return nil, false, staleReclaimed, fmt.Errorf("write project lock owner: %w", werr)
			}
			return &projectLockHandle{dir: dir, owner: owner, token: token}, false, staleReclaimed, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, false, staleReclaimed, err
		}
		if attempt == 0 && lockIsStale(dir, ttl) {
			// Re-check right before removal; removal errors are retried by the
			// next mkdir attempt.
			if lockIsStale(dir, ttl) {
				if rerr := os.RemoveAll(dir); rerr == nil {
					staleReclaimed = true
					continue
				}
			}
		}
		return nil, true, staleReclaimed, nil
	}
	return nil, true, staleReclaimed, nil
}

func (h *projectLockHandle) Release() {
	if h == nil {
		return
	}
	raw, err := os.ReadFile(h.owner)
	if err == nil && !strings.Contains(string(raw), "token="+h.token+"\n") {
		// Another owner reclaimed the stale lock; never remove theirs.
		return
	}
	_ = os.Remove(h.owner)
	_ = os.Remove(h.dir)
}

type modelLockHandle struct {
	file *os.File
}

// acquireModelLock is the cross-process global model-settings critical
// section used alongside the in-process mutex. It never waits: a busy lock is
// surfaced as 429 + Retry-After so the queue backs off.
func acquireModelLock(path string) (*modelLockHandle, bool, error) {
	if strings.TrimSpace(path) == "" {
		path = filepath.Join(os.TempDir(), "bridge-laneq-model-settings.lock")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	ok, err := fslock.TryLock(f, true)
	if err != nil {
		_ = f.Close()
		return nil, false, err
	}
	if !ok {
		_ = f.Close()
		return nil, true, nil
	}
	return &modelLockHandle{file: f}, false, nil
}

func (h *modelLockHandle) Release() {
	if h == nil || h.file == nil {
		return
	}
	_ = fslock.Unlock(h.file)
	_ = h.file.Close()
}
