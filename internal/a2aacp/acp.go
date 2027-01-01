// Package a2aacp implements the ACP stdio client used by a2a-server.
//
// It speaks Zed ACP JSON-RPC 2.0 over newline-delimited stdin/stdout and maps
// ACP sessions/updates onto the narrow a2aserver.ACPRunner seam:
//   - EnsureSession: initialize -> (optional authenticate) -> session/new
//   - RunTurn: session/prompt, streaming session/update notifications
//   - CancelTurn: session/cancel
//
// One adapter subprocess is kept per ACP session. Secrets are read from an
// optional 0600 env file and are never logged or included in errors in clear
// text; adapter stderr is captured through a redacting, length-bounded tail so
// Initialize/session failures remain diagnosable without leaking credentials.
package a2aacp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/stickland1101/bridge/internal/a2aserver"
	"github.com/stickland1101/bridge/internal/kit"
	"github.com/stickland1101/bridge/internal/tasklog"
)

// Config configures the ACP adapter client.
type Config struct {
	// Command is the ACP adapter executable (for example claude-agent-acp).
	Command string
	Args    []string
	// Env is an optional list of KEY=VALUE overrides inherited by the adapter.
	Env []string
	// EnvFile is an optional 0600 file with KEY=VALUE lines; its values override
	// Env. \n and \t escapes are expanded so multi-line header env vars work.
	EnvFile string
	// Cwd is the default session working directory.
	Cwd string
	// ModelOption, when set, is sent as session/set_config_option for configId
	// "model" after session/new (claude-agent-acp selects deepseek-flash with
	// the value "sonnet" in the bridge gateway setup).
	ModelOption string
	// AuthMethod, when set, triggers an ACP authenticate call after initialize.
	AuthMethod string
	// PermissionPolicy: approve-first (default), reject, or pause. "pause"
	// yields an INPUT_REQUIRED update but leaves the ACP request unanswered.
	PermissionPolicy string
	// Timeout bounds each individual ACP call (default 5m).
	Timeout time.Duration
	// Stderr, when set, receives redacted adapter stderr lines for operational
	// logs. The last 4 KiB (redacted) is always retained for failure diagnostics.
	Stderr io.Writer
}

var envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Runner is an a2aserver.ACPRRunner backed by real ACP adapter subprocesses.
type Runner struct {
	cfg      Config
	env      []string
	mu       sync.Mutex
	sessions map[string]*session
}

var _ a2aserver.ACPRunner = (*Runner)(nil)

// New validates cfg and returns a Runner. No adapter is spawned until the
// first EnsureSession call.
func New(cfg Config) (*Runner, error) {
	if strings.TrimSpace(cfg.Command) == "" {
		return nil, errors.New("a2aacp: adapter command is required")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 5 * time.Minute
	}
	switch cfg.PermissionPolicy {
	case "", "approve-first":
		cfg.PermissionPolicy = "approve-first"
	case "reject", "pause":
	default:
		return nil, fmt.Errorf("a2aacp: unknown permission policy %q", cfg.PermissionPolicy)
	}
	env := append([]string(nil), cfg.Env...)
	fileEnv, err := readEnvFile(cfg.EnvFile)
	if err != nil {
		return nil, err
	}
	env = mergeEnv(env, fileEnv)
	return &Runner{cfg: cfg, env: env, sessions: make(map[string]*session)}, nil
}

