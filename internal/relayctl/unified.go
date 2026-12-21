package relayctl

// Phase-1 bridge between relay-status.json and bridgedb.relay_groups. The JSON
// file remains authoritative; a unified write failure never prevents the file
// from being written. Readers try the unified DB first and fall back to the
// file on any error, empty DB, or newer-schema degradation.

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

type unifiedRelayMeta struct {
	Version int         `json:"version,omitempty"`
	PID     int         `json:"pid,omitempty"`
	Status  GroupStatus `json:"status"`
}

const unifiedRelayMetaLimit = 4096

// WriteUnifiedStatus mirrors a complete relay status snapshot into the unified
// DB. Only display/state fields are stored; tokens and enrollment codes never
// appear in StatusFile and are never copied here.
func WriteUnifiedStatus(ctx context.Context, store *bridgedb.Store, st *StatusFile) error {
	if store == nil || st == nil {
		return nil
	}
	groups := make([]bridgedb.RelayGroup, 0, len(st.Groups))
	now := time.Now().UnixMilli()
	for _, g := range st.Groups {
		if g.ID == "" {
			continue
		}
		meta, err := relayMetaJSON(st, g)
		if err != nil {
			return err
		}
		updated := now
		if g.Updated > 0 {
			updated = g.Updated * 1000
		}
		state := "disabled"
		if g.Enabled {
			state = "active"
		}
		groups = append(groups, bridgedb.RelayGroup{
			RelayGroupID: bridgedb.StableID("relay_group", g.ID),
			Name:         g.ID,
			Listen:       g.Listen,
			Enabled:      g.Enabled,
			ControlState: state,
			UpdatedAt:    updated,
			MetadataJSON: meta,
		})
	}
	return store.SyncRelayGroups(ctx, groups, true)
}

func relayMetaJSON(st *StatusFile, g GroupStatus) (string, error) {
	meta := unifiedRelayMeta{Version: st.Version, PID: st.PID, Status: g}
	raw, err := json.Marshal(meta)
	if err != nil {
		return "", err
	}
	if len(raw) <= unifiedRelayMetaLimit {
		return string(raw), nil
	}
	// Keep the schema-v1 4KiB metadata bound. First sacrifice the verbose
	// per-backend state list, then clip long error/reject diagnostics.
	meta.Status.BackendStates = nil
	meta.Status.StreamDrops = nil
	meta.Status.HotReload = nil
	if raw, err = json.Marshal(meta); err != nil {
		return "", err
	}
	if len(raw) <= unifiedRelayMetaLimit {
		return string(raw), nil
	}
	meta.Status.Error = clipText(meta.Status.Error, 512)
	meta.Status.Reject = clipText(meta.Status.Reject, 512)
	if raw, err = json.Marshal(meta); err != nil {
		return "", err
	}
	if len(raw) > unifiedRelayMetaLimit {
		return "", fmt.Errorf("%w: relay group %q metadata exceeds %d bytes", bridgedb.ErrInvalid, g.ID, unifiedRelayMetaLimit)
	}
	return string(raw), nil
}

func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// LoadUnifiedStatus reads relay current state from the unified DB. A missing
// DB, empty table, unreadable row, or newer/degraded schema is an error so the
// caller can fall back to relay-status.json.
func LoadUnifiedStatus(ctx context.Context, path string) (*StatusFile, error) {
	store, err := bridgedb.Open(ctx, bridgedb.Options{
		Path: path, Role: "dash-relay", ReadOnly: true, NoRegister: true,
	})
	if err != nil {
		return nil, err
	}
	defer store.Close()
	if h := store.Health(ctx); h.Status == "degraded" {
		return nil, fmt.Errorf("bridgedb relay read: degraded: %s", h.DegradedReason)
	}
	rows, err := store.ListRelayGroups(ctx)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, bridgedb.ErrNotFound
	}
	out := &StatusFile{Version: Version, Groups: make([]GroupStatus, 0, len(rows))}
	for _, row := range rows {
		var meta unifiedRelayMeta
		if err := json.Unmarshal([]byte(row.MetadataJSON), &meta); err == nil && meta.Status.ID != "" {
			out.Groups = append(out.Groups, meta.Status)
			if out.PID == 0 {
				out.PID = meta.PID
			}
			if meta.Version > out.Version {
				out.Version = meta.Version
			}
		} else {
			out.Groups = append(out.Groups, GroupStatus{
				ID: row.Name, Listen: row.Listen, Enabled: row.Enabled,
				Updated: row.UpdatedAt / 1000,
			})
		}
		if row.UpdatedAt/1000 > out.Updated {
			out.Updated = row.UpdatedAt / 1000
		}
	}
	out.SortGroups()
	return out, nil
}
