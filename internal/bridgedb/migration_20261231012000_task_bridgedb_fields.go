package bridgedb

// plan-67a69318-bridgedb-fields: disposition columns gate_reachability needs,
// plus tasks rebuild widening the state CHECK to the side states
// (blocked/waiting_human/exception/dead_letter) — without it CreateTask in a
// side state fails the CHECK from task_tracking_state_machine.
// parent_task_id already added by b1_unified_fields and
// gate_executor_capability by 20261230145817 (main); neither repeated.
// Timestamp after 20261230145817 so the rebuild copies that column.
func init() {
	registerTimestampMigration(
		"20261231012000_task_bridgedb_fields",
		"task_bridgedb_fields",
		`ALTER TABLE tasks ADD COLUMN action_kind TEXT NOT NULL DEFAULT 'lane';
ALTER TABLE tasks ADD COLUMN priority TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN frozen_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN gate_ttl_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN gate_evidence_source TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks RENAME TO tasks_pre_side_states;
CREATE TABLE tasks (
task_id TEXT PRIMARY KEY,
trace_id TEXT NOT NULL DEFAULT '',
source TEXT NOT NULL DEFAULT 'bridge',
lane_id TEXT NOT NULL DEFAULT '',
session_id TEXT NOT NULL DEFAULT '',
instance_id TEXT NOT NULL DEFAULT '',
state TEXT NOT NULL DEFAULT 'queued'
  CHECK (state IN ('queued','claimed','running','settled','merged','deployed','canary','done','starting','active','completed','failed','cancelled','unknown','blocked','waiting_human','exception','dead_letter')),
claim_token_hash TEXT NOT NULL DEFAULT '',
claim_owner TEXT NOT NULL DEFAULT '',
claim_expires_at INTEGER NOT NULL DEFAULT 0,
epoch INTEGER NOT NULL DEFAULT 0 CHECK (epoch >= 0),
sla_deadline_at INTEGER NOT NULL DEFAULT 0,
executor_role TEXT NOT NULL DEFAULT 'authority'
  CHECK (executor_role IN ('authority','background','attachment')),
executor_demoted_to TEXT NOT NULL DEFAULT ''
  CHECK (executor_demoted_to IN ('','background','attachment')),
title TEXT NOT NULL DEFAULT '',
repo TEXT NOT NULL DEFAULT '',
branch TEXT NOT NULL DEFAULT '',
marker TEXT NOT NULL DEFAULT '',
head_sha TEXT NOT NULL DEFAULT '',
started_at INTEGER NOT NULL DEFAULT 0,
ended_at INTEGER NOT NULL DEFAULT 0,
updated_at INTEGER NOT NULL DEFAULT 0,
created_at INTEGER NOT NULL DEFAULT 0,
exit_code INTEGER NOT NULL DEFAULT 0,
error TEXT NOT NULL DEFAULT '',
prompt_ref TEXT NOT NULL DEFAULT '',
prompt_sha256 TEXT NOT NULL DEFAULT '',
metadata_json TEXT NOT NULL DEFAULT '{}',
parent_task_id TEXT,
kind TEXT CHECK (kind IS NULL OR kind IN ('task','incident')),
phase TEXT, state_since INTEGER, version INTEGER, dedup_key TEXT,
successor_of TEXT, superseded_by TEXT, blocked_reason TEXT,
unblock_condition TEXT, waiting_since INTEGER, decision_ref TEXT,
parked_checkpoint_ref TEXT, dead_letter_reason TEXT, redrive_count INTEGER,
trust_grade TEXT CHECK (trust_grade IS NULL OR trust_grade IN ('verified','evidenced','claimed')),
topology TEXT CHECK (topology IS NULL OR topology IN ('pipeline','coordinator','fanout','verifier','race','debate')),
fact_class TEXT, stopping_kind TEXT, guardrail_class_json TEXT,
guardrail_refs_json TEXT, last_handle_at INTEGER, last_handle_event_id INTEGER,
stall_count INTEGER, stall_policy TEXT, budget_json TEXT, acceptance_ref TEXT,
rubric_ref TEXT, rubric_hash TEXT, eval_gate_kind TEXT, eval_return_state TEXT,
verifier_required INTEGER, fingerprint TEXT, prev_incident_id TEXT,
recurrence_count INTEGER, observation_until INTEGER, weight REAL,
weight_table_ver TEXT, intent_at INTEGER, task_class TEXT, reuse_refs_json TEXT,
action_kind TEXT NOT NULL DEFAULT 'lane',
priority TEXT NOT NULL DEFAULT '',
gate_executor_capability TEXT,
frozen_reason TEXT NOT NULL DEFAULT '',
gate_ttl_at INTEGER NOT NULL DEFAULT 0,
gate_evidence_source TEXT NOT NULL DEFAULT '',
CHECK (length(error) <= 2048),
CHECK (length(metadata_json) <= 4096)
);
INSERT INTO tasks (task_id, trace_id, source, lane_id, session_id, instance_id, state, claim_token_hash, claim_owner, claim_expires_at, epoch, sla_deadline_at, executor_role, executor_demoted_to, title, repo, branch, marker, head_sha, started_at, ended_at, updated_at, created_at, exit_code, error, prompt_ref, prompt_sha256, metadata_json, parent_task_id, kind, phase, state_since, version, dedup_key, successor_of, superseded_by, blocked_reason, unblock_condition, waiting_since, decision_ref, parked_checkpoint_ref, dead_letter_reason, redrive_count, trust_grade, topology, fact_class, stopping_kind, guardrail_class_json, guardrail_refs_json, last_handle_at, last_handle_event_id, stall_count, stall_policy, budget_json, acceptance_ref, rubric_ref, rubric_hash, eval_gate_kind, eval_return_state, verifier_required, fingerprint, prev_incident_id, recurrence_count, observation_until, weight, weight_table_ver, intent_at, task_class, reuse_refs_json, action_kind, priority, gate_executor_capability, frozen_reason, gate_ttl_at, gate_evidence_source) SELECT task_id, trace_id, source, lane_id, session_id, instance_id, state, claim_token_hash, claim_owner, claim_expires_at, epoch, sla_deadline_at, executor_role, executor_demoted_to, title, repo, branch, marker, head_sha, started_at, ended_at, updated_at, created_at, exit_code, error, prompt_ref, prompt_sha256, metadata_json, parent_task_id, kind, phase, state_since, version, dedup_key, successor_of, superseded_by, blocked_reason, unblock_condition, waiting_since, decision_ref, parked_checkpoint_ref, dead_letter_reason, redrive_count, trust_grade, topology, fact_class, stopping_kind, guardrail_class_json, guardrail_refs_json, last_handle_at, last_handle_event_id, stall_count, stall_policy, budget_json, acceptance_ref, rubric_ref, rubric_hash, eval_gate_kind, eval_return_state, verifier_required, fingerprint, prev_incident_id, recurrence_count, observation_until, weight, weight_table_ver, intent_at, task_class, reuse_refs_json, action_kind, priority, gate_executor_capability, frozen_reason, gate_ttl_at, gate_evidence_source FROM tasks_pre_side_states;
DROP TABLE tasks_pre_side_states;
CREATE UNIQUE INDEX idx_tasks_active_claim ON tasks(claim_token_hash) WHERE state IN ('claimed','running');
CREATE INDEX idx_tasks_sla_deadline ON tasks(sla_deadline_at) WHERE state NOT IN ('done');
CREATE INDEX idx_tasks_state_updated ON tasks(state, updated_at);
CREATE INDEX idx_tasks_instance ON tasks(instance_id, state);
CREATE INDEX idx_tasks_lane ON tasks(lane_id);
CREATE INDEX idx_tasks_claim_expires ON tasks(claim_expires_at) WHERE state IN ('claimed','running');
CREATE UNIQUE INDEX idx_tasks_trace_id ON tasks(trace_id) WHERE trace_id <> '';
CREATE UNIQUE INDEX idx_tasks_dedup_active ON tasks(dedup_key) WHERE dedup_key IS NOT NULL AND state NOT IN ('done','cancelled','failed');
CREATE INDEX idx_tasks_parent ON tasks(parent_task_id) WHERE parent_task_id IS NOT NULL;
CREATE INDEX idx_tasks_fingerprint ON tasks(fingerprint) WHERE fingerprint IS NOT NULL;
CREATE TRIGGER tasks_intent_at_immutable BEFORE UPDATE OF intent_at ON tasks
WHEN OLD.intent_at IS NOT NULL AND NEW.intent_at IS NOT OLD.intent_at
BEGIN
  SELECT RAISE(ABORT, 'intent_at is immutable');
END;
CREATE TRIGGER tasks_running_requires_claim_ins BEFORE INSERT ON tasks
WHEN NEW.state = 'running' AND NEW.claim_token_hash = ''
BEGIN
  SELECT RAISE(ABORT, 'running requires claim');
END;
CREATE TRIGGER tasks_running_requires_claim_upd BEFORE UPDATE ON tasks
WHEN NEW.state = 'running' AND NEW.claim_token_hash = ''
BEGIN
  SELECT RAISE(ABORT, 'running requires claim');
END;
CREATE TRIGGER tasks_claimed_requires_claim_ins BEFORE INSERT ON tasks
WHEN NEW.state = 'claimed' AND NEW.claim_token_hash = ''
BEGIN
  SELECT RAISE(ABORT, 'claimed requires claim');
END;
CREATE TRIGGER tasks_claimed_requires_claim_upd BEFORE UPDATE ON tasks
WHEN NEW.state = 'claimed' AND NEW.claim_token_hash = ''
BEGIN
  SELECT RAISE(ABORT, 'claimed requires claim');
END;`,
	)
}
