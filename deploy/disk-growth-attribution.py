#!/usr/bin/python3
"""Read-only disk growth attribution and watermark criteria.

This tool answers one question only: *which known data class grew* between two
observations, and does the current free space plus that growth rate require an
alert?  It never deletes, compresses, prunes, truncates, restarts or writes
inside an audited root.

Inputs:
  * ``deploy/disk-retention-policy.json`` is the single source of truth for the
    class roots (transcripts, lane-inbox, backups, session-git, bridge.db).
  * A previous snapshot written by this tool (``--write-snapshot``) is the
    baseline.  Snapshot files are operator-chosen and are refused inside an
    audited root.
  * Docker image inventory/classification is reused from
    ``deploy/disk_memory_audit.py`` (no second classifier).

Missing or unreadable sources are ``UNKNOWN``, never a silent zero.  A class
that is new or disappeared between snapshots has an ``UNKNOWN`` delta; it is
not counted as growth from an assumed zero.

Exit codes: 0 report only, 2 bad args/snapshot, 3 ``--fail-on-alert`` with a
critical watermark, 2 ``--fail-on-alert`` with a warn/projection alert.
"""
import argparse
import datetime
import importlib.util
import json
import os
import stat
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
GIB = 1 << 30
MIB = 1 << 20
UNKNOWN = "UNKNOWN"
STATUS_OK = "ok"
STATUS_PARTIAL = "partial"
SNAPSHOT_SCHEMA = "disk-growth-attribution-snapshot/v1"
REPORT_SCHEMA = "disk-growth-attribution/v1"
DEFAULT_POLICY = os.path.join(HERE, "disk-retention-policy.json")
DEFAULT_DISK_WARN_GIB = 12.0
DEFAULT_DISK_CRITICAL_GIB = 8.0
DEFAULT_PROJECTION_HOURS = 24.0
DEFAULT_GROWTH_WARN_GIB_PER_HOUR = 0.5
DEFAULT_MIN_WINDOW_SECONDS = 60

# name, category, policy path.  bridge.db-wal/shm are derived from bridge_db.
DEFAULT_CLASS_MAP = (
    ("transcripts-acp", "transcripts", ("transcripts", "acp_root")),
    ("transcripts-pi", "transcripts", ("transcripts", "pi_root")),
    ("archive-index", "transcripts", ("transcripts", "index_path")),
    ("lane-inbox", "inbox", ("lane_inbox", "root")),
    ("session-backups", "backups", ("session_backups", "root")),
    ("session-git", "session-git", ("session_git", "root")),
    ("bridge-db", "database", ("bridge_db", "path")),
)


