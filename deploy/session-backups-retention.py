#!/usr/bin/python3
"""Retention governor for colab-lab session-backup snapshots.

Scope: backup roots written by colab-lab/harness/session_backup_cron.sh
(outside this repo): `<root>/YYYYMMDD-HHMMSS/` timestamp directories plus
`latest` symlink, MANIFEST.txt and foreign files. This tool is an
independent, conservative governor that can be wired into cron/systemd on
the control plane; it never creates backups and never reads credentials.

Limits (all configurable; CLI > env > defaults, invalid -> defaults):
  * count:      default keep 6 snapshots (newest is always protected)
  * age:        default delete non-newest snapshots older than 24h
  * total bytes: default cap 1 GiB across matching snapshots

Safety rules:
  * Only real directories directly under --root whose basename matches
    ^[0-9]{8}-[0-9]{6}$ are candidates. Symlinks (including a
    timestamp-named symlink or `latest`), regular files, foreign names
    and directories outside the root are never followed or deleted.
  * The newest snapshot is NEVER deleted, even if it exceeds age/size
    limits; the target of `<root>/latest` is protected too.
  * Before each deletion the candidate path is re-validated: not a
    symlink, still a directory with the same inode, and its realpath is
    exactly `<real-root>/<name>` (inside the backup root). Size walks do
    not follow symlinks.
  * Settled-session migration gate: destructive `--apply` requires a
    non-empty regular marker file at `<root>/SETTLED-SESSIONS-MIGRATED`
    (override with `--migration-gate` or BRIDGE_SESSION_BACKUPS_MIGRATION_GATE)
    confirming settled sessions have been migrated/archived elsewhere.
    Missing/symlink/empty marker blocks all deletions (dry-run still reports
    candidates and gate=blocked, exit 0; --apply exits 3 with zero deletion).
  * Dry-run by default: prints candidates only. `--apply` performs
    deletion only when the migration gate is open. Exactly one summary log
    line is emitted per run.

Env:
  BRIDGE_SESSION_BACKUPS_ROOT
  BRIDGE_SESSION_BACKUPS_MAX_COUNT
  BRIDGE_SESSION_BACKUPS_MAX_AGE_HOURS
  BRIDGE_SESSION_BACKUPS_MAX_TOTAL_BYTES
  BRIDGE_SESSION_BACKUPS_MIGRATION_GATE

Examples:
  python3 deploy/session-backups-retention.py                    # dry-run
  python3 deploy/session-backups-retention.py --apply            # trim
  python3 deploy/session-backups-retention.py --root /path --max-count 6 \
      --max-age-hours 24 --max-total-bytes 1073741824 --apply

Exit codes: 0 ok (including dry-run), 2 bad --root / usage,
3 --apply refused because the settled-session migration gate is closed.
"""
import argparse
import importlib.util
import os
import re
import shutil
import stat as statmod
import sys
import time

DEFAULT_MAX_COUNT = 3
DEFAULT_MAX_AGE_HOURS = 24.0
DEFAULT_MAX_TOTAL_BYTES = 1 << 30  # 1 GiB
MAX_COUNT_LIMIT = 100000
MAX_AGE_HOURS_LIMIT = 3650 * 24.0
MAX_TOTAL_BYTES_LIMIT = 1 << 50  # 1 PiB

ENV_ROOT = "BRIDGE_SESSION_BACKUPS_ROOT"
ENV_MAX_COUNT = "BRIDGE_SESSION_BACKUPS_MAX_COUNT"
ENV_MAX_AGE = "BRIDGE_SESSION_BACKUPS_MAX_AGE_HOURS"
ENV_MAX_BYTES = "BRIDGE_SESSION_BACKUPS_MAX_TOTAL_BYTES"
ENV_MIGRATION_GATE = "BRIDGE_SESSION_BACKUPS_MIGRATION_GATE"
DEFAULT_MIGRATION_GATE_NAME = "SETTLED-SESSIONS-MIGRATED"

