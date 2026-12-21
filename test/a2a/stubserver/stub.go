package stubserver

import (
	"context"
	"encoding/gob"
	"encoding/json"
	"fmt"
	"iter"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
)

// MetadataKey is the request-metadata key that carries golden-task instructions.
const MetadataKey = "x-bridge-golden"

// ApprovalKey is checked on the message that continues an INPUT_REQUIRED task.
const ApprovalKey = "x-bridge-approval"

// Artifact kind markers, set on artifact metadata so clients do not need to
// guess from MIME types.
const (
	ArtifactKindKey  = "x-bridge-artifact"
	ArtifactResult   = "golden-result"
	ArtifactPatch    = "patch"
	ArtifactManifest = "manifest"
)

// GoldenRequest is the documented golden-task instruction contract. A real
// a2a-server backend must accept the same metadata shape, which is the
// integration point between this stub and the production server.
type GoldenRequest struct {
	Op              string `json:"op"`
	Workspace       string `json:"workspace,omitempty"`
	File            string `json:"file,omitempty"`
	Find            string `json:"find,omitempty"`
	Replace         string `json:"replace,omitempty"`
	TestCmd         string `json:"testCmd,omitempty"`
	RequireApproval bool   `json:"requireApproval,omitempty"`
	DelayMs         int    `json:"delayMs,omitempty"`
}

// Server is a running stub A2A server.
type Server struct {
	URL      string
	CardURL  string
	httpSrv  *http.Server
	listener net.Listener
	exec     *executor
}

// Config configures a stub server.
type Config struct {
	// Addr is the listen address, e.g. "127.0.0.1:0". Defaults to "127.0.0.1:0".
	Addr string
	// BaseDir restricts golden-task workspaces to directories under it.
	// Defaults to the OS temp dir.
	BaseDir string
	// Name is the agent card name.
	Name string
}

// Start launches the server on a background goroutine and returns once it is
// accepting connections.
func Start(cfg Config) (*Server, error) {
	if cfg.Addr == "" {
		cfg.Addr = "127.0.0.1:0"
	}
	if cfg.BaseDir == "" {
		cfg.BaseDir = os.TempDir()
	}
	if cfg.Name == "" {
		cfg.Name = "bridge-golden-stub"
	}
	absBase, err := filepath.Abs(cfg.BaseDir)
	if err != nil {
		return nil, err
	}

	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return nil, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	card := buildCard(baseURL, cfg.Name)

	exec := &executor{baseDir: absBase, pending: make(map[a2a.TaskID]GoldenRequest)}
	handler := a2asrv.NewHandler(exec)

	mux := http.NewServeMux()
	mux.Handle("/", a2asrv.NewJSONRPCHandler(handler))
	mux.Handle(a2asrv.WellKnownAgentCardPath, a2asrv.NewStaticAgentCardHandler(card))

	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()

	return &Server{
		URL:      baseURL,
		CardURL:  baseURL + a2asrv.WellKnownAgentCardPath,
		httpSrv:  srv,
		listener: ln,
		exec:     exec,
	}, nil
}

// Close stops the server.
func (s *Server) Close() error {
	return s.httpSrv.Close()
}

func buildCard(baseURL, name string) *a2a.AgentCard {
	return &a2a.AgentCard{
		Name:        name,
		Description: "Minimal A2A 1.0 stub for the bridge conformance and golden-task harness. Fake executor, no ACP backend.",
		Version:     "0.1.0-stub",
		SupportedInterfaces: []*a2a.AgentInterface{
			a2a.NewAgentInterface(baseURL, a2a.TransportProtocolJSONRPC),
		},
		DefaultInputModes:  []string{"text/plain", "application/json"},
		DefaultOutputModes: []string{"text/plain", "application/json"},
		Capabilities:       a2a.AgentCapabilities{Streaming: true},
		Skills: []a2a.AgentSkill{
			{
				ID:          "golden-task",
				Name:        "Golden task (edit file -> run tests -> patch artifact)",
				Description: "Edits one file, runs the configured test command and returns patch + manifest artifacts.",
				Tags:        []string{"golden", "conformance"},
				Examples:    []string{"edit calc.go and run go test"},
			},
			{
				ID:          "echo",
				Name:        "Echo",
				Description: "Echoes the request text back inside a completed task.",
				Tags:        []string{"echo"},
				Examples:    []string{"hello"},
			},
		},
	}
}

// The a2a-go in-memory TaskStore persists tasks with gob, so concrete types
// placed in data parts must be registered.
func init() {
	gob.Register(GoldenResult{})
	gob.Register(Manifest{})
	gob.Register(Entry{})
}

type executor struct {
	baseDir string

	mu      sync.Mutex
	pending map[a2a.TaskID]GoldenRequest
}

var _ a2asrv.AgentExecutor = (*executor)(nil)

