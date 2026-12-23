#!/usr/bin/python3
"""Production retention apply/enable wrapper with df evidence and escape.

Wraps the single destructive writer (deploy/disk-retention.py) and the
image retention tool (deploy/image-retention.py) so an operator/cron run:
  * defaults to dry-run; --apply requires the policy apply_gate ack and is
    rejected (rc=2, zero writes) when missing/wrong, or with --image-inventory;
  * honors BRIDGE_RETENTION_APPLY_DISABLED=1 (plus the underlying escape envs)
    as a fully inert escape switch: rc=0, no lock/state/heartbeat/evidence,
    no child process, no docker calls;
  * records df free bytes before/after, child summaries (including the
    apply manifest path/plan digest/reconcile outcome), step rcs and the
    enable-package result in an atomic 0600 evidence JSON;
  * enforces the policy shadow exit_date for --apply (expired => rc=2,
    zero writes before schedule/evidence/tree) and provides --exit-schedule
    to disable only the managed schedule as the retention exit/rollback;
  * optionally installs the unified schedule through
    deploy/disk-retention-cron/install.sh (default dry-run line; --apply
    renders the active apply line with ack + heartbeat) and retires legacy
    writers via deploy/retention-converge.sh.
"""
import argparse
import calendar
import hashlib
import json
import os
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
DISK = os.path.join(HERE, "disk-retention.py")
IMAGES = os.path.join(HERE, "image-retention.py")
INSTALLER = os.path.join(HERE, "disk-retention-cron", "install.sh")
CONVERGE = os.path.join(HERE, "retention-converge.sh")
DEFAULT_POLICY = os.path.join(HERE, "disk-retention-policy.json")
DEFAULT_ACK_ENV = "BRIDGE_DISK_RETENTION_APPLY_ACK"
DEFAULT_DISK_ESCAPE_ENV = "BRIDGE_DISK_RETENTION_DISABLED"
WRAPPER_ESCAPE_ENV = "BRIDGE_RETENTION_APPLY_DISABLED"


def _truthy(raw):
    return str(raw or "").strip().lower() in ("1", "true", "yes", "on")


def _emit(out, event, **fields):
    rec = {"event": event}
    rec.update(fields)
    out(json.dumps(rec, ensure_ascii=False, sort_keys=True))


def _load_policy(path):
    try:
        with open(path, "r", encoding="utf-8") as fh:
            doc = json.load(fh)
        return doc if isinstance(doc, dict) else None
    except Exception:
        return None


def _shadow_exit_state(policy, now=None):
    shadow = (policy or {}).get("shadow") if isinstance(policy, dict) else None
    shadow = shadow if isinstance(shadow, dict) else {}
    raw = str(shadow.get("exit_date") or "").strip()
    doc = {
        "exit_date": raw or None,
        "owner": shadow.get("owner"),
        "expires_at": None,
        "expired": False,
        "error": None,
    }
    if not raw:
        return doc
    try:
        expires_at = int(calendar.timegm(time.strptime(raw, "%Y-%m-%d")))
    except (TypeError, ValueError, OverflowError):
        doc["error"] = "invalid-exit-date"
        return doc
    doc["expires_at"] = expires_at
    if now is None:
        now = time.time()
    doc["expired"] = bool(float(now) >= expires_at)
    return doc


def _disable_schedule_cmd(args):
    cmd = ["bash", INSTALLER, "--disable", "--policy", args.config]
    if args.cron_file is not None:
        cmd += ["--cron-file", args.cron_file]
    if args.systemd_dir is not None:
        cmd += ["--systemd-dir", args.systemd_dir]
    if args.log is not None:
        cmd += ["--log", args.log]
    return cmd


def _escape_on(policy, args):
    policy = policy or {}
    defaults = policy.get("defaults") or {}
    env_name = str(defaults.get("escape_env") or DEFAULT_DISK_ESCAPE_ENV)
    if args.disabled:
        return True
    for key in (WRAPPER_ESCAPE_ENV, env_name, DEFAULT_DISK_ESCAPE_ENV):
        if key and _truthy(os.environ.get(key)):
            return True
    return False