_NAME_RE = re.compile(r"^[0-9]{8}-[0-9]{6}$")
_UNITS = {"": 1, "b": 1, "k": 1 << 10, "kb": 1 << 10, "kib": 1 << 10,
          "m": 1 << 20, "mb": 1 << 20, "mib": 1 << 20,
          "g": 1 << 30, "gb": 1 << 30, "gib": 1 << 30,
          "t": 1 << 40, "tb": 1 << 40, "tib": 1 << 40}


class Config:
    def __init__(self, max_count, max_age_hours, max_total_bytes, warnings):
        self.max_count = max_count
        self.max_age_hours = max_age_hours
        self.max_total_bytes = max_total_bytes
        self.warnings = warnings

    def __repr__(self):
        return ("Config(max_count=%r, max_age_hours=%r, max_total_bytes=%r)"
                % (self.max_count, self.max_age_hours, self.max_total_bytes))


def _valid_name(name):
    return bool(_NAME_RE.match(name)) and name not in (".", "..")


def _parse_int(raw, fallback, name, lo, hi, warnings):
    if raw is None or (isinstance(raw, str) and raw.strip() == ""):
        return fallback
    try:
        value = int(str(raw).strip(), 10)
    except ValueError:
        warnings.append("config-warning: %s=%r is not an integer; "
                        "falling back to %r" % (name, raw, fallback))
        return fallback
    if value < lo or value > hi:
        warnings.append("config-warning: %s=%d out of range [%d,%d]; "
                        "falling back to %r" % (name, value, lo, hi, fallback))
        return fallback
    return value


def _parse_float(raw, fallback, name, lo, hi, warnings):
    if raw is None or (isinstance(raw, str) and raw.strip() == ""):
        return fallback
    try:
        value = float(str(raw).strip())
    except ValueError:
        warnings.append("config-warning: %s=%r is not a number; "
                        "falling back to %r" % (name, raw, fallback))
        return fallback
    if value < lo or value > hi:
        warnings.append("config-warning: %s=%r out of range [%r,%r]; "
                        "falling back to %r" % (name, raw, lo, hi, fallback))
        return fallback
    return value


def _parse_bytes(raw, fallback, name, lo, hi, warnings):
    if raw is None or (isinstance(raw, str) and raw.strip() == ""):
        return fallback
    text = str(raw).strip().lower()
    m = re.match(r"^([0-9]+(?:\.[0-9]+)?)\s*([a-z]*)$", text)
    if not m or m.group(2) not in _UNITS:
        warnings.append("config-warning: %s=%r is not a byte size; "
                        "falling back to %r" % (name, raw, fallback))
        return fallback
    try:
        value = int(float(m.group(1)) * _UNITS[m.group(2)])
    except (ValueError, OverflowError):
        warnings.append("config-warning: %s=%r is not a byte size; "
                        "falling back to %r" % (name, raw, fallback))
        return fallback
    if value < lo or value > hi:
        warnings.append("config-warning: %s=%r out of range [%d,%d]; "
                        "falling back to %r" % (name, raw, lo, hi, fallback))
        return fallback
    return value


def resolve_config(max_count_raw=None, max_age_raw=None, max_bytes_raw=None,
                   env=None):
    env = os.environ if env is None else env
    warnings = []
    max_count = _parse_int(
        max_count_raw if max_count_raw is not None else env.get(ENV_MAX_COUNT),
        DEFAULT_MAX_COUNT, "--max-count", 1, MAX_COUNT_LIMIT, warnings)
    max_age_hours = _parse_float(
        max_age_raw if max_age_raw is not None else env.get(ENV_MAX_AGE),
        DEFAULT_MAX_AGE_HOURS, "--max-age-hours", 0.001,
        MAX_AGE_HOURS_LIMIT, warnings)
    max_total_bytes = _parse_bytes(
        max_bytes_raw if max_bytes_raw is not None else env.get(ENV_MAX_BYTES),
        DEFAULT_MAX_TOTAL_BYTES, "--max-total-bytes", 1,
        MAX_TOTAL_BYTES_LIMIT, warnings)
    return Config(max_count, max_age_hours, max_total_bytes, warnings)


