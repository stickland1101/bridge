package laneqsink

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	maxDispatchBodyBytes = 2 << 20
	maxPromptBytes       = 1 << 20
	defaultRetryAfter    = 10
)

// Config configures the embedded lane-queue dispatch sink. All fields can be
// supplied by the CLI; tests and embedders may use it directly.
type Config struct {
	Mode       string // "shadow" (default, safe) or "real"
	Token      string // inbound Bearer token for lane dispatch; never logged
	TokenEnv   string // env fallback when Token is empty
	Paused     bool
	LedgerPath string
	ModelsPath string

	CodegBaseURL    string
	CodegToken      string
	CodegTokenEnv   string
	CodegTimeout    time.Duration
	CodegHTTPClient *http.Client
	SetModeSettle   time.Duration

	CodegDBPath        string
	TranscriptDir      string
	SpawnVerifyTimeout time.Duration
	SpawnPollInterval  time.Duration

	SettingsPaths  []string
	PromptRoot     string
	LockRoot       string
	ProjectLockTTL time.Duration
	ModelLockPath  string

	// unexported test hook: replace atomic settings write while keeping
	// readback verification real.
	writeSettings func(path string, data []byte) error
}

// Service is the HTTP handler for the dispatch sink. It serializes all
// dispatch requests in one process and guards the global settings critical
// section with an in-process mutex plus a cross-process flock.
type Service struct {
	cfg      Config
	bindings map[string]Binding
	ledger   *ledger
	codeg    *codegClient
	mu       sync.Mutex
}

// New validates config and prepares the sink. It fails closed on missing
// inbound token, invalid mode, malformed/banned model config, or missing
// codeg token in real mode.
func New(cfg Config) (*Service, error) {
	cfg.Mode = strings.ToLower(strings.TrimSpace(cfg.Mode))
	if cfg.Mode == "" {
		cfg.Mode = "shadow"
	}
	if cfg.Mode != "shadow" && cfg.Mode != "real" {
		return nil, fmt.Errorf("laneqsink: mode must be shadow or real, got %q", cfg.Mode)
	}
	if strings.TrimSpace(cfg.Token) == "" {
		env := cfg.TokenEnv
		if env == "" {
			env = "BRIDGE_LANE_DISPATCH_TOKEN"
		}
		cfg.Token = strings.TrimSpace(os.Getenv(env))
	}
	if cfg.Token == "" {
		return nil, errors.New("laneqsink: inbound dispatch token is empty (set env BRIDGE_LANE_DISPATCH_TOKEN)")
	}
	if cfg.TokenEnv == "" {
		cfg.TokenEnv = "BRIDGE_LANE_DISPATCH_TOKEN"
	}
	home, _ := os.UserHomeDir()
	if strings.TrimSpace(cfg.LedgerPath) == "" {
		cfg.LedgerPath = DefaultLedgerPath(home)
	}
	if strings.TrimSpace(cfg.ModelsPath) == "" {
		cfg.ModelsPath = DefaultModelsPath(home)
	}
	if strings.TrimSpace(cfg.CodegBaseURL) == "" {
		cfg.CodegBaseURL = "http://127.0.0.1:3080/api"
	}
	if strings.TrimSpace(cfg.CodegToken) == "" {
		env := cfg.CodegTokenEnv
		if env == "" {
			env = "CODEG_TOKEN"
		}
		cfg.CodegToken = strings.TrimSpace(os.Getenv(env))
	}
	if cfg.Mode == "real" && cfg.CodegToken == "" {
		return nil, errors.New("laneqsink: real mode requires codeg token (set env CODEG_TOKEN)")
	}
	if cfg.CodegTimeout <= 0 {
		cfg.CodegTimeout = 120 * time.Second
	}
	if cfg.SetModeSettle <= 0 {
		cfg.SetModeSettle = 2 * time.Second
	}
	if cfg.SpawnVerifyTimeout <= 0 {
		cfg.SpawnVerifyTimeout = 30 * time.Second
	}
	if cfg.SpawnPollInterval <= 0 {
		cfg.SpawnPollInterval = 500 * time.Millisecond
	}
	if len(cfg.SettingsPaths) == 0 {
		cfg.SettingsPaths = DefaultSettingsPaths(home)
	}
	if strings.TrimSpace(cfg.PromptRoot) == "" {
		cfg.PromptRoot = filepath.Join(home, ".local", "state", "bridge", "laneq-prompts")
	}
	if strings.TrimSpace(cfg.LockRoot) == "" {
		cfg.LockRoot = DefaultLockRoot()
	}
	if cfg.ProjectLockTTL <= 0 {
		cfg.ProjectLockTTL = 20 * time.Minute
	}
	if strings.TrimSpace(cfg.ModelLockPath) == "" {
		cfg.ModelLockPath = filepath.Join(cfg.LockRoot, "bridge-laneq-model-settings.lock")
	}
	if strings.TrimSpace(cfg.CodegDBPath) == "" {
		cfg.CodegDBPath = filepath.Join(home, ".local", "share", "codeg", "codeg.db")
	}
	if strings.TrimSpace(cfg.TranscriptDir) == "" {
		cfg.TranscriptDir = filepath.Join(home, ".local", "share", "codeg", "acp-transcripts", "pi-remote")
	}
	bindings, err := LoadModelBindings(cfg.ModelsPath)
	if err != nil {
		return nil, err
	}
	l, err := openLedger(cfg.LedgerPath)
	if err != nil {
		return nil, err
	}
	s := &Service{
		cfg:      cfg,
		bindings: bindings,
		ledger:   l,
		codeg: &codegClient{
			baseURL: cfg.CodegBaseURL,
			token:   cfg.CodegToken,
			timeout: cfg.CodegTimeout,
			client:  cfg.CodegHTTPClient,
		},
	}
	return s, nil
}

