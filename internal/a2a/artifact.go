package a2a

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"mime"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

// Artifact metadata keys. They are the contract between sender and receiver,
// and with the presync-manifest package.
const (
	MetaLogicalPath = "logicalPath"
	MetaSHA256      = "sha256"
	MetaSize        = "size"
	MetaMTime       = "mtime"
	MetaBackend     = "backend"
	MetaTaskID      = "taskId"
	// MetaChunkIndex is set on every streamed part so a receiver can reject
	// duplicated, reordered or missing chunks.
	MetaChunkIndex = "chunkIndex"
)

// DefaultInlineThreshold is the size below which a file is inlined as a raw
// (file-with-bytes) part. Larger files use a signed FileStore URL.
const DefaultInlineThreshold int64 = 1 << 20

// DefaultChunkSize is the streaming chunk size used by ChunkEncoder.
const DefaultChunkSize = 256 << 10

// DefaultMaxChunkSize bounds a single received part. It exists to stop a
// malicious or buggy peer from forcing an unbounded allocation.
const DefaultMaxChunkSize = 8 << 20

var (
	ErrInvalidLogicalPath = errors.New("a2a: logical path must be a clean repository-relative path")
	ErrAbsolutePath       = errors.New("a2a: absolute paths are rejected")
	ErrInvalidSHA256      = errors.New("a2a: sha256 must be 64 lowercase hex characters")
	ErrInvalidFileMeta    = errors.New("a2a: invalid file metadata")
	ErrMissingFileMeta    = errors.New("a2a: artifact has no file metadata")
	ErrHashMismatch       = errors.New("a2a: sha256 mismatch")
	ErrSizeMismatch       = errors.New("a2a: size mismatch")
	ErrChunkOrder         = errors.New("a2a: out-of-order, duplicate or unexpected chunk")
	ErrChunkTooLarge      = errors.New("a2a: chunk exceeds maximum size")
	ErrNotRawChunk        = errors.New("a2a: streaming chunk must be a raw file part")
	ErrReceiverFinished   = errors.New("a2a: receiver already finished or aborted")
)

var (
	sha256Re     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	windowsAbsRe = regexp.MustCompile(`^[A-Za-z]:[/\\]`)
)

