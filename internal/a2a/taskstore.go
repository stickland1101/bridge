package a2a

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
)

// TaskStore is the official a2a-go pluggable task store contract. Do not add
// another task-storage abstraction: the a2a server takes a taskstore.Store.
type TaskStore = taskstore.Store

// FileTaskStore is the control-plane durable TaskStore. Each task is one JSON
// file under Dir, written with an atomic rename. The SDK's InMemory store is a
// test double only.
type FileTaskStore struct {
	dir  string
	auth taskstore.Authenticator
	now  func() time.Time
	mu   sync.Mutex
}

var _ taskstore.Store = (*FileTaskStore)(nil)

type taskRecord struct {
	Task        *a2a.Task             `json:"task"`
	Version     taskstore.TaskVersion `json:"version"`
	User        string                `json:"user"`
	LastUpdated time.Time             `json:"lastUpdated"`
}

// NewFileTaskStore opens a durable task store. If auth is nil, the owner is
// the empty user and List will report ErrUnauthenticated, matching the SDK's
// in-memory defaults.
func NewFileTaskStore(dir string, auth taskstore.Authenticator) (*FileTaskStore, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("a2a: task store requires a directory")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, err
	}
	if auth == nil {
		auth = func(context.Context) (string, error) { return "", nil }
	}
	return &FileTaskStore{dir: abs, auth: auth, now: time.Now}, nil
}

// Dir is the task directory.
func (s *FileTaskStore) Dir() string { return s.dir }

func (s *FileTaskStore) path(taskID a2a.TaskID) string {
	sum := sha256.Sum256([]byte(taskID))
	return filepath.Join(s.dir, hex.EncodeToString(sum[:])+".json")
}

func validateTaskShape(task *a2a.Task) error {
	if task == nil {
		return fmt.Errorf("%w: nil task", a2a.ErrInvalidRequest)
	}
	if task.ID == "" {
		return fmt.Errorf("%w: task has no id", a2a.ErrInvalidRequest)
	}
	if task.ContextID == "" {
		return fmt.Errorf("%w: task %s has no contextId", a2a.ErrInvalidRequest, task.ID)
	}
	return nil
}

func cloneTask(task *a2a.Task) (*a2a.Task, error) {
	raw, err := json.Marshal(task)
	if err != nil {
		return nil, err
	}
	var out a2a.Task
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *FileTaskStore) load(taskID a2a.TaskID) (*taskRecord, error) {
	raw, err := os.ReadFile(s.path(taskID))
	if errors.Is(err, os.ErrNotExist) {
		return nil, a2a.ErrTaskNotFound
	}
	if err != nil {
		return nil, err
	}
	var rec taskRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("a2a: corrupt task record %s: %w", taskID, err)
	}
	if rec.Task == nil {
		return nil, fmt.Errorf("a2a: corrupt task record %s: missing task", taskID)
	}
	return &rec, nil
}

