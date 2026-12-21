#!/usr/bin/python3
"""Retention for regenerable deploy binaries left directly in /tmp.

Only exact, hash-suffixed regular files are eligible:

  acp-remote-<7..40 hex>      bridge-<7..40 hex>
  bridge-bin.bak-<7..40 hex>

Everything else (directories, symlinks, unknown names, files with multiple
hard links) is ignored.  The newest --keep files of each family are always
protected, as are paths referenced by /tmp/bridge-deploy-state.json, paths
passed with --protect, and executables currently referenced by /proc.

Dry-run is the default; pass --apply to unlink eligible files.  The module
never recurses, follows symlinks, or touches codeg data / running images /
unidentified directories.

Exit codes: 0 ok (including dry-run with candidates), 2 bad root/args,
3 one or more unlink operations failed.
"""
import argparse
import json
import math
import os
import re
import stat
import sys
import time

DEFAULT_KEEP = 2
DEFAULT_MIN_AGE_HOURS = 24.0
DEFAULT_DEPLOY_STATE = "/tmp/bridge-deploy-state.json"

FAMILY_PATTERNS = (
    ("acp-remote", re.compile(r"^acp-remote-[0-9a-f]{7,40}$")),
    ("bridge-bin", re.compile(r"^bridge-[0-9a-f]{7,40}$")),
    ("bridge-bin-bak", re.compile(r"^bridge-bin\.bak-[0-9a-f]{7,40}$")),
)


def _family(name):
    for family, pattern in FAMILY_PATTERNS:
        if pattern.match(name):
            return family
    return None


def _under_root(path, root_real):
    try:
        if not os.path.isabs(path):
            return False
        candidate = os.path.realpath(path)
    except OSError:
        return False
    return candidate == root_real or candidate.startswith(root_real + os.sep)


def _deploy_state_paths(path, root_real):
    protected = set()
    try:
        with open(path, "r", encoding="utf-8") as fh:
            doc = json.load(fh)
    except (OSError, ValueError):
        return protected

    def walk(value):
        if isinstance(value, str):
            if value.startswith("/") and _under_root(value, root_real):
                protected.add(os.path.realpath(value))
        elif isinstance(value, dict):
            for item in value.values():
                walk(item)
        elif isinstance(value, list):
            for item in value:
                walk(item)

    walk(doc)
    return protected


def _proc_paths(root_real):
    protected = set()
    try:
        pids = os.listdir("/proc")
    except OSError:
        return protected
    for name in pids:
        if not name.isdigit():
            continue
        base = os.path.join("/proc", name)
        candidates = []
        try:
            candidates.append(os.readlink(os.path.join(base, "exe")))
        except OSError:
            pass
        try:
            with open(os.path.join(base, "cmdline"), "rb") as fh:
                raw = fh.read(65536)
            candidates.extend(part.decode("utf-8", "surrogateescape")
                              for part in raw.split(b"\0") if part)
        except OSError:
            pass
        for candidate in candidates:
            if _under_root(candidate, root_real):
                protected.add(os.path.realpath(candidate))
    return protected


def _eligible(st, now, min_age_seconds):
    if not stat.S_ISREG(st.st_mode):
        return False
    if st.st_nlink != 1:
        return False
    age = now - (st.st_mtime_ns / 1_000_000_000)
    return age >= min_age_seconds


