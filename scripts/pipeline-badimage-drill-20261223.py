#!/usr/bin/env python3
"""Bad-image rollback drill prep: one fail-first slice (shadow only).

This lane only covers the prerequisite slice named by the task:

* the drill script itself (``scripts/autodeploy-drill-r2-20261222.py`` is
  reused, not copied);
* the criterion "UNKNOWN never rolls back" (a canary that returns UNKNOWN must
  park, with no rollback hook invocation and no retry);
* the rollback point (it must be captured *before* apply, be complete, point at
  the previous known-good release, and still describe the artifacts that the
  rollback restores).

Fail-first order: mutation/negative controls must all be rejected before a
real PASS/FAIL/UNKNOWN scenario is trusted.  A control that classifies as OK
aborts the drill.  UNKNOWN is never counted as PASS.

Shadow only: no real container, no production DB/docker, no auto-claim, no
main/beta movement.  Exit codes follow the R2 drill: 0 PASS, 1 FAIL/ABORT,
2 UNKNOWN/usage, 3 BLOCKED (Gate0).
"""

from __future__ import annotations

import argparse
import importlib.util
import json
import os
import shlex
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path
from types import SimpleNamespace

sys.dont_write_bytecode = True

ROOT = Path(__file__).resolve().parent.parent
R2_PATH = ROOT / "scripts" / "autodeploy-drill-r2-20261222.py"
ATOMIC = ROOT / "deploy" / "deploy-atomic.py"

UNKNOWN = "UNKNOWN"
READY = "READY"
FAIL_FIRST_OK = "FAIL_FIRST_OK"
FIXTURE_INVALID = "FIXTURE_INVALID"
CANARY_INEFFECTIVE = "CANARY_INEFFECTIVE"


def load_r2():
    spec = importlib.util.spec_from_file_location("autodeploy_drill_r2", R2_PATH)
    if spec is None or spec.loader is None:
        raise RuntimeError(f"cannot load {R2_PATH}")
    mod = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = mod
    spec.loader.exec_module(mod)
    return mod


r2 = load_r2()
COMPONENTS = r2.COMPONENTS


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(
        description="Bad-image rollback drill prep (shadow only; auto-claim forbidden)")
    p.add_argument("--root", default="",
                   help="evidence directory (outside production state and the checkout)")
    p.add_argument("--keep", action="store_true", help="keep the isolated evidence directory")
    p.add_argument("--json", action="store_true", help="print the final summary as JSON")
    # Hidden hooks invoked by deploy-atomic inside the isolated drill root.
    p.add_argument("--internal-hook", choices=["apply", "canary"], default="",
                   help=argparse.SUPPRESS)
    p.add_argument("--hook-source", default="", help=argparse.SUPPRESS)
    p.add_argument("--hook-live", default="", help=argparse.SUPPRESS)
    p.add_argument("--hook-pointer", default="", help=argparse.SUPPRESS)
    p.add_argument("--hook-release", default="", help=argparse.SUPPRESS)
    p.add_argument("--hook-sha", default="", help=argparse.SUPPRESS)
    p.add_argument("--hook-state", default="", help=argparse.SUPPRESS)
    p.add_argument("--hook-mode", default="good", help=argparse.SUPPRESS)
    p.add_argument("--hook-obs", default="", help=argparse.SUPPRESS)
    p.add_argument("--hook-evidence", default="", help=argparse.SUPPRESS)
    return p


def prepare_root(args) -> Path:
    if args.root:
        root = Path(args.root).expanduser().resolve()
        r2.guard_shadow_root(root)
        root.mkdir(parents=True, exist_ok=True)
        return root
    base = Path(os.environ.get("BRIDGE_SESSION_TMP") or tempfile.gettempdir())
    base.mkdir(parents=True, exist_ok=True)
    root = Path(tempfile.mkdtemp(prefix="pipeline-badimage-drill-", dir=str(base)))
    r2.guard_shadow_root(root)
    return root


# ---------------------------------------------------------------------------
# Fail-first decisions (pure functions, deliberately easy to mutate)
# ---------------------------------------------------------------------------

def canary_precheck_decision(payload: dict) -> str:
    gate1, gate2 = payload.get("gate1"), payload.get("gate2")
    if gate1 == "FAIL":
        return FIXTURE_INVALID
    if gate1 == "PASS" and gate2 == "PASS":
        return CANARY_INEFFECTIVE
    if gate1 == "PASS" and gate2 == "FAIL":
        return FAIL_FIRST_OK
    return UNKNOWN


