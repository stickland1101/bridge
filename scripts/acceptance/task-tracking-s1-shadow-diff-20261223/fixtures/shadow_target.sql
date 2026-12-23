-- Shadow target contract (self-test fixture only).  It is the shape the
-- acceptance checks demand:
--   * tasks is the single authority; the PLAN export is its projection.
--   * observations are a separate input ledger, never a second writer.
--   * the diff reads the PLAN projection and compares exactly
--     state/attempts/epoch.
--   * an observation with no authority row is an explicit UNKNOWN row, not an
--     inner-join drop.
--   * the exit gate is declared and only opens when diff/UNKNOWN/stale are 0.
CREATE TABLE tasks (
	task_id TEXT PRIMARY KEY,
	trace_id TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL DEFAULT 'queued'
		CHECK (state IN ('queued','claimed','running','settled','merged','deployed','canary','done')),
	attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
	max_attempts INTEGER NOT NULL DEFAULT 5,
	epoch INTEGER NOT NULL DEFAULT 0 CHECK (epoch >= 0),
	claim_token_hash TEXT NOT NULL DEFAULT '',
	claim_owner TEXT NOT NULL DEFAULT '',
	claim_expires_at INTEGER NOT NULL DEFAULT 0,
	sla_deadline_at INTEGER NOT NULL DEFAULT 0,
	title TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL DEFAULT 0
);

-- Shadow input: latest executor observation per task.  Not the authority and
-- not the event journal; it may be replaced/truncated by the shadow reader.
CREATE TABLE task_observations (
	observation_id INTEGER PRIMARY KEY AUTOINCREMENT,
	task_id TEXT NOT NULL,
	state TEXT NOT NULL,
	attempts INTEGER NOT NULL DEFAULT 0,
	epoch INTEGER NOT NULL DEFAULT 0,
	observed_at INTEGER NOT NULL
);
CREATE INDEX idx_task_observations_task ON task_observations(task_id, observation_id);

-- Authority projection used by the PLAN export.  The diff's authority side is
-- this view, so "PLAN criteria" and "diff criteria" cannot drift apart.
CREATE VIEW task_plan_export AS
SELECT task_id, title, state, attempts, epoch,
	claim_owner AS owner, sla_deadline_at,
	CASE WHEN state = 'done' THEN 1 ELSE 0 END AS done
FROM tasks
WHERE task_id IS NOT NULL AND task_id <> '';

CREATE VIEW task_observation_latest AS
SELECT o.* FROM task_observations o
WHERE o.observation_id = (
	SELECT MAX(o2.observation_id) FROM task_observations o2 WHERE o2.task_id = o.task_id
);

-- Full shadow diff: one authority row per task plus orphan observations.
-- row_class is the machine-readable disposition; reason is never empty for a
-- non-MATCH row.
CREATE VIEW task_shadow_diff AS
SELECT p.task_id,
	COALESCE(o.state, '') AS observed_state,
	p.state AS authority_state,
	COALESCE(o.attempts, -1) AS observed_attempts,
	p.attempts AS authority_attempts,
	COALESCE(o.epoch, -1) AS observed_epoch,
	p.epoch AS authority_epoch,
	CASE
		WHEN o.task_id IS NULL THEN 'UNKNOWN'
		WHEN o.state IS NOT p.state OR o.attempts IS NOT p.attempts OR o.epoch IS NOT p.epoch THEN 'DIFF'
		WHEN o.observed_at < (SELECT t.updated_at FROM tasks t WHERE t.task_id = p.task_id) THEN 'STALE'
		ELSE 'MATCH'
	END AS row_class,
	CASE
		WHEN o.task_id IS NULL THEN 'no_observation'
		WHEN o.state IS NOT p.state THEN 'state'
		WHEN o.attempts IS NOT p.attempts THEN 'attempts'
		WHEN o.epoch IS NOT p.epoch THEN 'epoch'
		WHEN o.observed_at < (SELECT t.updated_at FROM tasks t WHERE t.task_id = p.task_id) THEN 'stale_observation'
		ELSE ''
	END AS reason
FROM task_plan_export p
LEFT JOIN task_observation_latest o ON o.task_id = p.task_id
UNION ALL
SELECT o.task_id, o.state, '', o.attempts, -1, o.epoch, -1,
	'UNKNOWN', 'orphan_observation'
FROM task_observation_latest o
WHERE NOT EXISTS (SELECT 1 FROM tasks t WHERE t.task_id = o.task_id);

-- Declared shadow exit.  can_exit=1 is only possible when every row is MATCH.
CREATE VIEW task_shadow_exit AS
SELECT
	CASE WHEN SUM(CASE WHEN row_class = 'MATCH' THEN 0 ELSE 1 END) = 0 THEN 1 ELSE 0 END AS can_exit,
	COALESCE(GROUP_CONCAT(DISTINCT CASE WHEN row_class <> 'MATCH' THEN row_class || ':' || reason END), '') AS reason,
	COUNT(*) AS rows_total,
	SUM(CASE WHEN row_class = 'MATCH' THEN 1 ELSE 0 END) AS rows_match,
	SUM(CASE WHEN row_class <> 'MATCH' THEN 1 ELSE 0 END) AS rows_blocked
FROM task_shadow_diff;

-- Scenario rows: t1 matches, t2 disagrees on state+attempts, t3 has no
-- observation (UNKNOWN), t4 is stale (fields agree but observation is old),
-- t-orphan exists only on the observation side (explicit UNKNOWN).
INSERT INTO tasks(task_id, state, attempts, epoch, claim_token_hash, claim_owner, updated_at, created_at, title) VALUES
	('t1', 'claimed', 1, 1, 'h1', 'o1', 100, 10, 't1-title'),
	('t2', 'running', 1, 2, 'h2', 'o2', 100, 20, 't2-title'),
	('t3', 'queued', 0, 0, '', '', 100, 30, 't3-title'),
	('t4', 'merged', 1, 3, '', '', 100, 40, 't4-title');
INSERT INTO task_observations(task_id, state, attempts, epoch, observed_at) VALUES
	('t1', 'claimed', 1, 1, 150),
	('t2', 'settled', 2, 2, 150),
	('t4', 'merged', 1, 3, 50),
	('t-orphan', 'queued', 0, 1, 150);
