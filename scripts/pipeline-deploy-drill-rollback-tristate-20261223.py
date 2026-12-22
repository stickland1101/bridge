#!/usr/bin/env python3
"""Rollback tri-state acceptance for the pipeline deploy drill (shadow only).

Companion to ``scripts/pipeline-deploy-drill-failfirst-20261223.py``.  It reuses
``scripts/autodeploy-drill-r2-20261222.py`` for the real claim simulation,
double pin, deploy-atomic state machine, canary hooks and git ref snapshots,
and adds two things the happy-path drill cannot prove on its own:

1. Fail-first fixture validity.  Before any bad-image rollback is trusted, the
   fixtures that *should* be rejected are run first:
   * shape-invalid image  -> gate1 FAIL  => FIXTURE_INVALID (abort, no pointer move)
   * bad flag absent      -> gate2 PASS  => CANARY_INEFFECTIVE (abort, no pointer move)
   * real bad image       -> gate1 PASS, gate2 FAIL => FAIL_FIRST_OK
   UNKNOWN is never treated as OK.

2. Rollback decision tri-state.  ``deploy-atomic`` returns rc=1 both when the
   rollback succeeded and when it failed, so the decision cannot be made from
   the exit code alone.  ``rollback_decision`` classifies the state document:
   * PASS    : status FAIL, phase rolled_back, rollback attempted+ok
   * FAIL    : status FAIL, phase rollback_failed (or rollback attempted but
               not ok); the pointer was NOT retracted
   * UNKNOWN : status UNKNOWN / stopped_unknown / rc 2-3, or any state that
               cannot be judged; stop without advance, rollback or retry
   Mutation fixtures feed the classifier states where rc or phase alone would
   look acceptable; every one must be rejected before the real scenarios run.

Shadow only: no real container, no production DB/docker, no auto-claim, no
main/beta movement.  Exit codes follow the R2 drill: 0 PASS, 1 FAIL/ABORT,
2 UNKNOWN/usage, 3 BLOCKED (Gate0).
"""

from __future__ import annotations

import argparse
import importlib.util
import json
import os
import shutil
import sys
import tempfile
from pathlib import Path
from types import SimpleNamespace

sys.dont_write_bytecode = True

ROOT = Path(__file__).resolve().parent.parent
R2_PATH = ROOT / "scripts" / "autodeploy-drill-r2-20261222.py"


def load_r2():
    spec = importlib.util.spec_from_file_location("autodeploy_drill_r2", R2_PATH)
    if spec is None or spec.loader is None:
        raise RuntimeError(f"cannot load {R2_PATH}")
    mod = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = mod
    spec.loader.exec_module(mod)
    return mod


r2 = load_r2()


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(
        description="Rollback tri-state acceptance (shadow only; auto-claim forbidden)")
    p.add_argument("--root", default="",
                   help="evidence directory (must be outside production state and the checkout)")
    p.add_argument("--keep", action="store_true", help="keep the isolated evidence directory")
    p.add_argument("--json", action="store_true", help="print the final summary as JSON")
    return p


def _prepare_root(args) -> Path:
    if args.root:
        root = Path(args.root).expanduser().resolve()
        r2.guard_shadow_root(root)
        root.mkdir(parents=True, exist_ok=True)
        return root
    root = Path(tempfile.mkdtemp(prefix="pipeline-deploy-drill-tristate-", dir="/tmp"))
    r2.guard_shadow_root(root)
    return root


# ---------------------------------------------------------------------------
# Decisions (pure functions: easy to mutate and review)
# ---------------------------------------------------------------------------

def canary_precheck_decision(payload: dict) -> str:
    gate1, gate2 = payload.get("gate1"), payload.get("gate2")
    if gate1 == "FAIL":
        return "FIXTURE_INVALID"
    if gate1 == "PASS" and gate2 == "PASS":
        return "CANARY_INEFFECTIVE"
    if gate1 == "PASS" and gate2 == "FAIL":
        return "FAIL_FIRST_OK"
    return "UNKNOWN"


