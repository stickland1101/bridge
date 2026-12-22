package featureflags

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// Snapshot is the portable flag inventory injected by a deploying repo.
type Snapshot struct {
	Schema        string          `json:"schema"`
	Version       string          `json:"version"`
	GeneratedAtMS int64           `json:"generated_at_ms"`
	Flags         []bridgedb.Flag `json:"flags"`
}

// ExportSnapshot reads the registry and content-addresses the inventory.
func ExportSnapshot(ctx context.Context, src interface {
	ListFlags(context.Context, string) ([]bridgedb.Flag, error)
}, nowMS int64) (Snapshot, []byte, error) {
	flags, err := src.ListFlags(ctx, "")
	if err != nil {
		return Snapshot{}, nil, err
	}
	version, err := bridgedb.SnapshotVersion(flags)
	if err != nil {
		return Snapshot{}, nil, err
	}
	if nowMS <= 0 {
		nowMS = time.Now().UTC().UnixMilli()
	}
	snap := Snapshot{Schema: "bridge.flags/v1", Version: version, GeneratedAtMS: nowMS, Flags: flags}
	b, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return Snapshot{}, nil, err
	}
	return snap, append(b, '\n'), nil
}

// DecodeSnapshot validates the schema and recomputes the version so a stale or
// edited file cannot be deployed under a false version.
func DecodeSnapshot(raw []byte) (Snapshot, error) {
	var snap Snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return Snapshot{}, fmt.Errorf("featureflags: decode snapshot: %w", err)
	}
	if snap.Schema != "bridge.flags/v1" {
		return Snapshot{}, fmt.Errorf("featureflags: snapshot schema %q", snap.Schema)
	}
	version, err := bridgedb.SnapshotVersion(snap.Flags)
	if err != nil {
		return Snapshot{}, err
	}
	if version != snap.Version {
		return Snapshot{}, fmt.Errorf("featureflags: snapshot version %q != content %q", snap.Version, version)
	}
	return snap, nil
}

// DeploymentFor turns a validated snapshot into the deployments-table row.
func DeploymentFor(snap Snapshot, deploymentID, repo, environment, commit, appliedBy string, nowMS int64) (bridgedb.Deployment, error) {
	payload, err := bridgedb.MarshalFlagSnapshotPayload(snap.Flags)
	if err != nil {
		return bridgedb.Deployment{}, err
	}
	return bridgedb.Deployment{
		DeploymentID: deploymentID, Repo: repo, Environment: environment, CommitSHA: commit,
		FlagSnapshotVersion: snap.Version, FlagSnapshotJSON: string(payload),
		DeployedAtMS: nowMS, AppliedBy: appliedBy,
	}, nil
}
