#!/usr/bin/python3
"""Disk watermark governor: auto archive round <9.5 GiB, alert <8.5 GiB.

Triggers (strictly less-than, CLI > env > defaults):
  * free < 9.5 GiB  -> run deploy/session-archive-retention.py --apply once,
    protected by a per-state cooldown (default 3600s) to avoid hammering;
    when --tmp-artifacts-root is configured, also run
    deploy/tmp-build-artifact-retention.py --apply for hash-suffixed deploy
    binaries in that flat root (same cooldown; dry-run remains no-op);
  * free < 8.5 GiB  -> write a lane-inbox style alert event to
    <lane-inbox-root>/disk-watermark-alerts/<seq>-blocked-<ts>.json
    (same v1 format as lane_notify), throttled by alert cooldown; the JSON
    status file is always written and records alert fallback if the inbox
    write fails, so there is always a status-file channel;
  * disk free unknown / probe error -> no action, no alert (fail-safe).

Escape switch: BRIDGE_DISK_GOVERNOR_DISABLED=1|true|yes|on or --disabled
stops everything (no archive, no alert, no state writes; exit 0). The
archive child also honors BRIDGE_SESSION_ARCHIVE_DISABLED.

Testing/injection: --disk-free-bytes N or --disk-free-gib X.X overrides
statvfs for deterministic smoke runs.

Exit codes: 0 ok/disabled/skipped/unknown, 2 bad args, 3 archive child failed.
"""
import argparse
import datetime as dt
import fcntl
import json
import os
import re
import socket
import subprocess
import sys
import time

GIB = 1 << 30
DEFAULT_RUN_BELOW_GIB = 9.5
DEFAULT_ALERT_BELOW_GIB = 8.5
DEFAULT_COOLDOWN_SECONDS = 3600
DEFAULT_ALERT_COOLDOWN_SECONDS = 3600
ENV_DISABLED = "BRIDGE_DISK_GOVERNOR_DISABLED"
ENV_RUN_BELOW = "BRIDGE_DISK_GOVERNOR_RUN_BELOW_GIB"
ENV_ALERT_BELOW = "BRIDGE_DISK_GOVERNOR_ALERT_BELOW_GIB"
ENV_COOLDOWN = "BRIDGE_DISK_GOVERNOR_COOLDOWN_SECONDS"
ENV_ALERT_COOLDOWN = "BRIDGE_DISK_GOVERNOR_ALERT_COOLDOWN_SECONDS"
ENV_STATE = "BRIDGE_DISK_GOVERNOR_STATE"
ENV_LANE_ROOT = "BRIDGE_LANE_INBOX_ROOT"
ENV_TMP_ARTIFACTS_ROOT = "BRIDGE_TMP_ARTIFACTS_ROOT"
LANE_ID = "disk-watermark-alerts"
GOVERNOR_EXTERNAL_ID = "disk-watermark-governor"
RECOVERY_MARKER = "DISK-WATERMARK-RECOVERED"
LANE_ID_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$")
EVENT_RE = re.compile(r"^(\d+)-([a-z]+)-(\d{8}T\d{6}Z)\.json$")


def _truthy(raw):
    return str(raw or "").strip().lower() in ("1", "true", "yes", "on")


def _parse_float(raw, fallback, name, warnings, lo=0.01, hi=1024.0):
    if raw is None or (isinstance(raw, str) and raw.strip() == ""):
        return fallback
    try:
        value = float(str(raw).strip())
    except (TypeError, ValueError):
        warnings.append("config-warning: %s=%r invalid; using %s"
                        % (name, raw, fallback))
        return fallback
    if value < lo or value > hi:
        warnings.append("config-warning: %s=%r out of range; using %s"
                        % (name, raw, fallback))
        return fallback
    return value


def _parse_nonneg_int(raw, fallback, name, warnings):
    if raw is None or (isinstance(raw, str) and raw.strip() == ""):
        return fallback
    try:
        value = int(str(raw).strip(), 10)
    except (TypeError, ValueError):
        warnings.append("config-warning: %s=%r invalid; using %d"
                        % (name, raw, fallback))
        return fallback
    if value < 0 or value > 86400 * 30:
        warnings.append("config-warning: %s=%r out of range; using %d"
                        % (name, raw, fallback))
        return fallback
    return value


