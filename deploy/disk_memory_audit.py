#!/usr/bin/python3
"""Read-only control-plane disk / memory audit.

Deliverable for PLAN §3 disk/memory line governance.  This tool NEVER deletes,
writes, truncates, restarts, or prunes anything.  It only reports:

  * df (statvfs) usage and threshold level;
  * MemTotal / MemAvailable and threshold level;
  * large-directory composition (recursive logical bytes, bounded depth);
  * Docker image inventory classified as running / rollback / regenerable;
  * a manual low-risk cleanup suggestion list (commands are suggestions only);
  * explicit tri-state status: ``ok`` / ``partial`` / ``UNKNOWN``.

Missing or unreadable sources are represented as the string ``"UNKNOWN"``,
never as a silent zero.  Protected paths (~/.local, ~/.codeg, .disk-reserve,
or explicit --protected-path) are shown in the composition table but are
never included in cleanup suggestions.

Thresholds are kept aligned with deploy/disk-memory-governance.py:
disk free <= 12 GiB warn, <= 8 GiB critical; MemAvailable <= 512 MiB warn,
<= 256 MiB critical.  The disk report also records whether free space is
below 9 GiB for the PLAN §3 line.
"""
import argparse
import datetime
import json
import os
import re
import subprocess
import sys
from collections import OrderedDict

GIB = 1 << 30
MIB = 1 << 20
UNKNOWN = "UNKNOWN"
STATUS_OK = "ok"
STATUS_PARTIAL = "partial"
STATUS_UNKNOWN = UNKNOWN

DEFAULT_DISK_WARN_GIB = 12.0
DEFAULT_DISK_CRITICAL_GIB = 8.0
DEFAULT_MEM_WARN_MIB = 512
DEFAULT_MEM_CRITICAL_MIB = 256
DEFAULT_ROOTS = ("/home/collin", "/var/lib/docker", "/work", "/tmp")
PROTECTED_COMPONENTS = frozenset({".local", ".codeg", ".disk-reserve"})
STOPPED_CONTAINER_STATES = frozenset({
    "created", "exited", "dead", "paused", "restarting",
})
ROLLBACK_TAG_RE = re.compile(
    r"(?:^|[-_.])(rollback|prev|previous|backup|bak|keep|last[-_]?good|stable)"
    r"(?:$|[-_.0-9])", re.IGNORECASE)


# ---------------------------------------------------------------------------
# small helpers

def _iso_now():
    return datetime.datetime.now(datetime.timezone.utc).strftime(
        "%Y-%m-%dT%H:%M:%SZ")


def _round_gib(value):
    if value is None or value == UNKNOWN:
        return UNKNOWN
    return round(value / GIB, 3)


def _round_mib(value):
    if value is None or value == UNKNOWN:
        return UNKNOWN
    return round(value / MIB, 1)


def _level_for(value, warn, critical):
    if value is None or value == UNKNOWN:
        return UNKNOWN
    if value <= critical:
        return "critical"
    if value <= warn:
        return "warn"
    return "ok"


_LEVEL_RANK = {"ok": 0, UNKNOWN: 1, "warn": 2, "critical": 3}


def _worst_level(*levels):
    return max(levels, key=lambda level: _LEVEL_RANK.get(level, 1))


def _normalize_path(path):
    return os.path.abspath(os.path.expanduser(str(path)))


def is_protected(path, protected_paths=None):
    """True when path is under ~/.local, ~/.codeg, .disk-reserve or explicit roots."""
    normalized = _normalize_path(path)
    parts = [part for part in normalized.split(os.sep) if part]
    if any(part in PROTECTED_COMPONENTS for part in parts):
        return True
    for root in protected_paths or ():
        root_norm = _normalize_path(root)
        if normalized == root_norm or normalized.startswith(root_norm + os.sep):
            return True
    return False


# ---------------------------------------------------------------------------
# probes