func (e *executor) Execute(_ context.Context, ec *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		if ec.StoredTask == nil {
			if !yield(a2a.NewSubmittedTask(ec, ec.Message), nil) {
				return
			}
		}

		req, ok := parseGoldenRequest(ec)
		if !ok && ec.StoredTask != nil && ec.StoredTask.Status.State == a2a.TaskStateInputRequired {
			e.mu.Lock()
			pending, found := e.pending[ec.TaskID]
			e.mu.Unlock()
			if found {
				req, ok = pending, true
			}
		}
		if !ok {
			e.echo(ec, yield)
			return
		}

		switch req.Op {
		case "edit_and_test":
			e.editAndTest(ec, req, yield)
		case "long_task":
			e.longTask(ec, req, yield)
		default:
			e.echo(ec, yield)
		}
	}
}

func (e *executor) Cancel(_ context.Context, ec *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateCanceled, nil), nil)
	}
}

func (e *executor) echo(ec *a2asrv.ExecutorContext, yield func(a2a.Event, error) bool) {
	if !yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateWorking, nil), nil) {
		return
	}
	text := messageText(ec.Message)
	if text == "" {
		text = "echo"
	}
	if !yield(a2a.NewArtifactEvent(ec, a2a.NewTextPart(text)), nil) {
		return
	}
	yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateCompleted, nil), nil)
}

func (e *executor) longTask(ec *a2asrv.ExecutorContext, req GoldenRequest, yield func(a2a.Event, error) bool) {
	if !yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateWorking, nil), nil) {
		return
	}
	delay := time.Duration(req.DelayMs) * time.Millisecond
	if delay <= 0 {
		delay = 500 * time.Millisecond
	}
	// Intentionally not tied to the request context: the task must be able to
	// finish after the client's SSE connection drops, so a reconnecting client
	// can recover the terminal state via SubscribeToTask or GetTask.
	time.Sleep(delay)
	if !yield(a2a.NewArtifactEvent(ec, a2a.NewTextPart("long task finished")), nil) {
		return
	}
	yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateCompleted, nil), nil)
}

func (e *executor) editAndTest(ec *a2asrv.ExecutorContext, req GoldenRequest, yield func(a2a.Event, error) bool) {
	if !yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateWorking, nil), nil) {
		return
	}

	ws, err := e.resolveWorkspace(req.Workspace)
	if err != nil {
		yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateFailed, failureMessage(err)), nil)
		return
	}

	// First turn with approval required: park the request and ask for input.
	if ec.StoredTask == nil && req.RequireApproval {
		e.mu.Lock()
		e.pending[ec.TaskID] = req
		e.mu.Unlock()
		msg := a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("approval required: reply with x-bridge-approval=true"))
		yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateInputRequired, msg), nil)
		return
	}

	// Continuation turn after INPUT_REQUIRED.
	if ec.StoredTask != nil && ec.StoredTask.Status.State == a2a.TaskStateInputRequired {
		if !approvalGiven(ec) {
			msg := a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("still waiting for x-bridge-approval=true"))
			yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateInputRequired, msg), nil)
			return
		}
		e.mu.Lock()
		if pending, ok := e.pending[ec.TaskID]; ok {
			req = pending
		}
		delete(e.pending, ec.TaskID)
		e.mu.Unlock()
	}

	result, manifest, patch, err := e.runGolden(ec, ws, req)
	if err != nil {
		yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateFailed, failureMessage(err)), nil)
		return
	}

	if !yield(withKind(a2a.NewArtifactEvent(ec, a2a.NewDataPart(result)), ArtifactResult, "golden result"), nil) {
		return
	}
	patchPart := a2a.NewTextPart(patch)
	patchPart.Filename = "golden.patch"
	patchPart.MediaType = "text/x-diff"
	if !yield(withKind(a2a.NewArtifactEvent(ec, patchPart), ArtifactPatch, "unified diff"), nil) {
		return
	}
	if !yield(withKind(a2a.NewArtifactEvent(ec, a2a.NewDataPart(manifest)), ArtifactManifest, "workspace manifest"), nil) {
		return
	}

	state := a2a.TaskStateCompleted
	if !result.Green {
		state = a2a.TaskStateFailed
	}
	yield(a2a.NewStatusUpdateEvent(ec, state, nil), nil)
}

// GoldenResult is the JSON payload of the golden-result artifact.
type GoldenResult struct {
	OK                   bool     `json:"ok"`
	Green                bool     `json:"green"`
	File                 string   `json:"file"`
	Changed              []string `json:"changed"`
	Resumed              bool     `json:"resumed"`
	PriorManifestPresent bool     `json:"priorManifestPresent"`
	PriorManifestIntact  bool     `json:"priorManifestIntact"`
	PriorMissing         []string `json:"priorMissing,omitempty"`
	TestOutput           string   `json:"testOutput"`
	Workspace            string   `json:"workspace"`
}

