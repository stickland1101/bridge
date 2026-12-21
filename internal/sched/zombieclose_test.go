package sched

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeZombieAPI struct {
	convs        []CodegConversationSummary
	conns        []CodegConnection
	snapshots    map[string]*CodegSessionSnapshot
	listConnsErr error
	snapshotErr  error
	updateErr    error
	updates      []fakeZombieUpdate
}

type fakeZombieUpdate struct {
	ID     int64
	Status string
}

func (f *fakeZombieAPI) ListAllConversations(_ context.Context, status string) ([]CodegConversationSummary, error) {
	out := make([]CodegConversationSummary, 0, len(f.convs))
	for _, c := range f.convs {
		if status == "" || strings.TrimSpace(c.Status) == status {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *fakeZombieAPI) ListConnections(context.Context) ([]CodegConnection, error) {
	if f.listConnsErr != nil {
		return nil, f.listConnsErr
	}
	return f.conns, nil
}

func (f *fakeZombieAPI) GetSessionSnapshot(_ context.Context, id string) (*CodegSessionSnapshot, error) {
	if f.snapshotErr != nil {
		return nil, f.snapshotErr
	}
	if s, ok := f.snapshots[id]; ok {
		return s, nil
	}
	return &CodegSessionSnapshot{}, nil
}

func (f *fakeZombieAPI) UpdateConversationStatus(_ context.Context, id int64, status string) error {
	if f.updateErr != nil {
		return f.updateErr
	}
	f.updates = append(f.updates, fakeZombieUpdate{ID: id, Status: status})
	for i := range f.convs {
		if f.convs[i].ID == id {
			f.convs[i].Status = status
		}
	}
	return nil
}

func writeZombieTranscript(t *testing.T, root, agentType, extID string, mtime time.Time, content string) string {
	t.Helper()
	dir := zombieAgentRegistryID(agentType)
	p := filepath.Join(root, dir, extID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return p
}

var zombieTestNow = time.Date(2026, 12, 18, 5, 0, 0, 0, time.UTC)

func zombieBaseConfig(api ZombieConversationAPI, root string) ZombieCloseConfig {
	return ZombieCloseConfig{
		API:             api,
		TranscriptsRoot: root,
		StalledMinAge:   6 * time.Hour,
		SampleWindow:    30 * time.Second,
		MaxClose:        5,
		Now:             zombieTestNow,
		Sleep:           func(time.Duration) {},
	}
}

func zombieSummary(id int64, ext string, updated time.Time) CodegConversationSummary {
	return CodegConversationSummary{
		ID: id, FolderID: 74, Title: "fixture", AgentType: "custom:pi-remote",
		Status: "in_progress", GitBranch: "fix/fixture", ExternalID: ext,
		CreatedAt: updated, UpdatedAt: updated,
	}
}

func TestCloseZombieSessionsCancelsStalledZombie(t *testing.T) {
	root := t.TempDir()
	old := zombieTestNow.Add(-36 * time.Hour)
	writeZombieTranscript(t, root, "custom:pi-remote", "ext-5663", old, "{\"k\":\"header\"}\n")
	api := &fakeZombieAPI{convs: []CodegConversationSummary{zombieSummary(5663, "ext-5663", old)}}
	rep, err := CloseZombieSessions(context.Background(), zombieBaseConfig(api, root))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Closed != 1 || rep.Verified != 1 || rep.WouldClose != 0 {
		t.Fatalf("report = %+v", rep)
	}
	if len(api.updates) != 1 || api.updates[0].ID != 5663 || api.updates[0].Status != "cancelled" {
		t.Fatalf("updates = %+v", api.updates)
	}
	if len(rep.Actions) != 1 || rep.Actions[0].Result != "cancelled" || rep.Actions[0].StatusAfter != "cancelled" {
		t.Fatalf("actions = %+v", rep.Actions)
	}
}

func TestCloseZombieSessionsSkipsLiveConnection(t *testing.T) {
	root := t.TempDir()
	old := zombieTestNow.Add(-36 * time.Hour)
	writeZombieTranscript(t, root, "custom:pi-remote", "ext-live", old, "{\"k\":\"header\"}\n")
	convID := int64(5663)
	api := &fakeZombieAPI{
		convs: []CodegConversationSummary{zombieSummary(5663, "ext-live", old)},
		conns: []CodegConnection{{ID: "aaaaaaaa-0000-1111-2222-333333333333", AgentType: "custom:pi-remote", Status: "connected"}},
		snapshots: map[string]*CodegSessionSnapshot{
			"aaaaaaaa-0000-1111-2222-333333333333": {ConversationID: &convID},
		},
	}
	rep, err := CloseZombieSessions(context.Background(), zombieBaseConfig(api, root))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Closed != 0 || rep.WouldClose != 0 || rep.SkippedLiveConnection != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if len(api.updates) != 0 {
		t.Fatalf("live conversation was updated: %+v", api.updates)
	}
}

func TestCloseZombieSessionsSkipsGrowingTranscript(t *testing.T) {
	root := t.TempDir()
	old := zombieTestNow.Add(-36 * time.Hour)
	p := writeZombieTranscript(t, root, "custom:pi-remote", "ext-grow", old, "{\"k\":\"header\"}\n")
	api := &fakeZombieAPI{convs: []CodegConversationSummary{zombieSummary(5699, "ext-grow", old)}}
	cfg := zombieBaseConfig(api, root)
	cfg.Sleep = func(time.Duration) {
		f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatalf("append: %v", err)
		}
		_, _ = f.WriteString("{\"k\":\"update\"}\n")
		_ = f.Close()
	}
	rep, err := CloseZombieSessions(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Closed != 0 || rep.SkippedGrowing != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if len(api.updates) != 0 {
		t.Fatalf("growing conversation was updated: %+v", api.updates)
	}
}

func TestCloseZombieSessionsSkipsRecentTranscriptWrite(t *testing.T) {
	root := t.TempDir()
	old := zombieTestNow.Add(-36 * time.Hour)
	// updated_at 很旧，但转录最近 10 分钟还在写：不能当僵尸误杀。
	writeZombieTranscript(t, root, "custom:pi-remote", "ext-recent", zombieTestNow.Add(-10*time.Minute), "{\"k\":\"header\"}\n")
	api := &fakeZombieAPI{convs: []CodegConversationSummary{zombieSummary(5700, "ext-recent", old)}}
	rep, err := CloseZombieSessions(context.Background(), zombieBaseConfig(api, root))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Closed != 0 || rep.SkippedRecent != 1 || len(api.updates) != 0 {
		t.Fatalf("report = %+v updates=%+v", rep, api.updates)
	}
}

func TestCloseZombieSessionsSkipsRecentConversation(t *testing.T) {
	root := t.TempDir()
	recent := zombieTestNow.Add(-2 * time.Hour)
	writeZombieTranscript(t, root, "custom:pi-remote", "ext-recent-conv", zombieTestNow.Add(-36*time.Hour), "{\"k\":\"header\"}\n")
	api := &fakeZombieAPI{convs: []CodegConversationSummary{zombieSummary(5701, "ext-recent-conv", recent)}}
	rep, err := CloseZombieSessions(context.Background(), zombieBaseConfig(api, root))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Closed != 0 || rep.SkippedRecent != 1 || len(api.updates) != 0 {
		t.Fatalf("report = %+v updates=%+v", rep, api.updates)
	}
}

func TestCloseZombieSessionsSkipsMissingTranscript(t *testing.T) {
	root := t.TempDir()
	old := zombieTestNow.Add(-36 * time.Hour)
	api := &fakeZombieAPI{convs: []CodegConversationSummary{zombieSummary(5702, "ext-missing", old)}}
	rep, err := CloseZombieSessions(context.Background(), zombieBaseConfig(api, root))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Closed != 0 || rep.SkippedMissingFile != 1 || len(api.updates) != 0 {
		t.Fatalf("report = %+v updates=%+v", rep, api.updates)
	}
}

func TestCloseZombieSessionsDryRunDoesNotMutate(t *testing.T) {
	root := t.TempDir()
	old := zombieTestNow.Add(-36 * time.Hour)
	writeZombieTranscript(t, root, "custom:pi-remote", "ext-dry", old, "{\"k\":\"header\"}\n")
	api := &fakeZombieAPI{convs: []CodegConversationSummary{zombieSummary(5703, "ext-dry", old)}}
	cfg := zombieBaseConfig(api, root)
	cfg.DryRun = true
	rep, err := CloseZombieSessions(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.DryRun || rep.WouldClose != 1 || rep.Closed != 0 || len(api.updates) != 0 {
		t.Fatalf("report = %+v updates=%+v", rep, api.updates)
	}
	if len(rep.Actions) != 1 || rep.Actions[0].Result != "dry-run" {
		t.Fatalf("actions = %+v", rep.Actions)
	}
}

func TestCloseZombieSessionsFailClosedOnConnectionListError(t *testing.T) {
	root := t.TempDir()
	old := zombieTestNow.Add(-36 * time.Hour)
	writeZombieTranscript(t, root, "custom:pi-remote", "ext-err", old, "{\"k\":\"header\"}\n")
	api := &fakeZombieAPI{
		convs:        []CodegConversationSummary{zombieSummary(5704, "ext-err", old)},
		listConnsErr: errors.New("codeg unreachable"),
	}
	rep, err := CloseZombieSessions(context.Background(), zombieBaseConfig(api, root))
	if err == nil {
		t.Fatalf("expected error, report=%+v", rep)
	}
	if len(api.updates) != 0 {
		t.Fatalf("mutated despite connection list failure: %+v", api.updates)
	}
}

func TestCloseZombieSessionsFailClosedOnSnapshotError(t *testing.T) {
	root := t.TempDir()
	old := zombieTestNow.Add(-36 * time.Hour)
	writeZombieTranscript(t, root, "custom:pi-remote", "ext-snaperr", old, "{\"k\":\"header\"}\n")
	api := &fakeZombieAPI{
		convs:       []CodegConversationSummary{zombieSummary(5705, "ext-snaperr", old)},
		conns:       []CodegConnection{{ID: "bbbbbbbb-0000-1111-2222-333333333333"}},
		snapshotErr: errors.New("snapshot failed"),
	}
	rep, err := CloseZombieSessions(context.Background(), zombieBaseConfig(api, root))
	if err == nil {
		t.Fatalf("expected error, report=%+v", rep)
	}
	if len(api.updates) != 0 {
		t.Fatalf("mutated despite snapshot failure: %+v", api.updates)
	}
}

func TestCloseZombieSessionsSkipsNotInProgress(t *testing.T) {
	root := t.TempDir()
	old := zombieTestNow.Add(-36 * time.Hour)
	writeZombieTranscript(t, root, "custom:pi-remote", "ext-done", old, "{\"k\":\"header\"}\n")
	c := zombieSummary(5706, "ext-done", old)
	c.Status = "completed"
	api := &fakeZombieAPI{convs: []CodegConversationSummary{c}}
	// fake ignores the status filter only if list returns all; here list filters,
	// so use a wrapper that returns the completed row anyway to exercise the guard.
	api.convs[0].Status = "completed"
	rep, err := CloseZombieSessions(context.Background(), zombieBaseConfig(api, root))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Closed != 0 || rep.Candidates != 0 || len(api.updates) != 0 {
		t.Fatalf("report = %+v updates=%+v", rep, api.updates)
	}
}

func TestCloseZombieSessionsMaxCloseLimit(t *testing.T) {
	root := t.TempDir()
	old := zombieTestNow.Add(-36 * time.Hour)
	writeZombieTranscript(t, root, "custom:pi-remote", "ext-a", old, "{\"k\":\"header\"}\n")
	writeZombieTranscript(t, root, "custom:pi-remote", "ext-b", old, "{\"k\":\"header\"}\n")
	api := &fakeZombieAPI{convs: []CodegConversationSummary{
		zombieSummary(5707, "ext-a", old),
		zombieSummary(5708, "ext-b", old.Add(-time.Second)),
	}}
	cfg := zombieBaseConfig(api, root)
	cfg.MaxClose = 1
	rep, err := CloseZombieSessions(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Closed != 1 || rep.SkippedLimit != 1 || len(api.updates) != 1 {
		t.Fatalf("report = %+v updates=%+v", rep, api.updates)
	}
	// oldest updated_at first: 5708 (old-1s) before 5707
	if api.updates[0].ID != 5708 {
		t.Fatalf("closed %d, want oldest 5708", api.updates[0].ID)
	}
}

func TestCloseZombieSessionsDefaultUnlimitedNoCapAtFive(t *testing.T) {
	root := t.TempDir()
	oldT := zombieTestNow.Add(-36 * time.Hour)
	var convs []CodegConversationSummary
	for i := 0; i < 8; i++ {
		ext := fmt.Sprintf("ext-nolimit-%d", i)
		writeZombieTranscript(t, root, "custom:pi-remote", ext, oldT.Add(-time.Duration(i)*time.Second), "{\"k\":\"header\"}\n")
		convs = append(convs, zombieSummary(int64(6000+i), ext, oldT))
	}
	api := &fakeZombieAPI{convs: convs}
	cfg := zombieBaseConfig(api, root)
	cfg.MaxClose = 0 // default: no self-imposed cap
	rep, err := CloseZombieSessions(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Closed != 8 || rep.SkippedLimit != 0 || len(api.updates) != 8 {
		t.Fatalf("default must not stop at old invented cap 5: report=%+v updates=%d", rep, len(api.updates))
	}
}

func TestCloseZombieSessionsUpdateErrorIsWarning(t *testing.T) {
	root := t.TempDir()
	old := zombieTestNow.Add(-36 * time.Hour)
	writeZombieTranscript(t, root, "custom:pi-remote", "ext-upderr", old, "{\"k\":\"header\"}\n")
	api := &fakeZombieAPI{
		convs:     []CodegConversationSummary{zombieSummary(5709, "ext-upderr", old)},
		updateErr: errors.New("boom"),
	}
	rep, err := CloseZombieSessions(context.Background(), zombieBaseConfig(api, root))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Closed != 0 || len(rep.Warnings) == 0 || !strings.Contains(rep.Warnings[0], "boom") {
		t.Fatalf("report = %+v", rep)
	}
}

func TestZombieAgentRegistryID(t *testing.T) {
	cases := map[string]string{
		"custom:pi-remote": "pi-remote",
		"claude_code":      "claude-acp",
		"codex":            "codex-acp",
		"pi":               "pi-acp",
		"open_code":        "opencode",
		"":                 "",
	}
	for in, want := range cases {
		if got := zombieAgentRegistryID(in); got != want {
			t.Fatalf("zombieAgentRegistryID(%q)=%q want %q", in, got, want)
		}
	}
}
