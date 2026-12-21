#!/usr/bin/python3
"""Unified, tiered, dry-run-first disk retention policy runner.

Reuses the existing per-class governors as libraries instead of duplicating
their mechanics:
  * deploy/session-archive-retention.py: transcript settle/tail classifier,
    atomic verified gzip archive, index writer/reader, gzip size meter;
  * deploy/session-backups-retention.py: backup planner, migration gate,
    safe-candidate revalidation and directory size walk;
  * session-git retained-file rules mirror internal/branchcleanup semantics
    (merge-base ancestor against integration refs; uncertain => keep).

Single source of truth: deploy/disk-retention-policy.json (tier actions,
measured-df thresholds, archive retention, class limits, round cap).
Default is dry-run inventory. --apply performs the same selected plan.

Safety rails:
  * in-flight/uncertain transcripts are never compressed or deleted;
  * settled transcripts are archived+verified+indexed before plain unlink;
  * expired archives are deleted only at critical tier after both gzip
    decompress verification and archive-index lookup;
  * session-backups and session-git are reclaimed only when the configured
    tier allows it; session-git requires settled + clean + pushed/merged;
  * flock concurrency lock; per-round reclaim cap; escape switch halts all
    actions and writes nothing; structured JSON-line events to stdout.
"""
import argparse
import fcntl
import gzip
import importlib.util
import json
import os
import re
import shutil
import stat as statmod
import subprocess
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
DEFAULT_POLICY = os.path.join(HERE, "disk-retention-policy.json")
GIB = 1 << 30
DEFAULT_ESCAPE_ENV = "BRIDGE_DISK_RETENTION_DISABLED"
DEFAULT_CAP_ENV = "BRIDGE_DISK_RETENTION_MAX_RECLAIM_BYTES"
DEFAULT_APPLY_ACK_ENV = "BRIDGE_DISK_RETENTION_APPLY_ACK"
DEFAULT_ALERT_COOLDOWN_SECONDS = 3600
DEFAULT_LANE_INBOX_ROOT = "~/.local/state/bridge/lane-inbox"
SNAPSHOT_NAME_RE = re.compile(r"^snapshot-[0-9]+\.json$")
HEX_RE = re.compile(r"^[0-9a-fA-F]{7,64}$")


def _load_module(name, filename):
    spec = importlib.util.spec_from_file_location(name,
                                                  os.path.join(HERE, filename))
    if spec is None or spec.loader is None:
        raise RuntimeError("cannot load %s" % filename)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


SA = _load_module("bridge_session_archive_retention",
                  "session-archive-retention.py")
SB = _load_module("bridge_session_backups_retention",
                  "session-backups-retention.py")
# Reuse the disk-watermark governor's lane-inbox writer/format instead of
# keeping a second alert implementation.
WM = _load_module("bridge_disk_watermark_governor",
                  "disk-watermark-governor.py")


def _truthy(raw):
    return str(raw or "").strip().lower() in ("1", "true", "yes", "on")


def _emit(out, event, **fields):
    rec = {"event": event}
    rec.update(fields)
    out(json.dumps(rec, ensure_ascii=False, sort_keys=True))


def _load_policy(path):
    if not os.path.exists(path):
        return None, "missing"
    try:
        with open(path, "r", encoding="utf-8") as fh:
            doc = json.load(fh)
    except Exception as exc:
        return None, "invalid:%s" % exc
    if not isinstance(doc, dict):
        return None, "invalid:not-object"
    return doc, ""


def _expand(path):
    return os.path.expanduser(path) if isinstance(path, str) else path


def _protected_allowlist(policy, policy_path):
    prot = policy.get("protection", {}) if isinstance(policy, dict) else {}
    if not isinstance(prot, dict):
        prot = {}
    codeg_paths = []
    for raw in prot.get("codeg_data_paths") or []:
        if isinstance(raw, str) and raw.strip():
            codeg_paths.append(os.path.abspath(_expand(raw.strip())))
    images = prot.get("rollback_images") or {}
    if not isinstance(images, dict):
        images = {}
    try:
        keep_rollbacks = int(images.get("keep_rollbacks", 2))
    except (TypeError, ValueError):
        keep_rollbacks = 2
    if keep_rollbacks < 2:
        keep_rollbacks = 2
    return {
        "source": "policy:%s:protection" % policy_path,
        "codeg_data_paths": sorted(set(codeg_paths)),
        "rollback_images": {
            "handled_by": images.get("handled_by", "deploy/image-retention.py"),
            "keep_live": bool(images.get("keep_live", True)),
            "keep_rollbacks": keep_rollbacks,
            "source": "policy:%s:protection.rollback_images" % policy_path,
        },
    }


def _is_protected_path(path, protection):
    if not isinstance(path, str) or not path:
        return ""
    norm = os.path.abspath(path)
    for root in protection.get("codeg_data_paths", []):
        if norm == root or norm.startswith(root + os.sep):
            return root
    return ""

def _safe_root_for_scan(root):
    if not root:
        return False, "empty-root"
    if os.path.abspath(root) == os.sep:
        return False, "unsafe-root-slash"
    if os.path.islink(root):
        return False, "unsafe-root-symlink"
    if not os.path.exists(root):
        return False, "missing"
    if not os.path.isdir(root):
        return False, "not-directory"
    return True, ""


def _resolve_roots(policy, args):
    tr = policy.get("transcripts", {}) if policy else {}
    sb = policy.get("session_backups", {}) if policy else {}
    sg = policy.get("session_git", {}) if policy else {}
    base = _expand(args.root) if args.root else None
    acp = args.transcripts_root or (
        os.path.join(base, "acp-transcripts") if base else _expand(
            tr.get("acp_root", "~/.local/share/codeg/acp-transcripts")))
    pi = args.pi_root or (
        os.path.join(base, "pi-sessions") if base else _expand(
            tr.get("pi_root", "~/.pi/agent/sessions")))
    backups = args.backups_root or (
        os.path.join(base, "session-backups") if base else _expand(
            sb.get("root", "~/.local/state/colab-lab/session-backups")))
    git = args.session_git_root or (
        os.path.join(base, "session-git") if base else _expand(
            sg.get("root", "~/.local/state/bridge/session-git")))
    index = args.index or _expand(
        tr.get("index_path", "~/.local/state/bridge/session-archive-index.jsonl"))
    lock = args.lock or _expand("~/.local/state/bridge/disk-retention.lock")
    state = args.state or _expand("~/.local/state/bridge/disk-retention-state.json")
    return {"transcripts": acp, "pi": pi, "backups": backups,
            "session_git": git, "index": index, "lock": lock, "state": state}