def _apply_gate(policy, args):
    if not args.apply:
        return True, {"apply_gate": "not-requested"}
    if not isinstance(policy, dict):
        return False, {"apply_gate": "blocked",
                       "apply_gate_reason": "config-missing-or-invalid",
                       "apply_gate_source": "policy:%s" % args.config}
    gate = policy.get("apply_gate") or {}
    if not isinstance(gate, dict):
        gate = {}
    expected = str(gate.get("ack") or "")
    env_name = str(gate.get("ack_env") or DEFAULT_ACK_ENV)
    if not gate.get("enabled", True) or not expected:
        return True, {"apply_gate": "open"}
    given = args.apply_ack if args.apply_ack is not None \
        else os.environ.get(env_name)
    source = "cli:--apply-ack" if args.apply_ack is not None \
        else "env:%s" % env_name
    if not given:
        return False, {"apply_gate": "blocked",
                       "apply_gate_reason": "missing-ack",
                       "apply_gate_source": source}
    if str(given) != expected:
        return False, {"apply_gate": "blocked",
                       "apply_gate_reason": "ack-mismatch",
                       "apply_gate_source": source}
    return True, {"apply_gate": "passed", "apply_gate_source": source}


def _df_info(path):
    st = os.statvfs(path)
    free = int(st.f_bavail) * int(st.f_frsize)
    total = int(st.f_blocks) * int(st.f_frsize)
    return {"path": path, "free_bytes": free, "total_bytes": total}


def _run(cmd, timeout=900):
    try:
        proc = subprocess.run(cmd, stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, text=True,
                              timeout=timeout, check=False)
        return proc.returncode, proc.stdout, proc.stderr
    except (OSError, subprocess.TimeoutExpired) as exc:
        return 127, "", str(exc)


def _parse_json_lines(text):
    events = []
    for line in text.splitlines():
        line = line.strip()
        if not line:
            continue
        try:
            events.append(json.loads(line))
        except ValueError:
            pass
    return events


def _last_event(events, name):
    found = [e for e in events if e.get("event") == name]
    return found[-1] if found else {}