def probe_disk(path, disk_warn_gib=DEFAULT_DISK_WARN_GIB,
               disk_critical_gib=DEFAULT_DISK_CRITICAL_GIB):
    result = {
        "path": str(path),
        "status": STATUS_UNKNOWN,
        "error": "",
        "total_bytes": UNKNOWN,
        "used_bytes": UNKNOWN,
        "free_bytes": UNKNOWN,
        "total_gib": UNKNOWN,
        "used_gib": UNKNOWN,
        "free_gib": UNKNOWN,
        "free_below_9gib": UNKNOWN,
        "warn_gib": disk_warn_gib,
        "critical_gib": disk_critical_gib,
        "level": UNKNOWN,
    }
    try:
        st = os.statvfs(path)
        total = st.f_blocks * st.f_frsize
        used = (st.f_blocks - st.f_bfree) * st.f_frsize
        free = st.f_bavail * st.f_frsize
    except OSError as exc:
        result["error"] = str(exc)
        return result
    result.update({
        "status": STATUS_OK,
        "total_bytes": total,
        "used_bytes": used,
        "free_bytes": free,
        "total_gib": _round_gib(total),
        "used_gib": _round_gib(used),
        "free_gib": _round_gib(free),
        "free_below_9gib": free < 9 * GIB,
        "level": _level_for(free / GIB, disk_warn_gib, disk_critical_gib),
    })
    return result


def probe_memory(meminfo_path="/proc/meminfo",
                 mem_warn_mib=DEFAULT_MEM_WARN_MIB,
                 mem_critical_mib=DEFAULT_MEM_CRITICAL_MIB):
    result = {
        "meminfo_path": str(meminfo_path),
        "status": STATUS_UNKNOWN,
        "error": "",
        "mem_total_bytes": UNKNOWN,
        "mem_total_mib": UNKNOWN,
        "available_bytes": UNKNOWN,
        "available_mib": UNKNOWN,
        "warn_mib": mem_warn_mib,
        "critical_mib": mem_critical_mib,
        "level": UNKNOWN,
    }
    try:
        values = {}
        with open(meminfo_path, "r", encoding="utf-8") as fh:
            for line in fh:
                if ":" not in line:
                    continue
                key, raw = line.split(":", 1)
                parts = raw.split()
                if not parts:
                    continue
                try:
                    values[key.strip()] = int(parts[0]) * 1024
                except ValueError:
                    continue
    except OSError as exc:
        result["error"] = str(exc)
        return result

    total = values.get("MemTotal")
    available = values.get("MemAvailable")
    if total is not None:
        result["mem_total_bytes"] = total
        result["mem_total_mib"] = _round_mib(total)
    if available is None:
        result["error"] = "MemAvailable missing"
        return result
    result.update({
        "available_bytes": available,
        "available_mib": _round_mib(available),
        "level": _level_for(available / MIB, mem_warn_mib, mem_critical_mib),
        "status": STATUS_OK if total is not None else STATUS_PARTIAL,
    })
    if total is None:
        result["error"] = "MemTotal missing"
    return result


# ---------------------------------------------------------------------------
# directory composition (logical st_size, symlinks never followed)

def _measure_tree(path):
    total = 0
    files = 0
    errors = 0
    try:
        for base, dirs, names in os.walk(path, followlinks=False):
            dirs[:] = [d for d in dirs
                       if not os.path.islink(os.path.join(base, d))]
            for name in names:
                full = os.path.join(base, name)
                try:
                    st = os.lstat(full)
                except OSError:
                    errors += 1
                    continue
                if os.path.islink(full):
                    continue
                if os.path.isfile(full):
                    total += st.st_size
                    files += 1
    except OSError:
        errors += 1
    return total, files, errors