// ValidateLogicalPath enforces the cross-runtime path contract: a canonical,
// slash-separated, repository-relative path. Absolute host paths are never
// rewritten; they are rejected.
func ValidateLogicalPath(p string) error {
	if p == "" {
		return fmt.Errorf("%w: empty", ErrInvalidLogicalPath)
	}
	if strings.ContainsRune(p, 0) {
		return fmt.Errorf("%w: NUL byte", ErrInvalidLogicalPath)
	}
	if strings.Contains(p, `\`) || windowsAbsRe.MatchString(p) || path.IsAbs(p) || filepath.IsAbs(p) {
		return fmt.Errorf("%w: %q", ErrAbsolutePath, p)
	}
	if path.Clean(p) != p {
		return fmt.Errorf("%w: %q is not canonical", ErrInvalidLogicalPath, p)
	}
	if p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return fmt.Errorf("%w: %q escapes the workspace", ErrInvalidLogicalPath, p)
	}
	return nil
}

// ResolvePath maps a logical path to a host path under root. It refuses any
// logical path that would escape root after cleaning.
func ResolvePath(root, logical string) (string, error) {
	if err := ValidateLogicalPath(logical); err != nil {
		return "", err
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	dest := filepath.Join(absRoot, filepath.FromSlash(logical))
	rel, err := filepath.Rel(absRoot, dest)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: %q escapes %s", ErrInvalidLogicalPath, logical, root)
	}
	return dest, nil
}

// FileMeta is the metadata carried by one file Artifact.
type FileMeta struct {
	LogicalPath string    `json:"logicalPath"`
	SHA256      string    `json:"sha256"`
	Size        int64     `json:"size"`
	MTime       time.Time `json:"mtime"`
	Backend     string    `json:"backend,omitempty"`
	TaskID      string    `json:"taskId,omitempty"`
}

// Validate checks the metadata invariants. Backend and TaskID are included in
// the metadata when non-empty but are not required by this low-level type.
func (m FileMeta) Validate() error {
	if err := ValidateLogicalPath(m.LogicalPath); err != nil {
		return err
	}
	if !sha256Re.MatchString(m.SHA256) {
		return fmt.Errorf("%w: %q", ErrInvalidSHA256, m.SHA256)
	}
	if m.Size < 0 {
		return fmt.Errorf("%w: negative size %d", ErrInvalidFileMeta, m.Size)
	}
	return nil
}

// Apply writes the metadata onto an Artifact. It merges with existing keys.
func (m FileMeta) Apply(a *a2a.Artifact) error {
	if a == nil {
		return errors.New("a2a: nil artifact")
	}
	if err := m.Validate(); err != nil {
		return err
	}
	if a.Metadata == nil {
		a.Metadata = make(map[string]any, 6)
	}
	a.Metadata[MetaLogicalPath] = m.LogicalPath
	a.Metadata[MetaSHA256] = m.SHA256
	a.Metadata[MetaSize] = m.Size
	a.Metadata[MetaMTime] = m.MTime.UTC().Format(time.RFC3339Nano)
	if m.Backend != "" {
		a.Metadata[MetaBackend] = m.Backend
	}
	if m.TaskID != "" {
		a.Metadata[MetaTaskID] = m.TaskID
	}
	return nil
}

// FileMetaFromArtifact extracts and validates file metadata from an Artifact.
func FileMetaFromArtifact(a *a2a.Artifact) (FileMeta, error) {
	if a == nil || a.Metadata == nil {
		return FileMeta{}, ErrMissingFileMeta
	}
	var m FileMeta
	var ok bool
	if m.LogicalPath, ok = a.Metadata[MetaLogicalPath].(string); !ok {
		return FileMeta{}, fmt.Errorf("%w: missing %s", ErrMissingFileMeta, MetaLogicalPath)
	}
	if m.SHA256, ok = a.Metadata[MetaSHA256].(string); !ok {
		return FileMeta{}, fmt.Errorf("%w: missing %s", ErrMissingFileMeta, MetaSHA256)
	}
	size, ok := int64FromAny(a.Metadata[MetaSize])
	if !ok {
		return FileMeta{}, fmt.Errorf("%w: missing %s", ErrMissingFileMeta, MetaSize)
	}
	m.Size = size
	m.MTime = timeFromAny(a.Metadata[MetaMTime])
	m.Backend, _ = a.Metadata[MetaBackend].(string)
	m.TaskID, _ = a.Metadata[MetaTaskID].(string)
	if err := m.Validate(); err != nil {
		return FileMeta{}, err
	}
	return m, nil
}

func int64FromAny(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		if n != float64(int64(n)) {
			return 0, false
		}
		return int64(n), true
	case float32:
		if n != float32(int64(n)) {
			return 0, false
		}
		return int64(n), true
	default:
		return 0, false
	}
}

func timeFromAny(v any) time.Time {
	switch t := v.(type) {
	case time.Time:
		return t
	case string:
		if parsed, err := time.Parse(time.RFC3339Nano, t); err == nil {
			return parsed
		}
	}
	return time.Time{}
}

// FileMetaFromFile computes metadata for a host file below root. The host path
// may be absolute; only the derived logical path is allowed to travel.
func FileMetaFromFile(root, hostPath, backend, taskID string) (FileMeta, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return FileMeta{}, err
	}
	absFile, err := filepath.Abs(hostPath)
	if err != nil {
		return FileMeta{}, err
	}
	rel, err := filepath.Rel(absRoot, absFile)
	if err != nil {
		return FileMeta{}, err
	}
	logical := filepath.ToSlash(rel)
	if err := ValidateLogicalPath(logical); err != nil {
		return FileMeta{}, fmt.Errorf("file %s is outside %s: %w", hostPath, root, err)
	}
	f, err := os.Open(absFile)
	if err != nil {
		return FileMeta{}, err
	}
	defer f.Close()
	h := sha256.New()
	size, err := io.Copy(h, f)
	if err != nil {
		return FileMeta{}, err
	}
	info, err := f.Stat()
	if err != nil {
		return FileMeta{}, err
	}
	meta := FileMeta{
		LogicalPath: logical,
		SHA256:      hex.EncodeToString(h.Sum(nil)),
		Size:        size,
		MTime:       info.ModTime().UTC(),
		Backend:     backend,
		TaskID:      taskID,
	}
	if err := meta.Validate(); err != nil {
		return FileMeta{}, err
	}
	return meta, nil
}

// FileArtifactID derives a stable artifact ID for a logical file, so every
// chunk update in a stream targets the same artifact.
func FileArtifactID(m FileMeta) a2a.ArtifactID {
	return a2a.ArtifactID("file:" + m.LogicalPath)
}

func mediaTypeFor(logical string) string {
	if mt := mime.TypeByExtension(path.Ext(logical)); mt != "" {
		return mt
	}
	return "application/octet-stream"
}

// FileArtifact builds a single-artifact representation of a file. Small files
// are inlined as raw bytes (FileWithBytes semantics); large files are stored
// in the FileStore and referenced by a signed, short-lived URL (FileWithUri
// semantics). The bytes themselves are verified against meta before sending.
func FileArtifact(meta FileMeta, data []byte, store *FileStore, ttl time.Duration) (*a2a.Artifact, error) {
	if err := meta.Validate(); err != nil {
		return nil, err
	}
	if int64(len(data)) != meta.Size {
		return nil, fmt.Errorf("%w: metadata says %d, data is %d", ErrSizeMismatch, meta.Size, len(data))
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != meta.SHA256 {
		return nil, fmt.Errorf("%w: data does not match metadata", ErrHashMismatch)
	}

	art := &a2a.Artifact{ID: FileArtifactID(meta), Name: meta.LogicalPath}
	if int64(len(data)) < DefaultInlineThreshold {
		part := a2a.NewRawPart(data)
		part.Filename = path.Base(meta.LogicalPath)
		part.MediaType = mediaTypeFor(meta.LogicalPath)
		art.Parts = a2a.ContentParts{part}
	} else {
		if store == nil {
			return nil, errors.New("a2a: large file requires a FileStore")
		}
		hash, err := store.Put(data)
		if err != nil {
			return nil, err
		}
		if hash != meta.SHA256 {
			return nil, fmt.Errorf("%w: store hash %s", ErrHashMismatch, hash)
		}
		rawURL, err := store.SignedURL(hash, ttl)
		if err != nil {
			return nil, err
		}
		part := a2a.NewFileURLPart(a2a.URL(rawURL), mediaTypeFor(meta.LogicalPath))
		part.Filename = path.Base(meta.LogicalPath)
		art.Parts = a2a.ContentParts{part}
	}
	if err := meta.Apply(art); err != nil {
		return nil, err
	}
	return art, nil
}

// ChunkEncoder turns a byte stream into append/lastChunk artifact update
// events. It verifies the source against Meta while reading: a source that
// does not match the declared hash or size produces an error and no events.
type ChunkEncoder struct {
	Meta       FileMeta
	ArtifactID a2a.ArtifactID
	TaskID     a2a.TaskID
	ContextID  string
	ChunkSize  int
}

// Encode reads r to EOF and returns the chunk events. The first event has
// append=false, later events append=true, and exactly one (the last) event has
// lastChunk=true. An empty file yields a single empty last chunk.
func (e *ChunkEncoder) Encode(r io.Reader) ([]*a2a.TaskArtifactUpdateEvent, error) {
	if err := e.Meta.Validate(); err != nil {
		return nil, err
	}
	taskID := e.TaskID
	if taskID == "" {
		taskID = a2a.TaskID(e.Meta.TaskID)
	}
	if taskID == "" {
		return nil, errors.New("a2a: chunk stream requires a task ID")
	}
	contextID := e.ContextID
	if contextID == "" {
		contextID = "task:" + string(taskID)
	}
	artifactID := e.ArtifactID
	if artifactID == "" {
		artifactID = FileArtifactID(e.Meta)
	}
	chunkSize := e.ChunkSize
	if chunkSize <= 0 {
		chunkSize = DefaultChunkSize
	}

	buf := make([]byte, chunkSize)
	h := sha256.New()
	var events []*a2a.TaskArtifactUpdateEvent
	var total int64
	for {
		n, readErr := r.Read(buf)
		if n > 0 {
			data := make([]byte, n)
			copy(data, buf[:n])
			_, _ = h.Write(data)
			total += int64(n)

			part := a2a.NewRawPart(data)
			part.Filename = path.Base(e.Meta.LogicalPath)
			part.MediaType = mediaTypeFor(e.Meta.LogicalPath)
			part.Metadata = map[string]any{MetaChunkIndex: len(events)}

			art := &a2a.Artifact{
				ID:    artifactID,
				Name:  e.Meta.LogicalPath,
				Parts: a2a.ContentParts{part},
			}
			if err := e.Meta.Apply(art); err != nil {
				return nil, err
			}
			ev := &a2a.TaskArtifactUpdateEvent{
				Append:    len(events) > 0,
				Artifact:  art,
				ContextID: contextID,
				TaskID:    taskID,
			}
			events = append(events, ev)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}
	if len(events) == 0 {
		part := a2a.NewRawPart([]byte{})
		part.Filename = path.Base(e.Meta.LogicalPath)
		part.MediaType = mediaTypeFor(e.Meta.LogicalPath)
		part.Metadata = map[string]any{MetaChunkIndex: 0}
		art := &a2a.Artifact{ID: artifactID, Name: e.Meta.LogicalPath, Parts: a2a.ContentParts{part}}
		if err := e.Meta.Apply(art); err != nil {
			return nil, err
		}
		events = append(events, &a2a.TaskArtifactUpdateEvent{
			Artifact:  art,
			ContextID: contextID,
			TaskID:    taskID,
		})
	}
	events[len(events)-1].LastChunk = true

	if total != e.Meta.Size {
		return nil, fmt.Errorf("%w: metadata says %d, read %d", ErrSizeMismatch, e.Meta.Size, total)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != e.Meta.SHA256 {
		return nil, fmt.Errorf("%w: source is %s, metadata says %s", ErrHashMismatch, got, e.Meta.SHA256)
	}
	return events, nil
}

// ChunkReceiver reassembles chunk events. It writes to a temporary file below
// Root and commits (renames) only after the size and sha256 have been verified.
// On any failure the temporary file is removed; the destination is untouched.
type ChunkReceiver struct {
	Root         string
	Expected     FileMeta
	ArtifactID   a2a.ArtifactID
	TaskID       a2a.TaskID
	MaxChunkSize int64

	file       *os.File
	tmpPath    string
	destPath   string
	hash       hash.Hash
	size       int64
	nextIndex  int
	started    bool
	finished   bool
	adoptedMet bool
}

// NewChunkReceiver starts a receiver. Expected may carry the trusted logical
// path/hash/size; when it is empty the metadata of the first event is adopted
// (integrity is still checked, but authenticity is then the transport's job).
func NewChunkReceiver(root string, expected FileMeta) (*ChunkReceiver, error) {
	if root == "" {
		return nil, errors.New("a2a: receiver requires a root directory")
	}
	if expected.LogicalPath != "" {
		if err := expected.Validate(); err != nil {
			return nil, err
		}
		if _, err := ResolvePath(root, expected.LogicalPath); err != nil {
			return nil, err
		}
	}
	return &ChunkReceiver{
		Root:         root,
		Expected:     expected,
		MaxChunkSize: DefaultMaxChunkSize,
		hash:         sha256.New(),
		adoptedMet:   expected.LogicalPath == "",
	}, nil
}

// Apply consumes one event. It reports done=true after a verified commit.
func (c *ChunkReceiver) Apply(ev *a2a.TaskArtifactUpdateEvent) (done bool, err error) {
	if c.finished {
		return false, ErrReceiverFinished
	}
	if err := c.apply(ev); err != nil {
		c.abortLocked()
		return false, err
	}
	return c.finished, nil
}

func (c *ChunkReceiver) apply(ev *a2a.TaskArtifactUpdateEvent) error {
	if ev == nil || ev.Artifact == nil {
		return errors.New("a2a: nil artifact update event")
	}
	meta, err := FileMetaFromArtifact(ev.Artifact)
	if err != nil {
		return err
	}
	if c.adoptedMet {
		c.Expected = meta
		c.adoptedMet = false
		c.ArtifactID = ev.Artifact.ID
	}
	if meta.LogicalPath != c.Expected.LogicalPath {
		return fmt.Errorf("%w: event path %q, stream path %q", ErrInvalidFileMeta, meta.LogicalPath, c.Expected.LogicalPath)
	}
	if meta.SHA256 != c.Expected.SHA256 {
		return fmt.Errorf("%w: event hash %s, stream hash %s", ErrHashMismatch, meta.SHA256, c.Expected.SHA256)
	}
	if meta.Size != c.Expected.Size {
		return fmt.Errorf("%w: event size %d, stream size %d", ErrSizeMismatch, meta.Size, c.Expected.Size)
	}
	if c.ArtifactID == "" {
		c.ArtifactID = ev.Artifact.ID
	} else if ev.Artifact.ID != "" && ev.Artifact.ID != c.ArtifactID {
		return fmt.Errorf("%w: artifact id changed", ErrChunkOrder)
	}
	if c.TaskID == "" {
		c.TaskID = ev.TaskID
	} else if ev.TaskID != "" && ev.TaskID != c.TaskID {
		return fmt.Errorf("%w: task id changed", ErrChunkOrder)
	}
	if c.started && !ev.Append {
		return fmt.Errorf("%w: append=false after first chunk", ErrChunkOrder)
	}
	if !c.started && ev.Append {
		return fmt.Errorf("%w: append=true on first chunk", ErrChunkOrder)
	}

	if !c.started {
		dest, err := ResolvePath(c.Root, c.Expected.LogicalPath)
		if err != nil {
			return err
		}
		c.destPath = dest
		f, err := os.CreateTemp(c.Root, ".a2a-chunk-*")
		if err != nil {
			return err
		}
		c.file = f
		c.tmpPath = f.Name()
		c.started = true
	}

	maxChunk := c.MaxChunkSize
	if maxChunk <= 0 {
		maxChunk = DefaultMaxChunkSize
	}
	if len(ev.Artifact.Parts) == 0 {
		return errors.New("a2a: chunk event has no parts")
	}
	for _, part := range ev.Artifact.Parts {
		if part == nil {
			return errors.New("a2a: nil part in chunk event")
		}
		raw, ok := part.Content.(a2a.Raw)
		if !ok {
			return ErrNotRawChunk
		}
		if idx, ok := chunkIndex(part); ok {
			if idx != c.nextIndex {
				return fmt.Errorf("%w: got chunk %d, want %d", ErrChunkOrder, idx, c.nextIndex)
			}
		}
		c.nextIndex++
		if int64(len(raw)) > maxChunk {
			return fmt.Errorf("%w: %d > %d", ErrChunkTooLarge, len(raw), maxChunk)
		}
		c.size += int64(len(raw))
		if c.size > c.Expected.Size {
			return fmt.Errorf("%w: received more than %d bytes", ErrSizeMismatch, c.Expected.Size)
		}
		if _, err := c.file.Write(raw); err != nil {
			return err
		}
		_, _ = c.hash.Write(raw)
	}

	if !ev.LastChunk {
		return nil
	}
	if err := c.file.Close(); err != nil {
		c.file = nil
		return err
	}
	c.file = nil
	if c.size != c.Expected.Size {
		return fmt.Errorf("%w: got %d bytes, want %d", ErrSizeMismatch, c.size, c.Expected.Size)
	}
	if got := hex.EncodeToString(c.hash.Sum(nil)); got != c.Expected.SHA256 {
		return fmt.Errorf("%w: got %s, want %s", ErrHashMismatch, got, c.Expected.SHA256)
	}
	if err := os.MkdirAll(filepath.Dir(c.destPath), 0o755); err != nil {
		return err
	}
	if err := os.Rename(c.tmpPath, c.destPath); err != nil {
		return err
	}
	c.tmpPath = ""
	if !c.Expected.MTime.IsZero() {
		_ = os.Chtimes(c.destPath, c.Expected.MTime, c.Expected.MTime)
	}
	c.finished = true
	return nil
}

func chunkIndex(p *a2a.Part) (int, bool) {
	if p.Metadata == nil {
		return 0, false
	}
	n, ok := int64FromAny(p.Metadata[MetaChunkIndex])
	if !ok {
		return 0, false
	}
	return int(n), true
}

// Abort discards an unfinished transfer. It is safe to call after completion.
func (c *ChunkReceiver) Abort() error {
	return c.abortLocked()
}

func (c *ChunkReceiver) abortLocked() error {
	c.finished = true
	var firstErr error
	if c.file != nil {
		if err := c.file.Close(); err != nil {
			firstErr = err
		}
		c.file = nil
	}
	if c.tmpPath != "" {
		if err := os.Remove(c.tmpPath); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
		c.tmpPath = ""
	}
	return firstErr
}