def _resolve_tier(policy, args):
    wm = policy.get("watermark", {}) if policy else {}
    if args.disk_free_bytes is not None:
        free = int(args.disk_free_bytes)
        source = "injected-bytes"
    elif args.disk_free_gib is not None:
        free = int(float(args.disk_free_gib) * GIB)
        source = "injected-gib"
    else:
        path = args.disk_path or wm.get("measure_path") or "/"
        try:
            st = os.statvfs(path)
            free = int(st.f_bavail * st.f_frsize)
            source = "statvfs:%s" % path
        except OSError as exc:
            return "unknown", None, "probe-error:%s" % exc
    low = float(wm.get("low_below_gib", 9.5)) * GIB
    crit = float(wm.get("critical_below_gib", 8.5)) * GIB
    if free < crit:
        tier = "critical"
    elif free < low:
        tier = "low"
    else:
        tier = "normal"
    return tier, free, source


def _tier_actions(policy, tier):
    tiers = policy.get("watermark", {}).get("tiers", {}) if policy else {}
    base = tiers.get(tier) if isinstance(tiers, dict) else None
    if not isinstance(base, dict):
        return {"transcripts_archive": False, "trim_backups": False,
                "reclaim_session_git": False,
                "delete_expired_archives": False}
    return {
        "transcripts_archive": bool(base.get("transcripts_archive", False)),
        "trim_backups": bool(base.get("trim_backups", False)),
        "reclaim_session_git": bool(base.get("reclaim_session_git", False)),
        "delete_expired_archives": bool(
            base.get("delete_expired_archives", False)),
    }


def _actions_log(actions, escape_on, tier):
    return ("tier=%s archive=%s trim_backups=%s reclaim_session_git=%s "
            "delete_expired_archives=%s escape=%s"
            % (tier, actions["transcripts_archive"], actions["trim_backups"],
               actions["reclaim_session_git"],
               actions["delete_expired_archives"],
               "on" if escape_on else "off"))


def _add_item(plans, data_class, path, action, reclaim_bytes, reason,
              op=None, meta=None, mtime_ns=0):
    plans.append({
        "data_class": data_class,
        "path": path,
        "action": action,
        "bytes": int(reclaim_bytes),
        "reason": reason,
        "op": op,
        "meta": meta or {},
        "mtime_ns": mtime_ns,
    })


def _load_index_records(index_path):
    by_archive = {}
    if not index_path or os.path.islink(index_path) or not os.path.isfile(index_path):
        return by_archive
    try:
        with open(index_path, "r", encoding="utf-8", errors="replace") as fh:
            for line in fh:
                line = line.strip()
                if not line:
                    continue
                try:
                    rec = json.loads(line)
                except Exception:
                    continue
                if isinstance(rec, dict) and rec.get("action") == "archive" \
                        and isinstance(rec.get("archive_path"), str):
                    by_archive[rec["archive_path"]] = rec
    except OSError:
        pass
    return by_archive


def _verify_gzip_matches_index(path, rec):
    try:
        expected = int(rec.get("bytes_in"))
    except Exception:
        return False
    if expected < 0:
        return False
    seen = 0
    try:
        with gzip.open(path, "rb") as fh:
            while True:
                chunk = fh.read(1 << 20)
                if not chunk:
                    break
                seen += len(chunk)
    except Exception:
        return False
    return seen == expected


def _walk_regular(root, suffix):
    found = []
    stack = [root]
    while stack:
        cur = stack.pop()
        try:
            entries = sorted(os.scandir(cur), key=lambda e: e.name)
        except OSError:
            continue
        for entry in entries:
            try:
                if entry.is_symlink():
                    continue
                if entry.is_dir(follow_symlinks=False):
                    stack.append(entry.path)
                elif entry.is_file(follow_symlinks=False) \
                        and entry.name.endswith(suffix):
                    found.append(entry.path)
            except OSError:
                continue
    return sorted(found)


def _plan_transcripts(policy, roots, now, tier, actions, plans, summary):
    tcfg = policy.get("transcripts", {})
    days = int(tcfg.get("archive_after_days", 14))
    settle = float(tcfg.get("settle_seconds", 1.0))
    retention_days = float(tcfg.get("archive_retention_days", 90))
    try:
        sacfg = SA.resolve_config(str(days), str(settle), env={})
    except Exception:
        sacfg = {"archive_after_days": max(days, SA.RECENT_GUARD_DAYS),
                 "settle_seconds": settle, "warnings": []}
    for warning in sacfg.get("warnings", []):
        _emit(SA_OUT, "warning", warning=warning)
    index_records = _load_index_records(roots["index"])
    old_archives = []
    archive_jobs = []
    for source, key in (("transcripts", "transcripts"), ("pi", "pi")):
        root = roots[key]
        ok, why = _safe_root_for_scan(root)
        if not ok:
            if why == "missing":
                summary["missing_roots"] += 1
            else:
                summary["errors"] += 1
                _emit(SA_OUT, "error", data_class="transcripts", root=root,
                      error=why)
            continue
        summary["roots_scanned"] += 1
        try:
            files, _ = SA.discover_plain(root)
        except ValueError as exc:
            summary["errors"] += 1
            _emit(SA_OUT, "error", data_class="transcripts", root=root,
                  error=str(exc))
            continue
        for path in files:
            try:
                st = os.lstat(path)
            except OSError:
                continue
            raw, reason, _, tail = SA._classify(path, source, sacfg, now)
            if raw == "candidate":
                try:
                    snap = SA.snapshot(path)
                    gz_size = SA.measure_gzip_size(path, st.st_mtime)
                    reclaimed = st.st_size - gz_size
                except Exception as exc:
                    _add_item(plans, "transcripts", path, "skip", 0,
                              "measure-error:%s" % exc,
                              mtime_ns=st.st_mtime_ns)
                    continue
                item_action = "archive" if actions["transcripts_archive"] \
                    else "skip"
                item_reason = "settled-expired-archive" \
                    if actions["transcripts_archive"] else \
                    "defer-tier-%s-archive-disabled" % tier
                # fill bytes later after cap using temp var
                archive_jobs.append({
                    "data_class": "transcripts", "path": path,
                    "action": item_action, "bytes": int(reclaimed),
                    "reason": item_reason, "op": "transcript_archive",
                    "meta": {"source": source, "root": root, "snap": snap,
                             "st": st, "tail": tail or {}},
                    "mtime_ns": st.st_mtime_ns,
                })
            else:
                if raw == "skip-recent-guard":
                    skip_reason = "in-flight-recent-mtime:%s" % reason
                elif raw == "skip-inflight":
                    skip_reason = "skip-inflight:%s" % reason
                elif raw == "skip-not-expired":
                    skip_reason = "not-expired:%s" % reason
                else:
                    skip_reason = "%s:%s" % (raw, reason)
                _add_item(plans, "transcripts", path, "skip", 0,
                          skip_reason, mtime_ns=st.st_mtime_ns)
        # already-archived expired .gz files
        for path in _walk_regular(root, ".jsonl.gz"):
            try:
                st = os.lstat(path)
                if statmod.S_ISLNK(st.st_mode) or not statmod.S_ISREG(st.st_mode):
                    continue
            except OSError:
                continue
            age_days = (now - st.st_mtime) / 86400.0
            if age_days < retention_days:
                _add_item(plans, "transcripts", path, "skip", 0,
                          "archive-retention-not-expired:age=%.2fd<%gd"
                          % (age_days, retention_days),
                          mtime_ns=st.st_mtime_ns)
                continue
            rec = index_records.get(path)
            if rec is None:
                _add_item(plans, "transcripts", path, "skip", 0,
                          "archive-index-missing:uncertain-keep",
                          mtime_ns=st.st_mtime_ns)
                continue
            if not _verify_gzip_matches_index(path, rec):
                _add_item(plans, "transcripts", path, "skip", 0,
                          "archive-verify-failed:uncertain-keep",
                          mtime_ns=st.st_mtime_ns)
                continue
            if not actions["delete_expired_archives"]:
                _add_item(plans, "transcripts", path, "skip", 0,
                          "defer-tier-%s-delete-expired-archives" % tier,
                          mtime_ns=st.st_mtime_ns)
                continue
            old_archives.append({
                "data_class": "transcripts", "path": path,
                "action": "delete-expired-archive", "bytes": int(st.st_size),
                "reason": "critical-expired-archive-verified",
                "op": "delete_archive",
                "meta": {"st": st},
                "mtime_ns": st.st_mtime_ns,
            })
    archive_jobs.sort(key=lambda x: (x["mtime_ns"], x["path"]))
    old_archives.sort(key=lambda x: (x["mtime_ns"], x["path"]))
    plans.extend(old_archives)
    plans.extend(archive_jobs)