def scan_directories(roots, top_n=10, large_dir_bytes=GIB,
                     protected_paths=None):
    root_reports = []
    any_ok = False
    all_ok = True
    known_total = 0
    has_known_total = False

    for root in roots:
        norm_root = _normalize_path(root)
        report = {
            "path": norm_root,
            "status": STATUS_UNKNOWN,
            "error": "",
            "protected": is_protected(norm_root, protected_paths),
            "total_bytes": UNKNOWN,
            "total_gib": UNKNOWN,
            "entry_count": UNKNOWN,
            "entries": [],
        }
        if not os.path.exists(norm_root):
            report["error"] = "path missing"
            all_ok = False
            root_reports.append(report)
            continue
        try:
            if os.path.isfile(norm_root) and not os.path.islink(norm_root):
                st = os.stat(norm_root)
                report.update({
                    "status": STATUS_OK,
                    "total_bytes": st.st_size,
                    "total_gib": _round_gib(st.st_size),
                    "entry_count": 0,
                    "entries": [],
                })
                any_ok = True
                known_total += st.st_size
                has_known_total = True
                root_reports.append(report)
                continue
            entries = []
            errors = 0
            with os.scandir(norm_root) as it:
                for entry in it:
                    try:
                        st = entry.stat(follow_symlinks=False)
                    except OSError:
                        errors += 1
                        continue
                    is_link = entry.is_symlink()
                    if is_link:
                        size = 0
                        files = 0
                        entry_errors = 0
                    elif entry.is_dir(follow_symlinks=False):
                        size, files, entry_errors = _measure_tree(entry.path)
                    elif entry.is_file(follow_symlinks=False):
                        size = st.st_size
                        files = 1
                        entry_errors = 0
                    else:
                        size = 0
                        files = 0
                        entry_errors = 0
                    errors += entry_errors
                    entries.append({
                        "path": entry.path,
                        "name": entry.name,
                        "kind": "symlink" if is_link else (
                            "directory" if entry.is_dir(follow_symlinks=False)
                            else "file"),
                        "bytes": size,
                        "gib": _round_gib(size),
                        "file_count": files,
                        "protected": is_protected(entry.path, protected_paths),
                        "status": STATUS_PARTIAL if entry_errors else STATUS_OK,
                        "read_errors": entry_errors,
                    })
            entries.sort(key=lambda item: item["bytes"], reverse=True)
            total = sum(item["bytes"] for item in entries)
            status = STATUS_PARTIAL if errors else STATUS_OK
            report.update({
                "status": status,
                "total_bytes": total,
                "total_gib": _round_gib(total),
                "entry_count": len(entries),
                "entries": entries[:max(0, top_n)],
            })
            if errors:
                report["error"] = "%d unreadable entries" % errors
                all_ok = False
            any_ok = True
            known_total += total
            has_known_total = True
        except OSError as exc:
            report["error"] = str(exc)
            all_ok = False
        root_reports.append(report)

    if not any_ok:
        overall_status = STATUS_UNKNOWN
    elif all_ok:
        overall_status = STATUS_OK
    else:
        overall_status = STATUS_PARTIAL

    return {
        "status": overall_status,
        "total_bytes": known_total if has_known_total else UNKNOWN,
        "total_gib": _round_gib(known_total) if has_known_total else UNKNOWN,
        "large_dir_bytes": large_dir_bytes,
        "roots": root_reports,
    }


# ---------------------------------------------------------------------------
# Docker inventory / classification

def _normalized_row(row):
    return {str(key).strip().lower(): value for key, value in row.items()}


def _row_get(row, *names):
    lowered = _normalized_row(row)
    compact = {key.replace("_", ""): value for key, value in lowered.items()}
    for name in names:
        key = str(name).lower()
        if key in lowered and lowered[key] not in (None, ""):
            return lowered[key]
        key2 = key.replace("_", "")
        if key2 in compact and compact[key2] not in (None, ""):
            return compact[key2]
    return None


def parse_docker_size(raw):
    if raw is None or raw == "":
        return None
    if isinstance(raw, (int, float)) and not isinstance(raw, bool):
        return int(raw)
    text = str(raw).strip().replace(" ", "")
    match = re.fullmatch(r"([0-9]+(?:\.[0-9]+)?)([A-Za-z]*)", text)
    if not match:
        return None
    number = float(match.group(1))
    unit = match.group(2).lower()
    if unit in ("", "b"):
        factor = 1
    elif unit in ("k", "kb"):
        factor = 1024
    elif unit in ("m", "mb"):
        factor = 1024 ** 2
    elif unit in ("g", "gb"):
        factor = 1024 ** 3
    elif unit in ("t", "tb"):
        factor = 1024 ** 4
    else:
        return None
    return int(number * factor)


def _read_json_lines(path):
    """Return (rows, bad_count, error)."""
    try:
        with open(path, "r", encoding="utf-8") as fh:
            lines = fh.readlines()
    except OSError as exc:
        return [], 0, str(exc)
    rows = []
    bad = 0
    for line in lines:
        text = line.strip()
        if not text:
            continue
        try:
            obj = json.loads(text)
        except (ValueError, TypeError):
            bad += 1
            continue
        if not isinstance(obj, dict):
            bad += 1
            continue
        rows.append(obj)
    return rows, bad, ""