def resolve_config(run_raw=None, alert_raw=None, cooldown_raw=None,
                   alert_cooldown_raw=None, env=None):
    env = os.environ if env is None else env
    warnings = []
    run_below = _parse_float(
        run_raw if run_raw is not None else env.get(ENV_RUN_BELOW),
        DEFAULT_RUN_BELOW_GIB, "run_below_gib", warnings)
    alert_below = _parse_float(
        alert_raw if alert_raw is not None else env.get(ENV_ALERT_BELOW),
        DEFAULT_ALERT_BELOW_GIB, "alert_below_gib", warnings)
    if alert_below >= run_below:
        warnings.append(
            "config-warning: alert_below_gib (%s) must be < run_below_gib "
            "(%s); using defaults %.1f/%.1f"
            % (alert_below, run_below, DEFAULT_RUN_BELOW_GIB,
               DEFAULT_ALERT_BELOW_GIB))
        run_below, alert_below = DEFAULT_RUN_BELOW_GIB, DEFAULT_ALERT_BELOW_GIB
    cooldown = _parse_nonneg_int(
        cooldown_raw if cooldown_raw is not None else env.get(ENV_COOLDOWN),
        DEFAULT_COOLDOWN_SECONDS, "cooldown_seconds", warnings)
    alert_cooldown = _parse_nonneg_int(
        alert_cooldown_raw if alert_cooldown_raw is not None
        else env.get(ENV_ALERT_COOLDOWN),
        DEFAULT_ALERT_COOLDOWN_SECONDS, "alert_cooldown_seconds", warnings)
    return {"run_below_gib": run_below, "alert_below_gib": alert_below,
            "cooldown_seconds": cooldown,
            "alert_cooldown_seconds": alert_cooldown, "warnings": warnings}


def read_disk_free(path):
    st = os.statvfs(path)
    return st.f_bavail * st.f_frsize, st.f_blocks * st.f_frsize


def read_state(path):
    try:
        with open(path, "r", encoding="utf-8") as fh:
            doc = json.load(fh)
        return doc if isinstance(doc, dict) else {}
    except Exception:
        return {}


def write_json_atomic(path, payload):
    parent = os.path.dirname(os.path.abspath(path)) or "."
    os.makedirs(parent, exist_ok=True)
    tmp = "%s.tmp-%d" % (path, os.getpid())
    data = json.dumps(payload, ensure_ascii=False, sort_keys=True,
                      indent=2) + "\n"
    try:
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write(data)
            fh.flush()
            os.fsync(fh.fileno())
        os.replace(tmp, path)
        try:
            dfd = os.open(parent, os.O_RDONLY)
            try:
                os.fsync(dfd)
            finally:
                os.close(dfd)
        except OSError:
            pass
    except BaseException:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise


def _lane_dir_safe(root, lane_id=LANE_ID):
    if not LANE_ID_RE.match(lane_id):
        return None
    if os.path.islink(root):
        return None
    try:
        os.makedirs(root, mode=0o700, exist_ok=True)
    except OSError:
        return None
    lane_dir = os.path.join(root, lane_id)
    try:
        os.makedirs(lane_dir, mode=0o700, exist_ok=True)
    except OSError:
        return None
    if os.path.islink(lane_dir) or not os.path.isdir(lane_dir):
        return None
    if os.path.realpath(lane_dir) != os.path.join(os.path.realpath(root),
                                                   lane_id):
        return None
    return lane_dir


