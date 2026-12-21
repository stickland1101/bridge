# Machine gate registry (settlement checks)

Single source of truth for settlement machine-gate registrations. New rules
start in `shadow` mode (reported but not blocking) and need a review date.
Rule IDs are defined once in `scripts/settlement-gate.py` (`RULES`); this table
only registers mode/owner/date/evidence and must match that catalog exactly.

| Name | Mode | Owner | Found | Expires | Evidence | Signal |
|---|---|---|---|---|---|---|
| enqueue-head | shadow | audit | 2026-12-21 | 2026-12-28 | scripts/settlement-gate.py: rule enqueue-head | `SETTLEMENT_GATE` rule line + JSON report |
| smoke-section | shadow | audit | 2026-12-21 | 2026-12-28 | scripts/settlement-gate.py: rule smoke-section | `SETTLEMENT_GATE` rule line + JSON report |
| shadow-registration | shadow | audit | 2026-12-21 | 2026-12-28 | scripts/settlement-gate.py: rule shadow-registration | registry parse errors / gate rule line |
| single-source-lint | shadow | audit | 2026-12-21 | 2026-12-28 | scripts/settlement-gate.py: rule single-source-lint | duplicate/missing registry row errors |
| empty-settlement-lt100 | shadow | audit | 2026-12-21 | 2026-12-28 | scripts/settlement-gate.py: rule empty-settlement-lt100 | changed-line count for report/docs-only branches |
