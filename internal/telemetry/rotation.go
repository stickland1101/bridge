// Package telemetry defines the read-only executor memory telemetry contract.
//
// Executor telemetry records are emitted as JSONL lines in executor-telemetry.jsonl.
// When the base file exceeds size or age thresholds it is rotated (renamed to
// executor-telemetry.<n>.jsonl) and a fresh base file is opened. Consumers read
// the whole sequence (rotated files by index ascending, then the current base
// file) so no record is lost across rotation.
package telemetry

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// JSONLRotator is a self-contained JSONL rotator for executor telemetry
// records. Records are appended as single JSON lines to the base file
// (<dir>/executor-telemetry.jsonl). When the base file's size exceeds
// MaxSize or its mtime is older than MaxAge, the base file is renamed to
// executor-telemetry.<n>.jsonl (n starting at 1) and a fresh base file is
// opened. A forced Rotate renames the base file regardless of thresholds.
//
// Consumers should use ReadAllRecords on the same directory to read every
// retained record regardless of rotation; files are read in index order
// (oldest rotated first) followed by the current base file.
//
// Zero value is not usable; use NewJSONLRotator.
type JSONLRotator struct {
	dir     string
	base    string
	maxSize int64
	maxAge  time.Duration
	nextIdx int
}

// NewJSONLRotator builds a rotator for files under dir. maxSize == 0 disables
// size rotation; maxAge == 0 disables age rotation. base must end with .jsonl.
func NewJSONLRotator(dir, base string, maxSize int64, maxAge time.Duration) *JSONLRotator {
	if base == "" {
		base = DefaultJSONLBaseName
	}
	if !strings.HasSuffix(base, ".jsonl") {
		base = base + ".jsonl"
	}
	return &JSONLRotator{
		dir:     dir,
		base:    base,
		maxSize: maxSize,
		maxAge:  maxAge,
	}
}

// DefaultJSONLBaseName is the default executor telemetry JSONL base name.
const DefaultJSONLBaseName = "executor-telemetry.jsonl"

// basePath returns the full path of the current base file.
func (r *JSONLRotator) basePath() string {
	return filepath.Join(r.dir, r.base)
}

// rotatePath returns the full path of the n-th rotated file.
func (r *JSONLRotator) rotatePath(n int) string {
	return filepath.Join(r.dir, defaultRotatedName(n))
}

func defaultRotatedName(n int) string {
	return "executor-telemetry." + strconv.Itoa(n) + ".jsonl"
}