def _dir_bytes(path):
    """Apparent byte size of regular files under path; never follow symlinks."""
    total = 0
    stack = [path]
    while stack:
        cur = stack.pop()
        try:
            with os.scandir(cur) as it:
                for entry in it:
                    try:
                        st = entry.stat(follow_symlinks=False)
                    except OSError:
                        continue
                    if statmod.S_ISLNK(st.st_mode):
                        continue
                    if statmod.S_ISDIR(st.st_mode):
                        stack.append(entry.path)
                    elif statmod.S_ISREG(st.st_mode):
                        total += st.st_size
        except OSError:
            continue
    return total


def _safe_candidate(real_root, path, rec):
    """Re-validate immediately before delete: inside root, real dir, same inode."""
    name = os.path.basename(path)
    if not _valid_name(name):
        return False
    try:
        st = os.lstat(path)
    except OSError:
        return False
    if statmod.S_ISLNK(st.st_mode) or not statmod.S_ISDIR(st.st_mode):
        return False
    if (st.st_dev, st.st_ino) != (rec["dev"], rec["ino"]):
        return False
    real_path = os.path.realpath(path)
    if real_path != os.path.join(real_root, name):
        return False
    try:
        if os.path.commonpath([real_root, real_path]) != real_root:
            return False
    except ValueError:
        return False
    return real_path != real_root


def _check_migration_gate(root, gate_path=None):
    """Fail-closed settled-session migration gate for destructive --apply."""
    path = (gate_path or os.environ.get(ENV_MIGRATION_GATE)
            or os.path.join(root, DEFAULT_MIGRATION_GATE_NAME))
    try:
        st = os.lstat(path)
    except FileNotFoundError:
        return False, "gate-missing", path
    except OSError:
        return False, "gate-unreadable", path
    if statmod.S_ISLNK(st.st_mode):
        return False, "gate-symlink", path
    if not statmod.S_ISREG(st.st_mode):
        return False, "gate-not-regular", path
    try:
        with open(path, "r", encoding="utf-8", errors="replace") as f:
            content = f.read(4096).strip()
    except OSError:
        return False, "gate-unreadable", path
    if not content:
        return False, "gate-empty", path
    return True, "open", path


def _fsync_dir(path):
    try:
        fd = os.open(path, os.O_RDONLY)
    except OSError:
        return
    try:
        os.fsync(fd)
    except OSError:
        pass
    finally:
        os.close(fd)


def _one_line(summary, deleted_paths):
    return ("session-backups-retention mode=%s root=%s gate=%s "
            "gate_reason=%s backups=%d kept=%d "
            "deleted=%d would_delete=%d deleted_by_age=%d "
            "deleted_by_count=%d deleted_by_bytes=%d skipped=%d "
            "deleted_bytes=%d remaining_bytes=%d max_count=%d "
            "max_age_hours=%g max_total_bytes=%d archived=%d "
            "archive_failed=%d archive_blobs_new=%d archive_bytes_new=%d "
            "archive_gc_deleted=%d archive_gc_blobs_deleted=%d "
            "archive_gc_bytes=%d deleted_paths=%s"
            % (summary["mode"], summary["root"], summary["gate"],
               summary["gate_reason"], summary["backups"],
               summary["kept"], summary["deleted"], summary["would_delete"],
               summary["deleted_by_age"], summary["deleted_by_count"],
               summary["deleted_by_bytes"], summary["skipped"],
               summary["deleted_bytes"], summary["remaining_bytes"],
               summary["max_count"], summary["max_age_hours"],
               summary["max_total_bytes"], summary.get("archived", 0),
               summary.get("archive_failed", 0),
               summary.get("archive_blobs_new", 0),
               summary.get("archive_bytes_new", 0),
               summary.get("archive_gc_deleted", 0),
               summary.get("archive_gc_blobs_deleted", 0),
               summary.get("archive_gc_bytes", 0),
               ",".join(deleted_paths) if deleted_paths else "-"))