def rollback_point_decision(point: dict) -> str:
    if not isinstance(point, dict) or point.get("status") != "OK":
        return UNKNOWN
    if point.get("previous_release_id") in (None, "", UNKNOWN):
        return UNKNOWN
    if point.get("previous_manifest_sha256") in (None, "", UNKNOWN):
        return UNKNOWN
    comps = point.get("previous_components")
    if not isinstance(comps, dict) or set(comps) != set(COMPONENTS):
        return UNKNOWN
    for value in comps.values():
        if not isinstance(value, dict) or value.get("sha256") in (None, "", UNKNOWN):
            return UNKNOWN
    return READY


def rollback_decision(state: dict, deploy_rc: int | None = None) -> str:
    status, phase = state.get("status"), state.get("phase")
    rollback = state.get("rollback") or {}
    if status == UNKNOWN or phase == "stopped_unknown" or deploy_rc in (2, 3):
        return UNKNOWN
    if (status == "FAIL" and phase == "rolled_back"
            and rollback.get("attempted") is True and rollback.get("ok") is True):
        return "PASS"
    if status == "FAIL" and (
            phase == "rollback_failed"
            or (rollback.get("attempted") is True and rollback.get("ok") is not True)):
        return "FAIL"
    return UNKNOWN


CANARY_MUTATIONS = [
    ("mut.canary.shape_invalid", {"gate1": "FAIL", "gate2": "PASS"}, FIXTURE_INVALID),
    ("mut.canary.no_bad_flag", {"gate1": "PASS", "gate2": "PASS"}, CANARY_INEFFECTIVE),
    ("mut.canary.unknown_gate", {"gate1": "PASS", "gate2": UNKNOWN}, UNKNOWN),
    ("mut.canary.missing_gate", {"gate1": "PASS"}, UNKNOWN),
]

ROLLBACK_POINT_MUTATIONS = [
    ("mut.point.none", None),
    ("mut.point.status_unknown", {"status": UNKNOWN}),
    ("mut.point.release_unknown", {"status": "OK", "previous_release_id": UNKNOWN}),
    ("mut.point.manifest_hash_unknown", {"status": "OK", "previous_manifest_sha256": UNKNOWN}),
    ("mut.point.components_missing", {"status": "OK", "previous_components": {}}),
    ("mut.point.component_sha_unknown", {"status": "OK", "previous_components": {
        name: {"sha256": UNKNOWN} for name in COMPONENTS}}),
]

ROLLBACK_STATE_MUTATIONS = [
    ("mut.state.unknown_no_rollback",
     {"status": UNKNOWN, "phase": "stopped_unknown", "rollback": {}}, 2),
    ("mut.state.unknown_with_rollback",
     {"status": UNKNOWN, "phase": "stopped_unknown",
      "rollback": {"attempted": True, "ok": True}}, 3),
    ("mut.state.pass_without_rollback", {"status": "PASS", "phase": "done"}, 0),
]


def _check_mutations() -> dict:
    results = {}
    for name, payload, want in CANARY_MUTATIONS:
        got = canary_precheck_decision(payload)
        r2.require(got == want, name, f"decision={got} want={want} (never FAIL_FIRST_OK)")
        r2.require(got != FAIL_FIRST_OK, name + ".not_ok", "invalid fixture must not be trusted")
        results[name] = got
    for name, point in ROLLBACK_POINT_MUTATIONS:
        got = rollback_point_decision(point)
        r2.require(got == UNKNOWN, name, f"decision={got} want={UNKNOWN} (never READY)")
        results[name] = got
    for name, state, rc in ROLLBACK_STATE_MUTATIONS:
        got = rollback_decision(state, rc)
        r2.require(got != "PASS", name, f"decision={got} must never be PASS")
        results[name] = got
    return results


def _positive_controls() -> dict:
    canary = canary_precheck_decision({"gate1": "PASS", "gate2": "FAIL"})
    r2.require(canary == FAIL_FIRST_OK, "control.canary.real_bad",
               f"decision={canary} (gate1 PASS, gate2 FAIL is the only trusted bad fixture)")
    point = {
        "status": "OK",
        "previous_release_id": "train-a-aaaaaaaaaaaa",
        "previous_manifest_sha256": "1" * 64,
        "previous_components": {
            name: {"sha256": "2" * 64} for name in COMPONENTS},
    }
    decision = rollback_point_decision(point)
    r2.require(decision == READY, "control.point.complete",
               f"decision={decision} (complete point is READY)")
    return {"canary": canary, "rollback_point": decision}