func (s *FileTaskStore) save(rec *taskRecord) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, ".task-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, s.path(rec.Task.ID)); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// Create implements taskstore.Store.
func (s *FileTaskStore) Create(ctx context.Context, task *a2a.Task) (taskstore.TaskVersion, error) {
	if err := validateTaskShape(task); err != nil {
		return taskstore.TaskVersionMissing, err
	}
	user, err := s.auth(ctx)
	if err != nil {
		return taskstore.TaskVersionMissing, fmt.Errorf("a2a: task store auth: %w", err)
	}
	copyTask, err := cloneTask(task)
	if err != nil {
		return taskstore.TaskVersionMissing, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.load(task.ID); err == nil {
		return taskstore.TaskVersionMissing, taskstore.ErrTaskAlreadyExists
	} else if !errors.Is(err, a2a.ErrTaskNotFound) {
		return taskstore.TaskVersionMissing, err
	}
	version := taskstore.TaskVersion(1)
	if err := s.save(&taskRecord{Task: copyTask, Version: version, User: user, LastUpdated: s.now()}); err != nil {
		return taskstore.TaskVersionMissing, err
	}
	return version, nil
}

// Update implements taskstore.Store with optimistic concurrency control.
func (s *FileTaskStore) Update(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
	if req == nil || req.Task == nil {
		return taskstore.TaskVersionMissing, fmt.Errorf("%w: nil update", a2a.ErrInvalidRequest)
	}
	if err := validateTaskShape(req.Task); err != nil {
		return taskstore.TaskVersionMissing, err
	}
	user, err := s.auth(ctx)
	if err != nil {
		return taskstore.TaskVersionMissing, fmt.Errorf("a2a: task store auth: %w", err)
	}
	copyTask, err := cloneTask(req.Task)
	if err != nil {
		return taskstore.TaskVersionMissing, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.load(req.Task.ID)
	if err != nil {
		return taskstore.TaskVersionMissing, err
	}
	if rec.User != user {
		return taskstore.TaskVersionMissing, a2a.ErrTaskNotFound
	}
	if req.PrevVersion != taskstore.TaskVersionMissing && req.PrevVersion != rec.Version {
		return taskstore.TaskVersionMissing, taskstore.ErrConcurrentModification
	}
	rec.Task = copyTask
	rec.Version++
	rec.LastUpdated = s.now()
	if err := s.save(rec); err != nil {
		return taskstore.TaskVersionMissing, err
	}
	return rec.Version, nil
}

// Get implements taskstore.Store.
func (s *FileTaskStore) Get(ctx context.Context, taskID a2a.TaskID) (*taskstore.StoredTask, error) {
	user, err := s.auth(ctx)
	if err != nil {
		return nil, fmt.Errorf("a2a: task store auth: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.load(taskID)
	if err != nil {
		return nil, err
	}
	if rec.User != user {
		return nil, a2a.ErrTaskNotFound
	}
	task, err := cloneTask(rec.Task)
	if err != nil {
		return nil, err
	}
	return &taskstore.StoredTask{Task: task, Version: rec.Version, User: rec.User}, nil
}

// List implements taskstore.Store.
func (s *FileTaskStore) List(ctx context.Context, req *a2a.ListTasksRequest) (*a2a.ListTasksResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("%w: nil list request", a2a.ErrInvalidRequest)
	}
	user, err := s.auth(ctx)
	if err != nil || user == "" {
		return nil, a2a.ErrUnauthenticated
	}
	pageSize := req.PageSize
	if pageSize == 0 {
		pageSize = 50
	} else if pageSize < 1 || pageSize > 100 {
		return nil, fmt.Errorf("page size must be between 1 and 100 inclusive, got %d: %w", pageSize, a2a.ErrInvalidRequest)
	}

	s.mu.Lock()
	records, err := s.all()
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}

	filtered := make([]*taskRecord, 0, len(records))
	for _, rec := range records {
		if rec.User != user {
			continue
		}
		if req.ContextID != "" && rec.Task.ContextID != req.ContextID {
			continue
		}
		if req.Status != a2a.TaskStateUnspecified && rec.Task.Status.State != req.Status {
			continue
		}
		if req.StatusTimestampAfter != nil && rec.Task.Status.Timestamp != nil &&
			rec.Task.Status.Timestamp.Before(*req.StatusTimestampAfter) {
			continue
		}
		filtered = append(filtered, rec)
	}
	sort.Slice(filtered, func(i, j int) bool {
		if !filtered[i].LastUpdated.Equal(filtered[j].LastUpdated) {
			return filtered[i].LastUpdated.After(filtered[j].LastUpdated)
		}
		return filtered[i].Task.ID > filtered[j].Task.ID
	})
	total := len(filtered)

	page := filtered
	if req.PageToken != "" {
		cursorTime, cursorID, err := decodeTaskPageToken(req.PageToken)
		if err != nil {
			return nil, err
		}
		start := sort.Search(len(filtered), func(i int) bool {
			rec := filtered[i]
			if !rec.LastUpdated.Equal(cursorTime) {
				return rec.LastUpdated.Before(cursorTime)
			}
			return rec.Task.ID < cursorID
		})
		page = filtered[start:]
	}
	var next string
	if pageSize >= len(page) {
		pageSize = len(page)
	} else {
		last := page[pageSize-1]
		next = encodeTaskPageToken(last.LastUpdated, last.Task.ID)
	}
	page = page[:pageSize]

	out := make([]*a2a.Task, 0, len(page))
	historyLength := 100
	if req.HistoryLength != nil {
		historyLength = *req.HistoryLength
	}
	for _, rec := range page {
		task, err := cloneTask(rec.Task)
		if err != nil {
			return nil, err
		}
		if historyLength <= 0 {
			task.History = []*a2a.Message{}
		} else if len(task.History) > historyLength {
			task.History = task.History[len(task.History)-historyLength:]
		}
		if !req.IncludeArtifacts {
			task.Artifacts = nil
		}
		out = append(out, task)
	}
	return &a2a.ListTasksResponse{
		Tasks:         out,
		TotalSize:     total,
		PageSize:      pageSize,
		NextPageToken: next,
	}, nil
}

func (s *FileTaskStore) all() ([]*taskRecord, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	records := make([]*taskRecord, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.dir, e.Name()))
		if err != nil {
			return nil, err
		}
		var rec taskRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return nil, fmt.Errorf("a2a: corrupt task record %s: %w", e.Name(), err)
		}
		if rec.Task == nil {
			continue
		}
		records = append(records, &rec)
	}
	return records, nil
}

func encodeTaskPageToken(t time.Time, id a2a.TaskID) string {
	return base64.URLEncoding.EncodeToString([]byte(t.Format(time.RFC3339Nano) + "_" + string(id)))
}

func decodeTaskPageToken(token string) (time.Time, a2a.TaskID, error) {
	raw, err := base64.URLEncoding.DecodeString(token)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("%w: bad page token", a2a.ErrParseError)
	}
	parts := strings.SplitN(string(raw), "_", 2)
	if len(parts) != 2 {
		return time.Time{}, "", fmt.Errorf("%w: bad page token", a2a.ErrParseError)
	}
	ts, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return time.Time{}, "", fmt.Errorf("%w: bad page token time", a2a.ErrParseError)
	}
	return ts, a2a.TaskID(parts[1]), nil
}