def _load_archive_module():
    """Load the sibling zstd archive tool (filename has dashes)."""
    path = os.path.join(os.path.dirname(os.path.abspath(__file__)),
                        "session-backups-archive.py")
    spec = importlib.util.spec_from_file_location(
        "bridge_session_backups_archive", path)
    if spec is None or spec.loader is None:
        raise RuntimeError("cannot load %s" % path)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def plan(root, cfg, now=None, gate_path=None):
    """Pure planning pass reused by run() and disk-retention.py.

    Returns gate status, scanned records (including protected/skip reasons),
    and the deterministic oldest-first planned deletion list.
    """
    now = time.time() if now is None else now
    gate_ok, gate_reason, _gate_file = _check_migration_gate(root, gate_path)
    summary = {
        "mode": "dry-run",
        "root": root,
        "gate": "open" if gate_ok else "blocked",
        "gate_reason": gate_reason,
        "backups": 0,
        "kept": 0,
        "deleted": 0,
        "would_delete": 0,
        "deleted_by_age": 0,
        "deleted_by_count": 0,
        "deleted_by_bytes": 0,
        "skipped": 0,
        "deleted_bytes": 0,
        "remaining_bytes": 0,
        "max_count": cfg.max_count,
        "max_age_hours": cfg.max_age_hours,
        "max_total_bytes": cfg.max_total_bytes,
        "archived": 0,
        "archive_failed": 0,
        "archive_blobs_new": 0,
        "archive_bytes_new": 0,
        "archive_gc_deleted": 0,
        "archive_gc_blobs_deleted": 0,
        "archive_gc_bytes": 0,
    }
    real_root = os.path.realpath(root)
    records = []
    try:
        entries = sorted(os.listdir(root))
    except OSError:
        return {"summary": summary, "real_root": real_root,
                "records": [], "planned": [], "live": []}

    for name in entries:
        path = os.path.join(root, name)
        try:
            st = os.lstat(path)
        except OSError:
            summary["skipped"] += 1
            continue
        if not _valid_name(name) or statmod.S_ISLNK(st.st_mode) \
                or not statmod.S_ISDIR(st.st_mode):
            summary["skipped"] += 1
            continue
        records.append({
            "name": name,
            "path": path,
            "mtime": st.st_mtime,
            "mtime_ns": st.st_mtime_ns,
            "size": _dir_bytes(path),
            "dev": st.st_dev,
            "ino": st.st_ino,
            "protected": False,
            "reason": "",
            "age_hours": max(0.0, (now - st.st_mtime) / 3600.0),
        })

    records.sort(key=lambda r: (r["mtime_ns"], r["name"]))
    summary["backups"] = len(records)
    if not records:
        return {"summary": summary, "real_root": real_root,
                "records": records, "planned": [], "live": []}

    newest_path = records[-1]["path"]
    protected = {newest_path}
    latest = os.path.join(root, "latest")
    if os.path.islink(latest):
        latest_real = os.path.realpath(latest)
        for rec in records:
            if os.path.realpath(rec["path"]) == latest_real:
                protected.add(rec["path"])
                break
    for rec in records:
        rec["protected"] = rec["path"] in protected

    reasons = {}
    details = {}
    # 1) age limit (strictly older than max_age_hours).
    for rec in records:
        if rec["path"] in protected:
            continue
        age_hours = rec["age_hours"]
        if age_hours > cfg.max_age_hours:
            reasons[rec["path"]] = "age"
            details[rec["path"]] = "age=%.2fh>%gh" % (
                age_hours, cfg.max_age_hours)

    # 2) count limit: delete oldest non-protected until count fits.
    live = [r for r in records if r["path"] not in reasons]
    while len(live) > cfg.max_count:
        victim = next((r for r in live if r["path"] not in protected), None)
        if victim is None:
            break
        reasons[victim["path"]] = "count"
        details[victim["path"]] = "count>max_count=%d" % cfg.max_count
        live.remove(victim)

    # 3) total byte limit: delete oldest non-protected until under cap.
    total_bytes = sum(r["size"] for r in live)
    while total_bytes > cfg.max_total_bytes:
        victim = next((r for r in live if r["path"] not in protected), None)
        if victim is None:
            break
        reasons[victim["path"]] = "bytes"
        details[victim["path"]] = "bytes>max_total_bytes=%d" % \
            cfg.max_total_bytes
        total_bytes -= victim["size"]
        live.remove(victim)

    planned = []
    for rec in records:
        if rec["path"] in reasons:
            rec["reason"] = details[rec["path"]]
            planned.append(rec)
        elif rec["path"] in protected:
            rec["reason"] = "protected-newest-or-latest"
        else:
            rec["reason"] = "keep-within-count-age-bytes"
    summary["would_delete"] = len(planned)
    return {"summary": summary, "real_root": real_root, "records": records,
            "planned": planned, "live": live}