# ---------------------------------------------------------------------------
# Drill-local hooks (only fixtures; deployment logic stays in the real modules)
# ---------------------------------------------------------------------------

def hook_apply(args) -> int:
    state_path = Path(args.hook_state) if args.hook_state else None
    point = {}
    if state_path is not None and state_path.is_file():
        try:
            point = (r2.read_json(state_path) or {}).get("rollback_point") or {}
        except (OSError, json.JSONDecodeError):
            point = {}
    evidence = Path(args.hook_evidence) if args.hook_evidence else \
        Path(args.hook_pointer).parent / "apply-observation.json"
    r2.write_json(evidence, {
        "rollback_point_present": bool(point),
        "rollback_point_status": point.get("status"),
        "previous_release_id": point.get("previous_release_id"),
        "observed_at": r2.now_utc(),
    }, mode=0o644)
    ns = SimpleNamespace(
        hook_source=args.hook_source, hook_live=args.hook_live,
        hook_pointer=args.hook_pointer, hook_release=args.hook_release,
        hook_sha=args.hook_sha,
    )
    return r2.hook_apply(ns)


def hook_canary(args) -> int:
    obs = Path(args.hook_obs)
    missing = [n for n in COMPONENTS
               if not (obs / n).is_file() or (obs / n).stat().st_size == 0]
    bad = (obs / "bad-image.flag").exists()
    gate1 = "PASS" if not missing else "FAIL"
    if args.hook_mode == "unknown":
        gate2 = UNKNOWN
        rc = 3 if gate1 == "PASS" else 1
    else:
        gate2 = "FAIL" if bad else "PASS"
        rc = 0 if gate1 == "PASS" and gate2 == "PASS" else 1
    payload = {
        "mode": args.hook_mode, "observed_at": r2.now_utc(),
        "gate1": gate1, "gate2": gate2, "missing": missing, "bad_image_flag": bad,
    }
    r2.write_json(Path(args.hook_evidence), payload, mode=0o644)
    print(f"CANARY_GATE1={gate1} CANARY_GATE2={gate2} mode={args.hook_mode} "
          f"missing={missing} bad_flag={bad} rc={rc}")
    return rc


# ---------------------------------------------------------------------------
# Real deploy-atomic runner (reuses the R2 hooks where they already exist)
# ---------------------------------------------------------------------------

def run_atomic(sub: Path, *, manifest: Path, live: Path, state: Path,
               baseline: Path, previous: Path, pointer: Path, canary_mode: str,
               release: str, sha: str, pointer_backup: Path,
               obs_source: Path) -> tuple[subprocess.CompletedProcess, dict]:
    apply_cmd = " ".join(shlex.quote(x) for x in [
        sys.executable, str(Path(__file__).resolve()), "--internal-hook", "apply",
        "--hook-source", str(obs_source), "--hook-live", str(live),
        "--hook-pointer", str(pointer), "--hook-release", release,
        "--hook-sha", sha, "--hook-state", str(state),
        "--hook-evidence", str(sub / "apply-observation.json"),
    ])
    canary_cmd = " ".join(shlex.quote(x) for x in [
        sys.executable, str(Path(__file__).resolve()), "--internal-hook", "canary",
        "--hook-mode", canary_mode, "--hook-obs", str(live),
        "--hook-evidence", str(sub / f"canary-{canary_mode}.json"),
    ])
    rollback_cmd = " ".join(shlex.quote(x) for x in [
        sys.executable, str(R2_PATH), "--internal-hook", "rollback",
        "--hook-request", "{request}", "--hook-live", str(live),
        "--hook-backup-obs", str(sub / "obs-good"), "--hook-pointer", str(pointer),
        "--hook-pointer-backup", str(pointer_backup),
    ])
    cmd = [
        sys.executable, str(ATOMIC), "run",
        "--manifest", str(manifest), "--observe-dir", str(live),
        "--state", str(state), "--baseline", str(baseline),
        "--previous-manifest", str(previous),
        "--apply-cmd", apply_cmd, "--canary-cmd", canary_cmd,
        "--rollback-cmd", rollback_cmd, "--known-good-pointer", str(pointer),
        "--apply-timeout", "30", "--canary-timeout", "30", "--rollback-timeout", "30",
    ]
    env = dict(os.environ)
    env.update({"PYTHONDONTWRITEBYTECODE": "1", "BRIDGE_MODE": "prod"})
    proc = subprocess.run(cmd, capture_output=True, text=True, env=env,
                          stdin=subprocess.DEVNULL, timeout=180)
    try:
        data = json.loads(proc.stdout)
    except json.JSONDecodeError:
        data = {}
    return proc, data


