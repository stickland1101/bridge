-- Current pre-S1 shape: legacy tasks authority only.  No task_id key, no
-- observation ledger, no PLAN projection, no shadow diff/exit.  This fixture
-- exists to prove the shadow checks are fail-first (red), not vacuous.
CREATE TABLE tasks (
	trace_id TEXT PRIMARY KEY,
	source TEXT NOT NULL DEFAULT 'bridge',
	lane_id TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	instance_id TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL DEFAULT 'starting'
		CHECK (state IN ('starting','active','completed','failed','cancelled','unknown')),
	started_at INTEGER NOT NULL,
	ended_at INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL,
	exit_code INTEGER NOT NULL DEFAULT 0,
	error TEXT NOT NULL DEFAULT '',
	prompt_ref TEXT NOT NULL DEFAULT '',
	prompt_sha256 TEXT NOT NULL DEFAULT '',
	metadata_json TEXT NOT NULL DEFAULT '{}'
);
INSERT INTO tasks(trace_id, state, started_at, updated_at) VALUES
	('legacy-a', 'active', 100, 120),
	('legacy-b', 'completed', 130, 140);
