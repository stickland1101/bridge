package dash

import (
	"context"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// readBackpressure 读 DB 里各队列当前背压样本（trunk-gate-12）。
// DB 缺失/无样本 => 空（UNKNOWN，不填假 0），不阻断面板采集。
func readBackpressure(dbPath string) []bridgedb.BackpressureSample {
	if dbPath == "" {
		return nil
	}
	store, err := bridgedb.OpenPassiveReadOnly(context.Background(), dbPath)
	if err != nil {
		return nil
	}
	defer store.Close()
	got, err := store.LatestBackpressure(context.Background())
	if err != nil {
		return nil
	}
	return got
}