def run(root, apply=False, keep=DEFAULT_KEEP,
        min_age_hours=DEFAULT_MIN_AGE_HOURS,
        deploy_state=DEFAULT_DEPLOY_STATE, extra_protect=(),
        out=print):
    if keep < 1:
        out("error: --keep must be >= 1")
        return 2
    if not math.isfinite(min_age_hours) or min_age_hours < 0:
        out("error: --min-age-hours must be a finite value >= 0")
        return 2
    try:
        dfd = os.open(root, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    except OSError as exc:
        out("error: cannot open root %s without following symlinks: %s"
            % (root, exc))
        return 2
    root_real = os.path.realpath(root)
    min_age_seconds = min_age_hours * 3600.0
    try:
        try:
            names = sorted(os.listdir(dfd))
        except OSError as exc:
            out("error: cannot list root %s: %s" % (root, exc))
            return 2

        matched = []  # (family, name, stat)
        families = {}
        for name in names:
            family = _family(name)
            if family is None:
                continue
            try:
                st = os.stat(name, dir_fd=dfd, follow_symlinks=False)
            except OSError:
                continue
            if not stat.S_ISREG(st.st_mode):
                continue
            matched.append((family, name, st))
            families[family] = families.get(family, 0) + 1

        protected = set()
        if deploy_state:
            protected.update(_deploy_state_paths(deploy_state, root_real))
        protected.update(_proc_paths(root_real))
        for item in extra_protect or ():
            if _under_root(item, root_real):
                protected.add(os.path.realpath(item))

        keep_names = set()
        by_family = {}
        for family, name, st in matched:
            by_family.setdefault(family, []).append((name, st))
        for items in by_family.values():
            items.sort(key=lambda pair: (pair[1].st_mtime_ns, pair[0]),
                       reverse=True)
            for name, _st in items[:keep]:
                keep_names.add(name)

        now = time.time()
        candidates = []
        for family, name, st in matched:
            real = os.path.realpath(os.path.join(root_real, name))
            if name in keep_names or real in protected:
                continue
            if not _eligible(st, now, min_age_seconds):
                continue
            candidates.append((family, name, st))

        deleted = 0
        bytes_deleted = 0
        errors = 0
        candidate_bytes = sum(st.st_size for _f, _n, st in candidates)
        for _family_name, name, old_st in candidates:
            if not apply:
                continue
            try:
                cur_st = os.stat(name, dir_fd=dfd, follow_symlinks=False)
                if (not _eligible(cur_st, time.time(), min_age_seconds)
                        or cur_st.st_dev != old_st.st_dev
                        or cur_st.st_ino != old_st.st_ino
                        or not _family(name)):
                    continue
                os.unlink(name, dir_fd=dfd)
                deleted += 1
                bytes_deleted += cur_st.st_size
            except OSError:
                errors += 1

        mode = "apply" if apply else "dry-run"
        family_text = ",".join(
            "%s:%d" % (key, families[key]) for key in sorted(families)) or "-"
        out("tmp-artifact-retention mode=%s root=%s scanned=%d matched=%d "
            "families=%s protected=%d candidates=%d reclaimable_bytes=%d "
            "deleted=%d deleted_bytes=%d errors=%d"
            % (mode, root, len(names), len(matched), family_text,
               len(keep_names) + len(protected), len(candidates),
               candidate_bytes, deleted, bytes_deleted, errors))
        return 3 if errors else 0
    finally:
        os.close(dfd)


def main(argv=None, out=print):
    parser = argparse.ArgumentParser(
        description="Retention for hash-suffixed regenerable binaries in /tmp "
                    "(dry-run by default; --apply to delete)")
    parser.add_argument("--root", default="/tmp",
                        help="flat directory to scan (default /tmp)")
    parser.add_argument("--apply", action="store_true",
                        help="unlink eligible candidates (default dry-run)")
    parser.add_argument("--keep", type=int, default=DEFAULT_KEEP,
                        help="newest files to keep per family (default 2)")
    parser.add_argument("--min-age-hours", type=float,
                        default=DEFAULT_MIN_AGE_HOURS,
                        help="minimum age before deletion (default 24)")
    parser.add_argument("--deploy-state", default=DEFAULT_DEPLOY_STATE,
                        help="JSON file whose /tmp paths are protected")
    parser.add_argument("--protect", action="append", default=[],
                        help="additional path to protect (repeatable)")
    args = parser.parse_args(argv)
    return run(args.root, apply=args.apply, keep=args.keep,
               min_age_hours=args.min_age_hours,
               deploy_state=args.deploy_state,
               extra_protect=args.protect, out=out)


if __name__ == "__main__":
    sys.exit(main())