def write_lane_alert(root, payload, lane_id=LANE_ID,
                     external_id=GOVERNOR_EXTERNAL_ID,
                     marker="DISK-WATERMARK-CRITICAL-ALERT",
                     schema="disk-watermark-alert/v1", kind="blocked"):
    """Write one v1 lane-inbox event atomically; return (path, error).

    Defaults preserve the governor's historical blocked event. Other disk
    watermark consumers (e.g. deploy/disk-retention.py) pass their own
    lane_id/marker so the alert channel and the writer stay single-sourced;
    kind="done" is the recovery/close event for an open alert episode.
    """
    kind = str(kind or "blocked").strip().lower()
    if not re.match(r"^[a-z]+$", kind):
        return None, "invalid-kind:%s" % kind
    lane_dir = _lane_dir_safe(root, lane_id)
    if lane_dir is None:
        return None, "lane-root-unsafe-or-unwritable"
    lock_path = os.path.join(lane_dir, ".lock")
    try:
        lock_fd = os.open(lock_path,
                          os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)
    except OSError as exc:
        return None, "lock-open-failed:%s" % exc
    try:
        with os.fdopen(lock_fd, "a+") as lockf:
            fcntl.flock(lockf.fileno(), fcntl.LOCK_EX)
            seq = 1
            try:
                for name in os.listdir(lane_dir):
                    m = EVENT_RE.match(name)
                    if m:
                        seq = max(seq, int(m.group(1)) + 1)
                    elif name.startswith(".") and name.endswith(".json"):
                        continue
            except OSError as exc:
                return None, "list-events-failed:%s" % exc
            now = dt.datetime.now(dt.timezone.utc)
            ts_iso = now.replace(microsecond=0).isoformat().replace(
                "+00:00", "Z")
            ts_compact = now.strftime("%Y%m%dT%H%M%SZ")
            event = {
                "v": 1,
                "lane_id": lane_id,
                "external_id": external_id,
                "seq": seq,
                "kind": kind,
                "marker": marker,
                "summary": payload.get("summary", "")[:4000],
                "summary_truncated": False,
                "trace": os.environ.get("BRIDGE_TRACE_ID", ""),
                "ts": ts_iso,
                "ts_compact": ts_compact,
                "host": socket.gethostname(),
                "schema": schema,
            }
            event.update(payload)
            event["v"] = 1
            event["lane_id"] = lane_id
            event["seq"] = seq
            event["kind"] = kind
            event["ts"] = ts_iso
            event["ts_compact"] = ts_compact
            name = "%d-%s-%s.json" % (seq, kind, ts_compact)
            final_path = os.path.join(lane_dir, name)
            tmp_path = os.path.join(lane_dir, ".%s.tmp-%d"
                                    % (name, os.getpid()))
            data = json.dumps(event, ensure_ascii=False, sort_keys=True,
                              indent=2) + "\n"
            try:
                fd = os.open(tmp_path,
                             os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
                with os.fdopen(fd, "w", encoding="utf-8") as fh:
                    fh.write(data)
                    fh.flush()
                    os.fsync(fh.fileno())
                os.replace(tmp_path, final_path)
                try:
                    dfd = os.open(lane_dir, os.O_RDONLY)
                    try:
                        os.fsync(dfd)
                    finally:
                        os.close(dfd)
                except OSError:
                    pass
            except BaseException as exc:
                try:
                    os.unlink(tmp_path)
                except OSError:
                    pass
                if isinstance(exc, OSError):
                    return None, "write-failed:%s" % exc
                raise
            return final_path, ""
    except OSError as exc:
        return None, "lock-io-failed:%s" % exc


def _lane_entries(root, lane_id=LANE_ID):
    """Lane event files as (seq, kind, path), newest first."""
    if not root:
        return []
    lane_dir = os.path.join(root, lane_id)
    try:
        names = os.listdir(lane_dir)
    except OSError:
        return []
    entries = []
    for name in names:
        m = EVENT_RE.match(name)
        if m:
            entries.append((int(m.group(1)), m.group(2),
                            os.path.join(lane_dir, name)))
    entries.sort(key=lambda e: e[0], reverse=True)
    return entries


def _read_lane_event(path, seq, kind):
    """Event dict with filename seq/kind authoritative over payload."""
    ev = {"seq": seq, "kind": kind, "path": path}
    try:
        with open(path, "r", encoding="utf-8") as fh:
            doc = json.load(fh)
        if isinstance(doc, dict):
            ev.update(doc)
    except Exception:
        pass
    ev["seq"] = seq
    ev["kind"] = kind
    return ev


def latest_lane_event(root, lane_id=LANE_ID):
    """Newest event in the lane, or None when there is no readable event."""
    entries = _lane_entries(root, lane_id)
    if not entries:
        return None
    seq, kind, path = entries[0]
    return _read_lane_event(path, seq, kind)


def lane_open_external_ids(root, lane_id=LANE_ID):
    """external_ids whose newest lane event is still kind=blocked.

    A newer done event only closes the writer it belongs to: two writers
    (governor, retention) share one lane, so the newest file alone must not
    hide an older still-open alert from the other writer.
    """
    seen = {}
    for seq, kind, path in _lane_entries(root, lane_id):
        ev = _read_lane_event(path, seq, kind)
        key = str(ev.get("external_id") or ev.get("marker") or "default")
        if key in seen:
            continue
        seen[key] = kind
    return {key for key, kind in seen.items() if kind == "blocked"}


def main(argv=None, out=print):
    parser = argparse.ArgumentParser(
        description="Disk watermark governor: auto session archive <9.5 GiB, "
                    "lane-inbox alert <8.5 GiB; escape BRIDGE_DISK_GOVERNOR_DISABLED=1")
    parser.add_argument("--disk-path",
                        default=os.environ.get("BRIDGE_DISK_GOVERNOR_PATH", "/"))
    parser.add_argument("--disk-free-bytes", default=None, type=str,
                        help="injected fake free bytes (testing)")
    parser.add_argument("--disk-free-gib", default=None, type=str,
                        help="injected fake free GiB (testing)")
    parser.add_argument("--run-below-gib", default=None)
    parser.add_argument("--alert-below-gib", default=None)
    parser.add_argument("--cooldown-seconds", default=None)
    parser.add_argument("--alert-cooldown-seconds", default=None)
    parser.add_argument("--state",
                        default=os.environ.get(ENV_STATE)
                        or os.path.expanduser(
                            "~/.local/state/bridge/disk-watermark-governor.json"))
    parser.add_argument("--lane-inbox-root",
                        default=os.environ.get(ENV_LANE_ROOT)
                        or os.path.expanduser(
                            "~/.local/state/bridge/lane-inbox"))
    parser.add_argument("--archive-script",
                        default=os.path.join(
                            os.path.dirname(os.path.abspath(__file__)),
                            "session-archive-retention.py"))
    parser.add_argument("--transcripts-root", default=None)
    parser.add_argument("--pi-root", default=None)
    parser.add_argument("--archive-index", default=None)
    parser.add_argument("--archive-settle-seconds", default=None)
    parser.add_argument("--tmp-artifacts-root",
                        default=os.environ.get(ENV_TMP_ARTIFACTS_ROOT) or None,
                        help="optional flat root (e.g. /tmp) for regenerable deploy-binary retention")
    parser.add_argument("--tmp-artifacts-script",
                        default=os.path.join(
                            os.path.dirname(os.path.abspath(__file__)),
                            "tmp-build-artifact-retention.py"))
    parser.add_argument("--tmp-artifacts-min-age-hours", default=None)
    parser.add_argument("--tmp-artifacts-keep", default=None)
    parser.add_argument("--tmp-artifacts-deploy-state", default=None)
    parser.add_argument("--dry-run", action="store_true",
                        help="evaluate/print only; do not run archive or write alert/state")
    parser.add_argument("--disabled", action="store_true",
                        help="escape switch: stop everything, zero writes")
    args = parser.parse_args(argv)
    disabled = args.disabled or _truthy(os.environ.get(ENV_DISABLED))
    cfg = resolve_config(args.run_below_gib, args.alert_below_gib,
                         args.cooldown_seconds, args.alert_cooldown_seconds)
    for warning in cfg["warnings"]:
        print(warning, file=sys.stderr)
    mode_label = "dry-run" if args.dry_run else "apply"
    if disabled:
        out("summary mode=%s disabled=true free_bytes=0 level=disabled "
            "retention_triggered=false retention_ran=false "
            "retention_skipped=disabled alert_written=false state=%s"
            % (mode_label, args.state))
        return 0

    override_free = None
    if args.disk_free_bytes is not None and str(args.disk_free_bytes).strip() != "":
        try:
            override_free = int(str(args.disk_free_bytes).strip(), 10)
            if override_free < 0:
                raise ValueError
        except ValueError:
            print("error: invalid --disk-free-bytes %r"
                  % args.disk_free_bytes, file=sys.stderr)
            return 2
    elif args.disk_free_gib is not None and str(args.disk_free_gib).strip() != "":
        try:
            override_free = int(float(str(args.disk_free_gib).strip()) * GIB)
            if override_free < 0:
                raise ValueError
        except ValueError:
            print("error: invalid --disk-free-gib %r" % args.disk_free_gib,
                  file=sys.stderr)
            return 2

    now = time.time()
    state = read_state(args.state)
    free_bytes = override_free
    disk_total = None
    probe_error = ""
    if free_bytes is None:
        try:
            free_bytes, disk_total = read_disk_free(args.disk_path)
        except OSError as exc:
            probe_error = str(exc)
            free_bytes = None
    free_gib = None if free_bytes is None else free_bytes / GIB
    run_below = cfg["run_below_gib"]
    alert_below = cfg["alert_below_gib"]
    if free_gib is None:
        level = "unknown"
    elif free_gib < alert_below:
        level = "critical"
    elif free_gib < run_below:
        level = "run"
    else:
        level = "ok"
    run_triggered = free_gib is not None and free_gib < run_below
    alert_triggered = free_gib is not None and free_gib < alert_below

    prior_run = state.get("last_run_at")
    prior_alert = state.get("last_alert_at")
    try:
        prior_run = float(prior_run) if prior_run is not None else None
    except (TypeError, ValueError):
        prior_run = None
    try:
        prior_alert = float(prior_alert) if prior_alert is not None else None
    except (TypeError, ValueError):
        prior_alert = None

    retention_ran = False
    retention_skipped = "above-threshold"
    retention_rc = None
    retention_stdout_tail = ""
    retention_stderr_tail = ""
    tmp_retention_ran = False
    tmp_retention_rc = None
    tmp_retention_stdout_tail = ""
    tmp_retention_stderr_tail = ""
    tmp_retention_skipped = (
        "not-configured" if not args.tmp_artifacts_root else "above-threshold")
    if run_triggered:
        if args.dry_run:
            retention_skipped = "dry-run"
            if args.tmp_artifacts_root:
                tmp_retention_skipped = "dry-run"
        elif prior_run is not None and (now - prior_run) < cfg["cooldown_seconds"]:
            retention_skipped = "cooldown"
            if args.tmp_artifacts_root:
                tmp_retention_skipped = "cooldown"
        else:
            retention_skipped = ""
            retention_ran = True
            cmd = [sys.executable, args.archive_script, "--apply"]
            if args.transcripts_root:
                cmd += ["--transcripts-root", args.transcripts_root]
            if args.pi_root:
                cmd += ["--pi-root", args.pi_root]
            if args.archive_index:
                cmd += ["--index", args.archive_index]
            if args.archive_settle_seconds is not None:
                cmd += ["--settle-seconds", str(args.archive_settle_seconds)]
            try:
                proc = subprocess.run(cmd, capture_output=True, text=True,
                                      timeout=300, check=False)
                retention_rc = proc.returncode
                retention_stdout_tail = (proc.stdout or "")[-4000:]
                retention_stderr_tail = (proc.stderr or "")[-4000:]
            except Exception as exc:
                retention_rc = 126
                retention_stderr_tail = str(exc)
            if args.tmp_artifacts_root:
                tmp_retention_skipped = ""
                tmp_retention_ran = True
                tmp_cmd = [sys.executable, args.tmp_artifacts_script,
                           "--root", args.tmp_artifacts_root, "--apply"]
                if args.tmp_artifacts_min_age_hours is not None:
                    tmp_cmd += ["--min-age-hours",
                                str(args.tmp_artifacts_min_age_hours)]
                if args.tmp_artifacts_keep is not None:
                    tmp_cmd += ["--keep", str(args.tmp_artifacts_keep)]
                if args.tmp_artifacts_deploy_state:
                    tmp_cmd += ["--deploy-state",
                                args.tmp_artifacts_deploy_state]
                try:
                    tmp_proc = subprocess.run(
                        tmp_cmd, capture_output=True, text=True,
                        timeout=120, check=False)
                    tmp_retention_rc = tmp_proc.returncode
                    tmp_retention_stdout_tail = (tmp_proc.stdout or "")[-4000:]
                    tmp_retention_stderr_tail = (tmp_proc.stderr or "")[-4000:]
                except Exception as exc:
                    tmp_retention_rc = 126
                    tmp_retention_stderr_tail = str(exc)
            state["last_run_at"] = now

    alert_written = False
    alert_skipped = "above-alert-threshold"
    alert_path = None
    alert_error = ""
    alert_event_payload = None
    if alert_triggered:
        if args.dry_run:
            alert_skipped = "dry-run"
        elif prior_alert is not None and (now - prior_alert) < cfg["alert_cooldown_seconds"]:
            alert_skipped = "cooldown"
        else:
            alert_skipped = ""
            alert_event_payload = {
                "summary": (
                    "disk watermark critical: free=%.2fGiB < alert=%.2fGiB "
                    "(run_below=%.2fGiB); retention_ran=%s rc=%s"
                    % (free_gib, alert_below, run_below,
                       str(retention_ran).lower(), retention_rc)),
                "free_bytes": free_bytes,
                "free_gib": round(free_gib, 4),
                "disk_total_bytes": disk_total,
                "run_below_gib": run_below,
                "alert_below_gib": alert_below,
                "cooldown_seconds": cfg["cooldown_seconds"],
                "alert_cooldown_seconds": cfg["alert_cooldown_seconds"],
                "retention_triggered": run_triggered,
                "retention_ran": retention_ran,
                "retention_rc": retention_rc,
                "retention_skipped": retention_skipped,
                "tmp_retention_ran": tmp_retention_ran,
                "tmp_retention_rc": tmp_retention_rc,
                "tmp_retention_skipped": tmp_retention_skipped,
            }
            alert_path, alert_error = write_lane_alert(
                args.lane_inbox_root, alert_event_payload)
            if alert_path:
                alert_written = True
                state["last_alert_at"] = now
                state["alert_channel"] = "lane-inbox"
            else:
                # Fallback channel is the status file below; still record time
                # to avoid tight alert loops if inbox is unavailable.
                state["last_alert_at"] = now
                alert_skipped = "lane-inbox-failed-status-file-fallback"
                state["alert_channel"] = "status-file"
            if not state.get("alert_open"):
                state["alert_open"] = True
                state["alert_open_at"] = now
            state["alert_event_kind"] = "blocked"
            state["alert_event_at"] = int(state.get("alert_open_at") or now)

    # Recovery/close: once an alert episode is open and the disk is back above
    # the alert watermark, write a done event. The episode stays open until the
    # close event really lands, so a failed close is retried on the next run;
    # the status file remains the fallback record meanwhile.
    recovery_attempted = False
    recovery_written = False
    recovery_path = None
    recovery_error = ""
    recovery_skipped = ""
    if free_gib is not None and not alert_triggered:
        own_id = GOVERNOR_EXTERNAL_ID
        episode_open = (own_id in lane_open_external_ids(args.lane_inbox_root)
                        or bool(state.get("alert_open")))
        if episode_open and args.dry_run:
            recovery_skipped = "dry-run"
        elif episode_open:
            recovery_attempted = True
            recovery_path, recovery_error = write_lane_alert(
                args.lane_inbox_root,
                {
                    "summary": (
                        "disk watermark recovered: free=%.2fGiB >= "
                        "alert=%.2fGiB" % (free_gib, alert_below)),
                    "free_bytes": free_bytes,
                    "free_gib": round(free_gib, 4),
                    "disk_total_bytes": disk_total,
                    "run_below_gib": run_below,
                    "alert_below_gib": alert_below,
                    "recovered": True,
                },
                external_id=own_id, marker=RECOVERY_MARKER, kind="done")
            state["alert_event_kind"] = "done"
            state["alert_event_at"] = int(now)
            if recovery_path:
                recovery_written = True
                state["alert_open"] = False
                state["alert_channel"] = "lane-inbox"
                state.pop("alert_open_at", None)
            else:
                state["alert_channel"] = "status-file"

    alert_open = bool(state.get("alert_open"))
    alert_kind = state.get("alert_event_kind")
    alert_channel = state.get("alert_channel")
    if alert_triggered or (alert_open and alert_kind == "blocked"):
        alert_state = "critical"
    elif free_gib is not None:
        alert_state = "ok"
    else:
        alert_state = "unknown"

    status = {
        "schema": "disk-watermark-governor-status/v1",
        "external_id": GOVERNOR_EXTERNAL_ID,
        "updated_at": dt.datetime.now(dt.timezone.utc).replace(
            microsecond=0).isoformat().replace("+00:00", "Z"),
        "host": socket.gethostname(),
        "mode": mode_label,
        "disk_path": args.disk_path,
        "disk_free_bytes": free_bytes,
        "disk_total_bytes": disk_total,
        "disk_free_gib": None if free_gib is None else round(free_gib, 4),
        "probe_error": probe_error,
        "thresholds": {
            "run_below_gib": run_below,
            "alert_below_gib": alert_below,
            "cooldown_seconds": cfg["cooldown_seconds"],
            "alert_cooldown_seconds": cfg["alert_cooldown_seconds"],
        },
        "level": level,
        "retention_triggered": run_triggered,
        "retention_ran": retention_ran,
        "retention_skipped_reason": retention_skipped or None,
        "retention_rc": retention_rc,
        "retention_stdout_tail": retention_stdout_tail,
        "retention_stderr_tail": retention_stderr_tail,
        "tmp_retention_ran": tmp_retention_ran,
        "tmp_retention_rc": tmp_retention_rc,
        "tmp_retention_stdout_tail": tmp_retention_stdout_tail,
        "tmp_retention_stderr_tail": tmp_retention_stderr_tail,
        "tmp_retention_skipped_reason": (
            None if tmp_retention_skipped == "" else tmp_retention_skipped),
        "alert_triggered": alert_triggered,
        "alert_written": alert_written,
        "alert_skipped_reason": alert_skipped or None,
        "alert_path": alert_path,
        "alert_error": alert_error,
        "alert_state": alert_state,
        "alert_event_kind": alert_kind,
        "alert_event_at": state.get("alert_event_at"),
        "alert_channel": alert_channel if alert_open else None,
        "alert_fallback": bool(alert_open and alert_channel == "status-file"
                                and alert_kind == "blocked"),
        "alert_recovery_attempted": recovery_attempted,
        "alert_recovery_written": recovery_written,
        "alert_recovery_path": recovery_path,
        "alert_recovery_error": recovery_error,
        "alert_recovery_fallback": bool(alert_open and alert_channel == "status-file"
                                        and alert_kind == "done"),
        "escape_disabled": False,
    }
    if not args.dry_run:
        try:
            state["updated_at"] = status["updated_at"]
            state["last_status"] = status
            write_json_atomic(args.state, state)
        except Exception as exc:
            out("warning: state write failed: %s" % exc)

    out("disk-watermark free_gib=%s run_below_gib=%s alert_below_gib=%s "
        "level=%s"
        % ("unknown" if free_gib is None else "%.3f" % free_gib,
           run_below, alert_below, level))
    out("retention triggered=%s ran=%s skipped=%s rc=%s"
        % (str(run_triggered).lower(), str(retention_ran).lower(),
           retention_skipped or "-", "none" if retention_rc is None else retention_rc))
    if retention_stdout_tail:
        for line in retention_stdout_tail.strip().splitlines()[-3:]:
            out("  archive: %s" % line)
    if args.tmp_artifacts_root:
        out("tmp-artifacts triggered=%s ran=%s skipped=%s rc=%s"
            % (str(run_triggered).lower(), str(tmp_retention_ran).lower(),
               tmp_retention_skipped or "-",
               "none" if tmp_retention_rc is None else tmp_retention_rc))
        if tmp_retention_stdout_tail:
            for line in tmp_retention_stdout_tail.strip().splitlines()[-2:]:
                out("  tmp: %s" % line)
    out("alert triggered=%s written=%s skipped=%s channel=%s path=%s"
        % (str(alert_triggered).lower(), str(alert_written).lower(),
           alert_skipped or "-", status["alert_channel"] or "-",
           alert_path or "-"))
    out("recovery written=%s attempted=%s skipped=%s path=%s"
        % (str(recovery_written).lower(), str(recovery_attempted).lower(),
           recovery_skipped or "-", recovery_path or "-"))
    out("summary mode=%s disabled=false free_bytes=%s level=%s "
        "retention_triggered=%s retention_ran=%s retention_skipped=%s "
        "alert_written=%s alert_fallback=%s state=%s "
        "tmp_retention_ran=%s tmp_retention_rc=%s"
        % (mode_label, "unknown" if free_bytes is None else free_bytes,
           level, str(run_triggered).lower(), str(retention_ran).lower(),
           retention_skipped or "-", str(alert_written).lower(),
           str(status["alert_fallback"]).lower(), args.state,
           str(tmp_retention_ran).lower(),
           "none" if tmp_retention_rc is None else tmp_retention_rc))
    if ((retention_ran and retention_rc not in (0, None))
            or (tmp_retention_ran and tmp_retention_rc not in (0, None))):
        return 3
    return 0


if __name__ == "__main__":
    sys.exit(main())