def _plan_backups(policy, roots, now, tier, actions, plans, summary):
    bcfg = policy.get("session_backups", {})
    root = roots["backups"]
    ok, why = _safe_root_for_scan(root)
    if not ok:
        if why == "missing":
            summary["missing_roots"] += 1
        else:
            summary["errors"] += 1
            _emit(SA_OUT, "error", data_class="session-backups", root=root,
                  error=why)
        return
    summary["roots_scanned"] += 1
    cfg = SB.Config(
        max_count=int(bcfg.get("max_count", 6)),
        max_age_hours=float(bcfg.get("max_age_hours", 24)),
        max_total_bytes=int(bcfg.get("max_total_bytes", 1 << 30)),
        warnings=[])
    p = SB.plan(root, cfg, now=now)
    gate = p["summary"].get("gate", "blocked")
    gate_reason = p["summary"].get("gate_reason", "unknown")
    planned = {r["path"]: r for r in p["planned"]}
    for rec in p["records"]:
        if rec["path"] in planned:
            detail = planned[rec["path"]].get("reason") or "candidate"
            if gate != "open":
                _add_item(plans, "session-backups", rec["path"], "skip", 0,
                          "gate-blocked:%s:would-delete-backup" % gate_reason,
                          mtime_ns=rec["mtime_ns"])
            elif not actions["trim_backups"]:
                _add_item(plans, "session-backups", rec["path"], "skip", 0,
                          "defer-tier-%s-would-delete-backup:%s"
                          % (tier, detail),
                          mtime_ns=rec["mtime_ns"])
            else:
                plans.append({
                    "data_class": "session-backups", "path": rec["path"],
                    "action": "delete-backup", "bytes": int(rec["size"]),
                    "reason": detail, "op": "delete_backup",
                    "meta": {"rec": rec, "real_root": p["real_root"]},
                    "mtime_ns": rec["mtime_ns"],
                })
        else:
            reason = rec.get("reason") or "keep"
            if rec.get("protected"):
                reason = "protected-newest-or-latest"
            _add_item(plans, "session-backups", rec["path"], "skip", 0,
                      reason, mtime_ns=rec["mtime_ns"])


def _git(repo, *args):
    try:
        return subprocess.run(
            ["git", "-C", repo] + list(args), stdout=subprocess.PIPE,
            stderr=subprocess.PIPE, text=True, timeout=8,
            env=dict(os.environ, GIT_TERMINAL_PROMPT="0"), check=False)
    except (OSError, subprocess.SubprocessError) as exc:
        return type("R", (), {"returncode": 127, "stdout": "",
                              "stderr": str(exc)})()


def _ref_exists(repo, ref):
    return _git(repo, "rev-parse", "--verify", "--quiet", ref).returncode == 0


def _is_ancestor(repo, head, ref):
    return _git(repo, "merge-base", "--is-ancestor", head, ref).returncode == 0


def _repo_pushed_or_merged(repo_path, head, branch, integration_refs):
    """Mirror internal/branchcleanup: verify ancestry, fail-closed on doubt."""
    if not repo_path or not os.path.isdir(repo_path):
        return False, "uncertain-repo-missing"
    if not head or not HEX_RE.match(str(head)):
        return False, "uncertain-head-invalid"
    if not _ref_exists(repo_path, "%s^{commit}" % head):
        return False, "uncertain-head-missing"
    for ref in integration_refs:
        if _ref_exists(repo_path, ref) and _is_ancestor(repo_path, head, ref):
            return True, "merged:%s" % ref
    branch = str(branch or "").strip()
    if branch and not branch.startswith("-") and ".." not in branch:
        remote_ref = "refs/remotes/origin/%s" % branch
        if _ref_exists(repo_path, remote_ref) \
                and _is_ancestor(repo_path, head, remote_ref):
            return True, "pushed:%s" % remote_ref
    res = _git(repo_path, "branch", "-r", "--contains", head)
    if res.returncode == 0 and res.stdout.strip():
        return True, "pushed:remote-contains"
    return False, "uncertain-not-pushed-or-merged"


def _snapshot_repos(doc):
    repos = doc.get("repos")
    if isinstance(repos, list) and repos:
        return repos, ""
    if isinstance(doc.get("root"), str) and isinstance(doc.get("head"), str):
        return [{"path": doc.get("root"), "head": doc.get("head"),
                 "branch": doc.get("branch", ""),
                 "dirty": bool(doc.get("dirty", False))}], ""
    return [], "uncertain-no-repo-metadata"


