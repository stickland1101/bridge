#!/usr/bin/python3
"""Production retention apply/enable wrapper with df evidence and escape.

Wraps the single destructive writer (deploy/disk-retention.py) and the
image retention tool (deploy/image-retention.py) so an operator/cron run:
  * defaults to dry-run; --apply requires the policy apply_gate ack and is
    rejected (rc=2, zero writes) when missing/wrong, or with --image-inventory;
  * honors BRIDGE_RETENTION_APPLY_DISABLED=1 (plus the underlying escape envs)
    as a fully inert escape switch: rc=0, no lock/state/heartbeat/evidence,
    no child process, no docker calls;
  * records df free bytes before/after, child summaries, step rcs and the
    enable-package result in an atomic 0600 evidence JSON;
  * optionally installs the unified schedule through
    deploy/disk-retention-cron/install.sh (default dry-run line; --apply
    renders the active apply line with ack + heartbeat) and retires legacy
    writers via deploy/retention-converge.sh.
"""
import argparse
import fcntl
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
DEFAULT_CRON_FILE = "/etc/cron.d/bridge-disk-retention"
SYSTEMD_UNITS = ("bridge-disk-retention.service",
                 "bridge-disk-retention.timer")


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


def _file_identity(path):
    """Small stable identity for quiescence evidence (never file contents)."""
    if not path:
        return None
    try:
        st = os.stat(path)
        return {"path": path, "exists": True,
                "mtime_ns": st.st_mtime_ns, "size": st.st_size}
    except OSError:
        return {"path": path, "exists": False}


def _lock_held(path):
    """True when an apply currently holds the retention flock."""
    if not path:
        return None
    try:
        fd = os.open(path, os.O_RDONLY)
    except FileNotFoundError:
        return False
    except OSError:
        return "unknown"
    try:
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            return True
        else:
            fcntl.flock(fd, fcntl.LOCK_UN)
            return False
    finally:
        os.close(fd)


def _active_apply_lines(kind, target):
    """Non-comment schedule lines that would still request a real apply."""
    paths = ([target] if kind == "cron" else
             [os.path.join(target, u) for u in SYSTEMD_UNITS])
    lines, errors = [], []
    for path in paths:
        try:
            with open(path, "r", encoding="utf-8", errors="replace") as fh:
                for raw in fh:
                    line = raw.strip()
                    if not line or line.startswith("#"):
                        continue
                    if "--apply" in line.split():
                        lines.append(line)
        except FileNotFoundError:
            continue
        except OSError as exc:
            errors.append("%s: %s" % (path, exc))
    return lines, errors