def _run_docker_json(docker_bin, args, timeout=10):
    try:
        proc = subprocess.run(
            [docker_bin] + list(args),
            stdout=subprocess.PIPE, stderr=subprocess.PIPE,
            text=True, check=False, timeout=timeout,
        )
    except (OSError, subprocess.SubprocessError) as exc:
        return [], 0, str(exc)
    if proc.returncode != 0:
        tail = (proc.stderr or "").strip().splitlines()
        detail = tail[-1] if tail else ""
        return [], 0, "docker rc=%d%s" % (
            proc.returncode, (": " + detail[:200]) if detail else "")
    rows = []
    bad = 0
    for line in (proc.stdout or "").splitlines():
        text = line.strip()
        if not text:
            continue
        try:
            obj = json.loads(text)
        except (ValueError, TypeError):
            bad += 1
            continue
        if isinstance(obj, dict):
            rows.append(obj)
        else:
            bad += 1
    return rows, bad, ""


def _load_docker_source(fixture_path, docker_bin, live_args):
    if fixture_path:
        rows, bad, error = _read_json_lines(fixture_path)
    else:
        rows, bad, error = _run_docker_json(docker_bin, live_args)
    if error:
        status = STATUS_UNKNOWN
    elif bad and rows:
        status = STATUS_PARTIAL
    elif bad and not rows:
        status = STATUS_UNKNOWN
    else:
        status = STATUS_OK
    return rows, bad, error, status


def _strip_registry(text):
    for prefix in ("docker.io/library/", "index.docker.io/library/",
                   "docker.io/"):
        if text.startswith(prefix):
            return text[len(prefix):]
    return text


def _parse_containers(rows):
    containers = []
    for row in rows:
        image = _row_get(row, "image")
        state = str(_row_get(row, "state") or "").strip().lower()
        containers.append({
            "id": _row_get(row, "id") or "",
            "image": str(image or "").strip(),
            "state": state,
            "names": _row_get(row, "names") or "",
        })
    return containers


def _parse_images(rows):
    images = []
    for row in rows:
        image_id = str(_row_get(row, "id") or "").strip()
        repository = str(_row_get(row, "repository") or "<none>").strip()
        tag = str(_row_get(row, "tag") or "<none>").strip()
        size_raw = _row_get(row, "size")
        size_bytes = parse_docker_size(size_raw)
        images.append({
            "id": image_id,
            "image_id": image_id,
            "repository": repository,
            "tag": tag,
            "size_raw": "" if size_raw is None else str(size_raw),
            "size_bytes": size_bytes if size_bytes is not None else UNKNOWN,
            "size_gib": _round_gib(size_bytes),
            "created_at": str(_row_get(row, "createdat", "created_at") or ""),
        })
    return images


def _norm_id(value):
    text = str(value or "").strip()
    if text.startswith("sha256:"):
        text = text[len("sha256:"):]
    return text


def _container_matches_image(container_image, image):
    if not container_image:
        return False
    ref = _strip_registry(str(container_image).strip())
    image_id_raw = str(image.get("id") or "").strip()
    image_id = _norm_id(image_id_raw)
    repo = str(image.get("repository") or "")
    tag = str(image.get("tag") or "")
    if ref.startswith("sha256:"):
        return ref == image_id_raw or _norm_id(ref) == image_id
    if "@sha256:" in ref:
        return ref.split("@sha256:", 1)[1] == image_id
    ref_repo_tag = _strip_registry("%s:%s" % (repo, tag))
    if ":" in ref:
        return ref == ref_repo_tag
    if ref == repo:
        return tag == "latest"
    if re.fullmatch(r"[0-9a-f]{6,64}", ref, re.IGNORECASE):
        return image_id.startswith(ref)
    return False