def _classify_session_git_file(path, now, cfg, integration_refs):
    st = os.lstat(path)
    age_hours = max(0.0, (now - st.st_mtime) / 3600.0)
    try:
        with open(path, "r", encoding="utf-8") as fh:
            doc = json.load(fh)
    except Exception as exc:
        return "skip", "uncertain-malformed-json:%s" % exc, st, age_hours
    if not isinstance(doc, dict):
        return "skip", "uncertain-malformed-json:not-object", st, age_hours
    if doc.get("dirty") is True:
        return "skip", "uncertain-dirty-worktree", st, age_hours
    repos, why = _snapshot_repos(doc)
    if why:
        return "skip", why, st, age_hours
    for repo in repos:
        if not isinstance(repo, dict):
            return "skip", "uncertain-malformed-repo", st, age_hours
        if repo.get("dirty") is True:
            return "skip", "uncertain-dirty-worktree", st, age_hours
        ok, detail = _repo_pushed_or_merged(
            repo.get("path"), repo.get("head"), repo.get("branch"),
            integration_refs)
        if not ok:
            return "skip", "%s:[%s]" % (detail, repo.get("path", "?")), \
                st, age_hours
    if age_hours < cfg["settled_after_hours"]:
        return "skip", "uncertain-not-settled:age=%.2fh<%gh" % (
            age_hours, cfg["settled_after_hours"]), st, age_hours
    return "candidate", "settled-clean-pushed-or-merged", st, age_hours


def _plan_session_git(policy, roots, now, tier, actions, plans, summary):
    cfg = policy.get("session_git", {})
    keep = int(cfg.get("keep_per_session", 8))
    settled_hours = float(cfg.get("settled_after_hours", 24))
    latest_hours = float(cfg.get("latest_max_age_hours", 72))
    integration_refs = cfg.get("integration_refs") or [
        "refs/remotes/origin/main", "refs/remotes/origin/beta",
        "refs/heads/main", "refs/heads/beta"]
    c = {"settled_after_hours": settled_hours}
    root = roots["session_git"]
    ok, why = _safe_root_for_scan(root)
    if not ok:
        if why == "missing":
            summary["missing_roots"] += 1
        else:
            summary["errors"] += 1
            _emit(SA_OUT, "error", data_class="session-git", root=root,
                  error=why)
        return
    summary["roots_scanned"] += 1
    candidates = []
    try:
        entries = sorted(os.scandir(root), key=lambda e: e.name)
    except OSError as exc:
        summary["errors"] += 1
        _emit(SA_OUT, "error", data_class="session-git", root=root,
              error=str(exc))
        return
    for entry in entries:
        try:
            if entry.is_symlink():
                continue
            if entry.is_dir(follow_symlinks=False):
                try:
                    names = sorted(os.listdir(entry.path))
                except OSError:
                    continue
                hist = [n for n in names if SNAPSHOT_NAME_RE.match(n)]
                protected = set(hist[-keep:]) if keep > 0 else set()
                for name in hist:
                    path = os.path.join(entry.path, name)
                    try:
                        st = os.lstat(path)
                        if statmod.S_ISLNK(st.st_mode) or not statmod.S_ISREG(st.st_mode):
                            continue
                    except OSError:
                        continue
                    if name in protected:
                        _add_item(plans, "session-git", path, "skip", 0,
                                  "keep-newest-per-session:%d" % keep,
                                  mtime_ns=st.st_mtime_ns)
                        continue
                    state, reason, st, _ = _classify_session_git_file(
                        path, now, c, integration_refs)
                    mtime_ns = st.st_mtime_ns
                    if state == "candidate":
                        if actions["reclaim_session_git"]:
                            candidates.append({
                                "data_class": "session-git", "path": path,
                                "action": "reclaim-session-git",
                                "bytes": int(st.st_size),
                                "reason": reason, "op": "delete_session_git",
                                "meta": {"st": st}, "mtime_ns": mtime_ns,
                            })
                        else:
                            _add_item(plans, "session-git", path, "skip", 0,
                                      "defer-tier-%s-would-reclaim-session-git"
                                      % tier, mtime_ns=mtime_ns)
                    else:
                        _add_item(plans, "session-git", path, "skip", 0,
                                  reason, mtime_ns=mtime_ns)
            elif entry.is_file(follow_symlinks=False) \
                    and entry.name.endswith(".json") \
                    and not entry.name.startswith("."):
                path = entry.path
                st = os.lstat(path)
                age_hours = max(0.0, (now - st.st_mtime) / 3600.0)
                if age_hours < latest_hours:
                    _add_item(plans, "session-git", path, "skip", 0,
                              "keep-latest:age=%.2fh<%gh"
                              % (age_hours, latest_hours),
                              mtime_ns=st.st_mtime_ns)
                    continue
                state, reason, st, _ = _classify_session_git_file(
                    path, now, c, integration_refs)
                if state == "candidate":
                    if actions["reclaim_session_git"]:
                        candidates.append({
                            "data_class": "session-git", "path": path,
                            "action": "reclaim-session-git",
                            "bytes": int(st.st_size), "reason": reason,
                            "op": "delete_session_git",
                            "meta": {"st": st},
                            "mtime_ns": st.st_mtime_ns,
                        })
                    else:
                        _add_item(plans, "session-git", path, "skip", 0,
                                  "defer-tier-%s-would-reclaim-session-git"
                                  % tier, mtime_ns=st.st_mtime_ns)
                else:
                    _add_item(plans, "session-git", path, "skip", 0,
                              reason, mtime_ns=st.st_mtime_ns)
        except OSError:
            continue
    candidates.sort(key=lambda x: (x["mtime_ns"], x["path"]))
    plans.extend(candidates)


def _apply_cap(plans, cap_bytes, out):
    remaining = max(0, int(cap_bytes))
    cap_hits = 0
    for item in plans:
        if item["action"] == "skip":
            continue
        cost = max(0, item["bytes"])
        if cost > remaining:
            item["would_action"] = item["action"]
            item["action"] = "skip"
            item["reason"] = "round-cap:would=%s:bytes=%d:remaining=%d" % (
                item.pop("op", item["would_action"]), cost, remaining)
            item["bytes"] = 0
            item["op"] = None
            cap_hits += 1
            continue
        remaining -= cost
        item["cap_remaining"] = remaining
    return cap_hits


