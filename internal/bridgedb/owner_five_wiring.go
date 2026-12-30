package bridgedb

import "github.com/stickland1101/bridge/internal/ownerfive"

// OwnerFiveProbe is the per-table true-row probe for gate #9: the
// table's deadline, last update, and evidence handle. The owner comes
// from OwnerTables, never from the probe.
type OwnerFiveProbe struct {
	DeadlineUnix int64
	UpdatedUnix  int64
	Handle       string
}

// JudgeOwnerTables is the production caller of ownerfive for the five
// pipeline tables: named owners from OwnerTables plus caller probes.
// A table without a probe is judged missing, not zero.
func JudgeOwnerTables(nowUnix int64, probes map[string]OwnerFiveProbe) ownerfive.Result {
	owners := OwnerTables()
	tables := make([]string, 0, len(owners))
	rows := make(map[string]ownerfive.Row, len(owners))
	for _, e := range owners {
		tables = append(tables, e.Table)
		if p, ok := probes[e.Table]; ok {
			rows[e.Table] = ownerfive.Row{Owner: e.Owner, DeadlineUnix: p.DeadlineUnix, UpdatedUnix: p.UpdatedUnix, Handle: p.Handle}
		}
	}
	return ownerfive.JudgeTables(tables, ownerfive.Input{NowUnix: nowUnix, Rows: rows})
}
