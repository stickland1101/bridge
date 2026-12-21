package a2a

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// ErrSnapshotNotFound reports that no snapshot index exists for a (task, reason)
// pair yet. It is distinct from a corrupt index, which is returned as-is.
var ErrSnapshotNotFound = errors.New("a2a: snapshot not found")

// SnapshotIndexDir is the FileStore subdirectory that holds one pointer record
// per (taskID, reason). The record names the manifest object; it contains no
// file bytes.
const SnapshotIndexDir = "snapshots"

// Workspace identifies the directory tree a snapshot captures. Root is a host
// path; it never leaves this process (only logical paths and content hashes are
// stored). Backend is informational and copied into file metadata.
type Workspace struct {
	Root    string
	Backend string
}

// WorkspaceResolver maps one A2A task to the workspace it ran in. The
// Snapshotter contract carries only a task ID, so the caller supplies this
// mapping: for cmd/a2a-server it is taskID -> TaskStore.Get -> contextId ->
// SessionStore.Get -> SessionBinding.Cwd, with the process -cwd as fallback.
type WorkspaceResolver func(ctx context.Context, taskID a2a.TaskID) (Workspace, error)

// WorkspaceSnapshotterConfig configures NewWorkspaceSnapshotter.
type WorkspaceSnapshotterConfig struct {
	// FileStore is required. It receives one content-addressed object per
	// workspace file plus the serialized manifest object.
	FileStore *FileStore
	// Resolve is required. It turns a task ID into a workspace root.
	Resolve WorkspaceResolver
	// SkipDirs lists directory names (matched at any depth) that are not
	// snapshotted. Nil defaults to {".git"}, matching the sync layer: a
	// workspace is a plain file tree and .git is rebuilt from the remote.
	SkipDirs []string
}

// SnapshotRecord is the idempotent index entry for one (taskID, reason)
// snapshot. It deliberately carries no timestamp: replaying the same snapshot
// over unchanged files produces byte-identical JSON, so repeated calls are
// indistinguishable on disk.
type SnapshotRecord struct {
	TaskID       a2a.TaskID     `json:"taskId"`
	Reason       SnapshotReason `json:"reason"`
	Backend      string         `json:"backend,omitempty"`
	ManifestHash string         `json:"manifestHash"`
	Entries      int            `json:"entries"`
	Bytes        int64          `json:"bytes"`
}

// WorkspaceSnapshotter implements Snapshotter: it walks a workspace, stores
// every regular file in a content-addressed FileStore, builds a manifest, stores
// the manifest object too, and writes a pointer record indexed by taskID and
// reason. It is safe for concurrent use and idempotent.
type WorkspaceSnapshotter struct {
	store   *FileStore
	resolve WorkspaceResolver
	skip    map[string]struct{}
}

var _ Snapshotter = (*WorkspaceSnapshotter)(nil)

// NewWorkspaceSnapshotter validates cfg and returns a snapshotter.
func NewWorkspaceSnapshotter(cfg WorkspaceSnapshotterConfig) (*WorkspaceSnapshotter, error) {
	if cfg.FileStore == nil {
		return nil, errors.New("a2a: workspace snapshotter requires a FileStore")
	}
	if cfg.Resolve == nil {
		return nil, errors.New("a2a: workspace snapshotter requires a WorkspaceResolver")
	}
	skipDirs := cfg.SkipDirs
	if skipDirs == nil {
		skipDirs = []string{".git"}
	}
	skip := make(map[string]struct{}, len(skipDirs))
	for _, d := range skipDirs {
		skip[d] = struct{}{}
	}
	return &WorkspaceSnapshotter{store: cfg.FileStore, resolve: cfg.Resolve, skip: skip}, nil
}

// Snapshot implements Snapshotter.
func (s *WorkspaceSnapshotter) Snapshot(ctx context.Context, taskID a2a.TaskID, reason SnapshotReason) error {
	_, err := s.Take(ctx, taskID, reason)
	return err
}