def _apply_transcript_archive(item, roots, now, settle_seconds):
    path = item["path"]
    meta = item["meta"]
    snap = meta["snap"]
    st = meta["st"]
    try:
        if SA.snapshot(path) != snap:
            return False, 0, "changed-during-settle"
        gz_path, bytes_in, bytes_out = SA._gzip_archive(path, snap)
    except (RuntimeError, OSError) as exc:
        return False, 0, "compress-failed:%s" % exc
    hmeta = SA._header_meta(path)
    record = {
        "v": 1,
        "schema": SA.INDEX_SCHEMA,
        "ts": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now)),
        "source": meta["source"],
        "root": meta["root"],
        "conversation_id": hmeta["conversation_id"],
        "file_id": os.path.splitext(os.path.basename(path))[0],
        "lane_id": hmeta["lane_id"] or None,
        "marker": (meta.get("tail") or {}).get("marker")
        or hmeta["marker"] or None,
        "header": hmeta["header"],
        "original_path": path,
        "archive_path": gz_path,
        "bytes_in": bytes_in,
        "bytes_out": bytes_out,
        "bytes_saved": max(0, bytes_in - bytes_out),
        "mtime_ns": st.st_mtime_ns,
        "age_days": round((now - st.st_mtime) / 86400.0, 4),
        "last_kind": (meta.get("tail") or {}).get("last_kind") or "",
        "reason": (meta.get("tail") or {}).get("reason") or "settled",
        "action": "archive",
    }
    try:
        SA.append_index(roots["index"], record)
    except Exception as exc:
        try:
            os.unlink(gz_path)
        except OSError:
            pass
        return False, 0, "index-error:%s" % exc
    try:
        if SA.snapshot(path) != snap:
            try:
                os.unlink(gz_path)
            except OSError:
                pass
            return False, 0, "changed-before-unlink"
        os.unlink(path)
        SA._fsync_dir(os.path.dirname(path) or ".")
    except OSError as exc:
        return False, 0, "unlink-error:%s" % exc
    return True, bytes_in - bytes_out, "archived"


def _apply_delete_archive(item, roots, now):
    path = item["path"]
    st = item["meta"]["st"]
    try:
        cur = os.lstat(path)
        if statmod.S_ISLNK(cur.st_mode) or not statmod.S_ISREG(cur.st_mode) \
                or (cur.st_dev, cur.st_ino) != (st.st_dev, st.st_ino):
            return False, 0, "changed-before-unlink"
        os.unlink(path)
        SA._fsync_dir(os.path.dirname(path) or ".")
    except OSError as exc:
        return False, 0, "unlink-error:%s" % exc
    try:
        SA.append_index(roots["index"], {
            "v": 1, "schema": SA.INDEX_SCHEMA,
            "ts": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now)),
            "action": "delete-archive", "archive_path": path,
            "bytes_in": st.st_size, "bytes_out": 0,
            "bytes_saved": st.st_size,
            "reason": "critical-expired-archive-verified"})
    except Exception:
        pass
    return True, st.st_size, "deleted-expired-archive"


def _apply_delete_backup(item):
    rec = item["meta"]["rec"]
    real_root = item["meta"]["real_root"]
    path = rec["path"]
    if not SB._safe_candidate(real_root, path, rec):
        return False, 0, "candidate-revalidation-failed"
    try:
        shutil.rmtree(path)
        SB._fsync_dir(real_root)
    except OSError as exc:
        return False, 0, "rmtree-error:%s" % exc
    return True, int(rec["size"]), "deleted-backup"


def _apply_delete_session_git(item):
    path = item["path"]
    st = item["meta"]["st"]
    try:
        cur = os.lstat(path)
        if statmod.S_ISLNK(cur.st_mode) or not statmod.S_ISREG(cur.st_mode) \
                or (cur.st_dev, cur.st_ino) != (st.st_dev, st.st_ino):
            return False, 0, "changed-before-unlink"
        os.unlink(path)
        SA._fsync_dir(os.path.dirname(path) or ".")
    except OSError as exc:
        return False, 0, "unlink-error:%s" % exc
    return True, int(st.st_size), "reclaimed-session-git"


def _emit_item(out, item, mode, applied=None):
    fields = {
        "data_class": item["data_class"],
        "path": item["path"],
        "action": item["action"],
        "bytes": item["bytes"],
        "reason": item["reason"],
        "mode": mode,
    }
    if applied is not None:
        fields["applied"] = bool(applied)
    _emit(out, "item", **fields)


def _write_state_atomic(path, payload):
    parent = os.path.dirname(os.path.abspath(path)) or "."
    os.makedirs(parent, exist_ok=True)
    tmp = "%s.tmp-%d" % (path, os.getpid())
    data = json.dumps(payload, ensure_ascii=False, sort_keys=True, indent=2) + "\n"
    try:
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write(data)
            fh.flush()
            os.fsync(fh.fileno())
        os.replace(tmp, path)
        SA._fsync_dir(parent)
    except BaseException:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise


def _heartbeat_doc(s):
    return {
        "schema": "bridge-disk-retention-heartbeat/v1",
        "ts": int(time.time()),
        "ts_iso": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "host": os.uname().nodename,
        "pid": os.getpid(),
        "mode": s.get("mode"),
        "tier": s.get("tier"),
        "free_bytes": s.get("free_bytes"),
        "free_source": s.get("free_source"),
        "reclaimed_bytes": s.get("reclaimed_bytes"),
        "actions": s.get("actions"),
        "skipped": s.get("skipped"),
        "apply_gate": s.get("apply_gate"),
        "alert_triggered": s.get("alert_triggered"),
        "alert_written": s.get("alert_written"),
        "watermark": s.get("watermark"),
        "threshold_hits": s.get("threshold_hits"),
        "retention_source": (s.get("retention") or {}).get("source"),
        "limit_hits": s.get("limit_hits"),
    }


def _emit_summary(out, s, heartbeat_path=None):
    """Emit the summary and (when wired) persist a per-run heartbeat.

    The heartbeat is operational telemetry outside the retained data roots:
    it makes "installed but never ran / stopped running" observable for the
    installer --check and status reader, including dry-run rounds.
    """
    if heartbeat_path:
        try:
            _write_state_atomic(heartbeat_path, _heartbeat_doc(s))
            s["heartbeat_path"] = heartbeat_path
        except Exception as exc:
            s["heartbeat_error"] = str(exc)
    _emit(out, "summary", **s)