def classify_images(images, containers, containers_available=True):
    classified = []
    counts = {"running": 0, "rollback": 0, "regenerable": 0, "unknown": 0}
    for image in images:
        item = dict(image)
        if not containers_available:
            classification = UNKNOWN
            reason = "container list unavailable; refusing to guess"
        else:
            matched = [
                c for c in containers
                if _container_matches_image(c.get("image"), image)
            ]
            running = [c for c in matched if c.get("state") == "running"]
            stopped = [
                c for c in matched
                if c.get("state") in STOPPED_CONTAINER_STATES
            ]
            repo_tag = "%s:%s" % (image.get("repository"), image.get("tag"))
            if running:
                classification = "running"
                reason = "referenced by running container(s): " + ",".join(
                    c.get("names") or c.get("id") or "?" for c in running)
            elif stopped:
                classification = "rollback"
                reason = "referenced by non-running container(s): " + ",".join(
                    c.get("names") or c.get("id") or "?" for c in stopped)
            elif (ROLLBACK_TAG_RE.search(str(image.get("tag") or ""))
                  or ROLLBACK_TAG_RE.search(str(image.get("repository") or ""))):
                classification = "rollback"
                reason = "explicit rollback/keep tag (%s)" % repo_tag
            elif not image.get("id") and image.get("repository") == "<none>" \
                    and image.get("tag") == "<none>":
                classification = UNKNOWN
                reason = "image row missing identity"
            else:
                classification = "regenerable"
                reason = ("not referenced by running/stopped containers and "
                          "no rollback/keep tag; rebuildable/redownloadable")
        item["classification"] = classification
        item["reason"] = reason
        classified.append(item)
        key = classification.lower()
        counts[key if key in counts else "unknown"] += 1
    return classified, counts


def audit_images(docker_ps_fixture=None, docker_images_fixture=None,
                 docker_bin="docker"):
    ps_rows, ps_bad, ps_error, ps_status = _load_docker_source(
        docker_ps_fixture, docker_bin,
        ["ps", "-a", "--no-trunc", "--format", "{{json .}}"])
    img_rows, img_bad, img_error, img_status = _load_docker_source(
        docker_images_fixture, docker_bin,
        ["images", "--no-trunc", "--format", "{{json .}}"])

    containers = _parse_containers(ps_rows)
    images = _parse_images(img_rows)
    containers_available = ps_status in (STATUS_OK, STATUS_PARTIAL)

    if img_status == STATUS_UNKNOWN:
        status = STATUS_UNKNOWN
        classified = []
        counts = {
            "running": UNKNOWN, "rollback": UNKNOWN,
            "regenerable": UNKNOWN, "unknown": UNKNOWN,
        }
    else:
        classified, counts = classify_images(
            images, containers, containers_available=containers_available)
        counts["unknown"] += img_bad
        if ps_status == STATUS_UNKNOWN:
            counts["running"] = UNKNOWN
            counts["rollback"] = UNKNOWN
            counts["regenerable"] = UNKNOWN
            counts["unknown"] = UNKNOWN if not images else len(classified) + img_bad
            status = STATUS_PARTIAL if (classified or img_bad) else STATUS_UNKNOWN
        elif img_status == STATUS_PARTIAL or ps_status == STATUS_PARTIAL:
            status = STATUS_PARTIAL
        else:
            status = STATUS_OK

    errors = []
    if ps_error:
        errors.append("docker ps: " + ps_error)
    if img_error:
        errors.append("docker images: " + img_error)
    return {
        "status": status,
        "source": ("fixture" if (docker_ps_fixture or docker_images_fixture)
                   else "docker"),
        "ps_status": ps_status,
        "images_status": img_status,
        "error": "; ".join(errors),
        "invalid_ps_rows": ps_bad,
        "invalid_image_rows": img_bad,
        "containers": containers,
        "images": classified,
        "counts": counts,
    }


# ---------------------------------------------------------------------------
# suggestions / report assembly

def _suggestion_base(kind, target, risk="low", **extra):
    item = {
        "kind": kind,
        "target": target,
        "risk": risk,
        "action": "manual_review_only",
        "executed": False,
    }
    item.update(extra)
    return item


def build_suggestions(directories, images, large_dir_bytes):
    suggestions = []

    if images.get("status") in (STATUS_OK, STATUS_PARTIAL):
        for image in images.get("images", []):
            if image.get("classification") != "regenerable":
                continue
            image_id = image.get("id") or ""
            repo_tag = "%s:%s" % (image.get("repository"), image.get("tag"))
            target = image_id or repo_tag
            command = "docker image rm %s" % target
            suggestions.append(_suggestion_base(
                "image_reclaim_candidate",
                target,
                risk="low",
                image_id=image_id or UNKNOWN,
                repository=image.get("repository"),
                tag=image.get("tag"),
                estimated_reclaim_bytes=image.get("size_bytes", UNKNOWN),
                estimated_reclaim_gib=image.get("size_gib", UNKNOWN),
                suggested_command=command,
                reason=image.get("reason", ""),
            ))

    for root in directories.get("roots", []):
        for entry in root.get("entries", []):
            if entry.get("protected"):
                continue
            size = entry.get("bytes")
            if not isinstance(size, int) or size < large_dir_bytes:
                continue
            name = str(entry.get("name") or "").lower()
            path = entry.get("path")
            if "transcript" in name:
                kind = "retention_review_candidate"
                command = "python3 deploy/transcript-retention.py"
                reason = "large transcript directory; review existing gzip retention (dry-run)"
            elif "provider-status" in name:
                kind = "retention_review_candidate"
                command = "python3 deploy/provider-status-retention.py"
                reason = "large provider-status directory; review existing retention (dry-run)"
            else:
                kind = "directory_review_candidate"
                command = "du -x -h --max-depth=2 -- %s" % path
                reason = ("large directory composition entry; inspect manually; "
                          "this auditor never deletes")
            suggestions.append(_suggestion_base(
                kind,
                path,
                risk="low",
                bytes=size,
                gib=entry.get("gib", _round_gib(size)),
                suggested_command=command,
                reason=reason,
            ))
    return suggestions


