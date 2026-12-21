package dash

import (
	"context"
	"errors"
	"os"

	"github.com/stickland1101/bridge/internal/bridgedb"
	"github.com/stickland1101/bridge/internal/lanequeue"
)

var errLiveSQLite = errors.New("live SQLite is not a passive source (requires -legacy-sqlite-reads until a passive reader is available)")

// passiveSQLiteStatus does only a stat. Even mode=ro can initialize WAL/SHM,
// so opening the database is not an option for strict observation.
func passiveSQLiteStatus(path string) error {
	_, err := os.Stat(path)
	if err == nil {
		return errLiveSQLite
	}
	return err
}

func (c *Collector) observeLaneQueue(ctx context.Context) (*lanequeue.View, bool, error) {
	legacy := c.cfg.LaneQueuePath
	var unified string
	if bridgedb.ReadEnabledFor(os.Getenv(bridgedb.ReadEnv), "lane_queue") {
		unified = c.cfg.BridgeDBPath
	}
	if legacy == "" && unified == "" {
		return nil, false, nil
	}
	if c.cfg.LegacySQLiteReads {
		view, err := lanequeue.ReadPreferredView(ctx, legacy, unified, 100, 0)
		return view, true, err
	}
	missingPath := legacy
	if missingPath == "" {
		missingPath = unified
	}
	for _, path := range []string{legacy, unified} {
		if path == "" {
			continue
		}
		if err := passiveSQLiteStatus(path); !errors.Is(err, os.ErrNotExist) {
			return nil, true, err
		}
	}
	return lanequeue.MissingView(missingPath, 0), true, nil
}