func (e *executor) runGolden(ec *a2asrv.ExecutorContext, ws string, req GoldenRequest) (*GoldenResult, *Manifest, string, error) {
	if req.File == "" {
		return nil, nil, "", fmt.Errorf("golden request: file is required")
	}
	rel, err := safeRelPath(req.File)
	if err != nil {
		return nil, nil, "", err
	}
	if req.Find == "" {
		return nil, nil, "", fmt.Errorf("golden request: find is required")
	}

	result := &GoldenResult{File: rel, Workspace: ws, Changed: []string{}}

	// Rotation/resume: a workspace restored by a new lease still carries the
	// previous manifest. Verify it before extending it.
	prev, err := LoadManifest(ws)
	var mergedFiles []Entry
	if err == nil && prev != nil {
		result.Resumed = true
		result.PriorManifestPresent = true
		result.PriorMissing = prev.Verify(ws)
		result.PriorManifestIntact = len(result.PriorMissing) == 0
		mergedFiles = prev.Files
	} else if err != nil && !os.IsNotExist(err) {
		return nil, nil, "", fmt.Errorf("load manifest: %w", err)
	}

	target := filepath.Join(ws, filepath.FromSlash(rel))
	orig, err := os.ReadFile(target)
	if err != nil {
		return nil, nil, "", fmt.Errorf("read %s: %w", rel, err)
	}
	if !strings.Contains(string(orig), req.Find) {
		return nil, nil, "", fmt.Errorf("find string not present in %s", rel)
	}
	updated := strings.Replace(string(orig), req.Find, req.Replace, 1)
	if err := os.WriteFile(target, []byte(updated), 0o644); err != nil {
		return nil, nil, "", fmt.Errorf("write %s: %w", rel, err)
	}
	result.Changed = append(result.Changed, rel)

	patch := UnifiedDiff(rel, orig, []byte(updated))

	result.Green = true
	if req.TestCmd != "" {
		out, err := runTestCmd(ws, req.TestCmd)
		result.TestOutput = out
		if err != nil {
			result.Green = false
		}
	}
	result.OK = result.Green

	entries := MergeEntries(mergedFiles, mustEntry(target, rel))
	manifest := &Manifest{
		Version:     ManifestVersion,
		ContextID:   ec.ContextID,
		Files:       entries,
		PatchSHA256: SHA256Hex([]byte(patch)),
	}
	if err := SaveManifest(ws, manifest); err != nil {
		return nil, nil, "", fmt.Errorf("save manifest: %w", err)
	}
	return result, manifest, patch, nil
}

func mustEntry(absPath, rel string) Entry {
	sum, size, err := HashFile(absPath)
	if err != nil {
		return Entry{Path: rel}
	}
	return Entry{Path: rel, SHA256: sum, Size: size}
}

func (e *executor) resolveWorkspace(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("golden request: workspace is required (stub-only; a real server derives it from the session)")
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(e.baseDir, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("workspace %q escapes base dir %q", abs, e.baseDir)
	}
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("workspace %q is not a directory", abs)
	}
	return abs, nil
}

func safeRelPath(p string) (string, error) {
	clean := filepath.ToSlash(filepath.Clean(p))
	if filepath.IsAbs(p) || strings.HasPrefix(clean, "../") || clean == ".." {
		return "", fmt.Errorf("unsafe file path %q", p)
	}
	return clean, nil
}

func runTestCmd(dir, cmdline string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", cmdline)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func parseGoldenRequest(ec *a2asrv.ExecutorContext) (GoldenRequest, bool) {
	var req GoldenRequest
	raw, ok := lookupMetadata(ec, MetadataKey)
	if !ok {
		return req, false
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return req, false
	}
	if err := json.Unmarshal(data, &req); err != nil {
		return req, false
	}
	return req, req.Op != ""
}

func lookupMetadata(ec *a2asrv.ExecutorContext, key string) (any, bool) {
	if ec.Metadata != nil {
		if v, ok := ec.Metadata[key]; ok {
			return v, true
		}
	}
	if ec.Message != nil && ec.Message.Metadata != nil {
		if v, ok := ec.Message.Metadata[key]; ok {
			return v, true
		}
	}
	return nil, false
}

func approvalGiven(ec *a2asrv.ExecutorContext) bool {
	if v, ok := lookupMetadata(ec, ApprovalKey); ok {
		switch b := v.(type) {
		case bool:
			return b
		case string:
			return b == "true" || b == "yes" || b == "1"
		}
	}
	text := strings.ToLower(messageText(ec.Message))
	return strings.Contains(text, "approve")
}

func messageText(m *a2a.Message) string {
	if m == nil {
		return ""
	}
	var b strings.Builder
	for _, p := range m.Parts {
		b.WriteString(p.Text())
	}
	return b.String()
}

func failureMessage(err error) *a2a.Message {
	return a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart(err.Error()))
}

func withKind(ev *a2a.TaskArtifactUpdateEvent, kind, desc string) *a2a.TaskArtifactUpdateEvent {
	ev.Artifact.Description = desc
	ev.Artifact.Metadata = map[string]any{ArtifactKindKey: kind}
	return ev
}