def _summary_base(mode, applied, tier, free_bytes, probe_source, actions,
                  escape_on, cap, actions_log):
    return {
        "mode": mode, "apply_requested": applied, "tier": tier,
        "free_bytes": free_bytes, "free_source": probe_source,
        "escape": "on" if escape_on else "off",
        "halted": bool(escape_on),
        "actions_log": actions_log,
        "max_reclaim_bytes": cap,
        "reclaimed_bytes": 0, "actions": 0, "skipped": 0,
        "missing_roots": 0, "roots_scanned": 0, "errors": 0,
        "limit_hits": {"round_cap": 0, "protected_paths": 0, "total": 0},
        "config": "loaded", "version": "bridge-disk-retention/v1",
    }


def _attach_policy_metadata(s, policy, policy_path, roots, cap, cap_source):
    wm = policy.get("watermark", {}) if isinstance(policy, dict) else {}
    if not isinstance(wm, dict):
        wm = {}
    try:
        low_gib = float(wm.get("low_below_gib", 9.5))
    except (TypeError, ValueError):
        low_gib = 9.5
    try:
        crit_gib = float(wm.get("critical_below_gib", 8.5))
    except (TypeError, ValueError):
        crit_gib = 8.5
    free = s.get("free_bytes")
    if free is None:
        low_hit = None
        crit_hit = None
    else:
        low_hit = bool(int(free) < int(low_gib * GIB))
        crit_hit = bool(int(free) < int(crit_gib * GIB))
    s["watermark"] = {
        "tier": s.get("tier"),
        "free_bytes": free,
        "source": s.get("free_source"),
        "measure_path": wm.get("measure_path", "/"),
        "low_below_gib": low_gib,
        "critical_below_gib": crit_gib,
        "thresholds_source": "policy:%s:watermark" % policy_path,
    }
    s["threshold_hits"] = {
        "watermark_low": low_hit,
        "watermark_critical": crit_hit,
        "tier": s.get("tier"),
    }
    protection = _protected_allowlist(policy, policy_path)
    retention = {
        "source": "policy:%s" % policy_path,
        "schema": policy.get("schema") if isinstance(policy, dict) else None,
        "max_reclaim_bytes": int(cap) if cap is not None else None,
        "max_reclaim_bytes_source": cap_source,
    }
    if isinstance(policy, dict) and roots:
        tcfg = policy.get("transcripts", {}) or {}
        bcfg = policy.get("session_backups", {}) or {}
        gcfg = policy.get("session_git", {}) or {}
        retention.update({
            "roots": {k: roots[k] for k in
                      ("transcripts", "pi", "backups", "session_git")},
            "transcripts": {
                "archive_after_days": tcfg.get("archive_after_days", 14),
                "archive_retention_days": tcfg.get("archive_retention_days", 90),
                "settle_seconds": tcfg.get("settle_seconds", 1.0),
            },
            "session_backups": {
                "max_count": bcfg.get("max_count", 6),
                "max_age_hours": bcfg.get("max_age_hours", 24),
                "max_total_bytes": bcfg.get("max_total_bytes", 1 << 30),
                "migration_gate": bcfg.get("migration_gate", "SETTLED-SESSIONS-MIGRATED"),
            },
            "session_git": {
                "keep_per_session": gcfg.get("keep_per_session", 8),
                "settled_after_hours": gcfg.get("settled_after_hours", 24),
                "latest_max_age_hours": gcfg.get("latest_max_age_hours", 72),
            },
        })
    s["retention"] = retention
    s["protection"] = protection
    return s


def _alert_settings(policy, args):
    cfg = policy.get("alerts", {}) if isinstance(policy, dict) else {}
    if not isinstance(cfg, dict):
        cfg = {}
    root = args.lane_inbox_root or cfg.get("lane_inbox_root") \
        or DEFAULT_LANE_INBOX_ROOT
    cooldown = args.alert_cooldown_seconds
    if cooldown is None:
        try:
            cooldown = int(cfg.get("cooldown_seconds",
                                   DEFAULT_ALERT_COOLDOWN_SECONDS))
        except (TypeError, ValueError):
            cooldown = DEFAULT_ALERT_COOLDOWN_SECONDS
    tiers = cfg.get("tiers") or ["critical"]
    if not isinstance(tiers, list):
        tiers = ["critical"]
    return {
        "enabled": bool(cfg.get("enabled", True)) and not args.no_alert,
        "root": _expand(root),
        "cooldown_seconds": max(0, int(cooldown)),
        "tiers": [str(t) for t in tiers],
        "lane_id": str(cfg.get("lane_id") or "disk-watermark-alerts"),
        "external_id": str(cfg.get("external_id") or "disk-retention"),
        "marker_critical": str(cfg.get("marker_critical")
                               or "DISK-WATERMARK-CRITICAL-ALERT"),
        "marker_low": str(cfg.get("marker_low")
                          or "DISK-WATERMARK-LOW-ALERT"),
        "schema": str(cfg.get("schema") or "disk-watermark-alert/v1"),
    }


def _last_alert_mtime(root, lane_id):
    """mtime of the newest lane event only while it is still an open alert.

    A done/recovery event closes the episode, so a new critical after recovery
    must not be suppressed by the old blocked event's cooldown.
    """
    latest = WM.latest_lane_event(root, lane_id)
    if not latest or latest.get("kind") != "blocked":
        return None
    try:
        return os.path.getmtime(latest["path"])
    except (OSError, KeyError):
        return None