def run(root, cfg, apply=False, out=print, now=None, gate_path=None,
        archive_root=None, archive_level=None, archive_gc=False,
        archive_cfg=None):
    now = time.time() if now is None else now
    archive_mod = None
    if archive_root:
        archive_mod = _load_archive_module()
    p = plan(root, cfg, now=now, gate_path=gate_path)
    summary = p["summary"]
    summary["mode"] = "apply" if apply else "dry-run"
    real_root = p["real_root"]
    records = p["records"]
    planned = p["planned"]
    live = p["live"]
    if not records:
        out(_one_line(summary, []))
        return summary
    deleted_paths = []
    deleted_set = set()
    if apply and summary["gate"] != "open":
        summary["kept"] = len(records)
        summary["remaining_bytes"] = sum(r["size"] for r in records)
        out(_one_line(summary, []))
        return summary
    for rec in planned:
        reason = rec["reason"].split("=", 1)[0].split(">", 1)[0]
        if reason not in ("age", "count", "bytes"):
            # details reason text is age=.../count>.../bytes>...; normalize
            reason = rec["reason"]
        if not apply:
            summary["deleted_by_" + reason] += 1
            deleted_paths.append(rec["path"])
            deleted_set.add(rec["path"])
            continue
        if not _safe_candidate(real_root, rec["path"], rec):
            summary["skipped"] += 1
            continue
        if archive_mod is not None:
            # Fail closed: never delete a snapshot that was not archived.
            try:
                asum = archive_mod.archive_snapshot(
                    rec["path"], archive_root, level=archive_level)
            except Exception:
                summary["archive_failed"] += 1
                summary["skipped"] += 1
                continue
            summary["archived"] += 1
            summary["archive_blobs_new"] += int(asum.get("blobs_new", 0))
            summary["archive_bytes_new"] += int(
                asum.get("blob_bytes_new", 0))
        try:
            shutil.rmtree(rec["path"])
            _fsync_dir(real_root)
        except OSError:
            summary["skipped"] += 1
            continue
        summary["deleted_by_" + reason] += 1
        summary["deleted"] += 1
        summary["deleted_bytes"] += rec["size"]
        deleted_paths.append(rec["path"])
        deleted_set.add(rec["path"])

    if not apply:
        summary["kept"] = len(live)
        summary["remaining_bytes"] = sum(r["size"] for r in live)
        # deleted_by_* describes planned reasons in dry-run too.
    else:
        remaining = [r for r in records if r["path"] not in deleted_set]
        summary["kept"] = len(remaining)
        summary["remaining_bytes"] = sum(r["size"] for r in remaining)
        if archive_mod is not None and archive_gc:
            try:
                gsum = archive_mod.gc(archive_root, apply=True,
                                      out=lambda _line: None,
                                      **(archive_cfg or {}))
                summary["archive_gc_deleted"] = int(
                    gsum.get("deleted", 0))
                summary["archive_gc_blobs_deleted"] = int(
                    gsum.get("blobs_deleted", 0))
                summary["archive_gc_bytes"] = int(
                    gsum.get("blob_bytes_deleted", 0))
            except Exception:
                summary["archive_gc_failed"] = 1
    out(_one_line(summary, deleted_paths))
    return summary