def audit(disk_path="/", meminfo_path="/proc/meminfo", roots=None,
          docker_ps_fixture=None, docker_images_fixture=None,
          docker_bin="docker", top_n=10, large_dir_bytes=GIB,
          protected_paths=None, disk_warn_gib=DEFAULT_DISK_WARN_GIB,
          disk_critical_gib=DEFAULT_DISK_CRITICAL_GIB,
          mem_warn_mib=DEFAULT_MEM_WARN_MIB,
          mem_critical_mib=DEFAULT_MEM_CRITICAL_MIB,
          generated_at=None):
    roots = list(roots) if roots is not None else list(DEFAULT_ROOTS)
    disk = probe_disk(disk_path, disk_warn_gib, disk_critical_gib)
    memory = probe_memory(meminfo_path, mem_warn_mib, mem_critical_mib)
    directories = scan_directories(
        roots, top_n=top_n, large_dir_bytes=large_dir_bytes,
        protected_paths=protected_paths)
    images = audit_images(
        docker_ps_fixture=docker_ps_fixture,
        docker_images_fixture=docker_images_fixture,
        docker_bin=docker_bin)
    suggestions = build_suggestions(directories, images, large_dir_bytes)

    unknown_details = []
    if disk["status"] == STATUS_UNKNOWN:
        unknown_details.append("disk: " + (disk.get("error") or "unavailable"))
    if memory["status"] == STATUS_UNKNOWN:
        unknown_details.append("memory: " + (memory.get("error") or "unavailable"))
    if directories["status"] == STATUS_UNKNOWN:
        unknown_details.append("directories: all roots unavailable")
    else:
        for root in directories["roots"]:
            if root["status"] == STATUS_UNKNOWN:
                unknown_details.append(
                    "directory root %s: %s" % (
                        root["path"], root.get("error") or "unavailable"))
    if images["status"] == STATUS_UNKNOWN:
        unknown_details.append("images: " + (images.get("error") or "unavailable"))
    elif images["status"] == STATUS_PARTIAL and images.get("invalid_image_rows"):
        unknown_details.append(
            "images: %d malformed row(s)" % images["invalid_image_rows"])

    statuses = [disk["status"], memory["status"],
                directories["status"], images["status"]]
    if all(status == STATUS_OK for status in statuses):
        overall_status = STATUS_OK
    elif all(status == STATUS_UNKNOWN for status in statuses):
        overall_status = STATUS_UNKNOWN
    else:
        overall_status = STATUS_PARTIAL

    level = _worst_level(disk["level"], memory["level"])
    return OrderedDict([
        ("schema", "disk-memory-audit/v1"),
        ("generated_at", generated_at or _iso_now()),
        ("read_only", True),
        ("host", os.uname().nodename),
        ("status", overall_status),
        ("level", level),
        ("disk", disk),
        ("memory", memory),
        ("directories", directories),
        ("images", images),
        ("suggestions", suggestions),
        ("protected_components", sorted(PROTECTED_COMPONENTS)),
        ("unknowns", [UNKNOWN] if unknown_details else []),
        ("unknown_details", unknown_details),
        ("thresholds", {
            "disk_warn_gib": disk_warn_gib,
            "disk_critical_gib": disk_critical_gib,
            "mem_warn_mib": mem_warn_mib,
            "mem_critical_mib": mem_critical_mib,
            "disk_line_9gib": 9.0,
        }),
    ])