def _load_audit_module():
    path = os.path.join(HERE, "disk_memory_audit.py")
    spec = importlib.util.spec_from_file_location(
        "bridge_disk_memory_audit", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


AUDIT = _load_audit_module()


# ---------------------------------------------------------------------------
# small helpers

def _iso_now():
    return datetime.datetime.now(datetime.timezone.utc).strftime(
        "%Y-%m-%dT%H:%M:%SZ")


def _round_gib(value):
    if not isinstance(value, (int, float)) or isinstance(value, bool):
        return UNKNOWN
    return round(value / GIB, 3)


def _round_mib(value):
    if not isinstance(value, (int, float)) or isinstance(value, bool):
        return UNKNOWN
    return round(value / MIB, 1)


def _int_or_none(value):
    if isinstance(value, int) and not isinstance(value, bool):
        return value
    return None


def _number_or_none(value):
    if isinstance(value, (int, float)) and not isinstance(value, bool):
        return value
    return None


def _delta(base, current):
    base_n = _int_or_none(base)
    current_n = _int_or_none(current)
    if base_n is None or current_n is None:
        return UNKNOWN
    return current_n - base_n


def _parse_timestamp(text):
    if not text:
        return None
    value = str(text).strip()
    if value.endswith("Z"):
        value = value[:-1] + "+00:00"
    try:
        parsed = datetime.datetime.fromisoformat(value)
    except ValueError:
        return None
    if parsed.tzinfo is None:
        parsed = parsed.replace(tzinfo=datetime.timezone.utc)
    return parsed.astimezone(datetime.timezone.utc)


def _level_for_gib(free_gib, warn_gib, critical_gib):
    if free_gib is None or free_gib == UNKNOWN:
        return UNKNOWN
    if free_gib <= critical_gib:
        return "critical"
    if free_gib <= warn_gib:
        return "warn"
    return "ok"


def _expand(path):
    return os.path.abspath(os.path.expanduser(str(path)))


def category_for_name(name):
    name = str(name or "")
    if name.startswith(("transcripts", "archive")):
        return "transcripts"
    if "inbox" in name:
        return "inbox"
    if name.startswith(("image", "docker")):
        return "images"
    if name.startswith("session-backups"):
        return "backups"
    if name.startswith("session-git"):
        return "session-git"
    if name.startswith("bridge-db"):
        return "database"
    if name.startswith("tmp"):
        return "tmp"
    if name.startswith("provider"):
        return "provider-status"
    return "other"


# ---------------------------------------------------------------------------
# policy / classes

def load_policy(path):
    with open(path, "r", encoding="utf-8") as fh:
        doc = json.load(fh)
    if not isinstance(doc, dict):
        raise ValueError("policy is not a JSON object: %s" % path)
    return doc


def _policy_value(policy, keys):
    node = policy
    for key in keys:
        if not isinstance(node, dict) or key not in node:
            return None
        node = node[key]
    if isinstance(node, str) and node:
        return node
    return None


def policy_watermarks(policy):
    """Return (warn_gib, critical_gib) from policy watermark, if present."""
    watermark = (policy or {}).get("watermark")
    if not isinstance(watermark, dict):
        return None, None
    return (_number_or_none(watermark.get("low_below_gib")),
            _number_or_none(watermark.get("critical_below_gib")))


def parse_class_arg(text):
    if "=" not in str(text):
        raise ValueError("class must be NAME=PATH: %r" % text)
    name, path = str(text).split("=", 1)
    name = name.strip()
    path = path.strip()
    if not name or not path:
        raise ValueError("class must be NAME=PATH: %r" % text)
    if any(ch in name for ch in " \t/\\"):
        raise ValueError("invalid class name: %r" % name)
    return name, path


def class_specs(policy, overrides=None):
    specs = {}
    for name, category, keys in DEFAULT_CLASS_MAP:
        path = _policy_value(policy or {}, keys)
        if path:
            specs[name] = {
                "path": _expand(path),
                "category": category,
                "source": "policy",
            }
    db_path = specs.get("bridge-db", {}).get("path")
    if db_path:
        for suffix, name in (("-wal", "bridge-db-wal"),
                             ("-shm", "bridge-db-shm")):
            specs[name] = {
                "path": db_path + suffix,
                "category": "database",
                "source": "policy-derived",
            }
    for text in overrides or []:
        name, path = parse_class_arg(text)
        expanded = _expand(path)
        if name in specs:
            specs[name] = {
                "path": expanded,
                "category": specs[name]["category"],
                "source": "cli-override",
            }
        else:
            specs[name] = {
                "path": expanded,
                "category": category_for_name(name),
                "source": "cli",
            }
    return specs


# ---------------------------------------------------------------------------
# measurement (read-only; symlinks are never followed)

def measure_class(path, top_children=5):
    result = {
        "path": str(path or ""),
        "status": UNKNOWN,
        "error": "",
        "bytes": UNKNOWN,
        "gib": UNKNOWN,
        "file_count": UNKNOWN,
        "errors": 0,
        "children": [],
    }
    if not path:
        result["error"] = "empty path"
        return result
    try:
        st = os.lstat(path)
    except OSError as exc:
        result["error"] = str(exc)
        return result
    if stat.S_ISLNK(st.st_mode):
        result.update({
            "status": STATUS_OK,
            "error": "symlink not followed",
            "bytes": 0,
            "gib": 0.0,
            "file_count": 0,
        })
        return result
    if stat.S_ISREG(st.st_mode):
        result.update({
            "status": STATUS_OK,
            "bytes": st.st_size,
            "gib": _round_gib(st.st_size),
            "file_count": 1,
        })
        return result
    if not stat.S_ISDIR(st.st_mode):
        result["error"] = "not a regular file or directory"
        return result

    total = 0
    files = 0
    errors = 0
    children = []
    try:
        with os.scandir(path) as it:
            for entry in it:
                try:
                    entry_stat = entry.stat(follow_symlinks=False)
                except OSError:
                    errors += 1
                    continue
                if entry.is_symlink():
                    size, count, child_errors = 0, 0, 0
                elif entry.is_dir(follow_symlinks=False):
                    size, count, child_errors = AUDIT._measure_tree(entry.path)
                elif entry.is_file(follow_symlinks=False):
                    size, count, child_errors = entry_stat.st_size, 1, 0
                else:
                    size, count, child_errors = 0, 0, 0
                errors += child_errors
                total += size
                files += count
                children.append({
                    "name": entry.name,
                    "path": entry.path,
                    "bytes": size,
                    "gib": _round_gib(size),
                    "file_count": count,
                    "errors": child_errors,
                })
    except OSError as exc:
        result["error"] = str(exc)
        return result

    children.sort(key=lambda row: row["bytes"], reverse=True)
    result.update({
        "status": STATUS_PARTIAL if errors else STATUS_OK,
        "bytes": total,
        "gib": _round_gib(total),
        "file_count": files,
        "errors": errors,
        "children": children[:max(0, int(top_children))],
    })
    if errors:
        result["error"] = "%d unreadable entries" % errors
    return result


def probe_disk(path="/", warn_gib=DEFAULT_DISK_WARN_GIB,
               critical_gib=DEFAULT_DISK_CRITICAL_GIB,
               free_bytes_override=None, used_bytes_override=None):
    result = {
        "path": str(path),
        "status": UNKNOWN,
        "error": "",
        "total_bytes": UNKNOWN,
        "used_bytes": UNKNOWN,
        "free_bytes": UNKNOWN,
        "total_gib": UNKNOWN,
        "used_gib": UNKNOWN,
        "free_gib": UNKNOWN,
        "warn_gib": warn_gib,
        "critical_gib": critical_gib,
        "level": UNKNOWN,
        "free_source": "statvfs",
    }
    try:
        st = os.statvfs(path)
        total = st.f_blocks * st.f_frsize
        used = (st.f_blocks - st.f_bfree) * st.f_frsize
        free = st.f_bavail * st.f_frsize
        result.update({
            "status": STATUS_OK,
            "total_bytes": total,
            "used_bytes": used,
            "free_bytes": free,
            "total_gib": _round_gib(total),
            "used_gib": _round_gib(used),
            "free_gib": _round_gib(free),
        })
    except OSError as exc:
        result["error"] = str(exc)

    if free_bytes_override is not None:
        free = int(free_bytes_override)
        result.update({
            "status": STATUS_OK if result["status"] == STATUS_OK else STATUS_PARTIAL,
            "free_bytes": free,
            "free_gib": _round_gib(free),
            "free_source": "injected-bytes",
        })
    if used_bytes_override is not None:
        used = int(used_bytes_override)
        result.update({
            "status": STATUS_OK if result["status"] == STATUS_OK else STATUS_PARTIAL,
            "used_bytes": used,
            "used_gib": _round_gib(used),
        })
    free_bytes = _int_or_none(result.get("free_bytes"))
    result["level"] = _level_for_gib(
        None if free_bytes is None else free_bytes / GIB,
        warn_gib, critical_gib)
    return result


def snapshot_images(docker_ps_fixture=None, docker_images_fixture=None,
                    docker_bin="docker"):
    return AUDIT.audit_images(
        docker_ps_fixture=docker_ps_fixture,
        docker_images_fixture=docker_images_fixture,
        docker_bin=docker_bin)


def build_snapshot(specs, disk_path="/", warn_gib=DEFAULT_DISK_WARN_GIB,
                   critical_gib=DEFAULT_DISK_CRITICAL_GIB, top_children=5,
                   images=None, generated_at=None, free_bytes_override=None,
                   used_bytes_override=None):
    classes = {}
    for name in sorted(specs):
        spec = specs[name]
        row = measure_class(spec["path"], top_children=top_children)
        row["category"] = spec.get("category") or category_for_name(name)
        row["source"] = spec.get("source", "")
        classes[name] = row
    doc = {
        "schema": SNAPSHOT_SCHEMA,
        "generated_at": generated_at or _iso_now(),
        "host": os.uname().nodename,
        "read_only": True,
        "disk": probe_disk(
            disk_path, warn_gib=warn_gib, critical_gib=critical_gib,
            free_bytes_override=free_bytes_override,
            used_bytes_override=used_bytes_override),
        "classes": classes,
    }
    if images is not None:
        doc["images"] = images
    return doc


# ---------------------------------------------------------------------------
# image / regenerable views

def _image_summary(images):
    if not isinstance(images, dict):
        return {
            "status": UNKNOWN,
            "by_classification": [],
            "total_known_bytes": UNKNOWN,
            "unknown_size_rows": UNKNOWN,
        }
    rows = images.get("images")
    if not isinstance(rows, list):
        return {
            "status": images.get("status", UNKNOWN),
            "by_classification": [],
            "total_known_bytes": UNKNOWN,
            "unknown_size_rows": UNKNOWN,
        }
    by_class = {}
    total = 0
    unknown_rows = 0
    for row in rows:
        cls = str(row.get("classification") or "unknown")
        size = _int_or_none(row.get("size_bytes"))
        item = by_class.setdefault(cls, {"classification": cls,
                                         "count": 0, "bytes": 0})
        item["count"] += 1
        if size is None:
            unknown_rows += 1
            item["bytes"] = UNKNOWN
        elif item["bytes"] != UNKNOWN:
            item["bytes"] += size
            total += size
    status = images.get("status", UNKNOWN)
    return {
        "status": status,
        "by_classification": [
            by_class[key] for key in sorted(by_class)
        ],
        "total_known_bytes": (total if status != UNKNOWN or rows
                              else UNKNOWN),
        "unknown_size_rows": unknown_rows,
    }


def _retention_tool(name, path):
    if name.startswith("transcripts-acp"):
        return "python3 deploy/transcript-retention.py"
    if name.startswith("transcripts-pi"):
        return "python3 deploy/session-archive-retention.py --pi-root %s" % path
    if name.startswith("lane-inbox"):
        return "python3 deploy/disk-retention.py"
    if name.startswith("session-backups"):
        return "python3 deploy/session-backups-retention.py --root %s" % path
    if name.startswith("session-git"):
        return "python3 deploy/disk-retention.py"
    if name.startswith("bridge-db"):
        return "python3 deploy/disk-retention.py"
    return ""


def build_followups(images, growth_classes):
    regenerable = []
    review = []
    if isinstance(images, dict) and images.get("status") in (
            STATUS_OK, STATUS_PARTIAL):
        for row in images.get("images", []):
            if row.get("classification") != "regenerable":
                continue
            target = row.get("id") or "%s:%s" % (
                row.get("repository"), row.get("tag"))
            regenerable.append({
                "kind": "image_reclaim_candidate",
                "target": target,
                "risk": "low",
                "action": "manual_review_only",
                "executed": False,
                "estimated_reclaim_bytes": row.get("size_bytes", UNKNOWN),
                "suggested_command": "docker image rm %s" % target,
                "reason": row.get("reason", ""),
            })
    for row in growth_classes:
        delta = row.get("delta_bytes")
        if not isinstance(delta, int) or delta <= 0:
            continue
        name = row["name"]
        path = row.get("path") or ""
        if name.startswith("tmp"):
            regenerable.append({
                "kind": "tmp_artifact_review_candidate",
                "target": path,
                "risk": "low",
                "action": "manual_review_only",
                "executed": False,
                "estimated_reclaim_bytes": delta,
                "suggested_command": (
                    "python3 deploy/tmp-build-artifact-retention.py --root %s"
                    % path),
                "reason": "temporary/build class grew; dry-run first",
            })
            continue
        command = _retention_tool(name, path)
        if command:
            review.append({
                "kind": "retention_review_candidate",
                "target": path,
                "risk": "review",
                "action": "manual_review_only",
                "executed": False,
                "growth_bytes": delta,
                "suggested_command": command,
                "reason": ("class grew %d bytes; use the existing retention "
                           "dry-run, never manual rm" % delta),
            })
    return regenerable, review


# ---------------------------------------------------------------------------
# watermark criteria

def evaluate_watermark(disk, growth_bytes_per_hour, window_seconds,
                      warn_gib=DEFAULT_DISK_WARN_GIB,
                      critical_gib=DEFAULT_DISK_CRITICAL_GIB,
                      projection_hours=DEFAULT_PROJECTION_HOURS,
                      growth_warn_gib_per_hour=DEFAULT_GROWTH_WARN_GIB_PER_HOUR,
                      min_window_seconds=DEFAULT_MIN_WINDOW_SECONDS,
                      growth_basis="UNKNOWN"):
    free = _int_or_none((disk or {}).get("free_bytes"))
    free_gib = None if free is None else free / GIB
    level = _level_for_gib(free_gib, warn_gib, critical_gib)
    rate = _number_or_none(growth_bytes_per_hour)
    reliable = (
        rate is not None and rate >= 0
        and isinstance(window_seconds, int)
        and window_seconds >= min_window_seconds
    )
    rate_gib = UNKNOWN if not reliable else round(rate / GIB, 3)
    projected_critical = UNKNOWN
    projected_exhaustion = UNKNOWN
    reasons = []
    if level == "critical":
        reasons.append("free<=%gGiB" % critical_gib)
    elif level == "warn":
        reasons.append("free<=%gGiB" % warn_gib)
    if reliable and rate > 0 and free is not None:
        projected_critical = round(
            max(0.0, (free - critical_gib * GIB) / rate), 2)
        projected_exhaustion = round(max(0.0, free / rate), 2)
        if projected_critical <= projection_hours:
            reasons.append(
                "projected-to-critical-within-%gh" % projection_hours)
        if rate_gib != UNKNOWN and rate_gib >= growth_warn_gib_per_hour:
            reasons.append("growth>=%gGiB/h" % growth_warn_gib_per_hour)
    return {
        "level": level,
        "free_bytes": free if free is not None else UNKNOWN,
        "free_gib": _round_gib(free),
        "warn_gib": warn_gib,
        "critical_gib": critical_gib,
        "growth_bytes_per_hour": (
            rate if reliable else UNKNOWN),
        "growth_gib_per_hour": rate_gib,
        "growth_basis": growth_basis if reliable else UNKNOWN,
        "projection_hours": projection_hours,
        "growth_warn_gib_per_hour": growth_warn_gib_per_hour,
        "min_window_seconds": min_window_seconds,
        "projected_hours_to_critical": projected_critical,
        "projected_hours_to_exhaustion": projected_exhaustion,
        "alert_required": bool(reasons),
        "reasons": reasons or ["none"],
    }


# ---------------------------------------------------------------------------
# comparison

def compare_snapshots(baseline, current,
                      warn_gib=DEFAULT_DISK_WARN_GIB,
                      critical_gib=DEFAULT_DISK_CRITICAL_GIB,
                      projection_hours=DEFAULT_PROJECTION_HOURS,
                      growth_warn_gib_per_hour=DEFAULT_GROWTH_WARN_GIB_PER_HOUR,
                      min_window_seconds=DEFAULT_MIN_WINDOW_SECONDS):
    baseline = baseline if isinstance(baseline, dict) else {}
    current = current if isinstance(current, dict) else {}
    base_ts = _parse_timestamp(baseline.get("generated_at"))
    cur_ts = _parse_timestamp(current.get("generated_at"))
    window_seconds = UNKNOWN
    if base_ts is not None and cur_ts is not None and cur_ts >= base_ts:
        window_seconds = int((cur_ts - base_ts).total_seconds())

    b_disk = baseline.get("disk") or {}
    c_disk = current.get("disk") or {}
    free_delta = _delta(b_disk.get("free_bytes"), c_disk.get("free_bytes"))
    used_delta = _delta(b_disk.get("used_bytes"), c_disk.get("used_bytes"))

    b_classes = baseline.get("classes") or {}
    c_classes = current.get("classes") or {}
    classes = []
    categories = {}
    unknown_details = []
    known_deltas = []
    for name in sorted(set(b_classes) | set(c_classes)):
        before = b_classes.get(name)
        after = c_classes.get(name)
        before_bytes = _int_or_none((before or {}).get("bytes"))
        after_bytes = _int_or_none((after or {}).get("bytes"))
        if before is None:
            status = "new"
        elif after is None:
            status = "removed"
        elif before_bytes is None or after_bytes is None:
            status = "unknown"
        else:
            status = "ok"
        delta = (after_bytes - before_bytes
                 if before_bytes is not None and after_bytes is not None
                 else UNKNOWN)
        category = ((after or before or {}).get("category")
                    or category_for_name(name))
        children = []
        b_children = {
            row.get("name"): row for row in (before or {}).get("children", [])
            if isinstance(row, dict)
        }
        c_children = {
            row.get("name"): row for row in (after or {}).get("children", [])
            if isinstance(row, dict)
        }
        for child_name in sorted(set(b_children) | set(c_children)):
            child_delta = _delta(
                (b_children.get(child_name) or {}).get("bytes"),
                (c_children.get(child_name) or {}).get("bytes"))
            children.append({
                "name": child_name,
                "delta_bytes": child_delta,
                "delta_gib": _round_gib(child_delta),
            })
        classes.append({
            "name": name,
            "category": category,
            "path": (after or before or {}).get("path", ""),
            "status": status,
            "baseline_bytes": (before_bytes if before_bytes is not None
                               else UNKNOWN),
            "current_bytes": (after_bytes if after_bytes is not None
                              else UNKNOWN),
            "delta_bytes": delta,
            "delta_gib": _round_gib(delta),
            "children": children,
        })
        if isinstance(delta, int):
            known_deltas.append(delta)
            item = categories.setdefault(category, {
                "category": category,
                "delta_bytes": 0,
                "classes": [],
            })
            item["delta_bytes"] += delta
            item["classes"].append(name)
        else:
            unknown_details.append("class %s: %s" % (name, status))

    category_rows = sorted(categories.values(),
                           key=lambda row: row["delta_bytes"], reverse=True)
    positive = [value for value in known_deltas if value > 0]
    total_positive = sum(positive) if known_deltas else UNKNOWN
    attributed = sum(known_deltas) if known_deltas else UNKNOWN
    for row in category_rows:
        row["delta_gib"] = _round_gib(row["delta_bytes"])
        if isinstance(total_positive, int) and total_positive > 0:
            row["share_of_positive_growth"] = round(
                max(0, row["delta_bytes"]) / total_positive, 3)
        else:
            row["share_of_positive_growth"] = UNKNOWN
    unattributed = (used_delta - attributed
                    if isinstance(used_delta, int)
                    and isinstance(attributed, int) else UNKNOWN)

    image_growth = {
        "baseline": _image_summary(baseline.get("images")),
        "current": _image_summary(current.get("images")),
        "by_classification": [],
    }
    b_img = {
        row["classification"]: row
        for row in image_growth["baseline"]["by_classification"]
    }
    c_img = {
        row["classification"]: row
        for row in image_growth["current"]["by_classification"]
    }
    for cls in sorted(set(b_img) | set(c_img)):
        image_growth["by_classification"].append({
            "classification": cls,
            "baseline_bytes": b_img.get(cls, {}).get("bytes", UNKNOWN),
            "current_bytes": c_img.get(cls, {}).get("bytes", UNKNOWN),
            "delta_bytes": _delta(
                b_img.get(cls, {}).get("bytes"),
                c_img.get(cls, {}).get("bytes")),
        })

    growth_basis = UNKNOWN
    rate = UNKNOWN
    if (isinstance(window_seconds, int)
            and window_seconds >= min_window_seconds):
        if isinstance(used_delta, int):
            growth_basis = "disk-used"
            rate = max(0, used_delta) / (window_seconds / 3600.0)
        elif isinstance(attributed, int):
            growth_basis = "attributed-classes"
            rate = max(0, attributed) / (window_seconds / 3600.0)
    watermark = evaluate_watermark(
        c_disk, rate, window_seconds, warn_gib=warn_gib,
        critical_gib=critical_gib, projection_hours=projection_hours,
        growth_warn_gib_per_hour=growth_warn_gib_per_hour,
        min_window_seconds=min_window_seconds, growth_basis=growth_basis)

    regenerable, review = build_followups(current.get("images"), classes)

    statuses = [c_disk.get("status", UNKNOWN)]
    statuses.extend(row["status"] for row in classes)
    if any(status == UNKNOWN for status in statuses):
        status = STATUS_PARTIAL
    elif any(status == STATUS_PARTIAL for status in statuses):
        status = STATUS_PARTIAL
    else:
        status = STATUS_OK
    if not unknown_details and window_seconds == UNKNOWN:
        unknown_details.append("window: baseline/current timestamp unavailable "
                               "or not increasing")
    return {
        "schema": REPORT_SCHEMA,
        "generated_at": current.get("generated_at") or _iso_now(),
        "read_only": True,
        "baseline_generated_at": baseline.get("generated_at", UNKNOWN),
        "current_generated_at": current.get("generated_at", UNKNOWN),
        "window_seconds": window_seconds,
        "status": status,
        "disk": {
            "baseline": b_disk,
            "current": c_disk,
            "free_delta_bytes": free_delta,
            "free_delta_gib": _round_gib(free_delta),
            "used_delta_bytes": used_delta,
            "used_delta_gib": _round_gib(used_delta),
        },
        "growth": {
            "total_positive_bytes": total_positive,
            "total_positive_gib": _round_gib(total_positive),
            "attributed_bytes": attributed,
            "attributed_gib": _round_gib(attributed),
            "unattributed_bytes": unattributed,
            "unattributed_gib": _round_gib(unattributed),
            "categories": category_rows,
            "classes": classes,
            "images": image_growth,
        },
        "regenerable": regenerable,
        "retention_review": review,
        "watermark": watermark,
        "unknowns": [UNKNOWN] if unknown_details else [],
        "unknown_details": unknown_details,
    }


def current_report(snapshot, warn_gib=DEFAULT_DISK_WARN_GIB,
                   critical_gib=DEFAULT_DISK_CRITICAL_GIB,
                   projection_hours=DEFAULT_PROJECTION_HOURS,
                   growth_warn_gib_per_hour=DEFAULT_GROWTH_WARN_GIB_PER_HOUR,
                   min_window_seconds=DEFAULT_MIN_WINDOW_SECONDS):
    disk = (snapshot or {}).get("disk") or {}
    watermark = evaluate_watermark(
        disk, UNKNOWN, UNKNOWN, warn_gib=warn_gib, critical_gib=critical_gib,
        projection_hours=projection_hours,
        growth_warn_gib_per_hour=growth_warn_gib_per_hour,
        min_window_seconds=min_window_seconds)
    classes = (snapshot or {}).get("classes") or {}
    unknown_details = [
        "class %s: %s" % (name, row.get("error") or row.get("status"))
        for name, row in sorted(classes.items())
        if row.get("status") == UNKNOWN
    ]
    regenerable, review = build_followups(
        (snapshot or {}).get("images"), [])
    if disk.get("status") == UNKNOWN:
        unknown_details.append(
            "disk: " + (disk.get("error") or "unavailable"))
    return {
        "schema": REPORT_SCHEMA,
        "generated_at": (snapshot or {}).get("generated_at", _iso_now()),
        "read_only": True,
        "baseline_generated_at": UNKNOWN,
        "current_generated_at": (snapshot or {}).get(
            "generated_at", UNKNOWN),
        "window_seconds": UNKNOWN,
        "status": STATUS_PARTIAL if unknown_details else STATUS_OK,
        "disk": {"baseline": {}, "current": disk,
                 "free_delta_bytes": UNKNOWN, "free_delta_gib": UNKNOWN,
                 "used_delta_bytes": UNKNOWN, "used_delta_gib": UNKNOWN},
        "growth": {
            "status": "no-baseline",
            "total_positive_bytes": UNKNOWN,
            "attributed_bytes": UNKNOWN,
            "unattributed_bytes": UNKNOWN,
            "categories": [],
            "classes": [],
            "images": _image_summary((snapshot or {}).get("images")),
        },
        "regenerable": regenerable,
        "retention_review": review,
        "watermark": watermark,
        "unknowns": [UNKNOWN] if unknown_details else [],
        "unknown_details": unknown_details,
    }


# ---------------------------------------------------------------------------
# output / files

def _format_text(report):
    lines = []
    disk = report.get("disk") or {}
    current_disk = disk.get("current") or {}
    lines.append(
        "growth schema=%s read_only=true status=%s window_s=%s" % (
            report.get("schema"), report.get("status"),
            report.get("window_seconds", UNKNOWN)))
    lines.append(
        "disk free_gib=%s delta_free_gib=%s used_delta_gib=%s level=%s" % (
            current_disk.get("free_gib", UNKNOWN),
            disk.get("free_delta_gib", UNKNOWN),
            disk.get("used_delta_gib", UNKNOWN),
            (report.get("watermark") or {}).get("level", UNKNOWN)))
    growth = report.get("growth") or {}
    if growth.get("status", "status-unknown") != "no-baseline":
        for row in growth.get("categories", []):
            lines.append(
                "category name=%s delta_gib=%s share=%s" % (
                    row["category"], row["delta_gib"],
                    row["share_of_positive_growth"]))
        for row in growth.get("classes", []):
            lines.append(
                "class name=%s category=%s status=%s delta_gib=%s "
                "baseline_gib=%s current_gib=%s" % (
                    row["name"], row["category"], row["status"],
                    row["delta_gib"], _round_gib(row["baseline_bytes"]),
                    _round_gib(row["current_bytes"])))
    for item in report.get("regenerable", []):
        lines.append(
            "regenerable kind=%s target=%s risk=%s executed=false" % (
                item["kind"], item["target"], item["risk"]))
    for item in report.get("retention_review", []):
        lines.append(
            "retention-review target=%s command=%s executed=false" % (
                item["target"], item["suggested_command"]))
    watermark = report.get("watermark") or {}
    lines.append(
        "watermark level=%s alert_required=%s growth_gib_per_hour=%s "
        "growth_basis=%s projected_hours_to_critical=%s "
        "projected_hours_to_exhaustion=%s reasons=%s" % (
            watermark.get("level", UNKNOWN),
            watermark.get("alert_required", UNKNOWN),
            watermark.get("growth_gib_per_hour", UNKNOWN),
            watermark.get("growth_basis", UNKNOWN),
            watermark.get("projected_hours_to_critical", UNKNOWN),
            watermark.get("projected_hours_to_exhaustion", UNKNOWN),
            ",".join(watermark.get("reasons") or [])))
    if report.get("unknowns"):
        lines.append("unknowns UNKNOWN details=%s" % "; ".join(
            report.get("unknown_details") or []))
    return lines


def _write_json(path, doc):
    parent = os.path.dirname(os.path.abspath(path))
    if parent:
        os.makedirs(parent, exist_ok=True)
    tmp = path + ".tmp.%d" % os.getpid()
    with open(tmp, "w", encoding="utf-8") as fh:
        json.dump(doc, fh, ensure_ascii=False, sort_keys=True, indent=2)
        fh.write("\n")
        fh.flush()
        os.fsync(fh.fileno())
    os.replace(tmp, path)


def _is_under_any(path, roots):
    normalized = os.path.abspath(os.path.expanduser(str(path)))
    for root in roots:
        if not root:
            continue
        root_norm = os.path.abspath(os.path.expanduser(str(root)))
        if normalized == root_norm or normalized.startswith(
                root_norm + os.sep):
            return True
    return False


# ---------------------------------------------------------------------------
# CLI

def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--json", action="store_true")
    parser.add_argument("--policy", default=DEFAULT_POLICY,
                        help="retention policy JSON (class roots)")
    parser.add_argument("--class", dest="classes", action="append",
                        default=None, metavar="NAME=PATH",
                        help="override/add an audited class (repeatable)")
    parser.add_argument("--snapshot", default=None,
                        help="baseline snapshot JSON to compare against")
    parser.add_argument("--write-snapshot", default=None,
                        help="explicitly write the current snapshot here")
    parser.add_argument("--disk-path", default="/")
    parser.add_argument("--top-children", type=int, default=5)
    parser.add_argument("--no-images", action="store_true",
                        help="skip docker image inventory")
    parser.add_argument("--docker-bin", default="docker")
    parser.add_argument("--docker-ps-fixture", default=None)
    parser.add_argument("--docker-images-fixture", default=None)
    parser.add_argument("--disk-warn-gib", type=float, default=None,
                        help="free-space warn threshold (default: policy "
                             "watermark.low_below_gib, else %g)"
                             % DEFAULT_DISK_WARN_GIB)
    parser.add_argument("--disk-critical-gib", type=float, default=None,
                        help="free-space critical threshold (default: policy "
                             "watermark.critical_below_gib, else %g)"
                             % DEFAULT_DISK_CRITICAL_GIB)
    parser.add_argument("--projection-hours", type=float,
                        default=DEFAULT_PROJECTION_HOURS)
    parser.add_argument("--growth-warn-gib-per-hour", type=float,
                        default=DEFAULT_GROWTH_WARN_GIB_PER_HOUR)
    parser.add_argument("--min-window-seconds", type=int,
                        default=DEFAULT_MIN_WINDOW_SECONDS)
    parser.add_argument("--disk-free-bytes", type=int, default=None,
                        help="test/override free bytes (never a real probe)")
    parser.add_argument("--disk-used-bytes", type=int, default=None,
                        help="test/override used bytes (never a real probe)")
    parser.add_argument("--now", default=None,
                        help="test/override snapshot timestamp (ISO-8601)")
    parser.add_argument("--fail-on-alert", action="store_true",
                        help="exit 2 on alert, 3 when the level is critical")
    args = parser.parse_args(argv)

    policy = {}
    try:
        policy = load_policy(args.policy)
    except (OSError, ValueError) as exc:
        print("warning: policy unavailable (%s); using --class only" % exc,
              file=sys.stderr)
    try:
        specs = class_specs(policy, args.classes)
    except ValueError as exc:
        print("error: %s" % exc, file=sys.stderr)
        return 2
    if not specs:
        print("error: no audited classes (policy empty and no --class)",
              file=sys.stderr)
        return 2
    if args.now is not None and _parse_timestamp(args.now) is None:
        print("error: invalid --now timestamp: %r" % args.now,
              file=sys.stderr)
        return 2

    policy_warn, policy_critical = policy_watermarks(policy)
    warn_gib = (args.disk_warn_gib if args.disk_warn_gib is not None else
                policy_warn if policy_warn is not None else
                DEFAULT_DISK_WARN_GIB)
    critical_gib = (args.disk_critical_gib
                    if args.disk_critical_gib is not None else
                    policy_critical if policy_critical is not None else
                    DEFAULT_DISK_CRITICAL_GIB)

    images = None
    if not args.no_images:
        images = snapshot_images(
            docker_ps_fixture=args.docker_ps_fixture,
            docker_images_fixture=args.docker_images_fixture,
            docker_bin=args.docker_bin)
    snapshot = build_snapshot(
        specs, disk_path=args.disk_path,
        warn_gib=warn_gib,
        critical_gib=critical_gib,
        top_children=args.top_children,
        images=images,
        generated_at=args.now or _iso_now(),
        free_bytes_override=args.disk_free_bytes,
        used_bytes_override=args.disk_used_bytes)

    if args.write_snapshot:
        roots = [spec["path"] for spec in specs.values()]
        if _is_under_any(args.write_snapshot, roots):
            print("refusing to write snapshot inside an audited root: %s"
                  % args.write_snapshot, file=sys.stderr)
            return 2
        try:
            _write_json(args.write_snapshot, snapshot)
        except OSError as exc:
            print("error: cannot write snapshot: %s" % exc, file=sys.stderr)
            return 2

    if args.snapshot:
        try:
            with open(args.snapshot, "r", encoding="utf-8") as fh:
                baseline = json.load(fh)
        except (OSError, ValueError) as exc:
            print("error: cannot read baseline snapshot %s: %s"
                  % (args.snapshot, exc), file=sys.stderr)
            return 2
        report = compare_snapshots(
            baseline, snapshot,
            warn_gib=warn_gib,
            critical_gib=critical_gib,
            projection_hours=args.projection_hours,
            growth_warn_gib_per_hour=args.growth_warn_gib_per_hour,
            min_window_seconds=args.min_window_seconds)
    else:
        report = current_report(
            snapshot,
            warn_gib=warn_gib,
            critical_gib=critical_gib,
            projection_hours=args.projection_hours,
            growth_warn_gib_per_hour=args.growth_warn_gib_per_hour,
            min_window_seconds=args.min_window_seconds)

    if args.json:
        print(json.dumps(report, ensure_ascii=False, sort_keys=True, indent=2))
    else:
        for line in _format_text(report):
            print(line)

    if args.fail_on_alert and report["watermark"]["alert_required"]:
        return 3 if report["watermark"]["level"] == "critical" else 2
    return 0


if __name__ == "__main__":
    sys.exit(main())
