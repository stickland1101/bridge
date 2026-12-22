package laneqsink

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/stickland1101/bridge/internal/fslock"
	"github.com/stickland1101/bridge/internal/lanequeue"
)

type testEnv struct {
	dir           string
	home          string
	settingsA     string
	settingsB     string
	ledgerPath    string
	modelsPath    string
	dbPath        string
	transcriptDir string
	promptRoot    string
	lockRoot      string
	codeg         *fakeCodeg
	codegSrv      *httptest.Server
}

const (
	testDispatchToken = "dispatch-secret-token"
	testCodegToken    = "codeg-secret-token"
	initialSettings   = `{"defaultProvider":"oldprov","defaultModel":"oldmodel","defaultThinkingLevel":"low","compaction":{"reserveTokens":10000,"enabled":true},"theme":"dark"}`
)

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	e := &testEnv{
		dir:           dir,
		home:          home,
		settingsA:     filepath.Join(home, ".pi", "agent", "settings.json"),
		settingsB:     filepath.Join(home, ".config", "bridge", "pi-sync", "settings.json"),
		ledgerPath:    filepath.Join(dir, "sink-ledger.jsonl"),
		modelsPath:    filepath.Join(dir, "models.json"),
		dbPath:        filepath.Join(dir, "codeg.db"),
		transcriptDir: filepath.Join(dir, "transcripts"),
		promptRoot:    filepath.Join(dir, "prompts"),
		lockRoot:      filepath.Join(dir, "locks"),
	}
	for _, d := range []string{filepath.Dir(e.settingsA), filepath.Dir(e.settingsB), e.transcriptDir, e.promptRoot, e.lockRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(e.settingsA, []byte(initialSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.settingsB, []byte(initialSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := createConversationDB(e.dbPath); err != nil {
		t.Fatal(err)
	}
	e.codeg = newFakeCodeg(e.settingsA, e.settingsB)
	e.codegSrv = httptest.NewServer(e.codeg)
	t.Cleanup(e.codegSrv.Close)
	return e
}

func (e *testEnv) config(mode string) Config {
	return Config{
		Mode:               mode,
		Token:              testDispatchToken,
		LedgerPath:         e.ledgerPath,
		ModelsPath:         e.modelsPath,
		CodegBaseURL:       e.codegSrv.URL + "/api",
		CodegToken:         testCodegToken,
		CodegTimeout:       2 * time.Second,
		SetModeSettle:      5 * time.Millisecond,
		SpawnVerifyTimeout: 700 * time.Millisecond,
		SpawnPollInterval:  10 * time.Millisecond,
		SettingsPaths:      []string{e.settingsA, e.settingsB},
		PromptRoot:         e.promptRoot,
		LockRoot:           e.lockRoot,
		ProjectLockTTL:     20 * time.Minute,
		ModelLockPath:      filepath.Join(e.lockRoot, "model-settings.lock"),
		CodegDBPath:        e.dbPath,
		TranscriptDir:      e.transcriptDir,
	}
}

func createConversationDB(path string) error {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS conversation (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		title TEXT, status TEXT, external_id TEXT, git_branch TEXT, folder INTEGER
	)`)
	return err
}

func insertConversation(t *testing.T, path, title, ext, branch string, folder int) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`INSERT INTO conversation(title,status,external_id,git_branch,folder) VALUES(?,?,?,?,?)`,
		title, "in_progress", ext, branch, folder)
	if err != nil {
		t.Fatal(err)
	}
}

type connectRecord struct {
	AgentType  string
	WorkingDir string
	Settings   []Binding
	Raw        []string
}

type fakeCodeg struct {
	mu            sync.Mutex
	settingsPaths []string
	calls         []string
	connects      []connectRecord
	prompts       []map[string]any
	connSeq       int
	mode          string
	external      string
	onPrompt      func(params map[string]any)
}

func newFakeCodeg(settingsPaths ...string) *fakeCodeg {
	return &fakeCodeg{settingsPaths: settingsPaths}
}

func (f *fakeCodeg) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	method := strings.TrimPrefix(r.URL.Path, "/api/")
	var params map[string]any
	_ = json.NewDecoder(r.Body).Decode(&params)
	f.mu.Lock()
	f.calls = append(f.calls, method)
	var resp any = map[string]any{"ok": true}
	switch method {
	case "acp_connect":
		f.connSeq++
		cid := fmt.Sprintf("conn-%d", f.connSeq)
		rec := connectRecord{AgentType: fmt.Sprint(params["agentType"]), WorkingDir: fmt.Sprint(params["workingDir"])}
		for _, p := range f.settingsPaths {
			raw, _ := os.ReadFile(p)
			rec.Raw = append(rec.Raw, string(raw))
			var doc struct {
				DefaultProvider      string `json:"defaultProvider"`
				DefaultModel         string `json:"defaultModel"`
				DefaultThinkingLevel string `json:"defaultThinkingLevel"`
				Compaction           struct {
					ReserveTokens int `json:"reserveTokens"`
				} `json:"compaction"`
			}
			_ = json.Unmarshal(raw, &doc)
			rec.Settings = append(rec.Settings, Binding{
				Provider: doc.DefaultProvider, Model: doc.DefaultModel,
				Thinking: doc.DefaultThinkingLevel, ReserveTokens: doc.Compaction.ReserveTokens,
			})
		}
		f.connects = append(f.connects, rec)
		resp = map[string]any{"connectionId": cid}
	case "acp_get_session_snapshot":
		var ext any
		if f.external != "" {
			ext = f.external
		}
		resp = map[string]any{
			"external_id":     ext,
			"conversation_id": nil,
			"modes":           map[string]any{"current_mode_id": f.mode},
		}
	case "acp_set_mode":
		f.mode = fmt.Sprint(params["modeId"])
		resp = map[string]any{"ok": true}
	case "acp_prompt":
		cp := map[string]any{}
		for k, v := range params {
			cp[k] = v
		}
		f.prompts = append(f.prompts, cp)
		hook := f.onPrompt
		f.mu.Unlock()
		if hook != nil {
			hook(params)
		}
		f.mu.Lock()
		resp = map[string]any{"ok": true}
	}
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (f *fakeCodeg) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeCodeg) Connects() []connectRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]connectRecord(nil), f.connects...)
}

func (f *fakeCodeg) Prompts() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.prompts...)
}

func postDispatch(t *testing.T, url, dispatchID string, payload map[string]any) (int, string, http.Header) {
	t.Helper()
	if _, ok := payload["dispatch_id"]; !ok {
		payload["dispatch_id"] = dispatchID
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testDispatchToken)
	req.Header.Set("Idempotency-Key", dispatchID)
	req.Header.Set("X-Bridge-Dispatch-ID", dispatchID)
	req.Header.Set("X-Bridge-Ticket-ID", "t-"+dispatchID)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw), resp.Header
}

func makePrompt(tag string) string {
	return strings.Repeat("TASKBOOK-", 20) + tag + strings.Repeat("-TAIL", 30)
}

func TestShadowQueueTickAccountsWithoutCodeg(t *testing.T) {
	e := newTestEnv(t)
	svc, err := New(e.config("shadow"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(svc)
	defer srv.Close()

	store, err := lanequeue.Open(lanequeue.Options{
		Path: filepath.Join(e.dir, "lane-queue.db"), LedgerPath: filepath.Join(e.dir, "dispatch.jsonl"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	prompt := makePrompt("SHADOW")
	res, err := store.Enqueue(context.Background(), lanequeue.EnqueueRequest{
		DispatchID: "d-shadow-1", AgentType: "custom:pi-remote", WorkingDir: "/work/bridge",
		Model: "STABLE_MODEL", Prompt: prompt, TTL: time.Hour,
	})
	if err != nil || res.Ticket.TicketID == "" {
		t.Fatalf("enqueue: %+v %v", res, err)
	}
	disp := lanequeue.NewHTTPDispatcher(lanequeue.HTTPConfig{
		URL: srv.URL + "/dispatch", Token: testDispatchToken, Timeout: 2 * time.Second,
	})
	eng := &lanequeue.Engine{
		Store: store, Dispatcher: disp, Capacity: oneSlotCapacity{}, MaxBatch: 4,
	}
	tick, err := eng.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tick.Dispatched) != 1 || tick.Failed != 0 {
		t.Fatalf("tick = %+v", tick)
	}
	if calls := e.codeg.Calls(); len(calls) != 0 {
		t.Fatalf("shadow called codeg: %v", calls)
	}
	recs, err := ReadRecords(e.ledgerPath, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 {
		t.Fatalf("records = %d %+v", len(recs), recs)
	}
	rec := recs[0]
	if rec.Mode != "shadow" || rec.Outcome != "shadow" || rec.FolderID != 74 || rec.Project != "bridge" {
		t.Fatalf("shadow record = %+v", rec)
	}
	if rec.Model.Provider != "gptload" || rec.Model.Model != "deepseek-v4.1-flash" ||
		rec.Model.Thinking != "xhigh" || rec.Model.ReserveTokens != 16384 {
		t.Fatalf("shadow model = %+v", rec.Model)
	}
	if rec.PromptHead == "" || len([]rune(rec.PromptHead)) > 80 || rec.PromptBytes != len(prompt) {
		t.Fatalf("prompt accounting = head=%q bytes=%d", rec.PromptHead, rec.PromptBytes)
	}
	if got, _ := os.ReadFile(e.settingsA); string(got) != initialSettings {
		t.Fatalf("shadow modified settings: %s", got)
	}

	status, body, _ := postDispatch(t, srv.URL+"/dispatch", "d-shadow-1", map[string]any{
		"ticket_id": "t-d-shadow-1", "agent_type": "custom:pi-remote",
		"working_dir": "/work/bridge", "model": "STABLE_MODEL", "prompt": prompt,
	})
	if status != http.StatusOK {
		t.Fatalf("duplicate status=%d body=%s", status, body)
	}
	recs2, _ := ReadRecords(e.ledgerPath, 10)
	if len(recs2) != 1 {
		t.Fatalf("duplicate appended record: %+v", recs2)
	}
}

type oneSlotCapacity struct{}

func (oneSlotCapacity) FreeSlots(ctx context.Context, req lanequeue.CapacityRequest) ([]lanequeue.Slot, error) {
	return []lanequeue.Slot{{Backend: "colab", Free: 1}}, nil
}

func TestRealDispatchExternalNullVerifiedAndIdempotent(t *testing.T) {
	e := newTestEnv(t)
	fullPrompt := makePrompt("REALEXTERNALNULL")
	e.codeg.external = "" // snapshot external_id is null
	e.codeg.onPrompt = func(params map[string]any) {
		insertConversation(t, e.dbPath, string([]rune(fullPrompt)[:80]), "ext-null-verified", "fix/test-branch", 74)
		if err := os.WriteFile(filepath.Join(e.transcriptDir, "ext-null-verified.jsonl"),
			[]byte(`{"type":"turn_end","model":"gptload/deepseek-v4.1-flash"}`+"\n"), 0o600); err != nil {
			panic(err)
		}
	}
	svc, err := New(e.config("real"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(svc)
	defer srv.Close()
	payload := map[string]any{
		"ticket_id": "t-real-1", "agent_type": "custom:pi-remote", "working_dir": "/work/bridge",
		"model": "STABLE_MODEL", "prompt": fullPrompt, "claim_token": "claim-1",
	}
	status, body, _ := postDispatch(t, srv.URL+"/dispatch", "d-real-1", payload)
	if status != http.StatusOK {
		t.Fatalf("status=%d body=%s", status, body)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if out["external_id"] != "ext-null-verified" {
		t.Fatalf("response = %s", body)
	}
	calls := e.codeg.Calls()
	wantPrefix := []string{"acp_connect", "acp_get_session_snapshot", "acp_set_mode", "acp_get_session_snapshot", "acp_prompt"}
	if len(calls) < len(wantPrefix) {
		t.Fatalf("calls = %v", calls)
	}
	for i, want := range wantPrefix {
		if calls[i] != want {
			t.Fatalf("calls[%d]=%q want %q all=%v", i, calls[i], want, calls)
		}
	}
	conns := e.codeg.Connects()
	if len(conns) != 1 || conns[0].AgentType != "custom:pi-remote" || conns[0].WorkingDir != "/work/bridge" {
		t.Fatalf("connect = %+v", conns)
	}
	for i, b := range conns[0].Settings {
		want := Binding{Provider: "gptload", Model: "deepseek-v4.1-flash", Thinking: "xhigh", ReserveTokens: 16384}
		if b != want {
			t.Fatalf("settings[%d] during dispatch = %+v want %+v", i, b, want)
		}
	}
	if len(conns[0].Raw) != 2 || conns[0].Raw[0] != conns[0].Raw[1] {
		t.Fatalf("settings paths not synced: %+v", conns[0].Raw)
	}
	prompts := e.codeg.Prompts()
	if len(prompts) != 1 {
		t.Fatalf("prompts = %+v", prompts)
	}
	if int(prompts[0]["folderId"].(float64)) != 74 {
		t.Fatalf("folderId = %v", prompts[0]["folderId"])
	}
	blocks := prompts[0]["blocks"].([]any)
	text := blocks[0].(map[string]any)["text"].(string)
	if text != fullPrompt {
		t.Fatalf("prompt text mismatch len=%d", len(text))
	}
	for _, p := range []string{e.settingsA, e.settingsB} {
		raw, _ := os.ReadFile(p)
		if string(raw) != initialSettings {
			t.Fatalf("settings not restored at %s: %s", p, raw)
		}
	}
	recs, _ := ReadRecords(e.ledgerPath, 10)
	if len(recs) != 1 || !recs[0].SpawnVerified || recs[0].Outcome != "accepted" || recs[0].ExternalID != "ext-null-verified" {
		t.Fatalf("records = %+v", recs)
	}
	ledgerRaw, _ := os.ReadFile(e.ledgerPath)
	if strings.Contains(string(ledgerRaw), "TAIL-TAIL") {
		t.Fatalf("ledger leaked full prompt: %s", ledgerRaw)
	}

	before := len(e.codeg.Calls())
	status2, body2, _ := postDispatch(t, srv.URL+"/dispatch", "d-real-1", payload)
	if status2 != status || body2 != body {
		t.Fatalf("duplicate changed result: %d %s vs %d %s", status2, body2, status, body)
	}
	if len(e.codeg.Calls()) != before {
		t.Fatalf("duplicate re-dispatched: %v", e.codeg.Calls())
	}
	recs, _ = ReadRecords(e.ledgerPath, 10)
	if len(recs) != 1 {
		t.Fatalf("duplicate appended ledger: %+v", recs)
	}

	svc2, err := New(e.config("real"))
	if err != nil {
		t.Fatal(err)
	}
	srv2 := httptest.NewServer(svc2)
	defer srv2.Close()
	status3, body3, _ := postDispatch(t, srv2.URL+"/dispatch", "d-real-1", payload)
	if status3 != status || body3 != body {
		t.Fatalf("restart duplicate changed result: %d %s", status3, body3)
	}
	if len(e.codeg.Calls()) != before {
		t.Fatalf("restart duplicate re-dispatched: %v", e.codeg.Calls())
	}
}

func TestRealLockBusy429RetryAfterAndTransient(t *testing.T) {
	e := newTestEnv(t)
	e.codeg.onPrompt = func(params map[string]any) {
		insertConversation(t, e.dbPath, "lock task", "ext-lock", "fix/lock", 74)
		f, err := os.OpenFile(filepath.Join(e.transcriptDir, "ext-lock.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			panic(err)
		}
		_, _ = f.WriteString("{\"turn\":1}\n")
		_ = f.Close()
	}
	svc, err := New(e.config("real"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(svc)
	defer srv.Close()
	lockDir := filepath.Join(e.lockRoot, "dispatch-lock-bridge")
	if err := os.Mkdir(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lockDir, "owner"), []byte("keeper"), 0o600); err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{
		"ticket_id": "t-lock", "agent_type": "custom:pi-remote", "working_dir": "/work/bridge",
		"model": "STABLE_MODEL", "prompt": makePrompt("LOCK"),
	}
	status, body, hdr := postDispatch(t, srv.URL+"/dispatch", "d-lock-1", payload)
	if status != http.StatusTooManyRequests {
		t.Fatalf("lock busy status=%d body=%s", status, body)
	}
	if hdr.Get("Retry-After") == "" {
		t.Fatal("missing Retry-After on lock busy")
	}
	if len(e.codeg.Calls()) != 0 {
		t.Fatalf("lock busy called codeg: %v", e.codeg.Calls())
	}
	if raw, _ := os.ReadFile(e.settingsA); string(raw) != initialSettings {
		t.Fatalf("lock busy touched settings: %s", raw)
	}
	if err := os.RemoveAll(lockDir); err != nil {
		t.Fatal(err)
	}
	status, body, _ = postDispatch(t, srv.URL+"/dispatch", "d-lock-1", payload)
	if status != http.StatusOK {
		t.Fatalf("after unlock status=%d body=%s", status, body)
	}

	if err := os.Mkdir(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	owner := filepath.Join(lockDir, "owner")
	_ = os.WriteFile(owner, []byte("stale owner"), 0o600)
	old := time.Now().Add(-25 * time.Minute)
	_ = os.Chtimes(owner, old, old)
	_ = os.Chtimes(lockDir, old, old)
	payload["prompt"] = makePrompt("STALE")
	payload["dispatch_id"] = "d-lock-2"
	status, body, _ = postDispatch(t, srv.URL+"/dispatch", "d-lock-2", payload)
	if status != http.StatusOK {
		t.Fatalf("stale lock status=%d body=%s", status, body)
	}
}

func TestValidateModelRejectsBannedAndAcceptsSubq(t *testing.T) {
	valid := []Binding{
		{Provider: "gptload", Model: "deepseek-v4.1-flash", Thinking: "xhigh", ReserveTokens: 16384},
		{Provider: "gptload", Model: "deepseek-v4.1-flash-subq", Thinking: "max", ReserveTokens: 868928},
		// A bare 1214 version token is not the dead deepseek family: wanai
		// must not be false-killed by substring matching.
		{Provider: "wanai", Model: "wanai-1214", Thinking: "xhigh", ReserveTokens: 16384},
		{Provider: "wanai", Model: "wanai/deepseek-v4.1-flash", Thinking: "xhigh", ReserveTokens: 16384},
	}
	for _, b := range valid {
		if err := ValidateModel(b); err != nil {
			t.Fatalf("valid binding %+v rejected: %v", b, err)
		}
	}
	bad := []Binding{
		{Provider: "gptload", Model: "deepseek-v4.1-flash-1214", Thinking: "xhigh", ReserveTokens: 16384},
		{Provider: "gptload", Model: "DEEPSEEK_V4.1_FLASH_1214", Thinking: "xhigh", ReserveTokens: 16384},
		{Provider: "gptload", Model: "deepseek-v4.1-flash-1214-preview", Thinking: "xhigh", ReserveTokens: 16384},
		{Provider: "apimoor", Model: "deepseek-v4.1-flash", Thinking: "xhigh", ReserveTokens: 16384},
		{Provider: "gpt", Model: "gpt-4o", Thinking: "xhigh", ReserveTokens: 16384},
		{Provider: "gptload", Model: "gpt-4o", Thinking: "xhigh", ReserveTokens: 16384},
		{Provider: "codex", Model: "deepseek-v4.1-flash", Thinking: "xhigh", ReserveTokens: 16384},
		{Provider: "gptload", Model: "codex-model", Thinking: "xhigh", ReserveTokens: 16384},
	}
	for _, b := range bad {
		if err := ValidateModel(b); err == nil {
			t.Fatalf("banned binding %+v accepted", b)
		}
	}

	e := newTestEnv(t)
	svc, err := New(e.config("shadow"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(svc)
	defer srv.Close()
	status, body, _ := postDispatch(t, srv.URL+"/dispatch", "d-banned", map[string]any{
		"ticket_id": "t-banned", "agent_type": "custom:pi-remote", "working_dir": "/work/bridge",
		"model": "gptload/DEEPSEEK_V4.1_FLASH_1214", "prompt": makePrompt("BANNED"),
	})
	if status != http.StatusBadRequest {
		t.Fatalf("banned model status=%d body=%s", status, body)
	}
	if len(e.codeg.Calls()) != 0 {
		t.Fatal("banned model called codeg")
	}
}

func TestTwoModelConcurrentSerialized(t *testing.T) {
	e := newTestEnv(t)
	modelCfg := `{"bindings":{
		"STABLE_MODEL":{"provider":"gptload","model":"deepseek-v4.1-flash","thinking":"xhigh","reserve_tokens":16384},
		"TEMP_MODEL":{"provider":"gptload","model":"deepseek-v4.1-flash-subq","thinking":"max","reserve_tokens":868928}
	}}`
	if err := os.WriteFile(e.modelsPath, []byte(modelCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	e.codeg.onPrompt = func(params map[string]any) {
		folder := int(params["folderId"].(float64))
		ext := fmt.Sprintf("ext-folder-%d", folder)
		insertConversation(t, e.dbPath, fmt.Sprintf("title-%d", folder), ext, "fix/model", folder)
		_ = os.WriteFile(filepath.Join(e.transcriptDir, ext+".jsonl"), []byte("{\"turn\":1}\n"), 0o600)
	}
	svc, err := New(e.config("real"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(svc)
	defer srv.Close()
	var wg sync.WaitGroup
	results := make([]struct {
		status int
		body   string
	}, 2)
	payloads := []map[string]any{
		{"ticket_id": "t-a", "agent_type": "custom:pi-remote", "working_dir": "/work/bridge",
			"model": "STABLE_MODEL", "prompt": makePrompt("STABLE")},
		{"ticket_id": "t-b", "agent_type": "custom:pi-remote", "working_dir": "/work/okx",
			"model": "TEMP_MODEL", "prompt": makePrompt("TEMP")},
	}
	ids := []string{"d-model-stable", "d-model-temp"}
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i].status, results[i].body, _ = postDispatch(t, srv.URL+"/dispatch", ids[i], payloads[i])
		}(i)
	}
	wg.Wait()
	for i, r := range results {
		if r.status != http.StatusOK {
			t.Fatalf("request %d status=%d body=%s", i, r.status, r.body)
		}
	}
	conns := e.codeg.Connects()
	if len(conns) != 2 {
		t.Fatalf("connects = %+v", conns)
	}
	wantByWorkdir := map[string]Binding{
		"/work/bridge": {Provider: "gptload", Model: "deepseek-v4.1-flash", Thinking: "xhigh", ReserveTokens: 16384},
		"/work/okx":    {Provider: "gptload", Model: "deepseek-v4.1-flash-subq", Thinking: "max", ReserveTokens: 868928},
	}
	seen := map[string]int{}
	for _, c := range conns {
		want, ok := wantByWorkdir[c.WorkingDir]
		if !ok {
			t.Fatalf("unexpected connect workdir %q", c.WorkingDir)
		}
		seen[c.WorkingDir]++
		for j, got := range c.Settings {
			if got != want {
				t.Fatalf("workdir %s settings[%d]=%+v want %+v (cross-model)", c.WorkingDir, j, got, want)
			}
		}
		if len(c.Raw) != 2 || c.Raw[0] != c.Raw[1] {
			t.Fatalf("settings not synced for %s: %+v", c.WorkingDir, c.Raw)
		}
	}
	if seen["/work/bridge"] != 1 || seen["/work/okx"] != 1 {
		t.Fatalf("seen = %+v", seen)
	}
	for _, p := range []string{e.settingsA, e.settingsB} {
		raw, _ := os.ReadFile(p)
		if string(raw) != initialSettings {
			t.Fatalf("settings not restored after concurrent models at %s: %s", p, raw)
		}
	}
	recs, _ := ReadRecords(e.ledgerPath, 10)
	if len(recs) != 2 {
		t.Fatalf("records = %d %+v", len(recs), recs)
	}
}

func TestSpawnVerifyTimeoutIsUnknownIdempotent(t *testing.T) {
	e := newTestEnv(t)
	cfg := e.config("real")
	cfg.SpawnVerifyTimeout = 80 * time.Millisecond
	cfg.SpawnPollInterval = 10 * time.Millisecond
	svc, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(svc)
	defer srv.Close()
	payload := map[string]any{
		"ticket_id": "t-unk", "agent_type": "custom:pi-remote", "working_dir": "/work/bridge",
		"model": "STABLE_MODEL", "prompt": makePrompt("UNKNOWN"),
	}
	status, body, _ := postDispatch(t, srv.URL+"/dispatch", "d-unknown-1", payload)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("unknown status=%d body=%s", status, body)
	}
	recs, _ := ReadRecords(e.ledgerPath, 10)
	if len(recs) != 1 || recs[0].Outcome != "unknown" || recs[0].SpawnVerified {
		t.Fatalf("unknown records = %+v", recs)
	}
	calls := len(e.codeg.Calls())
	status2, body2, _ := postDispatch(t, srv.URL+"/dispatch", "d-unknown-1", payload)
	if status2 != status || body2 != body {
		t.Fatalf("unknown duplicate changed: %d %s", status2, body2)
	}
	if len(e.codeg.Calls()) != calls {
		t.Fatalf("unknown duplicate re-prompted: %v", e.codeg.Calls())
	}
	if raw, _ := os.ReadFile(e.settingsA); string(raw) != initialSettings {
		t.Fatalf("settings not restored on unknown: %s", raw)
	}
}

func TestSettingsFailureRejectsBeforeCodeg(t *testing.T) {
	e := newTestEnv(t)
	if err := os.WriteFile(e.settingsB, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc, err := New(e.config("real"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(svc)
	defer srv.Close()
	status, body, _ := postDispatch(t, srv.URL+"/dispatch", "d-bad-settings", map[string]any{
		"ticket_id": "t-bs", "agent_type": "custom:pi-remote", "working_dir": "/work/bridge",
		"model": "STABLE_MODEL", "prompt": makePrompt("BADSETTINGS"),
	})
	if status < 400 || status >= 500 {
		t.Fatalf("settings failure status=%d body=%s", status, body)
	}
	if len(e.codeg.Calls()) != 0 {
		t.Fatalf("settings failure called codeg: %v", e.codeg.Calls())
	}
	if raw, _ := os.ReadFile(e.settingsA); string(raw) != initialSettings {
		t.Fatalf("settingsA modified: %s", raw)
	}

	e2 := newTestEnv(t)
	cfg2 := e2.config("real")
	cfg2.writeSettings = func(path string, data []byte) error { return nil }
	svc2, err := New(cfg2)
	if err != nil {
		t.Fatal(err)
	}
	srv2 := httptest.NewServer(svc2)
	defer srv2.Close()
	status, body, _ = postDispatch(t, srv2.URL+"/dispatch", "d-readback", map[string]any{
		"ticket_id": "t-rb", "agent_type": "custom:pi-remote", "working_dir": "/work/bridge",
		"model": "STABLE_MODEL", "prompt": makePrompt("READBACK"),
	})
	if status < 400 || status >= 500 {
		t.Fatalf("readback mismatch status=%d body=%s", status, body)
	}
	if len(e2.codeg.Calls()) != 0 {
		t.Fatalf("readback mismatch called codeg: %v", e2.codeg.Calls())
	}
}

func TestPromptRefTraversalRejected(t *testing.T) {
	e := newTestEnv(t)
	if err := os.WriteFile(filepath.Join(e.promptRoot, "good.txt"), []byte("good prompt text"), 0o600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(e.dir, "secret.txt")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc, err := New(e.config("shadow"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(svc)
	defer srv.Close()
	for i, ref := range []string{"../secret.txt", "/etc/passwd", secret, "sub/../../secret.txt"} {
		status, body, _ := postDispatch(t, srv.URL+"/dispatch", fmt.Sprintf("d-ref-%d", i), map[string]any{
			"ticket_id": "t-ref", "agent_type": "custom:pi-remote", "working_dir": "/work/bridge",
			"model": "STABLE_MODEL", "prompt_ref": ref,
		})
		if status != http.StatusBadRequest {
			t.Fatalf("ref %q status=%d body=%s", ref, status, body)
		}
	}
	status, body, _ := postDispatch(t, srv.URL+"/dispatch", "d-ref-good", map[string]any{
		"ticket_id": "t-ref-good", "agent_type": "custom:pi-remote", "working_dir": "/work/bridge",
		"model": "STABLE_MODEL", "prompt_ref": "good.txt",
	})
	if status != http.StatusOK {
		t.Fatalf("good ref status=%d body=%s", status, body)
	}
}

func TestModelLockBusyAndPausedReturn429(t *testing.T) {
	e := newTestEnv(t)
	cfg := e.config("real")
	svc, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(svc)
	defer srv.Close()
	lockFile, err := os.OpenFile(cfg.ModelLockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := fslock.TryLock(lockFile, true)
	if err != nil || !ok {
		t.Fatalf("test lock: ok=%v err=%v", ok, err)
	}
	payload := map[string]any{
		"ticket_id": "t-mlock", "agent_type": "custom:pi-remote", "working_dir": "/work/bridge",
		"model": "STABLE_MODEL", "prompt": makePrompt("MODELOCK"),
	}
	status, body, hdr := postDispatch(t, srv.URL+"/dispatch", "d-mlock", payload)
	if status != http.StatusTooManyRequests || hdr.Get("Retry-After") == "" {
		t.Fatalf("model lock busy status=%d hdr=%v body=%s", status, hdr, body)
	}
	_ = fslock.Unlock(lockFile)
	_ = lockFile.Close()
	if len(e.codeg.Calls()) != 0 {
		t.Fatalf("model lock busy called codeg: %v", e.codeg.Calls())
	}

	e2 := newTestEnv(t)
	cfg2 := e2.config("shadow")
	cfg2.Paused = true
	svc2, err := New(cfg2)
	if err != nil {
		t.Fatal(err)
	}
	srv2 := httptest.NewServer(svc2)
	defer srv2.Close()
	status, body, hdr = postDispatch(t, srv2.URL+"/dispatch", "d-paused", map[string]any{
		"ticket_id": "t-paused", "agent_type": "custom:pi-remote", "working_dir": "/work/bridge",
		"model": "STABLE_MODEL", "prompt": makePrompt("PAUSED"),
	})
	if status != http.StatusTooManyRequests || hdr.Get("Retry-After") == "" {
		t.Fatalf("paused status=%d hdr=%v body=%s", status, hdr, body)
	}
	recs, _ := ReadRecords(e2.ledgerPath, 10)
	if len(recs) != 0 {
		t.Fatalf("paused should not memoize/account accepted: %+v", recs)
	}
}

func TestUnknownWorkdirRejected(t *testing.T) {
	e := newTestEnv(t)
	svc, err := New(e.config("shadow"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(svc)
	defer srv.Close()
	status, body, _ := postDispatch(t, srv.URL+"/dispatch", "d-bad-dir", map[string]any{
		"ticket_id": "t-bad-dir", "agent_type": "custom:pi-remote", "working_dir": "/work/unknown",
		"model": "STABLE_MODEL", "prompt": makePrompt("BADDIR"),
	})
	if status != http.StatusBadRequest {
		t.Fatalf("unknown workdir status=%d body=%s", status, body)
	}
	if len(e.codeg.Calls()) != 0 {
		t.Fatal("unknown workdir called codeg")
	}
}