def rollback_decision(state: dict, deploy_rc: int | None = None) -> str:
    status = state.get("status")
    phase = state.get("phase")
    rollback = state.get("rollback") or {}
    if status == "UNKNOWN" or phase == "stopped_unknown" or deploy_rc in (2, 3):
        return "UNKNOWN"
    if (status == "FAIL" and phase == "rolled_back"
            and rollback.get("attempted") is True and rollback.get("ok") is True):
        return "PASS"
    if status == "FAIL" and (
            phase == "rollback_failed"
            or (rollback.get("attempted") is True and rollback.get("ok") is not True)):
        return "FAIL"
    return "UNKNOWN"


# ---------------------------------------------------------------------------
# Fail-first: classifier mutations and real canary fixtures
# ---------------------------------------------------------------------------

MUTATIONS = [
    ("mut.rc1_ok_false", {"status": "FAIL", "phase": "rolled_back",
                          "rollback": {"attempted": True, "ok": False}}, 1, "FAIL"),
    ("mut.rc1_rollback_failed", {"status": "FAIL", "phase": "rollback_failed",
                                 "rollback": {"attempted": True, "ok": True}}, 1, "FAIL"),
    ("mut.unknown_no_rollback", {"status": "UNKNOWN", "phase": "stopped_unknown",
                                 "rollback": {}}, 2, "UNKNOWN"),
    ("mut.pass_without_rollback", {"status": "PASS", "phase": "done"}, 0, "UNKNOWN"),
    ("mut.rc1_missing_rollback", {"status": "FAIL", "phase": "rolled_back"}, 1, "UNKNOWN"),
    ("mut.rc3_unknown", {"status": "UNKNOWN", "phase": "stopped_unknown",
                         "rollback": {"attempted": True, "ok": True}}, 3, "UNKNOWN"),
]


def _check_mutations() -> dict:
    results = {}
    for name, state, rc, want in MUTATIONS:
        got = rollback_decision(state, rc)
        r2.require(got == want, name, f"decision={got} want={want} (never PASS for bad state)")
        r2.require(got != "PASS", name + ".not_pass", "bad state must never classify as PASS")
        results[name] = got
    return results


def _canary_fixture(root: Path, name: str, *, missing: bool, bad: bool) -> str:
    obs = root / f"obs-fixture-{name}"
    r2.make_obs(obs, name, bad=bad)
    if missing:
        (obs / r2.COMPONENTS[0]).unlink()
    evidence = root / f"canary-fixture-{name}.json"
    old = os.environ.pop("DRILL_CANARY_FAULT", None)
    try:
        rc = r2.hook_canary(SimpleNamespace(
            hook_obs=str(obs), hook_evidence=str(evidence), hook_mode=name))
    finally:
        if old is not None:
            os.environ["DRILL_CANARY_FAULT"] = old
    payload = r2.read_json(evidence)
    decision = canary_precheck_decision(payload)
    r2.require(decision != "UNKNOWN", f"fixture.{name}.judged",
               f"gate1={payload.get('gate1')} gate2={payload.get('gate2')} decision={decision}")
    return decision


def _precheck_fixtures(root: Path) -> dict:
    sub = root / "precheck"
    sub.mkdir(parents=True, exist_ok=True)
    shift_a_ev = r2.shift_a(sub)
    pointer = r2.read_json(sub / "known-good.json")
    r2.require(pointer.get("release_id") == shift_a_ev["release_id"],
               "precheck.pointer_a", f"pointer={pointer.get('release_id')}")

    invalid = _canary_fixture(sub, "shape-invalid", missing=True, bad=False)
    r2.require(invalid == "FIXTURE_INVALID", "fixture.shape_invalid.rejected",
               f"decision={invalid} (gate1 FAIL must abort the drill)")

    ineffective = _canary_fixture(sub, "no-bad-flag", missing=False, bad=False)
    r2.require(ineffective == "CANARY_INEFFECTIVE", "fixture.no_bad_flag.rejected",
               f"decision={ineffective} (gate2 PASS must abort; pointer must not advance)")

    fail_first = _canary_fixture(sub, "real-bad", missing=False, bad=True)
    r2.require(fail_first == "FAIL_FIRST_OK", "fixture.real_bad.fail_first",
               f"decision={fail_first} (gate1 PASS, gate2 FAIL)")

    pointer_after = r2.read_json(sub / "known-good.json")
    r2.require(pointer_after == pointer, "precheck.pointer_unchanged",
               f"pointer still {pointer_after.get('release_id')} after all fixtures")
    return {"shape_invalid": invalid, "no_bad_flag": ineffective, "real_bad": fail_first}