// Take performs a snapshot and returns the stored record (useful for callers
// that want to know the manifest hash without a second lookup).
func (s *WorkspaceSnapshotter) Take(ctx context.Context, taskID a2a.TaskID, reason SnapshotReason) (SnapshotRecord, error) {
	if err := reason.Validate(); err != nil {
		return SnapshotRecord{}, err
	}
	if taskID == "" {
		return SnapshotRecord{}, errors.New("a2a: snapshot requires a task ID")
	}
	if err := ctx.Err(); err != nil {
		return SnapshotRecord{}, err
	}
	ws, err := s.resolve(ctx, taskID)
	if err != nil {
		return SnapshotRecord{}, fmt.Errorf("a2a: resolve workspace for task %s: %w", taskID, err)
	}
	if strings.TrimSpace(ws.Root) == "" {
		return SnapshotRecord{}, fmt.Errorf("a2a: task %s has no workspace root", taskID)
	}
	root, err := filepath.Abs(ws.Root)
	if err != nil {
		return SnapshotRecord{}, err
	}
	info, err := os.Stat(root)
	if err != nil {
		return SnapshotRecord{}, fmt.Errorf("a2a: workspace root for task %s: %w", taskID, err)
	}
	if !info.IsDir() {
		return SnapshotRecord{}, fmt.Errorf("a2a: workspace root for task %s is not a directory: %s", taskID, root)
	}

	metas, total, err := s.collect(ctx, root, string(taskID), ws.Backend)
	if err != nil {
		return SnapshotRecord{}, err
	}
	manifest, err := ManifestFromFileMetas(metas)
	if err != nil {
		return SnapshotRecord{}, err
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		return SnapshotRecord{}, err
	}
	manifestHash, err := s.store.Put(raw)
	if err != nil {
		return SnapshotRecord{}, fmt.Errorf("a2a: store manifest: %w", err)
	}
	rec := SnapshotRecord{
		TaskID:       taskID,
		Reason:       reason,
		Backend:      ws.Backend,
		ManifestHash: manifestHash,
		Entries:      len(manifest.Manifest),
		Bytes:        total,
	}
	recRaw, err := json.Marshal(rec)
	if err != nil {
		return SnapshotRecord{}, err
	}
	if err := writeFileAtomic(s.indexPath(taskID, reason), recRaw, 0o644); err != nil {
		return SnapshotRecord{}, fmt.Errorf("a2a: write snapshot index: %w", err)
	}
	return rec, nil
}

// Load returns the index record for (taskID, reason).
func (s *WorkspaceSnapshotter) Load(_ context.Context, taskID a2a.TaskID, reason SnapshotReason) (SnapshotRecord, error) {
	if err := reason.Validate(); err != nil {
		return SnapshotRecord{}, err
	}
	if taskID == "" {
		return SnapshotRecord{}, errors.New("a2a: snapshot requires a task ID")
	}
	raw, err := os.ReadFile(s.indexPath(taskID, reason))
	if errors.Is(err, os.ErrNotExist) {
		return SnapshotRecord{}, fmt.Errorf("%w: task %s reason %s", ErrSnapshotNotFound, taskID, reason)
	}
	if err != nil {
		return SnapshotRecord{}, err
	}
	var rec SnapshotRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return SnapshotRecord{}, fmt.Errorf("a2a: corrupt snapshot index for task %s reason %s: %w", taskID, reason, err)
	}
	return rec, nil
}

// LoadManifest returns the manifest object a snapshot recorded.
func (s *WorkspaceSnapshotter) LoadManifest(ctx context.Context, taskID a2a.TaskID, reason SnapshotReason) (*Manifest, error) {
	rec, err := s.Load(ctx, taskID, reason)
	if err != nil {
		return nil, err
	}
	raw, err := s.store.Read(rec.ManifestHash)
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("a2a: corrupt manifest %s: %w", rec.ManifestHash, err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// collect stores every regular file under root and returns its metadata.
func (s *WorkspaceSnapshotter) collect(ctx context.Context, root, taskID, backend string) ([]FileMeta, int64, error) {
	metas := make([]FileMeta, 0, 16)
	var total int64
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			if path != root {
				if _, skip := s.skip[d.Name()]; skip {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !d.Type().IsRegular() {
			// Symlinks, devices and sockets never travel: a symlink could
			// escape the workspace and a socket has no content.
			return nil
		}
		meta, err := FileMetaFromFile(root, path, backend, taskID)
		if err != nil {
			return err
		}
		hash, size, err := s.store.PutFile(path)
		if err != nil {
			return err
		}
		if hash != meta.SHA256 || size != meta.Size {
			return fmt.Errorf("%w: %s changed while snapshotting", ErrHashMismatch, meta.LogicalPath)
		}
		metas = append(metas, meta)
		total += meta.Size
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return metas, total, nil
}

func (s *WorkspaceSnapshotter) indexPath(taskID a2a.TaskID, reason SnapshotReason) string {
	sum := sha256.Sum256([]byte(taskID))
	return filepath.Join(s.store.Root(), SnapshotIndexDir, hex.EncodeToString(sum[:]), string(reason)+".json")
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".snapshot-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