// ensureBase creates the base file if it does not exist.
func (r *JSONLRotator) ensureBase() error {
	if err := os.MkdirAll(r.dir, 0o755); err != nil {
		return err
	}
	base := r.basePath()
	if _, err := os.Stat(base); err == nil {
		// already exists: derive next free index from existing rotated files.
		idxs, err := r.indexFiles()
		if err != nil {
			return err
		}
		if len(idxs) > 0 {
			r.nextIdx = idxs[len(idxs)-1] + 1
		} else {
			r.nextIdx = 1
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.Create(base)
	if err != nil {
		return err
	}
	f.Close()
	r.nextIdx = 1
	return nil
}

// Append writes one JSON line for rec to the current base file. It rotates
// the base file first if the size or age threshold has been reached.
func (r *JSONLRotator) Append(rec Record) error {
	if err := r.ensureBase(); err != nil {
		return err
	}

	// Check age: stat the base file; if older than maxAge, rotate before append.
	if r.maxAge > 0 {
		st, err := os.Stat(r.basePath())
		if err == nil && !st.IsDir() && time.Since(st.ModTime()) > r.maxAge {
			if err := r.rotate(); err != nil {
				return err
			}
		}
	}

	// Check size: if current base exceeds maxSize, rotate before append.
	if r.maxSize > 0 {
		st, err := os.Stat(r.basePath())
		if err == nil && st.Size() >= r.maxSize {
			if err := r.rotate(); err != nil {
				return err
			}
		}
	}

	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(r.basePath(), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(line); err != nil {
		return err
	}
	if _, err := f.Write([]byte("\n")); err != nil {
		return err
	}
	return nil
}

// rotate renames the current base file to executor-telemetry.<n>.jsonl and
// starts a new empty base file.
func (r *JSONLRotator) rotate() error {
	base := r.basePath()
	// if base doesn't exist yet there is nothing to rotate.
	if _, err := os.Stat(base); errors.Is(err, os.ErrNotExist) {
		f, err := os.Create(base)
		if err != nil {
			return err
		}
		f.Close()
		return nil
	} else if err != nil {
		return err
	}
	dst := r.rotatePath(r.nextIdx)
	if err := os.Rename(base, dst); err != nil {
		return err
	}
	f, err := os.Create(base)
	if err != nil {
		return err
	}
	f.Close()
	r.nextIdx++
	return nil
}

// Rotate forces an immediate rotation of the current base file regardless
// of thresholds. Safe to call when no base file exists.
func (r *JSONLRotator) Rotate() error {
	return r.rotate()
}

// Record is one executor telemetry observation serialisable as one JSONL line.
// Fields mirror telemetry.Snapshot plus the control-plane receive time.
type Record struct {
	Backend        string   `json:"backend"`
	ObservedAtMS   int64    `json:"observed_at_ms"`
	CapturedAtMS   *int64   `json:"captured_at_ms"`
	Source         string   `json:"source"`
	Synthetic      bool     `json:"synthetic,omitempty"`
	MemTotalMB     *int64   `json:"mem_total_mb"`
	MemAvailMB     *int64   `json:"mem_avail_mb"`
	Load1          *float64 `json:"load1"`
	ACPSessions    *int64   `json:"acp_sessions"`
	EstimatedMemMB *int64   `json:"estimated_mem_mb,omitempty"`
}

// indexFiles returns existing rotated file indexes, sorted ascending.
func (r *JSONLRotator) indexFiles() ([]int, error) {
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []int
	prefix := "executor-telemetry."
	suffix := ".jsonl"
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
			continue
		}
		middle := strings.TrimSuffix(strings.TrimPrefix(name, prefix), suffix)
		n, err := strconv.Atoi(middle)
		if err != nil {
			continue
		}
		out = append(out, n)
	}
	sort.Ints(out)
	return out, nil
}

// ReadAllRecords reads every retained record from the directory, returning
// them in log order: rotated files by ascending index (oldest first), then
// the current base file. Missing directory returns empty (no error).
func ReadAllRecords(dir string) ([]Record, error) {
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	files := rIndexFiles(dir)

	var out []Record
	for _, p := range files {
		recs, err := readRecordsFile(p)
		if err != nil {
			// Never silently drop a retained file: a corrupt/unreadable
			// segment means the consumer's view is incomplete.
			return out, fmt.Errorf("read telemetry segment %s: %w", p, err)
		}
		out = append(out, recs...)
	}
	return out, nil
}

// rIndexFiles lists executor-telemetry*.jsonl files under dir in consumption
// order: rotated files (executor-telemetry.<n>.jsonl) ascending by index,
// then the base file (executor-telemetry.jsonl) last.
func rIndexFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	type fi struct {
		index int // rotated index; -1 for base
		path  string
	}
	var files []fi
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "executor-telemetry") || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		idx := -1
		if strings.HasPrefix(name, "executor-telemetry.") {
			middle := strings.TrimSuffix(strings.TrimPrefix(name, "executor-telemetry."), ".jsonl")
			if n, err := strconv.Atoi(middle); err == nil {
				idx = n
			}
		}
		files = append(files, fi{index: idx, path: filepath.Join(dir, name)})
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].index == -1 {
			return false
		}
		if files[j].index == -1 {
			return true
		}
		return files[i].index < files[j].index
	})
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.path)
	}
	return out
}

// fileIndex returns the rotation index of a file path: base file -> -1,
// executor-telemetry.<n>.jsonl -> n.
func fileIndex(path string) int {
	base := filepath.Base(path)
	if base == DefaultJSONLBaseName {
		return -1
	}
	prefix := "executor-telemetry."
	suffix := ".jsonl"
	if !strings.HasPrefix(base, prefix) || !strings.HasSuffix(base, suffix) {
		return -1
	}
	middle := strings.TrimSuffix(strings.TrimPrefix(base, prefix), suffix)
	n, err := strconv.Atoi(middle)
	if err != nil {
		return -1
	}
	return n
}

// readRecordsFile reads a JSONL file of Record objects, tolerating a
// trailing partial line (a line without a terminating newline is still
// accepted if it parses as JSON).
func readRecordsFile(path string) ([]Record, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []Record
	dec := json.NewDecoder(strings.NewReader(string(data)))
	for {
		var rec Record
		if err := dec.Decode(&rec); err != nil {
			if err == io.EOF {
				break
			}
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

// bufioScannerReadRecordsFile reads a JSONL file line-by-line using bufio,
// skipping unparseable lines. Used by the consumer path where full
// robustness matters.
func bufioScannerReadRecordsFile(path string) ([]Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Record
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec Record
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		out = append(out, rec)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// Ensure types are referenced so they survive dead-code elimination.
var _ = Record{}
