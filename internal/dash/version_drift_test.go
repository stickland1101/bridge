package dash

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stickland1101/bridge/internal/versiondrift"
)

// dash/health 接点只留接口 + 点名：注入 VersionDrift hook 时 Snapshot 透出
// version_drift（含旧 ~/.local/bin/bridge 的 UNKNOWN/old 点名），不对 UI 做改动。
func TestSnapshotCarriesVersionDriftReport(t *testing.T) {
	col, _, _ := newTestCollector(t)
	report := &versiondrift.Report{
		Version:   1,
		CreatedAt: "2026-12-17T00:00:00Z",
		ReleaseID: "4c29f40",
		OK:        false,
		Components: map[string]versiondrift.Component{
			versiondrift.ComponentLocalBin: {
				Status:  versiondrift.StatusOld,
				Version: "2026-12-09",
				Path:    "/home/test/.local/bin/bridge",
				Label:   "~/.local/bin/bridge",
				Impact:  "第四份旧客户端",
			},
		},
	}
	called := 0
	col.cfg.VersionDrift = func() *versiondrift.Report {
		called++
		return report
	}
	snap := col.Refresh(context.Background())
	if called != 1 || snap.VersionDrift == nil {
		t.Fatalf("VersionDrift hook not surfaced: called=%d snap=%+v", called, snap.VersionDrift)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"version_drift"`) || !strings.Contains(string(raw), `.local/bin/bridge`) {
		t.Fatalf("snapshot JSON missing version_drift: %s", raw)
	}
}