func readEnvFile(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("a2aacp: read -acp-env-file: %w", err)
	}
	repl := strings.NewReplacer(`\n`, "\n", `\t`, "\t", `\\`, `\`)
	var out []string
	for i, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || !envNameRe.MatchString(key) {
			// Report the line number only; the value may be a secret.
			return nil, fmt.Errorf("a2aacp: invalid -acp-env-file entry on line %d", i+1)
		}
		out = append(out, key+"="+repl.Replace(strings.TrimSpace(value)))
	}
	return out, nil
}

func mergeEnv(base, overrides []string) []string {
	m := make(map[string]string, len(base)+len(overrides))
	order := make([]string, 0, len(base)+len(overrides))
	for _, kv := range append(append([]string(nil), base...), overrides...) {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if _, seen := m[k]; !seen {
			order = append(order, k)
		}
		m[k] = v
	}
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+m[k])
	}
	return out
}

type session struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	reader *bufio.Reader
	// stderrTail captures the adapter's last stderr bytes (redacted on output).
	stderrTail     *tasklog.TailBuffer
	stderrFlushers []*tasklog.RedactingWriter
	// readMu serializes full response reads (only one in-flight request per
	// session). writeMu is separate so session/cancel can be sent while a
	// prompt stream is blocked reading updates.
	readMu  sync.Mutex
	writeMu sync.Mutex
	id      atomic.Int64
}

func (s *session) nextID() int64 { return s.id.Add(1) }

func (r *Runner) start(ctx context.Context, cwd string) (*session, error) {
	if cwd == "" {
		cwd = r.cfg.Cwd
	}
	cmd := exec.Command(r.cfg.Command, r.cfg.Args...)
	cmd.Dir = cwd
	if len(r.env) > 0 {
		cmd.Env = mergeEnv(os.Environ(), r.env)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("a2aacp: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("a2aacp: stdout pipe: %w", err)
	}
	// Adapter stderr used to be discarded outright because third-party agents
	// can print request headers and credentials there. Keep a redacted,
	// length-bounded tail instead: without it an Initialize failure is only
	// "adapter closed stdout" and the actual stderr error is lost.
	tail := tasklog.NewTail(4096)
	tailRed := tasklog.NewRedactingWriter(tail)
	flushers := []*tasklog.RedactingWriter{tailRed}
	var stderrDst io.Writer = tailRed
	if r.cfg.Stderr != nil {
		cfgRed := tasklog.NewRedactingWriter(r.cfg.Stderr)
		flushers = append(flushers, cfgRed)
		stderrDst = io.MultiWriter(tailRed, cfgRed)
	}
	cmd.Stderr = stderrDst
	if err := cmd.Start(); err != nil {
		// cmd.Start failed before spawn: no stderr produced. Classify exec
		// errors (missing binary/PATH/env) so callers get a stable code too.
		_ = stdin.Close()
		msg := err.Error()
		code := tasklog.ClassifyStderr(msg)
		if code == "" {
			code = "adapter_start_failed"
		}
		return nil, fmt.Errorf("a2aacp: start adapter: %w [error_code=%s]", err, code)
	}
	s := &session{cmd: cmd, stdin: stdin, reader: bufio.NewReader(stdout), stderrTail: tail, stderrFlushers: flushers}
	if err := s.initialize(ctx, r); err != nil {
		_ = s.close()
		return nil, s.annotate(err)
	}
	return s, nil
}

func (s *session) flushStderr() {
	for _, f := range s.stderrFlushers {
		if f != nil {
			_ = f.Flush()
		}
	}
}

func (s *session) stderrDiagnostic() string {
	if s == nil {
		return ""
	}
	s.flushStderr()
	tail := ""
	if s.stderrTail != nil {
		tail = tasklog.TailText(tasklog.RedactSecrets(s.stderrTail.String()), 4096)
	}
	tail = strings.TrimSpace(tail)
	if tail == "" {
		return ""
	}
	code := tasklog.ClassifyStderr(tail)
	if code == "" {
		code = "adapter_failed"
	}
	return fmt.Sprintf(" [error_code=%s stderr=%s]", code, tail)
}

func (s *session) annotate(err error) error {
	diag := s.stderrDiagnostic()
	if diag == "" {
		return err
	}
	return fmt.Errorf("%w%s", err, diag)
}

func (s *session) initialize(ctx context.Context, r *Runner) error {
	initParams := map[string]any{
		"protocolVersion":    1,
		"clientInfo":         map[string]any{"name": "bridge-a2a-server", "version": "1.0"},
		"clientCapabilities": map[string]any{},
	}
	if _, err := s.call(ctx, r.cfg.Timeout, "initialize", initParams); err != nil {
		return err
	}
	if err := s.notify("notifications/initialized", map[string]any{}); err != nil {
		return err
	}
	if r.cfg.AuthMethod != "" {
		if _, err := s.call(ctx, r.cfg.Timeout, "authenticate", map[string]any{"methodId": r.cfg.AuthMethod}); err != nil {
			return fmt.Errorf("a2aacp: authenticate: %w", err)
		}
	}
	return nil
}

// EnsureSession starts and initializes an adapter process, or reattaches to
// an existing session ID with session/load when the caller asks for a resume.
func (r *Runner) EnsureSession(ctx context.Context, req a2aserver.SessionRequest) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if req.ResumeSessionID != "" {
		if _, ok := r.sessions[req.ResumeSessionID]; ok {
			return req.ResumeSessionID, nil
		}
		s, err := r.start(ctx, req.Cwd)
		if err != nil {
			return "", err
		}
		params := map[string]any{"sessionId": req.ResumeSessionID, "cwd": kit.FirstNonEmpty(req.Cwd, r.cfg.Cwd), "mcpServers": []any{}}
		if _, err := s.call(ctx, r.cfg.Timeout, "session/load", params); err != nil {
			_ = s.close()
			return "", s.annotate(fmt.Errorf("a2aacp: session/load: %w", err))
		}
		// A reloaded session does not inherit the client-side model choice;
		// re-apply it so a resumed turn uses the same adapter configuration.
		if r.cfg.ModelOption != "" {
			mp := map[string]any{"sessionId": req.ResumeSessionID, "configId": "model", "value": r.cfg.ModelOption}
			if _, err := s.call(ctx, r.cfg.Timeout, "session/set_config_option", mp); err != nil {
				_ = s.close()
				return "", s.annotate(fmt.Errorf("a2aacp: session/set_config_option (resume): %w", err))
			}
		}
		r.sessions[req.ResumeSessionID] = s
		return req.ResumeSessionID, nil
	}

	s, err := r.start(ctx, req.Cwd)
	if err != nil {
		return "", err
	}
	params := map[string]any{"cwd": kit.FirstNonEmpty(req.Cwd, r.cfg.Cwd), "mcpServers": []any{}}
	raw, err := s.call(ctx, r.cfg.Timeout, "session/new", params)
	if err != nil {
		_ = s.close()
		return "", s.annotate(fmt.Errorf("a2aacp: session/new: %w", err))
	}
	var result struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(raw, &result); err != nil || result.SessionID == "" {
		_ = s.close()
		return "", s.annotate(errors.New("a2aacp: session/new returned no sessionId"))
	}
	if r.cfg.ModelOption != "" {
		mp := map[string]any{"sessionId": result.SessionID, "configId": "model", "value": r.cfg.ModelOption}
		if _, err := s.call(ctx, r.cfg.Timeout, "session/set_config_option", mp); err != nil {
			_ = s.close()
			return "", s.annotate(fmt.Errorf("a2aacp: session/set_config_option: %w", err))
		}
	}
	r.sessions[result.SessionID] = s
	return result.SessionID, nil
}

// RunTurn implements a2aserver.ACPRunner. The returned iterator owns the
// session's read lock until the prompt response arrives.
func (r *Runner) RunTurn(ctx context.Context, req a2aserver.TurnRequest) iter.Seq2[a2aserver.TurnUpdate, error] {
	return func(yield func(a2aserver.TurnUpdate, error) bool) {
		r.mu.Lock()
		s, ok := r.sessions[req.SessionID]
		r.mu.Unlock()
		if !ok {
			// A persisted SessionBinding outlives this process. Reattach with
			// session/load before failing the turn.
			sid, err := r.EnsureSession(ctx, a2aserver.SessionRequest{
				ContextID:       req.ContextID,
				Backend:         req.Backend,
				Cwd:             r.cfg.Cwd,
				ResumeSessionID: req.SessionID,
			})
			if err != nil {
				yield(a2aserver.TurnUpdate{}, fmt.Errorf("a2aacp: resume ACP session %q: %w", req.SessionID, err))
				return
			}
			r.mu.Lock()
			s, ok = r.sessions[sid]
			r.mu.Unlock()
			if !ok {
				yield(a2aserver.TurnUpdate{}, fmt.Errorf("a2aacp: resumed session %q is unavailable", sid))
				return
			}
		}

		s.readMu.Lock()
		defer s.readMu.Unlock()

		prompt := promptText(req)
		id := s.nextID()
		request := map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  "session/prompt",
			"params":  map[string]any{"sessionId": req.SessionID, "prompt": []any{map[string]any{"type": "text", "text": prompt}}},
		}
		if err := s.write(request); err != nil {
			yield(a2aserver.TurnUpdate{}, err)
			return
		}
		wantID := strconv.FormatInt(id, 10)
		for {
			line, err := s.readLine(ctx)
			if err != nil {
				yield(a2aserver.TurnUpdate{}, err)
				return
			}
			var msg rpcMessage
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				continue
			}
			if msg.Method != "" {
				if msg.Method == "session/request_permission" {
					update, err := r.handlePermission(s, msg, yield)
					if err != nil {
						yield(a2aserver.TurnUpdate{}, err)
						return
					}
					if update != nil && !yield(*update, nil) {
						return
					}
					continue
				}
				if msg.Method == "session/update" {
					for _, update := range parseUpdate(msg.Params) {
						if !yield(update, nil) {
							return
						}
					}
				}
				continue
			}
			if string(msg.ID) != wantID {
				continue
			}
			if msg.Error != nil {
				yield(a2aserver.TurnUpdate{}, fmt.Errorf("a2aacp: session/prompt: %s (code %d)", msg.Error.Message, msg.Error.Code))
			}
			return
		}
	}
}

func (r *Runner) handlePermission(s *session, msg rpcMessage, yield func(a2aserver.TurnUpdate, error) bool) (*a2aserver.TurnUpdate, error) {
	var params struct {
		Options []struct {
			OptionID string `json:"optionId"`
			Name     string `json:"name"`
		} `json:"options"`
		Title string `json:"title"`
	}
	_ = json.Unmarshal(msg.Params, &params)
	perm := &a2aserver.PermissionRequest{ID: string(msg.ID), Title: params.Title}
	for _, o := range params.Options {
		perm.Options = append(perm.Options, o.OptionID+":"+o.Name)
	}
	switch r.cfg.PermissionPolicy {
	case "pause":
		return &a2aserver.TurnUpdate{Permission: perm}, nil
	case "reject":
		return nil, s.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(msg.ID), "result": map[string]any{"outcome": map[string]any{"outcome": "rejected"}}})
	default:
		optionID := "allow"
		if len(params.Options) > 0 && params.Options[0].OptionID != "" {
			optionID = params.Options[0].OptionID
		}
		return nil, s.write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(msg.ID), "result": map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": optionID}}})
	}
}

// CancelTurn sends a best-effort ACP cancellation notification.
func (r *Runner) CancelTurn(_ context.Context, sessionID string) error {
	r.mu.Lock()
	s, ok := r.sessions[sessionID]
	r.mu.Unlock()
	if !ok {
		return fmt.Errorf("a2aacp: unknown ACP session %q", sessionID)
	}
	return s.notify("session/cancel", map[string]any{"sessionId": sessionID})
}

// Close terminates every adapter subprocess. It is intended for shutdown.
func (r *Runner) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var errs []error
	for id, s := range r.sessions {
		if err := s.close(); err != nil {
			errs = append(errs, fmt.Errorf("session %s: %w", id, err))
		}
		delete(r.sessions, id)
	}
	return errors.Join(errs...)
}

func (s *session) close() error {
	_ = s.notify("session/cancel", map[string]any{})
	if s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	_ = s.stdin.Close()
	_ = s.cmd.Wait()
	s.flushStderr()
	return nil
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

func (s *session) write(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("a2aacp: marshal request: %w", err)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.stdin.Write(append(raw, '\n')); err != nil {
		return fmt.Errorf("a2aacp: write request: %w", err)
	}
	return nil
}

func (s *session) notify(method string, params any) error {
	return s.write(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (s *session) call(ctx context.Context, timeout time.Duration, method string, params any) (json.RawMessage, error) {
	s.readMu.Lock()
	defer s.readMu.Unlock()
	id := s.nextID()
	if err := s.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	wantID := strconv.FormatInt(id, 10)
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		line, err := s.readLine(cctx)
		if err != nil {
			return nil, fmt.Errorf("a2aacp: %s: %w", method, err)
		}
		var msg rpcMessage
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		if msg.Method == "session/request_permission" {
			// During setup, approve the first option so initialization cannot
			// deadlock on an unexpected permission prompt.
			_ = s.write(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": "allow"}}})
			continue
		}
		if string(msg.ID) != wantID {
			continue
		}
		if msg.Error != nil {
			return nil, fmt.Errorf("a2aacp: %s: %s (code %d)", method, msg.Error.Message, msg.Error.Code)
		}
		return msg.Result, nil
	}
}

func (s *session) readLine(ctx context.Context) (string, error) {
	type result struct {
		line string
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := s.reader.ReadString('\n')
		ch <- result{line: strings.TrimSpace(line), err: err}
	}()
	select {
	case res := <-ch:
		if res.err != nil {
			if errors.Is(res.err, io.EOF) {
				return "", errors.New("adapter closed stdout")
			}
			return "", res.err
		}
		return res.line, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// parseUpdate maps ACP session/update notifications into normalized updates.
func parseUpdate(raw json.RawMessage) []a2aserver.TurnUpdate {
	var params struct {
		Update struct {
			SessionUpdate string          `json:"sessionUpdate"`
			Content       json.RawMessage `json:"content"`
			Title         string          `json:"title"`
			Kind          string          `json:"kind"`
			Name          string          `json:"name"`
		} `json:"update"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil
	}
	u := params.Update
	text := contentText(u.Content)
	switch u.SessionUpdate {
	case "agent_message_chunk", "agent_message", "user_message_chunk":
		if text != "" {
			return []a2aserver.TurnUpdate{{Text: text}}
		}
	case "tool_call", "tool_call_update":
		label := kit.FirstNonEmpty(u.Title, u.Kind, u.Name, "tool")
		return []a2aserver.TurnUpdate{{ToolCall: label}}
	case "agent_thought_chunk":
		if text != "" {
			return []a2aserver.TurnUpdate{{StatusText: "thought: " + text}}
		}
	case "plan", "mode_update", "config_option_update":
		return []a2aserver.TurnUpdate{{StatusText: u.SessionUpdate}}
	}
	return nil
}

func contentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var single struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &single); err == nil && single.Text != "" {
		return single.Text
	}
	var many []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &many); err == nil {
		var b strings.Builder
		for _, part := range many {
			b.WriteString(part.Text)
		}
		return b.String()
	}
	return ""
}

func promptText(req a2aserver.TurnRequest) string {
	var parts []string
	if req.Prompt != nil {
		for _, p := range req.Prompt.Parts {
			if p == nil {
				continue
			}
			if t := p.Text(); t != "" {
				parts = append(parts, t)
			}
		}
	}
	if len(parts) == 0 {
		if data, ok := req.Resume.(map[string]any); ok {
			if t, ok := data["text"].(string); ok {
				parts = append(parts, t)
			}
		}
	}
	return strings.Join(parts, "\n")
}

func kit.FirstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