// Close is a no-op retained for symmetry with servers/embedders.
func (s *Service) Close() error { return nil }

type dispatchPayload struct {
	TicketID   string `json:"ticket_id"`
	DispatchID string `json:"dispatch_id"`
	ClaimToken string `json:"claim_token"`
	AgentType  string `json:"agent_type"`
	WorkingDir string `json:"working_dir"`
	PromptRef  string `json:"prompt_ref"`
	Prompt     string `json:"prompt"`
	Model      string `json:"model"`
}

type validatedDispatch struct {
	payload    dispatchPayload
	dispatchID string
	agentType  string
	project    string
	folderID   int
	binding    Binding
	prompt     string
	promptHead string
	promptHash string
}

type responseBody struct {
	ExternalID string `json:"external_id"`
	Detail     string `json:"detail"`
	Code       string `json:"code,omitempty"`
}

// healthResponse keeps the historical "detail":"ok mode=<mode>" string while
// exposing machine-checkable mode and paused fields for healthcheck guards.
type healthResponse struct {
	Detail string `json:"detail"`
	Mode   string `json:"mode"`
	Paused bool   `json:"paused"`
}

func jsonBody(b any) string {
	raw, _ := json.Marshal(b)
	return string(raw)
}

func writeResponse(w http.ResponseWriter, status int, body string, retryAfter int) {
	w.Header().Set("Content-Type", "application/json")
	if retryAfter > 0 {
		w.Header().Set("Retry-After", fmt.Sprintf("%d", retryAfter))
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body+"\n")
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" && r.Method == http.MethodGet {
		writeResponse(w, http.StatusOK, jsonBody(healthResponse{
			Detail: "ok mode=" + s.cfg.Mode,
			Mode:   s.cfg.Mode,
			Paused: s.cfg.Paused,
		}), 0)
		return
	}
	if r.URL.Path != "/dispatch" && r.URL.Path != "/" {
		writeResponse(w, http.StatusNotFound, jsonBody(responseBody{Detail: "not found"}), 0)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeResponse(w, http.StatusMethodNotAllowed, jsonBody(responseBody{Detail: "POST only"}), 0)
		return
	}
	if !s.authorized(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeResponse(w, http.StatusUnauthorized, jsonBody(responseBody{Detail: "unauthorized"}), 0)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxDispatchBodyBytes+1))
	if err != nil {
		writeResponse(w, http.StatusBadRequest, jsonBody(responseBody{Detail: "read body failed"}), 0)
		return
	}
	if len(body) > maxDispatchBodyBytes {
		writeResponse(w, http.StatusRequestEntityTooLarge, jsonBody(responseBody{Detail: "body too large"}), 0)
		return
	}
	var payload dispatchPayload
	dec := json.NewDecoder(strings.NewReader(string(body)))
	if err := dec.Decode(&payload); err != nil {
		writeResponse(w, http.StatusBadRequest, jsonBody(responseBody{Detail: "invalid JSON payload"}), 0)
		return
	}
	payload.DispatchID = strings.TrimSpace(payload.DispatchID)
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if payload.DispatchID == "" {
		payload.DispatchID = key
	}
	if payload.DispatchID == "" {
		writeResponse(w, http.StatusBadRequest, jsonBody(responseBody{Detail: "dispatch_id/Idempotency-Key required"}), 0)
		return
	}
	if key != "" && key != payload.DispatchID {
		writeResponse(w, http.StatusBadRequest, jsonBody(responseBody{Detail: "Idempotency-Key does not match dispatch_id"}), 0)
		return
	}
	if len(payload.DispatchID) > 128 || strings.ContainsAny(payload.DispatchID, "\r\n\t ") {
		writeResponse(w, http.StatusBadRequest, jsonBody(responseBody{Detail: "invalid dispatch_id"}), 0)
		return
	}
	if len(payload.TicketID) > 256 || strings.ContainsAny(payload.TicketID, "\r\n") {
		writeResponse(w, http.StatusBadRequest, jsonBody(responseBody{Detail: "invalid ticket_id"}), 0)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if rec, ok := s.ledger.Lookup(payload.DispatchID); ok {
		writeResponse(w, rec.HTTPStatus, rec.ResponseBody, rec.RetryAfter)
		return
	}
	// Pause is the escape switch for new dispatches only: an already-recorded
	// dispatch_id still replays its stored result above, and a paused reject is
	// never recorded/memoized.
	if s.cfg.Paused {
		writeResponse(w, http.StatusTooManyRequests, jsonBody(responseBody{Code: "paused", Detail: "sink paused (escape switch)"}), 30)
		return
	}

	vd, status, detail := s.validateDispatch(payload)
	if status != 0 {
		writeResponse(w, status, jsonBody(responseBody{Detail: detail}), 0)
		return
	}

	if s.cfg.Mode == "shadow" {
		s.dispatchShadow(w, vd)
		return
	}
	s.dispatchReal(w, vd)
}