def _rollback(args, out):
    """Stop the managed writer, prove quiescence; never run retention.

    This is the enable-gate rollback path, not another destructive mode:
    no disk/image child is started and no retained data is touched.  The
    still-open watermark alert is deliberately left alone so rollback cannot
    mask a critical disk condition with a false recovery event.
    """
    conflicts = [flag for flag, on in (
        ("--apply", args.apply),
        ("--install-schedule", args.install_schedule),
        ("--converge", args.converge),
        ("--image-inventory", args.image_inventory is not None)) if on]
    if conflicts:
        _emit(out, "error", error="rollback-conflict", flags=conflicts)
        _emit(out, "summary", wrapper="retention-apply-prod",
              mode="rollback", rollback="refused", halted=True, writes=0,
              reclaimed_bytes=0, conflicts=conflicts)
        return 2

    kind = "systemd" if args.systemd_dir else "cron"
    target = args.systemd_dir if kind == "systemd" \
        else (args.cron_file or DEFAULT_CRON_FILE)
    unit_present = kind == "systemd" and any(
        os.path.exists(os.path.join(target, u)) for u in SYSTEMD_UNITS)
    heartbeat_before = _file_identity(args.heartbeat)
    evidence = {
        "schema": "retention-rollback-evidence/v1",
        "generated_at": int(time.time()),
        "mode": "rollback",
        "target": target,
        "target_kind": kind,
        "to_dry_run": bool(args.rollback_to_dry_run),
        "policy": args.config,
        "heartbeat": {"before": heartbeat_before},
        "steps": [],
    }

    cmd = ["bash", INSTALLER, "--disable", "--policy", args.config]
    if args.cron_file is not None:
        cmd += ["--cron-file", args.cron_file]
    if args.systemd_dir is not None:
        cmd += ["--systemd-dir", args.systemd_dir]
    if args.log is not None:
        cmd += ["--log", args.log]
    rc, so, se = _run(cmd)
    evidence["disable"] = {"rc": rc, "tail": (so + se).strip()[-600:]}
    evidence["steps"].append({"name": "disable", "rc": rc})

    systemctl = {"attempted": False, "disable": {"rc": None},
                 "daemon_reload": {"rc": None}}
    if kind == "systemd" and unit_present and not args.no_systemctl:
        systemctl["attempted"] = True
        s_rc, s_out, s_err = _run(
            ["systemctl", "--user", "disable", "--now",
             "bridge-disk-retention.timer"])
        systemctl["disable"] = {"rc": s_rc,
                                "tail": (s_out + s_err).strip()[-400:]}
        evidence["steps"].append({"name": "systemctl-disable",
                                  "rc": s_rc})
        d_rc, d_out, d_err = _run(["systemctl", "--user", "daemon-reload"])
        systemctl["daemon_reload"] = {
            "rc": d_rc, "tail": (d_out + d_err).strip()[-400:]}
        evidence["steps"].append({"name": "systemctl-daemon-reload",
                                  "rc": d_rc})
    evidence["systemctl"] = systemctl

    reinstall_rc = None
    if args.rollback_to_dry_run and rc == 0:
        cmd = ["bash", INSTALLER, "--enable", "--policy", args.config]
        if args.cron_file is not None:
            cmd += ["--cron-file", args.cron_file]
        if args.systemd_dir is not None:
            cmd += ["--systemd-dir", args.systemd_dir]
        if args.log is not None:
            cmd += ["--log", args.log]
        if args.heartbeat is not None:
            cmd += ["--heartbeat", args.heartbeat]
        reinstall_rc, r_out, r_err = _run(cmd)
        evidence["dry_run_reinstall"] = {
            "rc": reinstall_rc, "tail": (r_out + r_err).strip()[-600:]}
        evidence["steps"].append({"name": "dry-run-reinstall",
                                  "rc": reinstall_rc})

    active, errors = _active_apply_lines(kind, target)
    held = _lock_held(args.lock)
    heartbeat_after = _file_identity(args.heartbeat)
    heartbeat_changed = (heartbeat_before is not None
                         and heartbeat_before != heartbeat_after)
    evidence["active_apply_lines"] = active
    evidence["verification_errors"] = errors
    evidence["lock"] = {"path": args.lock, "held": held}
    evidence["heartbeat"]["after"] = heartbeat_after
    evidence["heartbeat"]["changed"] = heartbeat_changed
    quiescent = (not active and not errors and held not in (True, "unknown")
                 and not heartbeat_changed)
    evidence["quiescent"] = quiescent

    failed = (rc != 0 or (reinstall_rc is not None and reinstall_rc != 0)
              or systemctl["disable"]["rc"] not in (None, 0)
              or systemctl["daemon_reload"]["rc"] not in (None, 0))
    if failed:
        status, final_rc = "failed", (rc or reinstall_rc
                                     or systemctl["disable"]["rc"]
                                     or systemctl["daemon_reload"]["rc"] or 1)
    elif not quiescent:
        status, final_rc = "not-quiescent", 3
    else:
        status, final_rc = "ok", 0
    evidence["rollback"] = {"rc": final_rc, "status": status}

    if args.evidence:
        try:
            _write_evidence(args.evidence, evidence)
        except OSError as exc:
            _emit(out, "error", error="evidence-write-failed:%s" % exc)
            if final_rc == 0:
                final_rc = 1
    _emit(out, "summary", wrapper="retention-apply-prod", mode="rollback",
          rollback=status, halted=final_rc != 0, writes=0,
          reclaimed_bytes=0, target=target, target_kind=kind,
          active_apply_lines=len(active), quiescent=quiescent,
          evidence=args.evidence)
    return final_rc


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
    parser.add_argument("--cron-file", default=None)
    parser.add_argument("--systemd-dir", default=None)
    parser.add_argument("--log", default=None)
    parser.add_argument("--converge", action="store_true")
    parser.add_argument("--rollback", action="store_true")
    parser.add_argument("--rollback-to-dry-run", action="store_true")
    parser.add_argument("--no-systemctl", action="store_true")
    args = parser.parse_args(argv)

    if args.rollback or args.rollback_to_dry_run:
        if args.rollback_to_dry_run and not args.rollback:
            _emit(out, "error", error="rollback-to-dry-run-requires-rollback")
            _emit(out, "summary", wrapper="retention-apply-prod",
                  mode="rollback", rollback="refused", halted=True,
                  writes=0, reclaimed_bytes=0)
            return 2
        return _rollback(args, out)

    policy = _load_policy(args.config)
    escape_on = _escape_on(policy, args)
    mode = "apply" if (args.apply and not escape_on) else "dry-run"

    if escape_on:
        _emit(out, "escape", action="halt", escape="on",
              reason="escape-switch", mode="dry-run",
              apply_requested=bool(args.apply))
        _emit(out, "summary", wrapper="retention-apply-prod", mode="dry-run",
              apply_requested=bool(args.apply), escape="on", halted=True,
              writes=0, reclaimed_bytes=0)
        return 0

    gate_ok, gate_info = _apply_gate(policy, args)
    if not gate_ok:
        _emit(out, "apply_gate", state="blocked",
              reason=gate_info.get("apply_gate_reason"),
              env=gate_info.get("apply_gate_source"))
        _emit(out, "summary", wrapper="retention-apply-prod", mode="dry-run",
              apply_requested=True, escape="off", halted=True, writes=0,
              reclaimed_bytes=0, **gate_info)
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
        "df_before_free_bytes": df_before["free_bytes"],
        "df_after_free_bytes": df_after["free_bytes"],
    })


if __name__ == "__main__":
    sys.exit(main())
