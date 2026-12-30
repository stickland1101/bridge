package dashcollect

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	sessionlog "github.com/stickland1101/bridge/internal/session"
)

// E1 fail-first: backends.json is configuration, not health. A component with
// no health source must be显形 unknown, never state=active (which the read
// side counts as online).
func TestReadComponentsWithoutHealthSourceIsUnknownNotActive(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "backends.json")
	writeFile(t, path, `{"backends":[
		{"name":"colab-a","url":"http://127.0.0.1:19001","kind":"colab","session":true,"max_concurrent":1},
		{"name":"kaggle-a","url":"http://127.0.0.1:19002","kind":"kaggle","session":true,"max_concurrent":1}
	]}`)
	present, comps, err := ReadComponents(path, 1700000100000)
	if err != nil || !present || len(comps) != 2 {
		t.Fatalf("present=%v comps=%+v err=%v", present, comps, err)
	}
	for _, c := range comps {
		if c.State == "active" {
			t.Fatalf("component %s state=active without any health fact (online虚高根因)", c.Name)
		}
		var meta map[string]any
		if err := json.Unmarshal([]byte(c.MetadataJSON), &meta); err != nil {
			t.Fatal(err)
		}
		if meta["health_state"] != "unknown" {
			t.Fatalf("component %s health_state=%v want unknown, meta=%s", c.Name, meta["health_state"], c.MetadataJSON)
		}
	}
}

// E1 fail-first: a session淘汰 by DISCONNECT (legacy registry: stale, not
// live) must not be stored as active in DB.
func TestSessionsFromEventsStaleIsNotActive(t *testing.T) {
	now := time.Unix(1700000100, 0)
	events := []sessionlog.Event{
		{TS: now.Unix() - 60, ID: "s1", Kind: "START", Backend: "colab-a", Trace: "tr-1", SID: "sid-1"},
		{TS: now.Unix() - 50, ID: "s1", Kind: "CONNECT", Backend: "colab-a", Trace: "tr-1", SID: "sid-1"},
		{TS: now.Unix() - 40, ID: "s1", Kind: "DISCONNECT", Backend: "colab-a", Trace: "tr-1", SID: "sid-1"},
		{TS: now.Unix() - 30, ID: "s2", Kind: "START", Backend: "colab-a", Trace: "tr-2", SID: "sid-2"},
		{TS: now.Unix() - 20, ID: "s2", Kind: "CONNECT", Backend: "colab-a", Trace: "tr-2", SID: "sid-2"},
	}
	got := SessionsFromEventsAt(events, now.UnixMilli(), 10*time.Minute)
	active := 0
	for _, s := range got {
		if s.State == "active" {
			active++
		}
	}
	if active != 1 {
		t.Fatalf("active=%d want 1 (stale淘汰会话不得计 live): %+v", active, got)
	}
}

func TestApplyComponentHealthOnlineOfflineStaleDynamic(t *testing.T) {
	dir := t.TempDir()
	now := int64(1700000100)
	writeFile(t, filepath.Join(dir, "colab.json"), `{"provider":"colab","kind":"leased","updated_at":1700000090,"backends":[
		{"name":"colab-a","state":"healthy","health_ok":true,"sessions":{"active":2,"max":4}},
		{"name":"colab-b","state":"offline","health_ok":false},
		{"name":"colab-dyn","state":"draining","health_ok":true,"sessions":{"active":1,"max":2}}
	]}`)
	writeFile(t, filepath.Join(dir, "kaggle.json"), `{"provider":"kaggle","kind":"leased","updated_at":1699999000,"backends":[
		{"name":"kaggle-a","state":"healthy","health_ok":true}
	]}`)
	present, comps, err := ReadComponents(writeBackendsFixture(t), now*1000)
	if err != nil || !present {
		t.Fatalf("present=%v err=%v", present, err)
	}
	got := ApplyComponentHealth(comps, []string{dir}, now*1000)
	byName := map[string]struct {
		state, health string
		max           int
	}{}
	for _, c := range got {
		var meta map[string]any
		if err := json.Unmarshal([]byte(c.MetadataJSON), &meta); err != nil {
			t.Fatal(err)
		}
		byName[c.Name] = struct {
			state, health string
			max           int
		}{c.State, meta["health_state"].(string), c.MaxSessions}
		if meta["health_checked_at"].(float64) != float64(now) {
			t.Fatalf("%s health_checked_at=%v", c.Name, meta["health_checked_at"])
		}
	}
	want := map[string][2]string{
		"colab-a":   {"active", "online"},
		"colab-b":   {"disabled", "offline"},
		"colab-dyn": {"draining", "online"},  // provider dynamic card, total scope
		"kaggle-a":  {"disabled", "unknown"}, // stale provider file
		"local-a":   {"active", "online"}, // local_synthetic mirrors router.healthy b.Local
	}
	for name, w := range want {
		g, ok := byName[name]
		if !ok || g.state != w[0] || g.health != w[1] {
			t.Fatalf("%s=%+v ok=%v want state=%s health=%s (all=%+v)", name, g, ok, w[0], w[1], byName)
		}
	}
	if byName["colab-a"].max != 4 {
		t.Fatalf("colab-a max_sessions=%d want 4 from provider", byName["colab-a"].max)
	}
}

func writeBackendsFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "backends.json")
	writeFile(t, path, `{"backends":[
		{"name":"local-a","local":true,"session":true,"max_concurrent":2},
		{"name":"colab-a","url":"http://127.0.0.1:19001","kind":"colab","session":true,"max_concurrent":1},
		{"name":"colab-b","url":"http://127.0.0.1:19003","kind":"colab","session":true,"max_concurrent":1},
		{"name":"kaggle-a","url":"http://127.0.0.1:19002","kind":"kaggle","session":true,"max_concurrent":1}
	]}`)
	return path
}

// dash21-health-row: legacy suppresses kind=colab config cards (incl. the
// historical "colab" single card) when lease/provider cards exist
// (dash.go suppressed). Collector must mirror that scope or the suppressed
// row inflates DB total by 1 and, having no provider backend of that name,
// stays health unknown forever. A config row of a leased kind absent from
// a FRESH provider roster is offline (roster absence is a health fact),
// not unknown; absent from a stale/missing roster stays unknown.
func TestApplyComponentHealthColabSuppressedAndRosterAbsentOffline(t *testing.T) {
	dir := t.TempDir()
	now := int64(1700000100)
	writeFile(t, filepath.Join(dir, "colab.json"), `{"provider":"colab","kind":"leased","updated_at":1700000090,"backends":[
		{"name":"colab-a","state":"offline","health_ok":false}
	]}`)
	writeFile(t, filepath.Join(dir, "kaggle.json"), `{"provider":"kaggle","kind":"leased","updated_at":1700000090,"backends":[
		{"name":"kaggle-a","state":"offline","health_ok":false}
	]}`)
	bpath := filepath.Join(t.TempDir(), "backends.json")
	writeFile(t, bpath, `{"backends":[
		{"name":"colab","url":"http://127.0.0.1:19000","kind":"colab","session":true},
		{"name":"colab-a","url":"http://127.0.0.1:19001","kind":"colab","session":true},
		{"name":"kaggle-a","url":"http://127.0.0.1:19002","kind":"kaggle","session":true},
		{"name":"kaggle-gone","url":"http://127.0.0.1:19003","kind":"kaggle","session":true},
		{"name":"local-a","local":true,"session":true}
	]}`)
	present, comps, err := ReadComponents(bpath, now*1000)
	if err != nil || !present {
		t.Fatalf("present=%v err=%v", present, err)
	}
	got := ApplyComponentHealth(comps, []string{dir}, now*1000)
	byName := map[string]string{}
	for _, c := range got {
		var meta map[string]any
		if err := json.Unmarshal([]byte(c.MetadataJSON), &meta); err != nil {
			t.Fatal(err)
		}
		byName[c.Name] = meta["health_state"].(string)
	}
	if _, ok := byName["colab"]; ok {
		t.Fatalf("suppressed colab config row must not be collected when provider roster non-empty: %v", byName)
	}
	if byName["kaggle-gone"] != "offline" {
		t.Fatalf("kaggle-gone absent from fresh roster health=%q want offline: %v", byName["kaggle-gone"], byName)
	}
	if byName["local-a"] != "online" {
		t.Fatalf("local-a health=%q want online (local_synthetic, dash21-local-health)", byName["local-a"])
	}
}

// local resident: legacy router.healthy synthesizes OK for b.Local
// unconditionally (router.go:549); collector must mirror that口径 or
// local/components_online is UNKNOWN forever and blocks the evidence gate.
// A resident row without local=true (remote resident) stays unknown.
func TestApplyComponentHealthLocalSyntheticOnline(t *testing.T) {
	dir := t.TempDir()
	now := int64(1700000100)
	path := filepath.Join(dir, "backends.json")
	writeFile(t, path, `{"backends":[
		{"name":"local","local":true,"session":true,"max_concurrent":2},
		{"name":"unicom-win","kind":"resident","url":"http://127.0.0.1:19003","session":true,"max_concurrent":1}
	]}`)
	present, comps, err := ReadComponents(path, now*1000)
	if err != nil || !present || len(comps) != 2 {
		t.Fatalf("present=%v comps=%+v err=%v", present, comps, err)
	}
	got := ApplyComponentHealth(comps, []string{filepath.Join(dir, "no-provider-status")}, now*1000)
	byName := map[string]map[string]any{}
	states := map[string]string{}
	for _, c := range got {
		var meta map[string]any
		if err := json.Unmarshal([]byte(c.MetadataJSON), &meta); err != nil {
			t.Fatal(err)
		}
		byName[c.Name] = meta
		states[c.Name] = c.State
	}
	if byName["local"]["health_state"] != "online" || byName["local"]["health_source"] != "local_synthetic" || states["local"] != "active" {
		t.Fatalf("local meta=%v state=%s want online/local_synthetic/active", byName["local"], states["local"])
	}
	if byName["local"]["health_observed_at"] != float64(now) {
		t.Fatalf("local observed=%v want %d", byName["local"]["health_observed_at"], now)
	}
	if byName["unicom-win"]["health_state"] != "unknown" || states["unicom-win"] == "active" {
		t.Fatalf("remote resident meta=%v state=%s want unknown/not active", byName["unicom-win"], states["unicom-win"])
	}
}