def _format_text(report):
    lines = []
    disk = report["disk"]
    mem = report["memory"]
    dirs = report["directories"]
    images = report["images"]
    lines.append(
        "audit host=%s status=%s level=%s read_only=true" % (
            report["host"], report["status"], report["level"]))
    lines.append(
        "disk path=%s status=%s free_gib=%s used_gib=%s total_gib=%s "
        "below_9gib=%s level=%s" % (
            disk["path"], disk["status"], disk["free_gib"],
            disk["used_gib"], disk["total_gib"], disk["free_below_9gib"],
            disk["level"]))
    lines.append(
        "mem status=%s available_mib=%s total_mib=%s level=%s" % (
            mem["status"], mem["available_mib"], mem["mem_total_mib"],
            mem["level"]))
    lines.append(
        "directories status=%s total_gib=%s roots=%d" % (
            dirs["status"], dirs["total_gib"], len(dirs["roots"])))
    for root in dirs["roots"]:
        lines.append(
            "  root path=%s status=%s total_gib=%s entries=%s" % (
                root["path"], root["status"], root["total_gib"],
                root["entry_count"]))
        for entry in root["entries"]:
            lines.append(
                "    entry path=%s bytes=%s gib=%s protected=%s" % (
                    entry["path"], entry["bytes"], entry["gib"],
                    "true" if entry["protected"] else "false"))
    counts = images["counts"]
    lines.append(
        "images status=%s running=%s rollback=%s regenerable=%s unknown=%s" % (
            images["status"], counts["running"], counts["rollback"],
            counts["regenerable"], counts["unknown"]))
    for image in images["images"]:
        lines.append(
            "  image id=%s <%s:%s> classification=%s size=%s" % (
                image["id"], image["repository"], image["tag"],
                image["classification"], image["size_raw"] or UNKNOWN))
    lines.append("suggestions count=%d (manual review only, nothing executed)" %
                 len(report["suggestions"]))
    for item in report["suggestions"]:
        lines.append(
            "  suggestion kind=%s target=%s risk=%s executed=false" % (
                item["kind"], item["target"], item["risk"]))
    if report["unknowns"]:
        lines.append("unknowns UNKNOWN details=%s" %
                     "; ".join(report["unknown_details"]))
    return lines


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--json", action="store_true")
    parser.add_argument("--disk-path",
                        default=os.environ.get("BRIDGE_GOVERNANCE_DISK_PATH", "/"))
    parser.add_argument("--meminfo", default="/proc/meminfo")
    parser.add_argument("--root", action="append", default=None,
                        help="directory root to include in composition (repeatable)")
    parser.add_argument("--top-n", type=int, default=10)
    parser.add_argument("--large-dir-bytes", type=int, default=GIB)
    parser.add_argument("--protected-path", action="append", default=None)
    parser.add_argument("--docker-bin", default="docker")
    parser.add_argument("--docker-ps-fixture", default=None)
    parser.add_argument("--docker-images-fixture", default=None)
    parser.add_argument("--disk-warn-gib", type=float,
                        default=DEFAULT_DISK_WARN_GIB)
    parser.add_argument("--disk-critical-gib", type=float,
                        default=DEFAULT_DISK_CRITICAL_GIB)
    parser.add_argument("--mem-warn-mib", type=int,
                        default=DEFAULT_MEM_WARN_MIB)
    parser.add_argument("--mem-critical-mib", type=int,
                        default=DEFAULT_MEM_CRITICAL_MIB)
    args = parser.parse_args(argv)

    report = audit(
        disk_path=args.disk_path,
        meminfo_path=args.meminfo,
        roots=args.root,
        docker_ps_fixture=args.docker_ps_fixture,
        docker_images_fixture=args.docker_images_fixture,
        docker_bin=args.docker_bin,
        top_n=args.top_n,
        large_dir_bytes=args.large_dir_bytes,
        protected_paths=args.protected_path,
        disk_warn_gib=args.disk_warn_gib,
        disk_critical_gib=args.disk_critical_gib,
        mem_warn_mib=args.mem_warn_mib,
        mem_critical_mib=args.mem_critical_mib,
    )
    if args.json:
        print(json.dumps(report, ensure_ascii=False, sort_keys=True, indent=2))
    else:
        for line in _format_text(report):
            print(line)
    return 0


if __name__ == "__main__":
    sys.exit(main())
