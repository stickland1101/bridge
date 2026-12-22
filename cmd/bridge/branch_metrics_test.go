package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

func TestBranchMetricsShowKeepsFailedRemoteUnknown(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "bridge.db")
	store, err := bridgedb.Open(ctx, bridgedb.Options{Path: dbPath, Role: "test", Source: bridgedb.SourceBridge})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	total := int64(4)
	if _, err := store.RecordBranchMetrics(ctx, bridgedb.BranchMetrics{
		Repo: "bridge", ObservedAtMS: now.UnixMilli(), Source: "ls-remote", Total: &total,
		RemoteObservedAtMS: now.Add(-time.Minute).UnixMilli(),
		RemoteFreshness:    bridgedb.BranchFreshnessUnknown,
		DetailJSON:         `{"observed":false,"ls_remote_error":"fatal: unable to access 'https://code.stickland.top/...': The requested URL returned error: 403"}`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	var out, errb bytes.Buffer
	if code := branchMetricsShowMain([]string{"-db", dbPath, "-repos", "bridge", "-json"}, &out, &errb); code != 0 {
		t.Fatalf("show -json code=%d stderr=%q", code, errb.String())
	}
	var body struct {
		Repos []struct {
			RemoteFreshness struct {
				Status string `json:"status"`
			} `json:"remote_freshness"`
			DetailJSON string `json:"detail_json"`
		} `json:"repos"`
	}
	if err := json.Unmarshal(out.Bytes(), &body); err != nil {
		t.Fatalf("show -json output: %v\n%s", err, out.String())
	}
	if len(body.Repos) != 1 || body.Repos[0].RemoteFreshness.Status != bridgedb.BranchFreshnessUnknown {
		t.Fatalf("remote freshness = %+v, want UNKNOWN", body.Repos)
	}
	if !strings.Contains(body.Repos[0].DetailJSON, "403") {
		t.Fatalf("403 missing from detail: %s", body.Repos[0].DetailJSON)
	}

	out.Reset()
	errb.Reset()
	if code := branchMetricsShowMain([]string{"-db", dbPath, "-repos", "bridge"}, &out, &errb); code != 0 {
		t.Fatalf("show code=%d stderr=%q", code, errb.String())
	}
	if !strings.Contains(out.String(), "remote=unknown") {
		t.Fatalf("text envelope = %q, want remote=unknown", out.String())
	}
}
