package bridgedb

// This timestamp migration carries two accounting tables:
//   - lane_outcomes: the terminal outcome verification record from the
//     outcome-gate branch (rebased off the stale integer V9 claim; V9 is the
//     supply watermark and this binary's frozen legacy ceiling is V13).
//   - lane_quality_audits: layer-3 quality audit rows, one per lane terminal
//     row, so weekly false-DONE/return/landing/shadow queries read bridge.db.
//
// The timestamp identity is the applied-set key; the compatibility version is
// allocated above CurrentSchemaVersion at apply time so older binaries degrade
// to schema_newer instead of colliding with a parallel branch's integer slot.

const laneOutcomesQualityMigrationID = "20261221124500_lane_outcomes_quality_audits"

const schemaLaneOutcomesQuality = `
CREATE TABLE lane_outcomes (
	lane_id TEXT PRIMARY KEY,
	outcome TEXT NOT NULL CHECK (outcome IN ('settled_verified','unpushed','silent_degenerate','zombie','cancelled')),
	model TEXT NOT NULL DEFAULT '',
	branch TEXT NOT NULL DEFAULT '',
	remote_head TEXT NOT NULL DEFAULT '',
	remote_state TEXT NOT NULL DEFAULT '',
	mode TEXT NOT NULL DEFAULT 'shadow' CHECK (mode IN ('shadow','active')),
	evidence_json TEXT NOT NULL DEFAULT '{}',
	checked_at INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	CHECK (length(lane_id) BETWEEN 1 AND 128),
	CHECK (length(model) <= 256),
	CHECK (length(branch) <= 512),
	CHECK (length(remote_head) <= 128),
	CHECK (length(remote_state) <= 32),
	CHECK (length(evidence_json) <= 16384)
);
CREATE INDEX idx_lane_outcomes_outcome ON lane_outcomes(outcome, updated_at);
CREATE INDEX idx_lane_outcomes_branch ON lane_outcomes(branch);

CREATE TABLE lane_quality_audits (
	lane_id TEXT PRIMARY KEY,
	branch TEXT NOT NULL DEFAULT '',
	head TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	task_class TEXT NOT NULL DEFAULT '',
	lane_state TEXT NOT NULL DEFAULT '',
	terminal INTEGER NOT NULL DEFAULT 0 CHECK (terminal IN (0,1)),
	outcome TEXT NOT NULL DEFAULT '' CHECK (outcome IN ('','settled_verified','unpushed','silent_degenerate','zombie','cancelled')),
	outcome_mode TEXT NOT NULL DEFAULT 'shadow' CHECK (outcome_mode IN ('shadow','active')),
	remote_state TEXT NOT NULL DEFAULT '',
	remote_head TEXT NOT NULL DEFAULT '',
	machine_gate TEXT NOT NULL DEFAULT 'UNKNOWN' CHECK (machine_gate IN ('PASS','SHADOW','RED','UNKNOWN')),
	gate_mode TEXT NOT NULL DEFAULT 'shadow' CHECK (gate_mode IN ('shadow','strict')),
	gate_expires_at INTEGER NOT NULL DEFAULT 0,
	sampling_checked INTEGER NOT NULL DEFAULT 0 CHECK (sampling_checked IN (0,1)),
	sampling_verdict TEXT NOT NULL DEFAULT '' CHECK (sampling_verdict IN ('','pass','fail','unknown')),
	sampling_note TEXT NOT NULL DEFAULT '',
	rating TEXT NOT NULL DEFAULT 'D' CHECK (rating IN ('A','B','C','D')),
	fake_done INTEGER NOT NULL DEFAULT 0 CHECK (fake_done IN (0,1)),
	fake_done_reason TEXT NOT NULL DEFAULT '',
	returned INTEGER NOT NULL DEFAULT 0 CHECK (returned IN (0,1)),
	return_reason TEXT NOT NULL DEFAULT '',
	landed INTEGER NOT NULL DEFAULT 0 CHECK (landed IN (0,1)),
	landed_evidence TEXT NOT NULL DEFAULT '',
	evidence_json TEXT NOT NULL DEFAULT '{}',
	audited_at INTEGER NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	CHECK (length(lane_id) BETWEEN 1 AND 128),
	CHECK (length(branch) <= 512),
	CHECK (length(head) <= 128),
	CHECK (length(model) <= 256),
	CHECK (length(task_class) <= 128),
	CHECK (length(lane_state) <= 32),
	CHECK (length(remote_state) <= 32),
	CHECK (length(remote_head) <= 128),
	CHECK (length(sampling_note) <= 2048),
	CHECK (length(fake_done_reason) <= 1024),
	CHECK (length(return_reason) <= 1024),
	CHECK (length(landed_evidence) <= 2048),
	CHECK (length(evidence_json) <= 16384),
	CHECK (landed = 0 OR length(landed_evidence) > 0),
	CHECK (terminal = 0 OR lane_state IN ('settled','merged','deployed','abandoned')),
	CHECK (audited_at > 0)
);
CREATE INDEX idx_lane_quality_audits_terminal ON lane_quality_audits(terminal, fake_done, returned, landed, audited_at);
CREATE INDEX idx_lane_quality_audits_model ON lane_quality_audits(model, task_class);
CREATE INDEX idx_lane_quality_audits_gate ON lane_quality_audits(gate_mode, gate_expires_at);
CREATE INDEX idx_lane_quality_audits_outcome ON lane_quality_audits(outcome, updated_at);
`

func init() {
	registerTimestampMigration(laneOutcomesQualityMigrationID, "lane_outcomes+quality_audits", schemaLaneOutcomesQuality)
}