def _maybe_alert(s, policy, args, now):
    """Attach watermark-alert outcome to summary; never mutates data."""
    cfg = _alert_settings(policy, args)
    tier = s.get("tier")
    free = s.get("free_bytes")
    triggered = bool(cfg["enabled"] and free is not None
                     and tier in cfg["tiers"])
    s["alert_triggered"] = triggered
    s["alert_written"] = False
    s["alert_lane_id"] = cfg["lane_id"]
    s["alert_marker"] = (cfg["marker_critical"] if tier == "critical"
                         else cfg["marker_low"])
    s["alert_skipped"] = "" if triggered else (
        "disabled" if not cfg["enabled"] else "above-alert-threshold")
    s["alert_error"] = ""
    s["alert_recovery_written"] = False
    s["alert_recovery_error"] = ""
    if not triggered:
        # Close our own open episode when the watermark is back to normal.
        # Only the writer's own newest event matters: the lane is shared.
        if cfg["enabled"] and cfg["external_id"] in WM.lane_open_external_ids(
                cfg["root"], cfg["lane_id"]):
            s["alert_marker"] = WM.RECOVERY_MARKER
            payload = {
                "source": "disk-retention",
                "tier": tier,
                "mode": s.get("mode"),
                "free_bytes": free,
                "free_gib": None if free is None else round(int(free) / GIB, 4),
                "recovered": True,
                "summary": ("disk watermark recovered: tier=%s free_gib=%s"
                            % (tier, "unknown" if free is None
                               else "%.2f" % (int(free) / GIB))),
            }
            path, error = WM.write_lane_alert(
                cfg["root"], payload, lane_id=cfg["lane_id"],
                external_id=cfg["external_id"],
                marker=WM.RECOVERY_MARKER, schema=cfg["schema"],
                kind="done")
            if path:
                s["alert_recovery_written"] = True
                s["alert_recovery_path"] = path
            else:
                s["alert_recovery_error"] = error or "unknown"
        return s
    last = _last_alert_mtime(cfg["root"], cfg["lane_id"])
    if last is not None and cfg["cooldown_seconds"] > 0 \
            and (now - last) < cfg["cooldown_seconds"]:
        s["alert_skipped"] = "cooldown"
        return s
    payload = {
        "source": "disk-retention",
        "tier": tier,
        "mode": s.get("mode"),
        "apply_requested": bool(s.get("apply_requested")),
        "free_bytes": free,
        "free_gib": None if free is None else round(int(free) / GIB, 4),
        "low_below_gib": (s.get("watermark") or {}).get("low_below_gib"),
        "critical_below_gib": (s.get("watermark") or {}).get(
            "critical_below_gib"),
        "policy": s.get("retention", {}).get("source"),
        "reclaimed_bytes": s.get("reclaimed_bytes"),
        "actions": s.get("actions"),
        "skipped": s.get("skipped"),
        "summary": ("disk watermark %s: free=%.2fGiB; retention mode=%s "
                    "apply_requested=%s"
                    % (tier, int(free) / GIB, s.get("mode"),
                       str(bool(s.get("apply_requested"))).lower())),
    }
    path, error = WM.write_lane_alert(
        cfg["root"], payload, lane_id=cfg["lane_id"],
        external_id=cfg["external_id"], marker=s["alert_marker"],
        schema=cfg["schema"])
    if path:
        s["alert_written"] = True
        s["alert_path"] = path
    else:
        s["alert_error"] = error or "unknown"
        s["alert_skipped"] = "lane-inbox-failed"
    return s


def _apply_gate(policy, args):
    gate = policy.get("apply_gate", {}) if isinstance(policy, dict) else {}
    if not isinstance(gate, dict):
        gate = {}
    if not args.apply:
        return True, {"apply_gate": "not-requested"}
    expected = str(gate.get("ack") or "")
    env_name = str(gate.get("ack_env") or DEFAULT_APPLY_ACK_ENV)
    given = args.apply_ack if args.apply_ack is not None \
        else os.environ.get(env_name)
    source = "cli:--apply-ack" if args.apply_ack is not None \
        else "env:%s" % env_name
    if not gate.get("enabled", True) or not expected:
        return True, {"apply_gate": "open"}
    if not given:
        return False, {"apply_gate": "blocked",
                       "apply_gate_reason": "missing-ack",
                       "apply_gate_source": source}
    if str(given) != expected:
        return False, {"apply_gate": "blocked",
                       "apply_gate_reason": "ack-mismatch",
                       "apply_gate_source": source}
    return True, {"apply_gate": "passed", "apply_gate_source": source}