func (s *Service) authorized(r *http.Request) bool {
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	parts := strings.Fields(authz)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return false
	}
	got := []byte(parts[1])
	want := []byte(s.cfg.Token)
	if len(got) != len(want) {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

func (s *Service) validateDispatch(p dispatchPayload) (validatedDispatch, int, string) {
	var v validatedDispatch
	v.payload = p
	v.dispatchID = p.DispatchID
	agent := strings.TrimSpace(p.AgentType)
	switch agent {
	case "custom:pi-remote":
		v.agentType = "custom:pi-remote"
	case "pi", "pi-remote", "custom:pi":
		v.agentType = "custom:pi-remote"
	default:
		return v, http.StatusBadRequest, "unsupported agent_type (only custom:pi-remote)"
	}
	project, folderID, err := MapWorkdir(p.WorkingDir)
	if err != nil {
		return v, http.StatusBadRequest, "unknown working_dir (folder mapping required)"
	}
	v.project = project
	v.folderID = folderID
	binding, err := ResolveModel(p.Model, s.bindings)
	if err != nil {
		if errors.Is(err, ErrBannedModel) {
			return v, http.StatusBadRequest, "banned model: " + err.Error()
		}
		return v, http.StatusBadRequest, "invalid model: " + err.Error()
	}
	v.binding = binding
	prompt, status, detail := s.resolvePrompt(p)
	if status != 0 {
		return v, status, detail
	}
	if len(prompt) > maxPromptBytes {
		return v, http.StatusBadRequest, "prompt exceeds 1MiB limit"
	}
	v.prompt = prompt
	v.promptHead = runePrefix(prompt, 80)
	v.promptHash = sha256Hex(prompt)
	return v, 0, ""
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (s *Service) resolvePrompt(p dispatchPayload) (string, int, string) {
	// Contract: inline prompt is authoritative; prompt_ref is only read when
	// prompt is empty. A prompt_ref always resolves under PromptRoot with
	// traversal and symlink checks.
	if p.Prompt != "" {
		return p.Prompt, 0, ""
	}
	ref := strings.TrimSpace(p.PromptRef)
	if ref == "" {
		return "", http.StatusBadRequest, "prompt or prompt_ref required"
	}
	if strings.ContainsRune(ref, 0) {
		return "", http.StatusBadRequest, "invalid prompt_ref"
	}
	root, err := filepath.Abs(s.cfg.PromptRoot)
	if err != nil {
		return "", http.StatusBadRequest, "invalid prompt root"
	}
	root = filepath.Clean(root)
	var candidate string
	if filepath.IsAbs(ref) {
		candidate = filepath.Clean(ref)
	} else {
		candidate = filepath.Clean(filepath.Join(root, ref))
	}
	if !pathWithin(root, candidate) {
		return "", http.StatusBadRequest, "prompt_ref escapes prompt root"
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", http.StatusBadRequest, "prompt root unavailable"
	}
	realCandidate, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", http.StatusBadRequest, "prompt_ref not found"
	}
	if !pathWithin(realRoot, realCandidate) {
		return "", http.StatusBadRequest, "prompt_ref symlink escapes prompt root"
	}
	info, err := os.Stat(realCandidate)
	if err != nil || !info.Mode().IsRegular() {
		return "", http.StatusBadRequest, "prompt_ref is not a regular file"
	}
	if info.Size() > maxPromptBytes {
		return "", http.StatusBadRequest, "prompt_ref exceeds 1MiB limit"
	}
	raw, err := os.ReadFile(realCandidate)
	if err != nil {
		return "", http.StatusBadRequest, "prompt_ref read failed"
	}
	if len(raw) == 0 {
		return "", http.StatusBadRequest, "prompt_ref is empty"
	}
	return string(raw), 0, ""
}

func pathWithin(root, candidate string) bool {
	rel, err := filepath.Rel(root, candidate)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	if rel == "." {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (s *Service) baseRecord(v validatedDispatch) Record {
	return Record{
		DispatchID:   v.dispatchID,
		TicketID:     strings.TrimSpace(v.payload.TicketID),
		Mode:         s.cfg.Mode,
		AgentType:    v.agentType,
		WorkingDir:   filepath.Clean(strings.TrimSpace(v.payload.WorkingDir)),
		Project:      v.project,
		FolderID:     v.folderID,
		ModelReq:     strings.TrimSpace(v.payload.Model),
		Model:        v.binding,
		PromptHead:   v.promptHead,
		PromptBytes:  len(v.prompt),
		PromptSHA256: v.promptHash,
	}
}

func (s *Service) appendRecord(rec Record) (Record, error) {
	return s.ledger.Append(rec)
}

func (s *Service) dispatchShadow(w http.ResponseWriter, v validatedDispatch) {
	rec := s.baseRecord(v)
	lockResult := "acquired"
	h, busy, stale, err := acquireProjectLock(s.cfg.LockRoot, v.project, "shadow:"+v.dispatchID, s.cfg.ProjectLockTTL)
	if err != nil {
		writeResponse(w, http.StatusInternalServerError, jsonBody(responseBody{Detail: "shadow lock probe failed"}), 0)
		return
	}
	if busy {
		lockResult = "busy"
	} else {
		if stale {
			lockResult = "acquired_stale_reclaimed"
		}
		h.Release()
	}
	rec.LockResult = lockResult
	rec.Outcome = "shadow"
	rec.HTTPStatus = http.StatusOK
	rec.Detail = fmt.Sprintf("shadow validated: project=%s folder=%d model=%s/%s thinking=%s reserve=%d lock=%s; no settings/codeg dispatch",
		v.project, v.folderID, v.binding.Provider, v.binding.Model, v.binding.Thinking, v.binding.ReserveTokens, lockResult)
	body := jsonBody(responseBody{ExternalID: "", Detail: rec.Detail})
	rec.ResponseBody = body
	rec.Memoizable = true
	if _, err := s.appendRecord(rec); err != nil {
		writeResponse(w, http.StatusInternalServerError, jsonBody(responseBody{Detail: "accounting write failed"}), 0)
		return
	}
	writeResponse(w, http.StatusOK, body, 0)
}

func (s *Service) rateLimited(w http.ResponseWriter, v validatedDispatch, code string, retryAfter int, detail string, rec Record) {
	if rec.Outcome == "" {
		rec = s.baseRecord(v)
		rec.Outcome = "rate_limited"
		rec.HTTPStatus = http.StatusTooManyRequests
		rec.RetryAfter = retryAfter
		rec.Detail = detail
		rec.Memoizable = false
	}
	if _, err := s.appendRecord(rec); err != nil {
		// Rate limit response must still tell the queue to back off.
		writeResponse(w, http.StatusTooManyRequests, jsonBody(responseBody{Code: code, Detail: detail}), retryAfter)
		return
	}
	writeResponse(w, http.StatusTooManyRequests, jsonBody(responseBody{Code: code, Detail: detail}), retryAfter)
}

func (s *Service) dispatchReal(w http.ResponseWriter, v validatedDispatch) {
	rec := s.baseRecord(v)
	plock, busy, stale, err := acquireProjectLock(s.cfg.LockRoot, v.project, "real:"+v.dispatchID, s.cfg.ProjectLockTTL)
	if err != nil {
		writeResponse(w, http.StatusInternalServerError, jsonBody(responseBody{Detail: "project lock error"}), 0)
		return
	}
	if busy {
		s.rateLimited(w, v, "lock_busy", defaultRetryAfter, "project dispatch lock busy", rec)
		return
	}
	defer plock.Release()
	if stale {
		rec.LockResult = "acquired_stale_reclaimed"
	} else {
		rec.LockResult = "acquired"
	}

	mlock, modelBusy, err := acquireModelLock(s.cfg.ModelLockPath)
	if err != nil {
		writeResponse(w, http.StatusInternalServerError, jsonBody(responseBody{Detail: "model lock error"}), 0)
		return
	}
	if modelBusy {
		s.rateLimited(w, v, "model_lock_busy", 5, "global model settings lock busy", rec)
		return
	}
	defer mlock.Release()

	snap, err := s.switchSettings(v.binding)
	if err != nil {
		rec.Outcome = "rejected"
		rec.HTTPStatus = http.StatusConflict
		rec.Detail = "settings switch/readback refused: " + sanitizeDetail(err.Error())
		_, _ = s.appendRecord(rec)
		writeResponse(w, http.StatusConflict, jsonBody(responseBody{Detail: rec.Detail}), 0)
		return
	}
	restored := false
	restore := func() error {
		if restored {
			return nil
		}
		restored = true
		return s.restoreSettings(snap)
	}
	defer func() {
		if !restored {
			_ = s.restoreSettings(snap)
		}
	}()

	failPrePrompt := func(detail string) {
		_ = restore()
		s.rateLimited(w, v, "codeg_retryable", 3, detail, rec)
	}

	// Take the spawn baseline before connect/prompt so a new DB row and
	// transcript byte growth can both be proven against it.
	baseline := takeSpawnBaseline(s.cfg.CodegDBPath, s.cfg.TranscriptDir)

	cid, err := s.codeg.connect(v.agentType, filepath.Clean(strings.TrimSpace(v.payload.WorkingDir)))
	if err != nil {
		failPrePrompt("pre-prompt acp_connect failed (safe retry): " + sanitizeDetail(err.Error()))
		return
	}
	snapInitial, err := s.codeg.snapshot(cid)
	if err != nil {
		failPrePrompt("pre-prompt snapshot failed (safe retry): " + sanitizeDetail(err.Error()))
		return
	}
	if err := s.codeg.setMode(cid, "bypassPermissions"); err != nil {
		failPrePrompt("pre-prompt acp_set_mode failed (safe retry): " + sanitizeDetail(err.Error()))
		return
	}
	if s.cfg.SetModeSettle > 0 {
		time.Sleep(s.cfg.SetModeSettle)
	}
	snapVerified, err := s.codeg.snapshot(cid)
	if err != nil {
		failPrePrompt("pre-prompt mode verification snapshot failed (safe retry): " + sanitizeDetail(err.Error()))
		return
	}
	if snapVerified.Mode != "bypassPermissions" {
		failPrePrompt(fmt.Sprintf("pre-prompt bypass mode not verified (mode=%q); safe retry", snapVerified.Mode))
		return
	}
	// Prefer snapshot external id if available, but keep baseline snapshot as
	// fallback for the external_id-null case.
	if snapVerified.ExternalID == "" {
		snapVerified.ExternalID = snapInitial.ExternalID
	}
	if snapVerified.ConversationID == "" {
		snapVerified.ConversationID = snapInitial.ConversationID
	}

	promptErr := s.codeg.prompt(cid, v.folderID, v.prompt)
	restoreErr := restore()

	if promptErr != nil {
		if isPrePromptPromptError(promptErr) {
			rec.Outcome = "rate_limited"
			rec.HTTPStatus = http.StatusTooManyRequests
			rec.RetryAfter = 3
			rec.Detail = "connection died before prompt (safe retry): " + sanitizeDetail(promptErr.Error())
			rec.Memoizable = false
			_, _ = s.appendRecord(rec)
			writeResponse(w, http.StatusTooManyRequests, jsonBody(responseBody{Code: "codeg_retryable", Detail: rec.Detail}), 3)
			return
		}
		detail := "dispatch outcome unknown: prompt call error after send: " + sanitizeDetail(promptErr.Error())
		if restoreErr != nil {
			detail += "; settings restore failed: " + sanitizeDetail(restoreErr.Error())
		}
		s.writeUnknown(w, rec, detail)
		return
	}
	if restoreErr != nil {
		s.writeUnknown(w, rec, "dispatch outcome unknown: prompt sent but settings restore/readback failed: "+sanitizeDetail(restoreErr.Error()))
		return
	}

	proof := verifySpawn(s.cfg, v.prompt, snapVerified, baseline)
	if !proof.Verified {
		s.writeUnknown(w, rec, "dispatch outcome unknown: spawn not proven; no auto-retry; manual/road3 record: "+proof.Reason)
		return
	}
	realExt := proof.ExternalID
	if realExt == "" {
		realExt = snapVerified.ExternalID
	}
	rec.Outcome = "accepted"
	rec.HTTPStatus = http.StatusOK
	rec.ExternalID = realExt
	rec.SpawnVerified = true
	rec.Detail = fmt.Sprintf("dispatched via codeg; spawn verified conversation_row=%d transcript_bytes=%d->%d", proof.ConversationID, proof.BaselineBytes, proof.CurrentBytes)
	body := jsonBody(responseBody{ExternalID: realExt, Detail: rec.Detail})
	rec.ResponseBody = body
	rec.Memoizable = true
	if _, err := s.appendRecord(rec); err != nil {
		writeResponse(w, http.StatusServiceUnavailable, jsonBody(responseBody{Code: "unknown", Detail: "dispatch sent but accounting write failed; treat unknown"}), 0)
		return
	}
	writeResponse(w, http.StatusOK, body, 0)
}

func (s *Service) writeUnknown(w http.ResponseWriter, rec Record, detail string) {
	rec.Outcome = "unknown"
	rec.HTTPStatus = http.StatusServiceUnavailable
	rec.SpawnVerified = false
	rec.Detail = detail
	body := jsonBody(responseBody{Code: "unknown", Detail: detail})
	rec.ResponseBody = body
	rec.Memoizable = true
	if _, err := s.appendRecord(rec); err != nil {
		writeResponse(w, http.StatusServiceUnavailable, body, 0)
		return
	}
	writeResponse(w, http.StatusServiceUnavailable, body, 0)
}

func sanitizeDetail(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 240 {
		s = s[:240]
	}
	return s
}

func isPrePromptPromptError(err error) bool {
	var he *codegHTTPError
	if errors.As(err, &he) {
		body := strings.ToLower(he.Body)
		if he.Status == http.StatusBadRequest || he.Status == http.StatusNotFound {
			if strings.Contains(body, "connection") || strings.Contains(body, "not found") || strings.Contains(body, "session") {
				return true
			}
		}
	}
	// A refused connect before any HTTP response was accepted is a safe
	// pre-send retry.
	if strings.Contains(strings.ToLower(err.Error()), "connection refused") {
		return true
	}
	return false
}

// VersionTag is useful in health/log prefixes; no secrets.
func VersionTag() string { return fmt.Sprintf("go%s", runtime.Version()) }