# ---------------------------------------------------------------------------
# Real rollback scenarios: PASS / FAIL / UNKNOWN
# ---------------------------------------------------------------------------

SCENARIOS = {
    "pass": (None, None),
    "fail": ("DRILL_ROLLBACK_FAULT", "fail"),
    "unknown": ("DRILL_CANARY_FAULT", "unknown"),
}


def _run_scenario(root: Path, name: str) -> dict:
    sub = root / f"scenario-{name}"
    sub.mkdir(parents=True, exist_ok=True)
    shift_a_ev = r2.shift_a(sub)
    refs_before = r2.refs_snapshot(r2.ROOT)
    r2.require_refs_known(refs_before, f"tristate.{name}.before")

    env_name, env_value = SCENARIOS[name]
    old = os.environ.get(env_name) if env_name else None
    if env_name:
        os.environ[env_name] = env_value
    stopped = None
    try:
        try:
            r2.shift_b(sub)
            state = r2.read_json(sub / "state-b.json")
            decision = rollback_decision(state)
            r2.require(decision == "PASS", f"tristate.{name}.decision",
                       f"decision={decision} phase={state.get('phase')} "
                       f"rollback_ok={(state.get('rollback') or {}).get('ok')}")
            pointer = r2.read_json(sub / "known-good.json")
            r2.require(pointer.get("release_id") == shift_a_ev["release_id"],
                       f"tristate.{name}.pointer_retracted",
                       f"pointer={pointer.get('release_id')} want={shift_a_ev['release_id']}")
            rollback_count = 1
        except r2.DrillStop as exc:
            stopped = {"status": exc.status, "rc": exc.rc, "check": exc.check,
                       "detail": r2.REDACTOR.reason(exc.detail)}
            state = r2.read_json(sub / "state-b.json")
            decision = rollback_decision(state)
            rollback = state.get("rollback") or {}
            rollback_count = 1 if rollback.get("attempted") is True else 0
            if name == "fail":
                r2.require(decision == "FAIL", f"tristate.{name}.decision",
                           f"decision={decision} phase={state.get('phase')} "
                           f"rollback_ok={rollback.get('ok')}")
                r2.require(rollback.get("attempted") is True and rollback.get("ok") is False,
                           f"tristate.{name}.rollback_failed",
                           f"attempted={rollback.get('attempted')} ok={rollback.get('ok')} "
                           f"reason={rollback.get('reason')}")
                pointer = r2.read_json(sub / "known-good.json")
                r2.require(pointer.get("release_id") != shift_a_ev["release_id"],
                           f"tristate.{name}.pointer_not_retracted",
                           f"pointer={pointer.get('release_id')} still bad; "
                           "FAIL must never be reported as PASS")
            elif name == "unknown":
                r2.require(decision == "UNKNOWN", f"tristate.{name}.decision",
                           f"decision={decision} phase={state.get('phase')}")
                r2.require(rollback_count == 0, f"tristate.{name}.no_rollback",
                           f"rollback={rollback!r} (UNKNOWN stops without rollback or retry)")
            else:  # pragma: no cover - a stopped PASS scenario is a drill failure
                raise
    finally:
        if env_name:
            if old is None:
                os.environ.pop(env_name, None)
            else:
                os.environ[env_name] = old

    refs_after = r2.refs_snapshot(r2.ROOT)
    r2.require_refs_known(refs_after, f"tristate.{name}.after")
    r2.require_refs_unchanged(refs_before, refs_after, f"tristate.{name}")

    return {"scenario": name, "decision": decision,
            "phase": state.get("phase"), "status": state.get("status"),
            "rollback_attempts": rollback_count,
            "rollback_ok": (state.get("rollback") or {}).get("ok"),
            "pointer": r2.read_json(sub / "known-good.json").get("release_id"),
            "pointer_a": shift_a_ev["release_id"], "stopped": stopped}


# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------