def main(argv=None, out=print):
    parser = argparse.ArgumentParser(
        description="Trim timestamped session-backup snapshots by count, age "
                    "and total bytes. Dry-run unless --apply.")
    parser.add_argument(
        "--root",
        default=(os.environ.get(ENV_ROOT)
                 or os.environ.get("COLAB_LAB_SESSION_BACKUP_ROOT")
                 or os.path.expanduser(
                     "~/.local/state/colab-lab/session-backups")),
        help="backup root containing YYYYMMDD-HHMMSS directories")
    parser.add_argument("--max-count", default=None)
    parser.add_argument("--max-age-hours", default=None)
    parser.add_argument("--max-total-bytes", default=None)
    parser.add_argument(
        "--migration-gate", default=None,
        help="marker file confirming settled sessions were migrated; "
             "default <root>/%s (env %s)"
             % (DEFAULT_MIGRATION_GATE_NAME, ENV_MIGRATION_GATE))
    parser.add_argument("--apply", action="store_true",
                        help="actually delete snapshots (default dry-run; "
                             "requires open migration gate)")
    parser.add_argument(
        "--archive-root", default=os.environ.get(
            "BRIDGE_SESSION_BACKUPS_ARCHIVE_ROOT"),
        help="incremental zstd archive root; when set, --apply archives "
             "each snapshot before deleting it and keeps it on archive "
             "failure (env BRIDGE_SESSION_BACKUPS_ARCHIVE_ROOT)")
    parser.add_argument("--archive-level", default=None,
                        help="zstd level 1-19 for archived snapshots")
    parser.add_argument("--archive-gc", action="store_true",
                        help="after apply, expire archived snapshots by "
                             "archive retention (count/age/bytes)")
    parser.add_argument("--archive-max-count", default=None)
    parser.add_argument("--archive-max-age-hours", default=None)
    parser.add_argument("--archive-max-total-bytes", default=None)
    args = parser.parse_args(argv)

    cfg = resolve_config(args.max_count, args.max_age_hours,
                         args.max_total_bytes)
    for warning in cfg.warnings:
        print(warning, file=sys.stderr)

    root = args.root
    if root == "/" or os.path.islink(root) or not os.path.isdir(root):
        print("refusing bad --root: %r (must be an existing directory, "
              "not / or a symlink)" % root, file=sys.stderr)
        return 2
    archive_cfg = {}
    if args.archive_max_count is not None:
        archive_cfg["max_count"] = int(args.archive_max_count)
    if args.archive_max_age_hours is not None:
        archive_cfg["max_age_hours"] = float(args.archive_max_age_hours)
    if args.archive_max_total_bytes is not None:
        archive_cfg["max_total_bytes"] = int(args.archive_max_total_bytes)
    summary = run(root, cfg, apply=args.apply, out=out,
                  gate_path=args.migration_gate,
                  archive_root=args.archive_root,
                  archive_level=args.archive_level,
                  archive_gc=args.archive_gc, archive_cfg=archive_cfg)
    if args.apply and summary.get("gate") != "open":
        print("refusing --apply: settled-session migration gate closed (%s); "
              "no snapshots deleted. After confirming settled sessions are "
              "migrated/archived elsewhere, write a non-empty marker at the "
              "gate path and rerun." % summary.get("gate_reason"),
              file=sys.stderr)
        return 3
    return 0


if __name__ == "__main__":
    sys.exit(main())
