package dash

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/credevents"
)

// Impl3: GET /api/creds/events (lane/repo/ref/allow-deny/time filters,
// admin-only, missing-DB empty state) and lane/repo/ref scoping on
// /api/creds/denials.

func TestCredsEventsEndpointFiltersAndMissingDB(t *testing.T) {
	c, _, _ := setupCredsDash(t, true)
	h := c.Handler("")

	// Missing DB: fail-open empty state, 200, and the file is NOT created.
	dbPath := c.credsDBPath()
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("precondition: db should be missing, stat err=%v", err)
	}
	w := doReq(h, "GET", "/api/creds/events?lane=lane-a&decision=deny", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("missing-db events status = %d body=%s", w.Code, w.Body.String())
	}
	var emptyResp struct {
		OK      bool               `json:"ok"`
		Missing bool               `json:"missing_db"`
		Count   int                `json:"count"`
		Events  []credevents.Event `json:"events"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &emptyResp); err != nil {
		t.Fatalf("parse missing response: %v body=%s", err, w.Body.String())
	}
	if !emptyResp.OK || !emptyResp.Missing || emptyResp.Count != 0 || len(emptyResp.Events) != 0 {
		t.Fatalf("missing response = %+v", emptyResp)
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("missing-db query created the DB file (stat err=%v)", err)
	}
	// Denials on missing DB likewise fail-open empty, no file.
	w = doReq(h, "GET", "/api/creds/denials", "admin", "apw", "")
	if w.Code != http.StatusOK || !bytes.Contains(w.Body.Bytes(), []byte(`"missing_db":true`)) {
		t.Fatalf("missing denials = %d %s", w.Code, w.Body.String())
	}

	// Seed a real DB with mixed decisions/refs and one planted secret.
	now := time.Now().UTC()
	db, err := credevents.Open(context.Background(), credevents.Options{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	secret := "cbt" + "_EventsEndpoint_0123456789"
	for _, e := range []credevents.Event{
		{TS: now.Add(-time.Minute).UnixMilli(), Actor: "lane", Event: "use.git", Entry: "gh", Lane: "lane-a", Repo: "acme/repo", Ref: "refs/heads/main", Decision: "deny", Code: "protected-ref", Result: "denied", Detail: "tok=" + secret},
		{TS: now.Add(-30 * time.Second).UnixMilli(), Actor: "lane", Event: "use.git", Entry: "gh", Lane: "lane-a", Repo: "acme/repo", Ref: "refs/heads/fix/x", Decision: "allow", Result: "ok"},
		{TS: now.Add(-10 * time.Second).UnixMilli(), Actor: "lane", Event: "use.git", Entry: "gh", Lane: "lane-b", Repo: "acme/other", Ref: "refs/heads/main", Decision: "deny", Code: "protected-ref", Result: "denied"},
	} {
		if _, err := db.AppendEvent(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()

	// The query/filter tests exercise the explicit SQLite compatibility path.
	// A separate passive-reader test covers the default with a cold WAL DB.
	c.cfg.LegacySQLiteReads = true

	// Viewer forbidden.
	if w := doReq(h, "GET", "/api/creds/events", "view", "vpw", ""); w.Code != http.StatusForbidden {
		t.Fatalf("viewer events status = %d", w.Code)
	}
	// Bad decision rejected.
	if w := doReq(h, "GET", "/api/creds/events?decision=maybe", "admin", "apw", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("bad decision status = %d body=%s", w.Code, w.Body.String())
	}

	type eventsResp struct {
		OK      bool               `json:"ok"`
		Missing bool               `json:"missing_db"`
		Count   int                `json:"count"`
		Events  []credevents.Event `json:"events"`
	}
	get := func(path string) eventsResp {
		t.Helper()
		w := doReq(h, "GET", path, "admin", "apw", "")
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d body=%s", path, w.Code, w.Body.String())
		}
		if bytes.Contains(w.Body.Bytes(), []byte(secret)) {
			t.Fatalf("GET %s leaked planted secret", path)
		}
		var resp eventsResp
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		if resp.Missing {
			t.Fatalf("GET %s unexpectedly missing_db", path)
		}
		return resp
	}
	if r := get("/api/creds/events"); r.Count != 3 {
		t.Fatalf("all count = %d want 3", r.Count)
	}
	if r := get("/api/creds/events?decision=deny"); r.Count != 2 {
		t.Fatalf("deny count = %d want 2", r.Count)
	}
	if r := get("/api/creds/events?decision=allow&ref=refs/heads/fix/x"); r.Count != 1 || r.Events[0].Lane != "lane-a" {
		t.Fatalf("allow+ref = %+v", r)
	}
	if r := get("/api/creds/events?lane=lane-a&repo=acme/repo&ref=refs/heads/main&decision=deny"); r.Count != 1 {
		t.Fatalf("scoped count = %d want 1 (%+v)", r.Count, r)
	}
	if r := get("/api/creds/events?repo=acme/other"); r.Count != 1 {
		t.Fatalf("repo count = %d want 1", r.Count)
	}
	// Time filter: since 20s ago leaves only the newest row.
	if r := get("/api/creds/events?since_s=20"); r.Count != 1 {
		t.Fatalf("since_s count = %d want 1", r.Count)
	}

	// Denials scoped by lane+repo+ref via the same params.
	w = doReq(h, "GET", "/api/creds/denials?since_s=3600&lane=lane-a&repo=acme/repo&ref=refs/heads/main", "admin", "apw", "")
	if w.Code != http.StatusOK {
		t.Fatalf("scoped denials status = %d body=%s", w.Code, w.Body.String())
	}
	var dr struct {
		OK      bool                   `json:"ok"`
		Denials credevents.DenialStats `json:"denials"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &dr); err != nil {
		t.Fatalf("parse scoped denials: %v", err)
	}
	if !dr.OK || dr.Denials.Denied != 1 || !bucketHas(dr.Denials.ByRef, "refs/heads/main", 1) {
		t.Fatalf("scoped denials = %+v", dr.Denials)
	}
	// Sanity: the seeded DB file really is at the collector path.
	if filepath.Base(dbPath) != "bridge.db" {
		t.Fatalf("unexpected dbPath %s", dbPath)
	}
}