def prepare_b(sub: Path, shift_a_evidence: dict, canary_mode: str) -> dict:
    pointer = sub / "known-good.json"
    pointer_a = sub / "known-good-a.json"
    shutil.copy2(pointer, pointer_a)
    sha = "b" * 40
    release = f"train-b-{sha[:12]}"
    claim = r2.claim_sim(sub, "b", sha)
    obs_bad = sub / "obs-bad"
    r2.make_obs(obs_bad, "bad", bad=True)
    pin = r2.pin_shift(sub, "b", sha, release, obs_bad, claim)
    target_a = sub / "manifest-a.json"
    target_b = sub / "manifest-b.json"
    r2.write_json(target_b, r2.build_manifest(
        release, known_good=shift_a_evidence["release_id"], obs=obs_bad,
        pin_file=sub / "pin-components-b.json", previous_manifest=target_a),
        mode=0o644)
    return {"sha": sha, "release": release, "pin": pin, "pointer_a": pointer_a,
            "obs_bad": obs_bad, "target_a": target_a, "target_b": target_b,
            "live": sub / "live", "state": sub / "state-b.json", "pointer": pointer}


def check_rollback_point(point: dict, label: str, want_release: str) -> None:
    decision = rollback_point_decision(point)
    r2.require(decision == READY, f"{label}.ready", f"decision={decision}")
    r2.require(point.get("previous_release_id") == want_release,
               f"{label}.previous_release",
               f"previous_release={point.get('previous_release_id')} want={want_release}")


# ---------------------------------------------------------------------------
# Scenarios (each gets a fresh shift A so the pointer is not polluted)
# ---------------------------------------------------------------------------

def scenario_unknown(root: Path) -> dict:
    sub = root / "scenario-unknown"
    sub.mkdir(parents=True, exist_ok=True)
    a = r2.shift_a(sub)
    b = prepare_b(sub, a, "unknown")
    proc, data = run_atomic(
        sub, manifest=b["target_b"], live=b["live"], state=b["state"],
        baseline=b["target_a"], previous=b["target_a"], pointer=b["pointer"],
        canary_mode="unknown", release=b["release"], sha=b["sha"],
        pointer_backup=b["pointer_a"], obs_source=b["obs_bad"])
    state = r2.read_json(b["state"])
    r2.require(proc.returncode == 2, "unknown.deploy_rc",
               f"deploy-atomic rc={proc.returncode} (UNKNOWN must be 2)")
    r2.require(data.get("status") == UNKNOWN and state.get("phase") == "stopped_unknown",
               "unknown.deploy_state",
               f"status={data.get('status')} phase={state.get('phase')}")
    r2.require(not (state.get("rollback") or {}),
               "unknown.no_rollback_record",
               f"rollback={state.get('rollback')!r} (UNKNOWN must not roll back)")
    r2.require(not (sub / "rollback-evidence.json").exists(),
               "unknown.no_rollback_hook", "rollback hook never ran")
    r2.require(r2.read_json(b["pointer"]).get("release_id") == b["release"],
               "unknown.pointer_not_retracted",
               "candidate pointer stays at B because no rollback is allowed; UNKNOWN is not PASS")
    check_rollback_point(state.get("rollback_point") or {}, "unknown.point", a["release_id"])
    obs = r2.read_json(sub / "apply-observation.json")
    r2.require(obs.get("rollback_point_present") is True
               and obs.get("rollback_point_status") == "OK"
               and obs.get("previous_release_id") == a["release_id"],
               "unknown.point_before_apply",
               f"apply saw point={obs.get('rollback_point_status')} "
               f"previous={obs.get('previous_release_id')}")
    return {"scenario": "unknown", "rc": proc.returncode,
            "status": data.get("status"), "phase": state.get("phase"),
            "rollback": state.get("rollback"), "point": state.get("rollback_point")}