def main(argv=None) -> int:
    args = build_parser().parse_args(argv)
    root: Path | None = None
    keep_root = bool(args.keep)
    try:
        r2.gate0(r2.ROOT)
        hits = r2.env_auto_claim_truthy()
        r2.require(not hits, "auto_claim.env_off",
                   "auto-claim env unset/off" if not hits
                   else f"refuse truthy auto-claim env {hits}; never enable it for a drill")

        root = _prepare_root(args)
        r2.EVIDENCE = []
        for key in r2.COUNTS:
            r2.COUNTS[key] = 0
        r2.EVIDENCE_PATH = root / "evidence.jsonl"
        r2.EVIDENCE_PATH.write_text("", encoding="utf-8")
        r2.record("PASS", "tristate.root", f"isolated_root={root} keep={keep_root}")
        r2.record("PASS", "tristate.mode",
                  "shadow: no real deploy, no auto-claim, no production DB/docker writes")

        # Fail first: reject bad decisions/fixtures before trusting the good run.
        mutations = _check_mutations()
        fixtures = _precheck_fixtures(root)
        scenarios = {}
        for name in ("fail", "unknown", "pass"):
            scenarios[name] = _run_scenario(root, name)
        decisions = {name: ev["decision"] for name, ev in scenarios.items()}
        r2.require(decisions == {"pass": "PASS", "fail": "FAIL", "unknown": "UNKNOWN"},
                   "tristate.three_states",
                   f"decisions={decisions} (all three states real, none collapsed to PASS)")

        payload = {
            "overall": "PASS", "rc": 0, "root": str(root),
            "mutations": mutations, "fixtures": fixtures,
            "scenarios": scenarios, "decisions": decisions,
            "auto_claim": False, "finished_at": r2.now_utc(),
        }
        r2.write_json(root / "tristate.json", payload, mode=0o644)
        summary = {"overall": "PASS", "rc": 0, "counts": dict(r2.COUNTS),
                   "root": str(root), "decisions": decisions,
                   "finished_at": r2.now_utc()}
        r2.write_json(root / "summary.json", summary, mode=0o644)
        print(f"TRISTATE_SUMMARY overall=PASS pass={r2.COUNTS['PASS']} "
              f"fail={r2.COUNTS['FAIL']} unknown={r2.COUNTS['UNKNOWN']} "
              f"blocked={r2.COUNTS['BLOCKED']} rc=0 decisions={decisions} root={root}")
        if args.json:
            print(json.dumps(payload, ensure_ascii=False, sort_keys=True))
        return 0
    except r2.DrillStop as exc:
        summary = {"overall": exc.status, "rc": exc.rc, "counts": dict(r2.COUNTS),
                   "root": str(root) if root else None, "stopped_at": exc.check,
                   "detail": r2.REDACTOR.reason(exc.detail), "finished_at": r2.now_utc()}
        if root is not None:
            r2.write_json(root / "summary.json", summary, mode=0o644)
        print(f"TRISTATE_SUMMARY overall={exc.status} pass={r2.COUNTS['PASS']} "
              f"fail={r2.COUNTS['FAIL']} unknown={r2.COUNTS['UNKNOWN']} "
              f"blocked={r2.COUNTS['BLOCKED']} rc={exc.rc} stopped_at={exc.check}")
        if args.json:
            print(json.dumps(summary, ensure_ascii=False, sort_keys=True))
        return exc.rc
    except Exception as exc:
        detail = f"{type(exc).__name__}: {exc}"
        r2.record("FAIL", "tristate.unexpected", detail)
        if root is not None:
            r2.write_json(root / "summary.json",
                          {"overall": "FAIL", "rc": 1, "counts": dict(r2.COUNTS),
                           "root": str(root), "detail": r2.REDACTOR.reason(detail),
                           "finished_at": r2.now_utc()}, mode=0o644)
        print(f"TRISTATE_SUMMARY overall=FAIL pass={r2.COUNTS['PASS']} "
              f"fail={r2.COUNTS['FAIL']} unknown={r2.COUNTS['UNKNOWN']} "
              f"blocked={r2.COUNTS['BLOCKED']} rc=1")
        return 1
    finally:
        if root is not None and not keep_root:
            shutil.rmtree(root, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
