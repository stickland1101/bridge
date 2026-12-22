#!/usr/bin/env python3
"""Fail-first acceptance for the pipeline bad-image rollback drill.

This is the focused 2026-12-23 companion to the R2 drill package.  It reuses
``scripts/autodeploy-drill-r2-20261222.py`` (claim simulation, double pin,
deploy-atomic hooks, rollback and ref snapshots) instead of reimplementing
deploy logic, and adds the fail-first ordering proof:

1. Gate0 positive landing checks and a refusal to run with a truthy
   ``PIPELINE_ENABLED`` / ``BRIDGE_DEPLOY_AGENT_AUTO_CLAIM``.
2. Shift A (known-good) establishes a real known-good pointer and live set.
3. Bad-image pre-check on an isolated fixture: gate1 (shape) MUST PASS while
   gate2 (deep probe) MUST FAIL.  A shape-only canary would accept this image;
   the deep gate is what rejects it.  The pointer must not move.
4. Shift B runs the injected bad image through the real deploy-atomic state
   machine: deploy rc=1, status FAIL, phase rolled_back, exactly one rollback,
   pointer B -> A, live bytes restored, main/beta refs unchanged.
5. Auto-claim stayed off for both shifts (pin evidence says ``auto_claim``
   false; serve output never claimed the pending request).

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
        description="Fail-first bad-image rollback acceptance (shadow only; auto-claim forbidden)")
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
    root = Path(tempfile.mkdtemp(prefix="pipeline-deploy-drill-failfirst-", dir="/tmp"))
    r2.guard_shadow_root(root)
    return root


def _failfirst_precheck(root: Path, shift_a_ev: dict) -> dict:
    """Prove the bad fixture fails only at the deep gate, without moving state."""
    obs_bad = root / "obs-bad-precheck"
    r2.make_obs(obs_bad, "bad", bad=True)
    canary_args = SimpleNamespace(
        hook_obs=str(obs_bad),
        hook_evidence=str(root / "canary-bad-precheck.json"),
        hook_mode="bad-precheck",
    )
    rc = r2.hook_canary(canary_args)
    payload = r2.read_json(root / "canary-bad-precheck.json")
    r2.require(rc == 1, "failfirst.precheck_rc",
               f"deep canary rc={rc} on bad fixture (must be FAIL=1)")
    r2.require(payload.get("gate1") == "PASS", "failfirst.shape_only_would_accept",
               f"gate1={payload.get('gate1')} (shape is complete, so a shape-only canary "
               "would wrongly accept the bad image)")
    r2.require(payload.get("gate2") == "FAIL", "failfirst.deep_gate_rejects",
               f"gate2={payload.get('gate2')} (deep probe must reject the bad image)")
    pointer = r2.read_json(root / "known-good.json")
    r2.require(pointer.get("release_id") == shift_a_ev["release_id"],
               "failfirst.precheck_no_pointer_move",
               f"pointer={pointer.get('release_id')} still shift-a "
               f"{shift_a_ev['release_id']}")
    return payload


def _assert_shift_b(shift_a_ev: dict, shift_b_ev: dict) -> None:
    canary = shift_b_ev.get("canary") or {}
    r2.require(canary.get("gate1") == "PASS" and canary.get("gate2") == "FAIL",
               "failfirst.shiftb_fail_before_rollback",
               f"gate1={canary.get('gate1')} gate2={canary.get('gate2')} "
               "(failure must come from the deep gate)")
    deploy = shift_b_ev.get("deploy") or {}
    r2.require(deploy.get("rc") == 1 and deploy.get("status") == "FAIL"
               and deploy.get("phase") == "rolled_back",
               "failfirst.shiftb_deploy_state",
               f"rc={deploy.get('rc')} status={deploy.get('status')} "
               f"phase={deploy.get('phase')}")
    rollback = shift_b_ev.get("rollback") or {}
    r2.require(rollback.get("attempted") is True and rollback.get("ok") is True,
               "failfirst.shiftb_rollback_once",
               f"attempted={rollback.get('attempted')} ok={rollback.get('ok')}")
    pointer = shift_b_ev.get("pointer_after") or {}
    r2.require(pointer.get("release_id") == shift_a_ev["release_id"],
               "failfirst.shiftb_pointer_retracted",
               f"pointer={pointer.get('release_id')} want={shift_a_ev['release_id']}")


def _assert_auto_claim_off(root: Path) -> None:
    for shift in ("a", "b"):
        pin = r2.read_json(root / f"pin-{shift}.json")
        r2.require(pin.get("auto_claim") is False,
                   f"failfirst.auto_claim_{shift}",
                   f"pin-{shift}.json auto_claim={pin.get('auto_claim')} (must stay false)")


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
        r2.record("PASS", "failfirst.root", f"isolated_root={root} keep={keep_root}")
        r2.record("PASS", "failfirst.mode",
                  "shadow: no real deploy, no auto-claim, no production DB/docker writes")

        shift_a_ev = r2.shift_a(root)
        precheck = _failfirst_precheck(root, shift_a_ev)
        shift_b_ev = r2.shift_b(root)
        _assert_shift_b(shift_a_ev, shift_b_ev)
        _assert_auto_claim_off(root)

        payload = {
            "overall": "PASS", "rc": 0,
            "root": str(root),
            "shift_a": shift_a_ev["release_id"],
            "shift_b": shift_b_ev["release_id"],
            "precheck": {"gate1": precheck.get("gate1"), "gate2": precheck.get("gate2")},
            "deploy_b": shift_b_ev.get("deploy"),
            "rollback": shift_b_ev.get("rollback"),
            "pointer_after": (shift_b_ev.get("pointer_after") or {}).get("release_id"),
            "auto_claim": False,
            "finished_at": r2.now_utc(),
        }
        r2.write_json(root / "failfirst.json", payload, mode=0o644)
        summary = {"overall": "PASS", "rc": 0, "counts": dict(r2.COUNTS),
                   "root": str(root), "finished_at": r2.now_utc()}
        r2.write_json(root / "summary.json", summary, mode=0o644)
        print(f"FAILFIRST_SUMMARY overall=PASS pass={r2.COUNTS['PASS']} "
              f"fail={r2.COUNTS['FAIL']} unknown={r2.COUNTS['UNKNOWN']} "
              f"blocked={r2.COUNTS['BLOCKED']} rc=0 root={root}")
        if args.json:
            print(json.dumps(payload, ensure_ascii=False, sort_keys=True))
        return 0
    except r2.DrillStop as exc:
        summary = {"overall": exc.status, "rc": exc.rc, "counts": dict(r2.COUNTS),
                   "root": str(root) if root else None, "stopped_at": exc.check,
                   "detail": r2.REDACTOR.reason(exc.detail), "finished_at": r2.now_utc()}
        if root is not None:
            r2.write_json(root / "summary.json", summary, mode=0o644)
        print(f"FAILFIRST_SUMMARY overall={exc.status} pass={r2.COUNTS['PASS']} "
              f"fail={r2.COUNTS['FAIL']} unknown={r2.COUNTS['UNKNOWN']} "
              f"blocked={r2.COUNTS['BLOCKED']} rc={exc.rc} stopped_at={exc.check}")
        if args.json:
            print(json.dumps(summary, ensure_ascii=False, sort_keys=True))
        return exc.rc
    except Exception as exc:  # keep a drill failure visible and non-zero
        detail = f"{type(exc).__name__}: {exc}"
        r2.record("FAIL", "failfirst.unexpected", detail)
        if root is not None:
            r2.write_json(root / "summary.json",
                          {"overall": "FAIL", "rc": 1, "counts": dict(r2.COUNTS),
                           "root": str(root), "detail": r2.REDACTOR.reason(detail),
                           "finished_at": r2.now_utc()}, mode=0o644)
        print(f"FAILFIRST_SUMMARY overall=FAIL pass={r2.COUNTS['PASS']} "
              f"fail={r2.COUNTS['FAIL']} unknown={r2.COUNTS['UNKNOWN']} "
              f"blocked={r2.COUNTS['BLOCKED']} rc=1")
        return 1
    finally:
        if root is not None and not keep_root:
            shutil.rmtree(root, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