def main(argv=None, out=print):
    parser = argparse.ArgumentParser(
        description="Tiered disk retention runner; dry-run inventory by default.")
    parser.add_argument("--config", default=DEFAULT_POLICY)
    parser.add_argument("--root", default=None,
                        help="tree containing acp-transcripts/session-backups/session-git")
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
    parser.add_argument("--inventory", action="store_true",
                        help="explicit dry-run inventory (default)")
    parser.add_argument("--apply", action="store_true",
                        help="execute the selected plan (default dry-run)")
    parser.add_argument("--apply-ack", default=None,
                        help="explicit acknowledgement required by the "
                             "policy apply gate (or set the policy ack_env)")
    parser.add_argument("--lane-inbox-root", default=None,
                        help="lane-inbox root for watermark alerts "
                             "(default: policy alerts.lane_inbox_root)")
    parser.add_argument("--alert-cooldown-seconds", type=int, default=None,
                        help="minimum seconds between watermark alerts")
    parser.add_argument("--no-alert", action="store_true",
                        help="do not emit a watermark alert event")
    parser.add_argument("--heartbeat", default=None,
                        help="write a per-run heartbeat JSON (mode/tier/"
                             "watermark/alert) for freshness checks")
    parser.add_argument("--disabled", action="store_true",
                        help="escape switch: halt all actions")
    args = parser.parse_args(argv)
    now = time.time() if args.now is None else args.now
    policy_path = args.config
    policy, perr = _load_policy(policy_path)
    escape_env = (policy or {}).get("defaults", {}).get(
        "escape_env", DEFAULT_ESCAPE_ENV)
    escape_on = args.disabled or _truthy(os.environ.get(escape_env)) \
        or _truthy(os.environ.get(DEFAULT_ESCAPE_ENV))
    mode = "apply" if (args.apply and not escape_on) else "dry-run"
    if perr:
        actions = _tier_actions({}, "normal")
        s = _summary_base(mode, args.apply, "unknown", None, perr, actions,
                          escape_on, 0,
                          _actions_log(actions, escape_on, "unknown"))
        s["config"] = perr
        _attach_policy_metadata(s, {}, policy_path, None, 0, "config:%s" % perr)
        if escape_on:
            _emit(out, "escape", action="halt", escape="on",
                  reason="escape-switch", config=perr)
        else:
            _emit(out, "config_missing" if perr == "missing" else "config_error",
                  config=perr, path=policy_path)
        _emit_summary(out, s, args.heartbeat)
        return 0 if perr == "missing" else 2

    roots = _resolve_roots(policy, args)
    tier, free_bytes, probe_source = _resolve_tier(policy, args)
    actions = _tier_actions(policy, tier)
    defaults = policy.get("defaults", {})
    cap_raw = args.max_reclaim_bytes
    if cap_raw is not None:
        cap_source = "cli:--max-reclaim-bytes"
    if cap_raw is None:
        cap_env_name = defaults.get("max_reclaim_bytes_env", DEFAULT_CAP_ENV)
        env_cap = os.environ.get(cap_env_name)
        if env_cap and str(env_cap).strip():
            try:
                cap_raw = int(str(env_cap).strip(), 10)
                cap_source = "env:%s" % cap_env_name
            except ValueError:
                cap_raw = None
        if cap_raw is None:
            cap_raw = int(defaults.get("max_reclaim_bytes_per_round",
                                       2147483648))
            cap_source = "policy:%s:defaults.max_reclaim_bytes_per_round" % policy_path
    cap = max(0, int(cap_raw))
    if escape_on:
        s = _summary_base(mode, args.apply, tier, free_bytes, probe_source,
                          actions, True, cap,
                          _actions_log(actions, True, tier))
        _attach_policy_metadata(s, policy, policy_path, roots, cap, cap_source)
        _emit(out, "escape", action="halt", escape="on",
              reason="escape-switch", tier=tier,
              actions_log=s["actions_log"])
        _emit_summary(out, s, args.heartbeat)
        return 0

    # Apply gate: --apply is inert until the policy acknowledgement is given.
    # Checked before the lock is created so a blocked apply writes nothing.
    gate_ok, gate_info = _apply_gate(policy, args)
    if not gate_ok:
        s = _summary_base("dry-run", args.apply, tier, free_bytes,
                          probe_source, actions, False, cap,
                          _actions_log(actions, False, tier))
        _attach_policy_metadata(s, policy, policy_path, roots, cap, cap_source)
        s.update(gate_info)
        s["mode"] = "dry-run"
        s["apply_requested"] = True
        s["halted"] = True
        _emit(out, "apply_gate", state="blocked",
              reason=gate_info.get("apply_gate_reason"),
              env=gate_info.get("apply_gate_source"))
        _emit_summary(out, s, args.heartbeat)
        return 2

    # Concurrency lock: lock-held yields without touching roots.
    lock_parent = os.path.dirname(os.path.abspath(roots["lock"])) or "."
    try:
        os.makedirs(lock_parent, exist_ok=True)
        lock_fd = os.open(roots["lock"],
                          os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)
    except OSError as exc:
        s = _summary_base(mode, args.apply, tier, free_bytes, probe_source,
                          actions, False, cap,
                          _actions_log(actions, False, tier))
        _attach_policy_metadata(s, policy, policy_path, roots, cap, cap_source)
        s["skipped"] = "lock-open-error:%s" % exc
        _emit(out, "error", error=s["skipped"])
        _emit_summary(out, s, args.heartbeat)
        return 0
    try:
        try:
            fcntl.flock(lock_fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            s = _summary_base(mode, args.apply, tier, free_bytes, probe_source,
                              actions, False, cap,
                              _actions_log(actions, False, tier))
            _attach_policy_metadata(s, policy, policy_path, roots, cap, cap_source)
            s["skipped"] = "lock-held"
            _emit(out, "lock", state="held", path=roots["lock"])
            _emit_summary(out, s, args.heartbeat)
            return 0

        plans = []
        summary = {"missing_roots": 0, "roots_scanned": 0, "errors": 0}
        global SA_OUT
        SA_OUT = out
        if tier == "unknown":
            actions = {"transcripts_archive": False, "trim_backups": False,
                       "reclaim_session_git": False,
                       "delete_expired_archives": False}
        _plan_transcripts(policy, roots, now, tier, actions, plans, summary)
        _plan_backups(policy, roots, now, tier, actions, plans, summary)
        _plan_session_git(policy, roots, now, tier, actions, plans, summary)
        protection = _protected_allowlist(policy, policy_path)
        protected_hits = 0
        for item in plans:
            if item["action"] == "skip":
                continue
            protected_root = _is_protected_path(item["path"], protection)
            if protected_root:
                item["would_action"] = item["action"]
                item["action"] = "skip"
                item["reason"] = "protected-path:%s" % protected_root
                item["bytes"] = 0
                item["op"] = None
                protected_hits += 1
        cap_hits = _apply_cap(plans, cap, out)

        settle = float(policy.get("transcripts", {}).get(
            "settle_seconds", 1.0))
        if args.apply and not escape_on and settle > 0 and any(
                p["action"] != "skip" and p.get("op") == "transcript_archive"
                for p in plans):
            time.sleep(settle)

        reclaimed = 0
        action_count = 0
        for item in plans:
            if item["action"] == "skip":
                _emit_item(out, item, mode)
                continue
            if not args.apply:
                _emit_item(out, item, "dry-run", applied=None)
                continue
            try:
                if item["op"] == "transcript_archive":
                    ok, actual, detail = _apply_transcript_archive(
                        item, roots, now, settle)
                elif item["op"] == "delete_archive":
                    ok, actual, detail = _apply_delete_archive(item, roots, now)
                elif item["op"] == "delete_backup":
                    ok, actual, detail = _apply_delete_backup(item)
                elif item["op"] == "delete_session_git":
                    ok, actual, detail = _apply_delete_session_git(item)
                else:
                    ok, actual, detail = False, 0, "unknown-op"
            except Exception as exc:
                ok, actual, detail = False, 0, "apply-error:%s" % exc
            if not ok:
                item["action"] = "skip"
                item["reason"] = "apply-failed:%s" % detail
                item["bytes"] = 0
                _emit_item(out, item, "apply", applied=False)
                continue
            item["bytes"] = int(actual)
            item["reason"] = "%s:%s" % (item["reason"], detail)
            reclaimed += int(actual)
            action_count += 1
            _emit_item(out, item, "apply", applied=True)

        if not args.apply:
            reclaimed = sum(int(it["bytes"]) for it in plans
                            if it["action"] != "skip")
            action_count = sum(1 for it in plans if it["action"] != "skip")
        s = _summary_base(mode, args.apply, tier, free_bytes, probe_source,
                          actions, False, cap,
                          _actions_log(actions, False, tier))
        _attach_policy_metadata(s, policy, policy_path, roots, cap, cap_source)
        s.update(gate_info)
        s.update({
            "reclaimed_bytes": int(reclaimed),
            "actions": int(action_count),
            "skipped": sum(1 for it in plans if it["action"] == "skip"),
            "missing_roots": summary["missing_roots"],
            "roots_scanned": summary["roots_scanned"],
            "errors": summary["errors"],
            "items": len(plans),
            "now": int(now),
            "limit_hits": {
                "round_cap": int(cap_hits),
                "protected_paths": int(protected_hits),
                "total": int(cap_hits + protected_hits),
            },
        })
        _maybe_alert(s, policy, args, now)
        _emit_summary(out, s, args.heartbeat)
        if args.apply:
            try:
                _write_state_atomic(roots["state"], s)
            except OSError:
                pass
        return 0
    finally:
        try:
            fcntl.flock(lock_fd, fcntl.LOCK_UN)
        except OSError:
            pass
        os.close(lock_fd)


if __name__ == "__main__":
    sys.exit(main())
