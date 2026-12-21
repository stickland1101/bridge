package relayctl

import (
	"strconv"

	"github.com/stickland1101/bridge/internal/bridgedb"
)

// OwnerSnapshot projects only the public, typed fields into the owner. It
// never copies raw diagnostics, peer addresses, PID, or credential material.
func OwnerSnapshot(st *StatusFile, observedAtMS int64) bridgedb.RelaySnapshot {
	out := bridgedb.RelaySnapshot{ObservedAtMS: observedAtMS,
		Groups: make([]bridgedb.ObservedRelayGroup, 0, len(st.Groups))}
	for _, g := range st.Groups {
		port, _ := strconv.Atoi(g.ID) // invalid IDs are rejected by the owner
		out.Groups = append(out.Groups, bridgedb.ObservedRelayGroup{
			Port: port, Enabled: g.Enabled, Agents: g.Agents, Members: g.Members, Backends: g.Backends,
		})
	}
	return out
}

// StatusFromOwner converts the projection for existing dashboard consumers.
// The source heartbeat, not the time at which the panel read the socket,
// supplies the observation timestamp (even for a zero-group observation).
func StatusFromOwner(in bridgedb.RelayObservation) *StatusFile {
	out := &StatusFile{Version: Version, Updated: in.ObservedAtMS / 1000, Groups: make([]GroupStatus, 0, len(in.Groups))}
	for _, g := range in.Groups {
		id := strconv.Itoa(g.Port)
		out.Groups = append(out.Groups, GroupStatus{
			ID: id, Enabled: g.Enabled, Agents: g.Agents,
			Members: g.Members, Backends: g.Backends, Updated: out.Updated,
		})
	}
	return out
}