def scenario_bad_image(root: Path) -> dict:
    sub = root / "scenario-bad-image"
    sub.mkdir(parents=True, exist_ok=True)
    a = r2.shift_a(sub)
    b = prepare_b(sub, a, "bad")
    proc, data = run_atomic(
        sub, manifest=b["target_b"], live=b["live"], state=b["state"],
        baseline=b["target_a"], previous=b["target_a"], pointer=b["pointer"],
        canary_mode="bad", release=b["release"], sha=b["sha"],
        pointer_backup=b["pointer_a"], obs_source=b["obs_bad"])
    state = r2.read_json(b["state"])
    rollback = state.get("rollback") or {}
    r2.require(proc.returncode == 1, "bad.deploy_rc",
               f"deploy-atomic rc={proc.returncode} (bad image is FAIL=1)")
    r2.require(data.get("status") == "FAIL" and state.get("phase") == "rolled_back",
               "bad.deploy_state",
               f"status={data.get('status')} phase={state.get('phase')}")
    r2.require(rollback.get("attempted") is True and rollback.get("ok") is True,
               "bad.rollback_once",
               f"attempted={rollback.get('attempted')} ok={rollback.get('ok')}")
    canary = r2.read_json(sub / "canary-bad.json")
    r2.require(canary.get("gate1") == "PASS" and canary.get("gate2") == "FAIL",
               "bad.canary_two_gates",
               f"gate1={canary.get('gate1')} gate2={canary.get('gate2')}")
    point = state.get("rollback_point") or {}
    check_rollback_point(point, "bad.point", a["release_id"])
    r2.require(r2.read_json(b["pointer"]).get("release_id") == a["release_id"],
               "bad.pointer_retracted",
               f"pointer={r2.read_json(b['pointer']).get('release_id')} want={a['release_id']}")
    for name in COMPONENTS:
        want = ((point.get("previous_components") or {}).get(name) or {}).get("sha256")
        got = r2.DM.hash_path(b["live"] / name)
        r2.require(got == want, f"bad.restored_from_point.{name}",
                   "live bytes equal the captured rollback point")
    evidence = r2.read_json(sub / "rollback-evidence.json")
    r2.require((evidence.get("pointer_before") or {}).get("release_id") == b["release"],
               "bad.pointer_before", f"before={(evidence.get('pointer_before') or {}).get('release_id')}")
    r2.require((evidence.get("pointer_after") or {}).get("release_id") == a["release_id"],
               "bad.pointer_after", f"after={(evidence.get('pointer_after') or {}).get('release_id')}")
    rollback_before = json.dumps(state.get("rollback"), sort_keys=True)
    proc2, data2 = run_atomic(
        sub, manifest=b["target_b"], live=b["live"], state=b["state"],
        baseline=b["target_a"], previous=b["target_a"], pointer=b["pointer"],
        canary_mode="bad", release=b["release"], sha=b["sha"],
        pointer_backup=b["pointer_a"], obs_source=b["obs_bad"])
    state2 = r2.read_json(b["state"])
    r2.require("no-op" in " ".join(data2.get("steps") or []),
               "bad.second_run_noop",
               f"second run rc={proc2.returncode} steps={data2.get('steps')}")
    r2.require(json.dumps(state2.get("rollback"), sort_keys=True) == rollback_before,
               "bad.rollback_not_repeated",
               "stored rollback record unchanged; no second rollback hook run")
    return {"scenario": "bad-image", "rc": proc.returncode,
            "status": data.get("status"), "phase": state.get("phase"),
            "rollback": rollback, "point": point}


def scenario_point_unavailable(root: Path) -> dict:
    sub = root / "scenario-point-unavailable"
    sub.mkdir(parents=True, exist_ok=True)
    a = r2.shift_a(sub)
    b = prepare_b(sub, a, "unknown")
    missing = sub / "missing-previous-manifest.json"
    proc, data = run_atomic(
        sub, manifest=b["target_b"], live=b["live"], state=b["state"],
        baseline=b["target_a"], previous=missing, pointer=b["pointer"],
        canary_mode="good", release=b["release"], sha=b["sha"],
        pointer_backup=b["pointer_a"], obs_source=b["obs_bad"])
    state = r2.read_json(b["state"])
    point = state.get("rollback_point") or {}
    r2.require(proc.returncode == 2, "point_unavailable.rc",
               f"deploy-atomic rc={proc.returncode} (UNKNOWN must be 2)")
    r2.require(data.get("status") == UNKNOWN and state.get("phase") == "stopped_unknown",
               "point_unavailable.state",
               f"status={data.get('status')} phase={state.get('phase')}")
    r2.require(rollback_point_decision(point) == UNKNOWN,
               "point_unavailable.judged_unknown",
               f"decision={rollback_point_decision(point)} status={point.get('status')}")
    r2.require(not (state.get("rollback") or {}) and not (sub / "rollback-evidence.json").exists(),
               "point_unavailable.no_rollback", "no rollback without a trustworthy point")
    r2.require(not (sub / "apply-observation.json").exists(),
               "point_unavailable.no_apply", "apply hook never ran")
    r2.require(r2.read_json(b["pointer"]).get("release_id") == a["release_id"],
               "point_unavailable.pointer_unchanged",
               f"pointer={r2.read_json(b['pointer']).get('release_id')} still A")
    return {"scenario": "point-unavailable", "rc": proc.returncode,
            "status": data.get("status"), "phase": state.get("phase"),
            "point": point}


# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------

def main(argv=None) -> int:
    args = build_parser().parse_args(argv)
    if args.internal_hook == "apply":
        return hook_apply(args)
    if args.internal_hook == "canary":
        return hook_canary(args)

    root: Path | None = None
    keep_root = False
    try:
        r2.gate0(r2.ROOT)
        hits = r2.env_auto_claim_truthy()
        r2.require(not hits, "auto_claim.env_off",
                   "auto-claim env unset/off" if not hits
                   else f"refuse truthy auto-claim env {hits}; never enable it for a drill")

        root = prepare_root(args)
        keep_root = bool(args.keep)
        r2.EVIDENCE_PATH = root / "evidence.jsonl"
        r2.EVIDENCE_PATH.write_text("", encoding="utf-8")
        r2.record("PASS", "shadow.root", f"isolated_root={root} keep={keep_root}")
        r2.record("PASS", "shadow.mode",
                  "shadow: no real deploy, no auto-claim, no production DB/docker writes")

        mutations = _check_mutations()
        controls = _positive_controls()
        unknown = scenario_unknown(root)
        bad = scenario_bad_image(root)
        point_missing = scenario_point_unavailable(root)

        summary = {
            "overall": "PASS", "rc": 0, "counts": dict(r2.COUNTS),
            "root": str(root), "mutations": mutations, "controls": controls,
            "scenarios": {"unknown": unknown, "bad_image": bad,
                          "point_unavailable": point_missing},
            "finished_at": r2.now_utc(),
        }
        r2.write_json(root / "summary.json", summary, mode=0o644)
        print(f"BADIMAGE_SUMMARY overall=PASS pass={r2.COUNTS['PASS']} "
              f"fail={r2.COUNTS['FAIL']} unknown={r2.COUNTS['UNKNOWN']} "
              f"blocked={r2.COUNTS['BLOCKED']} rc=0 root={root}")
        if args.json:
            print(json.dumps(summary, ensure_ascii=False, sort_keys=True))
        return 0
    except r2.DrillStop as exc:
        summary = {
            "overall": exc.status, "rc": exc.rc, "counts": dict(r2.COUNTS),
            "root": str(root) if root else None, "stopped_at": exc.check,
            "detail": r2.REDACTOR.reason(exc.detail), "finished_at": r2.now_utc(),
        }
        if root is not None:
            r2.write_json(root / "summary.json", summary, mode=0o644)
        print(f"BADIMAGE_SUMMARY overall={exc.status} pass={r2.COUNTS['PASS']} "
              f"fail={r2.COUNTS['FAIL']} unknown={r2.COUNTS['UNKNOWN']} "
              f"blocked={r2.COUNTS['BLOCKED']} rc={exc.rc} stopped_at={exc.check}")
        if args.json:
            print(json.dumps(summary, ensure_ascii=False, sort_keys=True))
        return exc.rc
    except Exception as exc:  # keep an unexpected drill failure visible and non-zero
        detail = f"{type(exc).__name__}: {exc}"
        r2.record("FAIL", "drill.unexpected", detail)
        summary = {"overall": "FAIL", "rc": 1, "counts": dict(r2.COUNTS),
                   "root": str(root) if root else None,
                   "detail": r2.REDACTOR.reason(detail), "finished_at": r2.now_utc()}
        if root is not None:
            r2.write_json(root / "summary.json", summary, mode=0o644)
        print(f"BADIMAGE_SUMMARY overall=FAIL pass={r2.COUNTS['PASS']} "
              f"fail={r2.COUNTS['FAIL']} unknown={r2.COUNTS['UNKNOWN']} "
              f"blocked={r2.COUNTS['BLOCKED']} rc=1")
        return 1
    finally:
        if root is not None and not keep_root:
            shutil.rmtree(root, ignore_errors=True)


if __name__ == "__main__":
    sys.exit(main())
