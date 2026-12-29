package bridgedb

import (
	"context"
	"path/filepath"
	"testing"
)

// Legacy backend rows written before the dash-import marker existed
// (e.g. removed kaggle cards) must be pruned by a complete components
// snapshot: the importer is the only writer of backends.
func TestSyncDashComponentsPrunesUnmarkedStaleRows(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, Options{Path: filepath.Join(t.TempDir(), "bridge.db"), Role: "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.db.ExecContext(ctx, `INSERT INTO backends(backend_id,name,kind,url,state,updated_at,metadata_json)
		VALUES('kaggle-legacy','kaggle-legacy','leased','http://127.0.0.1:9','active',100,'{}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SyncDashComponents(ctx, []DashComponent{
		{Name: "b1", Kind: "leased", URL: "http://127.0.0.1:1", State: "active", UpdatedAt: 200},
	}, 2000); err != nil {
		t.Fatal(err)
	}
	rows, _, err := st.ListDashComponents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Name != "b1" {
		t.Fatalf("stale unmarked row not pruned: %+v", rows)
	}
}
