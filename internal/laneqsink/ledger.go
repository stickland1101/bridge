package laneqsink

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/stickland1101/bridge/internal/fslock"
)

// Record is one persisted sink accounting row. It never stores the full task
// prompt: only dispatch_id, first <=80 runes, byte count and SHA-256.
type Record struct {
	Seq           int64   `json:"seq"`
	Time          string  `json:"ts"`
	DispatchID    string  `json:"dispatch_id"`
	TicketID      string  `json:"ticket_id,omitempty"`
	Mode          string  `json:"mode"`
	Outcome       string  `json:"outcome"`
	HTTPStatus    int     `json:"http_status"`
	RetryAfter    int     `json:"retry_after,omitempty"`
	ExternalID    string  `json:"external_id,omitempty"`
	AgentType     string  `json:"agent_type,omitempty"`
	WorkingDir    string  `json:"working_dir,omitempty"`
	Project       string  `json:"project,omitempty"`
	FolderID      int     `json:"folder_id,omitempty"`
	LockResult    string  `json:"lock_result,omitempty"`
	ModelReq      string  `json:"model_requested,omitempty"`
	Model         Binding `json:"model"`
	PromptHead    string  `json:"prompt_head,omitempty"`
	PromptBytes   int     `json:"prompt_bytes,omitempty"`
	PromptSHA256  string  `json:"prompt_sha256,omitempty"`
	SpawnVerified bool    `json:"spawn_verified"`
	Detail        string  `json:"detail,omitempty"`
	Memoizable    bool    `json:"memoizable"`
	ResponseBody  string  `json:"response_body,omitempty"`
}

func DefaultLedgerPath(home string) string {
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return filepath.Join(home, ".local", "state", "bridge", "laneq-sink.jsonl")
}

// ReadRecords reads persisted ledger rows in chronological order. limit<=0
// returns all rows; a positive limit returns the last N rows.
func ReadRecords(path string, limit int) ([]Record, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var out []Record
	sc := bufio.NewScanner(f)
	// Ledger lines are small (no prompt text), but allow generous room.
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec Record
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		out = append(out, rec)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

type ledger struct {
	path string
	mu   sync.Mutex
	seq  int64
	memo map[string]Record
}

func openLedger(path string) (*ledger, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("laneqsink: ledger path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create ledger dir: %w", err)
	}
	l := &ledger{path: path, memo: map[string]Record{}}
	recs, err := ReadRecords(path, 0)
	if err != nil {
		return nil, fmt.Errorf("read ledger: %w", err)
	}
	for _, rec := range recs {
		if rec.Seq > l.seq {
			l.seq = rec.Seq
		}
		if rec.Memoizable && rec.DispatchID != "" {
			l.memo[rec.DispatchID] = rec
		}
	}
	// Ensure the file exists with restrictive permissions.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open ledger: %w", err)
	}
	_ = f.Close()
	return l, nil
}

func (l *ledger) Lookup(dispatchID string) (Record, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, ok := l.memo[dispatchID]
	return rec, ok
}

func (l *ledger) Append(rec Record) (Record, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	rec.Seq = l.seq
	if rec.Time == "" {
		rec.Time = time.Now().UTC().Format(time.RFC3339Nano)
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return Record{}, err
	}
	line = append(line, '\n')
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_RDWR, 0o600)
	if err != nil {
		return Record{}, err
	}
	if err := fslock.Lock(f, true); err != nil {
		_ = f.Close()
		return Record{}, err
	}
	_, werr := f.Write(line)
	if werr == nil {
		werr = f.Sync()
	}
	_ = fslock.Unlock(f)
	_ = f.Close()
	if werr != nil {
		return Record{}, werr
	}
	if rec.Memoizable && rec.DispatchID != "" {
		l.memo[rec.DispatchID] = rec
	}
	return rec, nil
}