def _write_evidence(path, doc):
    parent = os.path.dirname(os.path.abspath(path)) or "."
    os.makedirs(parent, exist_ok=True)
    tmp = os.path.join(parent, ".retention-evidence-%d.tmp" % os.getpid())
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    try:
        os.fchmod(fd, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            json.dump(doc, fh, ensure_ascii=False, sort_keys=True, indent=2)
            fh.write("\n")
        os.replace(tmp, path)
    finally:
        try:
            os.unlink(tmp)
        except OSError:
            pass


def _disk_cmd(args):
    cmd = [sys.executable, DISK, "--config", args.config]
    if args.root is not None:
        cmd += ["--root", args.root]
    for name in ("transcripts_root", "pi_root", "backups_root",
                 "session_git_root", "index", "lock", "state", "disk_path"):
        val = getattr(args, name)
        if val is not None:
            cmd += ["--" + name.replace("_", "-"), val]
    if args.disk_free_bytes is not None:
        cmd += ["--disk-free-bytes", str(args.disk_free_bytes)]
    if args.disk_free_gib is not None:
        cmd += ["--disk-free-gib", str(args.disk_free_gib)]
    if args.max_reclaim_bytes is not None:
        cmd += ["--max-reclaim-bytes", str(args.max_reclaim_bytes)]
    if args.now is not None:
        cmd += ["--now", str(args.now)]
    if args.lane_inbox_root is not None:
        cmd += ["--lane-inbox-root", args.lane_inbox_root]
    if args.bridge_db is not None:
        cmd += ["--bridge-db", args.bridge_db]
    if args.bridge_bin is not None:
        cmd += ["--bridge-bin", args.bridge_bin]
    if args.alert_cooldown_seconds is not None:
        cmd += ["--alert-cooldown-seconds", str(args.alert_cooldown_seconds)]
    if args.no_alert:
        cmd += ["--no-alert"]
    if args.heartbeat is not None:
        cmd += ["--heartbeat", args.heartbeat]
    if args.shadow_records is not None:
        cmd += ["--shadow-records", args.shadow_records]
    if args.apply_manifest is not None:
        cmd += ["--apply-manifest", args.apply_manifest]
    if args.expect_manifest is not None:
        cmd += ["--expect-manifest", args.expect_manifest]
    if args.disabled:
        cmd += ["--disabled"]
    if args.apply:
        cmd += ["--apply"]
        if args.apply_ack is not None:
            cmd += ["--apply-ack", args.apply_ack]
    return cmd


def _image_cmd(args):
    cmd = [sys.executable, IMAGES]
    if args.image_inventory is not None:
        cmd += ["--inventory", args.image_inventory]
    if args.apply and args.image_inventory is None:
        cmd += ["--apply"]
    if args.keep_rollbacks is not None:
        cmd += ["--keep-rollbacks", str(args.keep_rollbacks)]
    if args.image_repo_prefix is not None:
        cmd += ["--repo-prefix", args.image_repo_prefix]
    for value in args.running_image or []:
        cmd += ["--running-image", value]
    for value in args.live_image or []:
        cmd += ["--live-image", value]
    if args.disabled:
        cmd += ["--disabled"]
    return cmd


def _schedule_cmd(args, ack):
    cmd = ["bash", INSTALLER, "--enable", "--policy", args.config]
    if args.cron_file is not None:
        cmd += ["--cron-file", args.cron_file]
    if args.systemd_dir is not None:
        cmd += ["--systemd-dir", args.systemd_dir]
    if args.log is not None:
        cmd += ["--log", args.log]
    if args.heartbeat is not None:
        cmd += ["--heartbeat", args.heartbeat]
    if args.apply:
        cmd += ["--apply", "--apply-ack", ack]
    return cmd


def _file_sha256(path):
    try:
        h = hashlib.sha256()
        with open(path, "rb") as fh:
            for chunk in iter(lambda: fh.read(65536), b""):
                h.update(chunk)
        return h.hexdigest()
    except OSError:
        return None


def main(argv=None, out=print):
    parser = argparse.ArgumentParser(
        description="Retention apply/enable wrapper: dry-run by default, "
                    "explicit ack gate, df before/after evidence, escape.")
    parser.add_argument("--config", default=DEFAULT_POLICY)
    parser.add_argument("--root", default=None)
    parser.add_argument("--transcripts-root", default=None)
    parser.add_argument("--pi-root", default=None)
    parser.add_argument("--backups-root", default=None)
    parser.add_argument("--session-git-root", default=None)
    parser.add_argument("--index", default=None)
    parser.add_argument("--lock", default=None)
    parser.add_argument("--state", default=None)
    parser.add_argument("--disk-path", default=None)
    parser.add_argument("--disk-free-bytes", type=int, default=None)
    parser.add_argument("--disk-free-gib", type=float, default=None)
    parser.add_argument("--max-reclaim-bytes", type=int, default=None)
    parser.add_argument("--now", type=float, default=None)
    parser.add_argument("--lane-inbox-root", default=None)
    parser.add_argument("--bridge-db", default=None)
    parser.add_argument("--bridge-bin", default=None)
    parser.add_argument("--alert-cooldown-seconds", type=int, default=None)
    parser.add_argument("--no-alert", action="store_true")
    parser.add_argument("--heartbeat", default=None)
    parser.add_argument("--shadow-records", default=None)
    parser.add_argument("--apply-manifest", default=None,
                        help="dry-run/apply manifest JSON path with plan "
                             "digest and per-item rollback instructions")
    parser.add_argument("--expect-manifest", default=None,
                        help="apply only: require this reviewed dry-run "
                             "manifest to match the current plan")
    parser.add_argument("--apply", action="store_true")
    parser.add_argument("--apply-ack", default=None)
    parser.add_argument("--disabled", action="store_true")
    parser.add_argument("--df-path", default="/")
    parser.add_argument("--evidence", default=None)
    parser.add_argument("--skip-images", action="store_true")
    parser.add_argument("--image-inventory", default=None)
    parser.add_argument("--image-repo-prefix", default=None)
    parser.add_argument("--keep-rollbacks", default=None)
    parser.add_argument("--running-image", action="append", default=[])
    parser.add_argument("--live-image", action="append", default=[])
    parser.add_argument("--install-schedule", action="store_true")
    parser.add_argument("--exit-schedule", "--disable-schedule",
                        dest="exit_schedule", action="store_true",
                        help="retention exit: disable only the managed "
                             "cron/systemd schedule (does not delete data)")
    parser.add_argument("--cron-file", default=None)
    parser.add_argument("--systemd-dir", default=None)
    parser.add_argument("--log", default=None)
    parser.add_argument("--converge", action="store_true")
    args = parser.parse_args(argv)

    policy = _load_policy(args.config)
    escape_on = _escape_on(policy, args)
    mode = "apply" if (args.apply and not escape_on) else "dry-run"
    exit_now = args.now if args.now is not None else time.time()
    exit_state = _shadow_exit_state(policy, exit_now)

    if escape_on:
        _emit(out, "escape", action="halt", escape="on",
              reason="escape-switch", mode="dry-run",
              apply_requested=bool(args.apply))
        _emit(out, "summary", wrapper="retention-apply-prod", mode="dry-run",
              apply_requested=bool(args.apply), escape="on", halted=True,
              writes=0, reclaimed_bytes=0)
        return 0

    if args.exit_schedule:
        if args.apply or args.install_schedule:
            _emit(out, "error", error="exit-schedule-combined-with-apply-refused")
            _emit(out, "summary", wrapper="retention-apply-prod", mode="exit",
                  apply_requested=bool(args.apply), escape="off", halted=True,
                  writes=0, reclaimed_bytes=0,
                  error="exit-schedule-combined-with-apply-refused")
            return 2
        rc, so, se = _run(_disable_schedule_cmd(args))
        detail = (so + se).strip()
        _emit(out, "retention_exit", action="schedule-disabled", rc=rc,
              target=args.cron_file or args.systemd_dir, detail=detail[-400:])
        _emit(out, "summary", wrapper="retention-apply-prod", mode="exit",
              apply_requested=False, escape="off", halted=False,
              writes=1 if rc == 0 else 0, reclaimed_bytes=0,
              schedule_rc=rc, target=args.cron_file or args.systemd_dir,
              retention_exit=exit_state)
        return rc

    gate_ok, gate_info = _apply_gate(policy, args)
    if not gate_ok:
        _emit(out, "apply_gate", state="blocked",
              reason=gate_info.get("apply_gate_reason"),
              env=gate_info.get("apply_gate_source"))
        _emit(out, "summary", wrapper="retention-apply-prod", mode="dry-run",
              apply_requested=True, escape="off", halted=True, writes=0,
              reclaimed_bytes=0, **gate_info)
        return 2

    if args.apply and exit_state.get("expired"):
        _emit(out, "retention_exit", state="expired", action="halt",
              exit_date=exit_state.get("exit_date"),
              expires_at=exit_state.get("expires_at"),
              owner=exit_state.get("owner"), reason="retention-exit-expired")
        _emit(out, "summary", wrapper="retention-apply-prod", mode="dry-run",
              apply_requested=True, escape="off", halted=True, writes=0,
              reclaimed_bytes=0,
              apply_gate=gate_info.get("apply_gate"),
              skipped="retention-exit-expired", retention_exit=exit_state)
        return 2

    if args.apply and args.image_inventory is not None:
        _emit(out, "error", error="apply-with-image-inventory-refused")
        _emit(out, "summary", wrapper="retention-apply-prod", mode="dry-run",
              apply_requested=True, escape="off", halted=True, writes=0,
              reclaimed_bytes=0, apply_gate=gate_info.get("apply_gate"),
              error="apply-with-image-inventory-refused")
        return 2

    ack = args.apply_ack if args.apply_ack is not None \
        else os.environ.get(DEFAULT_ACK_ENV)
    if not ack and policy:
        env_name = str(((policy.get("apply_gate") or {})
                        .get("ack_env")) or DEFAULT_ACK_ENV)
        ack = os.environ.get(env_name)
    if not ack:
        ack = ""

    steps = []
    evidence = {
        "schema": "retention-apply-evidence/v1",
        "generated_at": int(time.time()),
        "mode": mode,
        "apply_requested": bool(args.apply),
        "policy": args.config,
        "apply_gate": gate_info.get("apply_gate"),
        "retention_exit": exit_state,
    }

    def finish(rc, extra_summary=None):
        if args.evidence:
            try:
                _write_evidence(args.evidence, evidence)
            except OSError as exc:
                _emit(out, "error", error="evidence-write-failed:%s" % exc)
                if rc == 0:
                    rc = 1
        summary = {
            "wrapper": "retention-apply-prod", "mode": mode,
            "apply_requested": bool(args.apply), "escape": "off",
            "halted": False, "writes": 1 if args.apply else 0,
            "evidence": args.evidence,
            "retention_exit": exit_state,
        }
        summary.update(extra_summary or {})
        _emit(out, "summary", **summary)
        return rc

    if args.converge:
        rc, so, se = _run(["bash", CONVERGE])
        evidence["converge"] = {"rc": rc, "tail": (so + se).strip()[-400:]}
        steps.append({"name": "converge", "rc": rc})
        evidence["steps"] = steps
        if rc != 0:
            return finish(rc, {"reclaimed_bytes": 0,
                               "converge_rc": rc})

    if args.install_schedule:
        cmd = _schedule_cmd(args, ack)
        rc, so, se = _run(cmd)
        target = args.cron_file or args.systemd_dir
        evidence["schedule"] = {
            "rc": rc, "mode": mode, "target": target,
            "sha256": _file_sha256(args.cron_file) if args.cron_file else None,
            "tail": (so + se).strip()[-400:],
        }
        steps.append({"name": "schedule", "rc": rc})
        evidence["steps"] = steps
        if rc != 0:
            return finish(rc, {"reclaimed_bytes": 0, "schedule_rc": rc})

    df_before = _df_info(args.df_path)
    evidence["df"] = {"before": df_before}

    disk_rc, disk_out, disk_err = _run(_disk_cmd(args))
    disk_events = _parse_json_lines(disk_out)
    for line in disk_out.splitlines():
        if line.strip():
            out(line)
    disk_summary = _last_event(disk_events, "summary")
    evidence["disk"] = {
        "rc": disk_rc,
        "summary": disk_summary,
        "stderr_tail": disk_err.strip()[-400:],
    }
    evidence["apply_manifest"] = {
        "path": disk_summary.get("manifest_path"),
        "schema": disk_summary.get("manifest_schema"),
        "plan_sha256": disk_summary.get("plan_sha256"),
        "reconcile": disk_summary.get("reconcile"),
    }
    steps.append({"name": "disk", "rc": disk_rc})
    if disk_rc != 0:
        df_after = _df_info(args.df_path)
        evidence["df"]["after"] = df_after
        evidence["df"]["delta_free_bytes"] = (
            df_after["free_bytes"] - df_before["free_bytes"])
        evidence["steps"] = steps
        return finish(disk_rc, {
            "reclaimed_bytes": disk_summary.get("reclaimed_bytes", 0),
            "disk_rc": disk_rc,
            "apply_gate": disk_summary.get("apply_gate"),
            "manifest_path": disk_summary.get("manifest_path"),
            "plan_sha256": disk_summary.get("plan_sha256"),
            "reconcile": disk_summary.get("reconcile"),
        })

    if args.skip_images:
        image_info = {"skipped": True, "rc": 0,
                      "summary": "summary skipped=true"}
    else:
        img_rc, img_out, img_err = _run(_image_cmd(args))
        lines = [l for l in img_out.splitlines() if l.strip()]
        summary_line = ""
        for line in lines:
            if line.startswith("summary "):
                summary_line = line
        image_info = {
            "rc": img_rc,
            "summary": summary_line,
            "tail": "\n".join(lines[-5:]),
            "stderr_tail": img_err.strip()[-400:],
        }
        steps.append({"name": "images", "rc": img_rc})
        if img_rc != 0:
            evidence["images"] = image_info
            evidence["steps"] = steps
            df_after = _df_info(args.df_path)
            evidence["df"]["after"] = df_after
            evidence["df"]["delta_free_bytes"] = (
                df_after["free_bytes"] - df_before["free_bytes"])
            return finish(img_rc, {
                "reclaimed_bytes": disk_summary.get("reclaimed_bytes", 0),
                "disk_rc": disk_rc, "image_rc": img_rc,
            })
    evidence["images"] = image_info

    df_after = _df_info(args.df_path)
    evidence["df"]["after"] = df_after
    evidence["df"]["delta_free_bytes"] = (
        df_after["free_bytes"] - df_before["free_bytes"])
    evidence["steps"] = steps
    return finish(0, {
        "reclaimed_bytes": disk_summary.get("reclaimed_bytes", 0),
        "disk_rc": disk_rc,
        "image_rc": image_info.get("rc", 0),
        "apply_gate": disk_summary.get("apply_gate"),
        "manifest_path": disk_summary.get("manifest_path"),
        "plan_sha256": disk_summary.get("plan_sha256"),
        "reconcile": disk_summary.get("reconcile"),
        "df_before_free_bytes": df_before["free_bytes"],
        "df_after_free_bytes": df_after["free_bytes"],
    })


if __name__ == "__main__":
    sys.exit(main())
