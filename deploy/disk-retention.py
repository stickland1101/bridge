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
import calendar
import fcntl
import gzip
import hashlib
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
DEFAULT_ESCAPE_FILE = "~/.local/state/bridge/disk-retention.disabled"
DEFAULT_CAP_ENV = "BRIDGE_DISK_RETENTION_MAX_RECLAIM_BYTES"
DEFAULT_APPLY_ACK_ENV = "BRIDGE_DISK_RETENTION_APPLY_ACK"
DEFAULT_ALERT_COOLDOWN_SECONDS = 3600
DEFAULT_LANE_INBOX_ROOT = "~/.local/state/bridge/lane-inbox"
DEFAULT_SESSION_GIT_HISTORY_MAX_BYTES = 64 << 20
SNAPSHOT_NAME_RE = re.compile(r"^snapshot-[0-9]+\.json$")
HEX_RE = re.compile(r"^[0-9a-fA-F]{7,64}$")
DEFAULT_APPLY_MANIFEST_SCHEMA = "bridge-disk-retention-apply-manifest/v1"
DEFAULT_APPLY_MANIFEST_NAME = "disk-retention-apply-manifest.json"

# Apply is limited to this explicit reclaimable allowlist. Every entry carries
# an honest recovery class and a per-item rollback instruction persisted in
# the apply manifest before any data mutation. An unknown op is downgraded to
# skip/no-rollback-instruction and can never be executed by apply.
APPLY_ROLLBACK_BY_OP = {
    "transcript_archive": {
        "reversible": True,
        "recovery": "local-recoverable-from-archive",
        "rollback": (
            "restore the original plaintext from {path}.gz "
            "(gzip -dc {path}.gz > {path}); then append a compensating "
            "delete-archive record for {path}.gz to the archive index"),
    },
    "delete_archive": {
        "reversible": False,
        "recovery": "external-backup-only",
        "rollback": (
            "local delete is irreversible past archive_retention_days; "
            "restore {path} from the control-host backup/snapshot if audit "
            "needs it, then verify the archive index record"),
    },
    "delete_backup": {
        "reversible": False,
        "recovery": "external-backup-or-newer-retained-slot",
        "rollback": (
            "local delete of old backup {path} is irreversible; restore "
            "from the newest retained session-backup slot or off-host "
            "snapshot, or regenerate from live sessions if still available"),
    },
    "delete_session_git": {
        "reversible": False,
        "recovery": "regenerate-from-source-or-backup",
        "rollback": (
            "recreate {path} by re-running the session-git snapshot if the "
            "source repo still exists, otherwise restore from backup; "
            "the snapshot was verified settled/clean/merged-or-pushed"),
    },
    "delete_lane_inbox": {
        "reversible": False,
        "recovery": "db-mirror-or-external-backup",
        "rollback": (
            "restore settled lane directory {path} from the unified DB "
            "lane_inbox table or host backup if audit needs it"),
    },
    "prune_lane_events": {
        "reversible": False,
        "recovery": "external-db-backup-only",
        "rollback": (
            "aged/capped lane_events rows in {path} are irreversibly "
            "pruned; restore bridge.db from the latest backup/snapshot if "
            "audit needs the rows"),
    },
    "prune_lane_inbox": {
        "reversible": False,
        "recovery": "external-db-backup-only",
        "rollback": (
            "aged/capped lane_inbox rows in {path} are irreversibly "
            "pruned; restore bridge.db from the latest backup/snapshot if "
            "audit needs the rows"),
    },
    "checkpoint_wal": {
        "reversible": True,
        "recovery": "logical-data-preserved-in-db",
        "rollback": (
            "no row restore needed: checkpoint-wal merges/truncates the WAL "
            "for {path} while logical rows remain in bridge.db; restore the "
            "pre-checkpoint WAL copy only if a forensic backup was taken"),
    },
}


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
LI = _load_module("bridge_lane_inbox", "lane_inbox.py")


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
    li = policy.get("lane_inbox", {}) if policy else {}
    db = policy.get("bridge_db", {}) if policy else {}
    lane_inbox = (os.path.join(base, "lane-inbox") if base else
                  _expand(li.get("root", DEFAULT_LANE_INBOX_ROOT)))
    bridge_db = (os.path.join(base, "bridge.db") if base else
                 _expand(db.get("path", "~/.local/state/bridge/bridge.db")))
    index = args.index or _expand(
        tr.get("index_path", "~/.local/state/bridge/session-archive-index.jsonl"))
    lock = args.lock or _expand("~/.local/state/bridge/disk-retention.lock")
    state = args.state or _expand("~/.local/state/bridge/disk-retention-state.json")
    manifest = getattr(args, "apply_manifest", None) or os.path.join(
        os.path.dirname(os.path.abspath(state)), DEFAULT_APPLY_MANIFEST_NAME)
    return {"transcripts": acp, "pi": pi, "backups": backups,
            "session_git": git, "lane_inbox": lane_inbox,
            "bridge_db": bridge_db,
            "index": index, "lock": lock, "state": state,
            "manifest": manifest}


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
                "delete_expired_archives": False,
                "lane_inbox_cleanup": False,
                "bridge_db_maintenance": False}
    return {
        "transcripts_archive": bool(base.get("transcripts_archive", False)),
        "trim_backups": bool(base.get("trim_backups", False)),
        "reclaim_session_git": bool(base.get("reclaim_session_git", False)),
        "delete_expired_archives": bool(
            base.get("delete_expired_archives", False)),
        "lane_inbox_cleanup": bool(base.get("lane_inbox_cleanup", False)),
        "bridge_db_maintenance": bool(
            base.get("bridge_db_maintenance", False)),
    }


def _actions_log(actions, escape_on, tier):
    return ("tier=%s archive=%s trim_backups=%s reclaim_session_git=%s "
            "delete_expired_archives=%s lane_inbox_cleanup=%s "
            "bridge_db_maintenance=%s escape=%s"
            % (tier, actions["transcripts_archive"], actions["trim_backups"],
               actions["reclaim_session_git"],
               actions["delete_expired_archives"],
               actions["lane_inbox_cleanup"],
               actions["bridge_db_maintenance"],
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


def _read_session_git_doc(path):
    try:
        with open(path, "r", encoding="utf-8") as fh:
            doc = json.load(fh)
    except Exception as exc:
        return None, "uncertain-malformed-json:%s" % exc
    if not isinstance(doc, dict):
        return None, "uncertain-malformed-json:not-object"
    return doc, ""


def _snapshot_meta(doc):
    sid = doc.get("sid") if isinstance(doc.get("sid"), str) else ""
    trace = doc.get("trace") if isinstance(doc.get("trace"), str) else ""
    try:
        at = int(doc.get("at") or 0)
    except (TypeError, ValueError):
        at = 0
    return sid, trace, at


def _snapshot_age_hours(doc, st, now):
    """Conservative age: the younger of file mtime and the snapshot stamp."""
    age = max(0.0, (now - st.st_mtime) / 3600.0)
    if isinstance(doc, dict):
        try:
            at = float(doc.get("at") or 0)
        except (TypeError, ValueError):
            at = 0.0
        if at > 0:
            age = min(age, max(0.0, (now - at) / 3600.0))
    return age


def _snapshot_repo_problem(repo):
    """Reason a repo row is not provably clean/source-gone, or ''."""
    if not isinstance(repo, dict):
        return "uncertain-malformed-repo"
    if repo.get("dirty") is True:
        return "uncertain-dirty-worktree"
    path = repo.get("path")
    if not isinstance(path, str) or not path:
        return "uncertain-repo-path-missing"
    head = repo.get("head")
    if not isinstance(head, str) or not HEX_RE.match(head.strip()):
        return "uncertain-head-invalid"
    return ""


def _snapshot_source_gone(doc):
    """True when every recorded repo path is absent and every row is sane.

    Production shape: snapshots record executor isolation dirs such as
    /tmp/lane-* or /work/<lane>-*, which no longer exist on the control
    plane after the lease ends.  The snapshot itself is complete and clean;
    this is different from an unreadable/dirty worktree.  A missing repo path
    is only accepted when the row is clean and carries a well-formed head;
    otherwise the snapshot stays an uncertain recovery point.
    """
    if doc.get("dirty") is True:
        return False
    repos, why = _snapshot_repos(doc)
    if why or not repos:
        return False
    for repo in repos:
        if _snapshot_repo_problem(repo):
            return False
        if os.path.exists(repo["path"]):
            return False
    return True


def _classify_session_git_doc(doc, age_hours, cfg, integration_refs):
    if doc.get("dirty") is True:
        return "skip", "uncertain-dirty-worktree"
    repos, why = _snapshot_repos(doc)
    if why:
        return "skip", why
    missing = []
    for repo in repos:
        problem = _snapshot_repo_problem(repo)
        if problem:
            return "skip", problem
        path = repo["path"]
        if not os.path.isdir(path):
            missing.append(path)
            continue
        ok, detail = _repo_pushed_or_merged(
            path, repo.get("head"), repo.get("branch"), integration_refs)
        if not ok:
            return "skip", "%s:[%s]" % (detail, path)
    if age_hours < cfg["settled_after_hours"]:
        return "skip", "uncertain-not-settled:age=%.2fh<%gh" % (
            age_hours, cfg["settled_after_hours"])
    if missing:
        if len(missing) != len(repos):
            return "skip", "uncertain-partial-source-gone:[%s]" % (
                ",".join(missing[:3]))
        if not _snapshot_source_gone(doc):
            return "skip", "uncertain-source-gone"
        grace = float(cfg["source_gone_after_hours"])
        if age_hours < grace:
            return "skip", "uncertain-source-gone-grace:age=%.2fh<%gh" % (
                age_hours, grace)
        return "source-gone", "settled-source-gone:age=%.2fh>=%gh" % (
            age_hours, grace)
    return "candidate", "settled-clean-pushed-or-merged"


def _classify_session_git_file(path, now, cfg, integration_refs):
    st = os.lstat(path)
    age_hours = _snapshot_age_hours(None, st, now)
    doc, why = _read_session_git_doc(path)
    if why:
        return "skip", why, st, age_hours
    age_hours = _snapshot_age_hours(doc, st, now)
    state, reason = _classify_session_git_doc(
        doc, age_hours, cfg, integration_refs)
    return state, reason, st, age_hours


def _session_git_history_max_bytes(cfg):
    raw = cfg.get("history_max_bytes", DEFAULT_SESSION_GIT_HISTORY_MAX_BYTES)
    if isinstance(raw, bool):
        return DEFAULT_SESSION_GIT_HISTORY_MAX_BYTES
    try:
        val = int(raw)
    except (TypeError, ValueError):
        return DEFAULT_SESSION_GIT_HISTORY_MAX_BYTES
    if val < 0:
        return DEFAULT_SESSION_GIT_HISTORY_MAX_BYTES
    return val


def _session_git_limits(cfg):
    """Normalize every session-git policy key in one place.

    Callers (planner, classifier config, summary retention block) must all
    read policy through this function so a key has exactly one interpretation
    and one default.
    """
    cfg = cfg if isinstance(cfg, dict) else {}

    def number(key, default):
        raw = cfg.get(key, default)
        if isinstance(raw, bool):
            return float(default)
        try:
            return max(0.0, float(raw))
        except (TypeError, ValueError):
            return float(default)

    def integer(key, default, minimum=None):
        raw = cfg.get(key, default)
        if isinstance(raw, bool):
            val = int(default)
        else:
            try:
                val = int(raw)
            except (TypeError, ValueError):
                val = int(default)
        if minimum is not None and val < minimum:
            val = minimum
        return val

    refs = cfg.get("integration_refs")
    if not isinstance(refs, list) or not refs:
        refs = ["refs/remotes/origin/main", "refs/remotes/origin/beta",
                "refs/heads/main", "refs/heads/beta"]
    refs = [r for r in refs if isinstance(r, str) and r]
    if not refs:
        refs = ["refs/remotes/origin/main", "refs/remotes/origin/beta",
                "refs/heads/main", "refs/heads/beta"]
    return {
        "keep_per_session": integer("keep_per_session", 8, 0),
        "history_max_bytes": _session_git_history_max_bytes(cfg),
        "settled_after_hours": number("settled_after_hours", 24),
        "latest_max_age_hours": number("latest_max_age_hours", 72),
        "source_gone_after_hours": number("source_gone_after_hours", 168),
        "source_gone_keep_per_session": integer(
            "source_gone_keep_per_session", 1, 1),
        "session_max_age_hours": number("session_max_age_hours", 720),
        "integration_refs": refs,
    }


def _plan_session_git(policy, roots, now, tier, actions, plans, summary):
    cfg = policy.get("session_git", {})
    limits = _session_git_limits(cfg)
    keep = limits["keep_per_session"]
    history_max_bytes = limits["history_max_bytes"]
    settled_hours = limits["settled_after_hours"]
    latest_hours = limits["latest_max_age_hours"]
    source_gone_keep = limits["source_gone_keep_per_session"]
    session_max_age_hours = limits["session_max_age_hours"]
    integration_refs = limits["integration_refs"]
    c = {
        "settled_after_hours": settled_hours,
        "source_gone_after_hours": limits["source_gone_after_hours"],
    }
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
    sg = summary.setdefault("session_git", {})
    for key in ("files", "bytes", "protected_files", "protected_bytes",
                "candidate_files", "candidate_bytes", "deferred_files",
                "source_gone_files", "source_gone_bytes",
                "source_gone_candidate_files", "source_gone_candidate_bytes"):
        sg.setdefault(key, 0)
    sg.setdefault("skip_reasons", {})
    sg.update({
        "keep_per_session": keep,
        "history_max_bytes": history_max_bytes,
        "settled_after_hours": settled_hours,
        "latest_max_age_hours": latest_hours,
        "source_gone_after_hours": limits["source_gone_after_hours"],
        "source_gone_keep_per_session": source_gone_keep,
        "session_max_age_hours": session_max_age_hours,
    })

    def count_file(st, source_gone, protected, candidate):
        sg["files"] += 1
        sg["bytes"] += int(st.st_size)
        if source_gone:
            sg["source_gone_files"] += 1
            sg["source_gone_bytes"] += int(st.st_size)
        if protected:
            sg["protected_files"] += 1
            sg["protected_bytes"] += int(st.st_size)
        if candidate:
            sg["candidate_files"] += 1
            sg["candidate_bytes"] += int(st.st_size)
            if source_gone:
                sg["source_gone_candidate_files"] += 1
                sg["source_gone_candidate_bytes"] += int(st.st_size)

    def count_skip(reason):
        key = str(reason).split(":", 1)[0]
        sg["skip_reasons"][key] = sg["skip_reasons"].get(key, 0) + 1

    candidates = []
    try:
        entries = sorted(os.scandir(root), key=lambda e: e.name)
    except OSError as exc:
        summary["errors"] += 1
        _emit(SA_OUT, "error", data_class="session-git", root=root,
              error=str(exc))
        return

    sessions = {}
    latest_files = []
    for entry in entries:
        try:
            if entry.is_symlink():
                continue
            if entry.is_dir(follow_symlinks=False):
                try:
                    names = sorted(os.listdir(entry.path))
                except OSError:
                    continue
                hist_entries = []
                for name in names:
                    if not SNAPSHOT_NAME_RE.match(name):
                        continue
                    path = os.path.join(entry.path, name)
                    try:
                        st = os.lstat(path)
                    except OSError:
                        continue
                    if statmod.S_ISLNK(st.st_mode) \
                            or not statmod.S_ISREG(st.st_mode):
                        continue
                    hist_entries.append((name, path, st))
                sessions[entry.name] = hist_entries
            elif entry.is_file(follow_symlinks=False) \
                    and entry.name.endswith(".json") \
                    and not entry.name.startswith("."):
                latest_files.append((entry.name, entry.path,
                                     os.lstat(entry.path)))
        except OSError:
            continue

    # Root latest files are rewritten every sync cycle; a fresh one marks
    # the session in-flight even when its history dir was not touched.
    recent_keys = set()
    for name, path, st in latest_files:
        if (now - st.st_mtime) / 3600.0 >= settled_hours:
            continue
        doc, _ = _read_session_git_doc(path)
        if doc is None:
            continue
        sid, trace, _ = _snapshot_meta(doc)
        for key in (sid, trace, name[:-5]):
            if key:
                recent_keys.add(key)

    for name, hist_entries in sorted(sessions.items()):
        if not hist_entries:
            continue
        newest_name, newest_path, newest_st = hist_entries[-1]
        newest_doc, newest_why = _read_session_git_doc(newest_path)
        newest_age_h = _snapshot_age_hours(
            None if newest_why else newest_doc, newest_st, now)
        inflight = ""
        if newest_age_h < settled_hours:
            inflight = "keep-inflight-session:newest-age=%.2fh<%gh" % (
                newest_age_h, settled_hours)
        elif name in recent_keys:
            inflight = "keep-inflight-session:latest-writer-recent"
        elif newest_why:
            inflight = "keep-inflight-session:newest-%s" % newest_why
        elif newest_doc.get("dirty") is True:
            inflight = "keep-inflight-session:dirty"
        expired = (not inflight
                   and newest_age_h >= session_max_age_hours)
        source_gone = (newest_doc is not None
                       and _snapshot_source_gone(newest_doc))
        protected = set()
        if inflight:
            protected = {n for n, _, _ in hist_entries}
        elif source_gone:
            for n, _, _ in hist_entries[-source_gone_keep:]:
                protected.add(n)
        elif expired:
            # Expiry may shorten history but never removes the newest
            # recovery point: one snapshot per session always survives.
            protected.add(newest_name)
        elif keep > 0:
            # Newest-first contiguous protection: keep at most keep
            # snapshots AND at most history_max_bytes total (always keep
            # the newest snapshot even if it alone exceeds the budget).
            kept = 0
            kept_bytes = 0
            for n, _, st in reversed(hist_entries):
                if kept >= keep:
                    break
                if kept > 0 and history_max_bytes > 0 \
                        and kept_bytes + st.st_size > history_max_bytes:
                    break
                protected.add(n)
                kept += 1
                kept_bytes += st.st_size
        if not protected:
            # keep_per_session=0 disables the count cap, not the recovery
            # point: the newest snapshot always survives.
            protected.add(newest_name)
        for n, path, st in hist_entries:
            if n in protected:
                if inflight:
                    reason = inflight
                elif source_gone:
                    reason = "keep-newest-source-gone:%d" % source_gone_keep
                elif expired:
                    reason = "keep-newest-expired-session"
                else:
                    reason = "keep-newest-per-session:%d" % keep
                count_file(st, source_gone, True, False)
                _add_item(plans, "session-git", path, "skip", 0, reason,
                          mtime_ns=st.st_mtime_ns)
                continue
            state, reason, st, _ = _classify_session_git_file(
                path, now, c, integration_refs)
            mtime_ns = st.st_mtime_ns
            file_source_gone = (state == "source-gone"
                                or reason.startswith("uncertain-source-gone"))
            if state in ("candidate", "source-gone"):
                count_file(st, file_source_gone, False, True)
                if actions["reclaim_session_git"]:
                    candidates.append({
                        "data_class": "session-git", "path": path,
                        "action": "reclaim-session-git",
                        "bytes": int(st.st_size), "reason": reason,
                        "op": "delete_session_git",
                        "meta": {"st": st}, "mtime_ns": mtime_ns,
                    })
                else:
                    sg["deferred_files"] += 1
                    _add_item(plans, "session-git", path, "skip", 0,
                              "defer-tier-%s-would-reclaim-session-git"
                              % tier, mtime_ns=mtime_ns)
            else:
                count_file(st, file_source_gone, False, False)
                count_skip(reason)
                _add_item(plans, "session-git", path, "skip", 0,
                          reason, mtime_ns=mtime_ns)

    for name, path, st in latest_files:
        age_hours = _snapshot_age_hours(None, st, now)
        if age_hours < latest_hours:
            count_file(st, False, True, False)
            _add_item(plans, "session-git", path, "skip", 0,
                      "keep-latest:age=%.2fh<%gh" % (age_hours, latest_hours),
                      mtime_ns=st.st_mtime_ns)
            continue
        doc, why = _read_session_git_doc(path)
        if why:
            count_file(st, False, False, False)
            count_skip(why)
            _add_item(plans, "session-git", path, "skip", 0, why,
                      mtime_ns=st.st_mtime_ns)
            continue
        age_hours = _snapshot_age_hours(doc, st, now)
        if doc.get("dirty") is True:
            count_file(st, False, False, False)
            count_skip("uncertain-dirty-worktree")
            _add_item(plans, "session-git", path, "skip", 0,
                      "uncertain-dirty-worktree", mtime_ns=st.st_mtime_ns)
            continue
        sid, trace, at = _snapshot_meta(doc)
        hist_entries = (sessions.get(sid) or sessions.get(trace)
                        or sessions.get(name[:-5]) or [])
        redundant = False
        if hist_entries:
            newest_doc, newest_why = _read_session_git_doc(
                hist_entries[-1][1])
            if newest_why or newest_doc is None \
                    or newest_doc.get("dirty") is True:
                count_file(st, False, True, False)
                _add_item(plans, "session-git", path, "skip", 0,
                          "keep-latest-session:newest-uncertain",
                          mtime_ns=st.st_mtime_ns)
                continue
            _, _, newest_at = _snapshot_meta(newest_doc)
            if at > 0 and newest_at > 0:
                redundant = newest_at >= at
            else:
                # Legacy snapshots may omit "at": compare mtimes instead.
                redundant = hist_entries[-1][2].st_mtime >= st.st_mtime
            if not redundant:
                # The root latest is newer than history: it is the recovery
                # point, so age alone never makes it a deletion candidate.
                count_file(st, _snapshot_source_gone(doc), True, False)
                _add_item(plans, "session-git", path, "skip", 0,
                          "keep-latest-session:newest-recovery-point",
                          mtime_ns=st.st_mtime_ns)
                continue
        else:
            # Orphan latest is the only recovery point for this session.
            count_file(st, _snapshot_source_gone(doc), True, False)
            _add_item(plans, "session-git", path, "skip", 0,
                      "keep-latest-orphan:recovery-point",
                      mtime_ns=st.st_mtime_ns)
            continue
        state, reason, st, _ = _classify_session_git_file(
            path, now, c, integration_refs)
        file_source_gone = state == "source-gone"
        if state in ("candidate", "source-gone"):
            count_file(st, file_source_gone, False, True)
            if redundant:
                reason = "%s:latest-redundant-history-newer" % reason
            if actions["reclaim_session_git"]:
                candidates.append({
                    "data_class": "session-git", "path": path,
                    "action": "reclaim-session-git",
                    "bytes": int(st.st_size), "reason": reason,
                    "op": "delete_session_git",
                    "meta": {"st": st}, "mtime_ns": st.st_mtime_ns,
                })
            else:
                sg["deferred_files"] += 1
                _add_item(plans, "session-git", path, "skip", 0,
                          "defer-tier-%s-would-reclaim-session-git"
                          % tier, mtime_ns=st.st_mtime_ns)
        else:
            count_file(st, file_source_gone, False, False)
            count_skip(reason)
            _add_item(plans, "session-git", path, "skip", 0, reason,
                      mtime_ns=st.st_mtime_ns)

    candidates.sort(key=lambda x: (x["mtime_ns"], x["path"]))
    plans.extend(candidates)


def _resolve_bridge_bin(policy, args):
    dbcfg = policy.get("bridge_db", {}) if isinstance(policy, dict) else {}
    env_name = str(dbcfg.get("bridge_bin_env") or "BRIDGE_BIN")
    for cand in (args.bridge_bin, os.environ.get(env_name),
                 dbcfg.get("bridge_bin"), shutil.which("bridge"),
                 _expand("~/.local/bin/bridge")):
        if isinstance(cand, str) and cand.strip():
            cand = _expand(cand.strip())
            if os.path.isabs(cand) or os.path.sep in cand:
                if os.path.isfile(cand) and os.access(cand, os.X_OK):
                    return cand
            else:
                found = shutil.which(cand)
                if found:
                    return found
    return ""


def _run_bridge_db_json(bridge_bin, db_path, subargs, timeout=90):
    if not bridge_bin:
        return None, "bridge-bin-missing"
    cmd = [bridge_bin, "db", "-db", db_path] + list(subargs)
    try:
        proc = subprocess.run(cmd, stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, text=True,
                              timeout=timeout, check=False)
    except (OSError, subprocess.SubprocessError) as exc:
        return None, "cli-exec-error:%s" % exc
    if proc.returncode != 0:
        detail = (proc.stderr or proc.stdout or "").strip().splitlines()
        return None, "cli-rc=%d:%s" % (
            proc.returncode, detail[-1] if detail else "no-output")
    try:
        doc = json.loads(proc.stdout)
    except Exception as exc:
        return None, "cli-json-error:%s" % exc
    if not isinstance(doc, dict) or not doc.get("ok", False):
        return None, "cli-not-ok"
    return doc, ""


def _lane_inbox_entries(lane_dir):
    """Fail-closed snapshot of one lane directory; (ok, reason, files, bytes)."""
    try:
        names = sorted(os.listdir(lane_dir))
    except OSError as exc:
        return False, "dir-read-error:%s" % exc, [], 0
    files, total = [], 0
    for name in names:
        path = os.path.join(lane_dir, name)
        try:
            st = os.lstat(path)
        except OSError as exc:
            return False, "stat-error:%s" % exc, [], 0
        if name.startswith("."):
            if not statmod.S_ISREG(st.st_mode):
                return False, "uncertain-hidden-non-regular:%s" % name, [], 0
            files.append({"name": name, "size": st.st_size,
                          "ino": st.st_ino, "mtime_ns": st.st_mtime_ns})
            total += st.st_size
            continue
        if statmod.S_ISLNK(st.st_mode) or not statmod.S_ISREG(st.st_mode):
            return False, "uncertain-non-regular-entry:%s" % name, [], 0
        if not LI.EVENT_RE.match(name):
            return False, "uncertain-unknown-entry:%s" % name, [], 0
        files.append({"name": name, "size": st.st_size,
                      "ino": st.st_ino, "mtime_ns": st.st_mtime_ns})
        total += st.st_size
    return True, "", files, total


def _plan_lane_inbox(policy, roots, now, tier, actions, plans, summary):
    root = roots["lane_inbox"]
    if not os.path.exists(root):
        return
    if os.path.islink(root) or not os.path.isdir(root):
        summary["errors"] += 1
        _emit(SA_OUT, "error", data_class="lane-inbox", root=root,
              error="not-directory-or-symlink")
        return
    summary["roots_scanned"] += 1
    cfg = policy.get("lane_inbox", {}) if isinstance(policy, dict) else {}
    settle_hours = float(cfg.get("settled_after_hours", 72))
    alert_cfg = policy.get("alerts", {}) if isinstance(policy, dict) else {}
    alert_lanes = set(cfg.get("alert_lanes") or [])
    if isinstance(alert_cfg, dict) and alert_cfg.get("lane_id"):
        alert_lanes.add(str(alert_cfg.get("lane_id")))
    for lane_id in LI.list_lanes(root):
        lane_dir = os.path.join(root, lane_id)
        if lane_id in alert_lanes:
            _add_item(plans, "lane-inbox", lane_dir, "skip", 0,
                      "alert-lane:retained")
            continue
        try:
            info = LI.load_lane(root, lane_id)
        except Exception as exc:
            _add_item(plans, "lane-inbox", lane_dir, "skip", 0,
                      "uncertain-load-error:%s" % exc)
            continue
        if not info["events"]:
            _add_item(plans, "lane-inbox", lane_dir, "skip", 0,
                      "uncertain-no-events:keep")
            continue
        # Pin the stat identity the classification below is based on. A
        # same-name rewrite between load_lane and the delete snapshot changes
        # mtime even when seq/kind look unchanged.
        base_stats = {}
        for ev in info["events"]:
            try:
                st = os.lstat(ev["_path"])
            except OSError as exc:
                base_stats = None
                _add_item(plans, "lane-inbox", lane_dir, "skip", 0,
                          "uncertain-stat-error:%s" % exc)
                break
            base_stats[ev["_file"]] = (st.st_ino, st.st_size, st.st_mtime_ns)
        if base_stats is None:
            continue
        if info["gaps"] or info["duplicates"] or info["malformed"]:
            why = []
            if info["gaps"]:
                why.append("gap=%s" % info["gaps"][:5])
            if info["duplicates"]:
                why.append("duplicates=%d" % len(info["duplicates"]))
            if info["malformed"]:
                why.append("malformed=%d" % len(info["malformed"]))
            _add_item(plans, "lane-inbox", lane_dir, "skip", 0,
                      "uncertain-incomplete-lane:%s" % ";".join(why))
            continue
        last = info["events"][-1]
        if last.get("kind") != "done":
            _add_item(plans, "lane-inbox", lane_dir, "skip", 0,
                      "unsettled-lane:last-kind=%s" % last.get("kind"))
            continue
        decision, detail = LI.classify(last, tasks={})
        if decision != "done":
            _add_item(plans, "lane-inbox", lane_dir, "skip", 0,
                      "uncertain-done-fields:%s" % detail)
            continue
        ok, why, files, total = _lane_inbox_entries(lane_dir)
        if not ok:
            _add_item(plans, "lane-inbox", lane_dir, "skip", 0, why)
            continue
        # The snapshot above is what apply will revalidate against. Re-read the
        # lane now: an event that landed between load_lane and the snapshot
        # would otherwise be deleted without ever being classified.
        try:
            again = LI.load_lane(root, lane_id)
        except Exception as exc:
            _add_item(plans, "lane-inbox", lane_dir, "skip", 0,
                      "uncertain-reread-error:%s" % exc)
            continue
        snap = {rec["name"]: rec for rec in files}
        changed = bool(again["gaps"] or again["duplicates"]
                       or again["malformed"]
                       or again["events"] != info["events"])
        if not changed:
            for ev in again["events"]:
                rec = snap.get(ev["_file"])
                try:
                    st = os.lstat(ev["_path"])
                except OSError:
                    changed = True
                    break
                if rec is None or base_stats.get(ev["_file"]) != (
                        st.st_ino, st.st_size, st.st_mtime_ns) or (
                        rec["ino"], rec["size"], rec["mtime_ns"]) != (
                        st.st_ino, st.st_size, st.st_mtime_ns):
                    changed = True
                    break
        if changed:
            _add_item(plans, "lane-inbox", lane_dir, "skip", 0,
                      "changed-during-scan:keep")
            continue
        mtimes = [rec["mtime_ns"] for rec in files
                  if not rec["name"].startswith(".")]
        if not mtimes:
            _add_item(plans, "lane-inbox", lane_dir, "skip", 0,
                      "uncertain-no-event-mtime:keep")
            continue
        latest_ns = max(mtimes)
        age_hours = max(0.0, (now - latest_ns / 1e9) / 3600.0)
        if age_hours < settle_hours:
            _add_item(plans, "lane-inbox", lane_dir, "skip", 0,
                      "recent-done:age=%.2fh<%gh" % (age_hours, settle_hours))
            continue
        if not actions.get("lane_inbox_cleanup", False):
            _add_item(plans, "lane-inbox", lane_dir, "skip", 0,
                      "defer-tier-%s-lane-inbox-cleanup" % tier)
            continue
        plans.append({
            "data_class": "lane-inbox", "path": lane_dir,
            "action": "delete-lane-inbox", "bytes": int(total),
            "reason": "settled-done-lane:age=%.2fh>=%gh:events=%d"
                      % (age_hours, settle_hours, len(info["events"])),
            "op": "delete_lane_inbox",
            "meta": {"lane_id": lane_id, "files": files,
                     "root": root,
                     "max_seq": int(info["events"][-1]["seq"]),
                     "event_count": len(info["events"]),
                     "latest_mtime_ns": int(latest_ns)},
            "mtime_ns": int(latest_ns),
        })


def _plan_bridge_db(policy, roots, tier, actions, plans, summary, args):
    db_path = roots["bridge_db"]
    if not os.path.isfile(db_path):
        return
    summary["roots_scanned"] += 1
    dbcfg = policy.get("bridge_db", {}) if isinstance(policy, dict) else {}
    lecfg = dbcfg.get("lane_events", {}) if isinstance(dbcfg, dict) else {}
    if not isinstance(lecfg, dict):
        lecfg = {}
    try:
        max_age_days = max(0, int(lecfg.get("max_age_days", 30)))
    except (TypeError, ValueError):
        max_age_days = 30
    try:
        max_rows = max(0, int(lecfg.get("max_rows", 200000)))
    except (TypeError, ValueError):
        max_rows = 200000
    wal_mode = str(dbcfg.get("wal_checkpoint_mode") or "TRUNCATE")
    bridge_bin = _resolve_bridge_bin(policy, args)
    doc, err = _run_bridge_db_json(
        bridge_bin, db_path,
        ["prune-lane-events", "-max-age-days", str(max_age_days),
         "-max-rows", str(max_rows), "-dry-run", "-json"])
    if err:
        summary["errors"] += 1
        _emit(SA_OUT, "error", data_class="bridge-db-lane-events",
              root=db_path, error=err)
        _add_item(plans, "bridge-db-lane-events", db_path, "skip", 0,
                  "bridge-db-inspect-failed:%s" % err)
    else:
        pr = doc.get("prune") if isinstance(doc.get("prune"), dict) else {}
        deleted = int(pr.get("deleted_total") or 0)
        bytes_est = int(pr.get("bytes_estimated") or 0)
        if deleted > 0:
            if actions.get("bridge_db_maintenance", False):
                plans.append({
                    "data_class": "bridge-db-lane-events", "path": db_path,
                    "action": "prune-lane-events",
                    "bytes": max(0, bytes_est),
                    "reason": "lane-events:age=%d:cap=%d:cutoff_ms=%s"
                              % (int(pr.get("deleted_by_age") or 0),
                                 int(pr.get("deleted_by_cap") or 0),
                                 pr.get("cutoff_ms")),
                    "op": "prune_lane_events",
                    "meta": {"max_age_days": max_age_days,
                             "max_rows": max_rows,
                             "dry": pr},
                    "mtime_ns": 0,
                })
            else:
                _add_item(plans, "bridge-db-lane-events", db_path, "skip",
                          max(0, bytes_est),
                          "defer-tier-%s-bridge-db-maintenance" % tier)
    licfg = dbcfg.get("lane_inbox", {}) if isinstance(dbcfg, dict) else {}
    if not isinstance(licfg, dict):
        licfg = {}
    try:
        li_max_age_days = max(0, int(licfg.get("max_age_days", 30)))
    except (TypeError, ValueError):
        li_max_age_days = 30
    try:
        li_max_rows = max(0, int(licfg.get("max_rows", 200000)))
    except (TypeError, ValueError):
        li_max_rows = 200000
    doc, err = _run_bridge_db_json(
        bridge_bin, db_path,
        ["prune-lane-inbox", "-max-age-days", str(li_max_age_days),
         "-max-rows", str(li_max_rows), "-dry-run", "-json"])
    if err:
        summary["errors"] += 1
        _emit(SA_OUT, "error", data_class="bridge-db-lane-inbox",
              root=db_path, error=err)
        _add_item(plans, "bridge-db-lane-inbox", db_path, "skip", 0,
                  "bridge-db-inspect-failed:%s" % err)
    else:
        pr = doc.get("prune") if isinstance(doc.get("prune"), dict) else {}
        deleted = int(pr.get("deleted_total") or 0)
        bytes_est = int(pr.get("bytes_estimated") or 0)
        if deleted > 0:
            if actions.get("bridge_db_maintenance", False):
                plans.append({
                    "data_class": "bridge-db-lane-inbox", "path": db_path,
                    "action": "prune-lane-inbox",
                    "bytes": max(0, bytes_est),
                    "reason": "lane-inbox:age=%d:cap=%d:cutoff_ms=%s"
                              % (int(pr.get("deleted_by_age") or 0),
                                 int(pr.get("deleted_by_cap") or 0),
                                 pr.get("cutoff_ms")),
                    "op": "prune_lane_inbox",
                    "meta": {"max_age_days": li_max_age_days,
                             "max_rows": li_max_rows,
                             "dry": pr},
                    "mtime_ns": 0,
                })
            else:
                _add_item(plans, "bridge-db-lane-inbox", db_path, "skip",
                          max(0, bytes_est),
                          "defer-tier-%s-bridge-db-maintenance" % tier)
    doc, err = _run_bridge_db_json(
        bridge_bin, db_path,
        ["checkpoint-wal", "-wal-mode", wal_mode, "-dry-run", "-json"])
    if err:
        summary["errors"] += 1
        _emit(SA_OUT, "error", data_class="bridge-db-wal",
              root=db_path, error=err)
        _add_item(plans, "bridge-db-wal", db_path, "skip", 0,
                  "bridge-db-inspect-failed:%s" % err)
    else:
        cp = doc.get("checkpoint") if isinstance(doc.get("checkpoint"), dict) else {}
        wal_bytes = int(cp.get("wal_bytes_before") or 0)
        if wal_bytes > 0:
            if actions.get("bridge_db_maintenance", False):
                plans.append({
                    "data_class": "bridge-db-wal", "path": db_path,
                    "action": "checkpoint-wal",
                    "bytes": wal_bytes,
                    "reason": "wal-bytes=%d:mode=%s" % (wal_bytes, wal_mode),
                    "op": "checkpoint_wal",
                    "meta": {"wal_mode": wal_mode, "dry": cp},
                    "mtime_ns": 0,
                })
            else:
                _add_item(plans, "bridge-db-wal", db_path, "skip",
                          wal_bytes,
                          "defer-tier-%s-bridge-db-maintenance" % tier)


def _apply_delete_lane_inbox(item):
    lane_dir = item["path"]
    meta = item.get("meta") or {}
    root = meta.get("root") or os.path.dirname(lane_dir)
    lane_id = meta.get("lane_id") or os.path.basename(lane_dir)
    if os.path.islink(lane_dir) or not os.path.isdir(lane_dir):
        return False, 0, "changed-before-rmtree"
    ok, why, files, total = _lane_inbox_entries(lane_dir)
    if not ok:
        return False, 0, "candidate-revalidation-failed:%s" % why
    expected = meta.get("files")
    if isinstance(expected, list) and files != expected:
        return False, 0, "changed-before-rmtree"
    # Revalidate seq/mtime after the snapshot and immediately before the
    # delete: a new event or same-name rewrite in that window must skip.
    try:
        again = LI.load_lane(root, lane_id)
    except Exception as exc:
        return False, 0, "candidate-revalidation-failed:%s" % exc
    events = again.get("events") or []
    max_seq = int(events[-1].get("seq") or 0) if events else 0
    if (again.get("gaps") or again.get("duplicates")
            or again.get("malformed")
            or max_seq != int(meta.get("max_seq") or 0)
            or len(events) != int(meta.get("event_count") or 0)):
        return False, 0, "changed-before-rmtree"
    snap = {rec["name"]: rec for rec in files}
    for ev in events:
        rec = snap.get(ev.get("_file"))
        try:
            st = os.lstat(ev["_path"])
        except OSError as exc:
            return False, 0, "candidate-revalidation-failed:%s" % exc
        if rec is None or (rec["ino"], rec["size"], rec["mtime_ns"]) != (
                st.st_ino, st.st_size, st.st_mtime_ns):
            return False, 0, "changed-before-rmtree"
    mtimes = [rec["mtime_ns"] for rec in files
              if not rec["name"].startswith(".")]
    if mtimes and meta.get("latest_mtime_ns") is not None \
            and max(mtimes) != int(meta["latest_mtime_ns"]):
        return False, 0, "changed-before-rmtree"
    try:
        shutil.rmtree(lane_dir)
        SA._fsync_dir(root or ".")
    except OSError as exc:
        return False, 0, "rmtree-error:%s" % exc
    return True, int(total), "deleted-lane-inbox"


def _apply_prune_lane_events(item, policy, args):
    meta = item.get("meta") or {}
    db_path = item["path"]
    bridge_bin = _resolve_bridge_bin(policy, args)
    doc, err = _run_bridge_db_json(
        bridge_bin, db_path,
        ["prune-lane-events", "-max-age-days", str(meta.get("max_age_days", 30)),
         "-max-rows", str(meta.get("max_rows", 200000)), "-json"])
    if err:
        return False, 0, err
    pr = doc.get("prune") if isinstance(doc.get("prune"), dict) else {}
    actual = int(pr.get("bytes_estimated") or 0)
    return True, actual, "pruned-lane-events:%s" % int(pr.get("deleted_total") or 0)


def _apply_prune_lane_inbox(item, policy, args):
    meta = item.get("meta") or {}
    db_path = item["path"]
    bridge_bin = _resolve_bridge_bin(policy, args)
    doc, err = _run_bridge_db_json(
        bridge_bin, db_path,
        ["prune-lane-inbox", "-max-age-days", str(meta.get("max_age_days", 30)),
         "-max-rows", str(meta.get("max_rows", 200000)), "-json"])
    if err:
        return False, 0, err
    pr = doc.get("prune") if isinstance(doc.get("prune"), dict) else {}
    actual = int(pr.get("bytes_estimated") or 0)
    return True, actual, "pruned-lane-inbox:%s" % int(pr.get("deleted_total") or 0)


def _apply_checkpoint_wal(item, policy, args):
    meta = item.get("meta") or {}
    db_path = item["path"]
    mode = str(meta.get("wal_mode") or "TRUNCATE")
    bridge_bin = _resolve_bridge_bin(policy, args)
    doc, err = _run_bridge_db_json(
        bridge_bin, db_path,
        ["checkpoint-wal", "-wal-mode", mode, "-json"])
    if err:
        return False, 0, err
    cp = doc.get("checkpoint") if isinstance(doc.get("checkpoint"), dict) else {}
    if int(cp.get("busy") or 0) > 0:
        return False, 0, "wal-checkpoint-busy"
    planned = int(item.get("bytes") or 0)
    after = int(cp.get("wal_bytes_after") or 0)
    actual = max(0, planned - after)
    return True, actual, "wal-checkpoint:%s" % mode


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


def _watermark_projection(free_bytes, planned_bytes, cap_bytes, low_gib,
                          critical_gib, applied=False, cap_hits=0,
                          missing_roots=0, errors=0):
    """Project one round against the 9.5/8.5 GiB watermark from real rows.

    ``planned_bytes`` is the uncapped sum of selected item bytes and
    ``cap_bytes`` is the cap actually enforced.  The result is explicitly a
    projection (measured free + this round's capped plan), not a claim that
    those bytes were reclaimed.  It answers the operational question the
    summary alone did not: after this round, how far is the disk still from
    the low watermark, and how many further capped rounds are needed?
    """
    try:
        low = int(float(low_gib) * GIB)
        crit = int(float(critical_gib) * GIB)
    except (TypeError, ValueError):
        low, crit = int(9.5 * GIB), int(8.5 * GIB)
    if free_bytes is None:
        return {
            "known": False,
            "basis": "no-measured-free-bytes",
            "low_target_bytes": low,
            "critical_target_bytes": crit,
            "blockers": ["free-bytes-unknown"],
            "next_round_required": None,
        }
    free = max(0, int(free_bytes))
    planned = max(0, int(planned_bytes or 0))
    cap = None if cap_bytes is None else max(0, int(cap_bytes))
    reclaimable = planned if cap is None else min(planned, cap)
    projected = free + reclaimable
    remaining_low = max(0, low - projected)
    remaining_crit = max(0, crit - projected)

    def rounds_needed(remaining):
        if remaining <= 0:
            return 0
        if cap is None or cap <= 0:
            return None
        return (remaining + cap - 1) // cap

    blockers = []
    if projected < low:
        if cap is not None and planned > cap:
            blockers.append("round-cap")
        else:
            blockers.append("insufficient-reclaimable")
        if missing_roots:
            blockers.append("missing-roots")
        if errors:
            blockers.append("plan-errors")
    if not applied:
        blockers.append("apply-not-requested")
    return {
        "known": True,
        "basis": "measured-free+selected-plan-bytes-after-round-cap",
        "free_bytes": free,
        "planned_reclaim_bytes": planned,
        "reclaimable_this_round_bytes": reclaimable,
        "cap_bytes": cap,
        "cap_hits": int(cap_hits),
        "projected_free_bytes": projected,
        "low_target_bytes": low,
        "critical_target_bytes": crit,
        "deficit_to_low_bytes": max(0, low - free),
        "deficit_to_critical_bytes": max(0, crit - free),
        "projected_deficit_to_low_bytes": remaining_low,
        "projected_deficit_to_critical_bytes": remaining_crit,
        "rounds_to_low": rounds_needed(remaining_low),
        "rounds_to_critical": rounds_needed(remaining_crit),
        "single_round_can_reach_low": projected >= low,
        "single_round_can_reach_critical": projected >= crit,
        "next_round_required": projected < low,
        "blockers": blockers,
    }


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


def _manifest_identity(items):
    ident = []
    for item in items or []:
        if item.get("action") == "skip":
            continue
        ident.append((
            str(item.get("data_class") or ""),
            str(item.get("path") or ""),
            str(item.get("action") or ""),
            int(item.get("bytes") or 0),
        ))
    return sorted(ident)


def _manifest_plan_sha256(items):
    payload = json.dumps(_manifest_identity(items), ensure_ascii=False,
                         separators=(",", ":"))
    return hashlib.sha256(payload.encode("utf-8")).hexdigest()


def _manifest_item_record(item):
    op = item.get("op") or ""
    spec = APPLY_ROLLBACK_BY_OP.get(op) or {}
    path = str(item.get("path") or "")
    return {
        "data_class": item.get("data_class"),
        "path": path,
        "action": item.get("action"),
        "bytes": int(item.get("bytes") or 0),
        "reason": item.get("reason"),
        "reclaimable": True,
        "reversible": bool(spec.get("reversible", False)),
        "recovery": spec.get("recovery", "unknown"),
        "rollback": str(spec.get("rollback", "")).replace("{path}", path),
        "applied": None,
        "actual_bytes": 0,
        "detail": "planned",
    }


def _manifest_safety(plans, rollback_missing=0):
    counts = {
        "in_flight": 0,
        "uncertain": 0,
        "protected": 0,
        "round_cap": 0,
        "not_expired": 0,
        "gate_blocked": 0,
        "other_skipped": 0,
        "rollback_missing": int(rollback_missing),
    }
    for item in plans:
        if item.get("action") != "skip":
            continue
        reason = str(item.get("reason") or "")
        if reason.startswith("in-flight") or reason.startswith("skip-inflight"):
            counts["in_flight"] += 1
        elif "uncertain" in reason:
            counts["uncertain"] += 1
        elif reason.startswith("protected-path"):
            counts["protected"] += 1
        elif reason.startswith("round-cap"):
            counts["round_cap"] += 1
        elif reason.startswith("not-expired") or \
                reason.startswith("archive-retention-not-expired"):
            counts["not_expired"] += 1
        elif reason.startswith("gate-blocked"):
            counts["gate_blocked"] += 1
        else:
            counts["other_skipped"] += 1
    return counts


def _manifest_summary(items, planned_bytes, applied_count=0,
                      applied_bytes=0, failed_count=0, skipped_count=0,
                      cap_hits=0, protected_hits=0, rollback_missing=0):
    return {
        "planned_count": len(items),
        "planned_bytes": int(planned_bytes),
        "applied_count": int(applied_count),
        "applied_bytes": int(applied_bytes),
        "failed_count": int(failed_count),
        "reclaimed_bytes": int(applied_bytes),
        "bytes_delta": int(applied_bytes) - int(planned_bytes),
        "skipped_count": int(skipped_count),
        "round_cap_hits": int(cap_hits),
        "protected_hits": int(protected_hits),
        "rollback_missing": int(rollback_missing),
    }


def _manifest_doc(policy_path, mode, phase, tier, now, items, plan_sha256,
                  reconcile, safety, summary):
    return {
        "schema": DEFAULT_APPLY_MANIFEST_SCHEMA,
        "ts": int(now),
        "ts_iso": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(int(now))),
        "mode": mode,
        "phase": phase,
        "tier": tier,
        "policy": policy_path,
        "plan_sha256": plan_sha256,
        "items": items,
        "summary": summary,
        "reconcile": reconcile,
        "safety": safety,
        "rollback_note": (
            "apply only executes the policy reclaimable allowlist; every "
            "item carries recovery and rollback instructions; unknown ops "
            "are downgraded to skip/no-rollback-instruction before apply"),
    }


def _load_manifest_file(path):
    try:
        with open(path, "r", encoding="utf-8") as fh:
            doc = json.load(fh)
    except FileNotFoundError:
        return None, "missing"
    except Exception as exc:
        return None, "unreadable:%s" % exc
    if not isinstance(doc, dict):
        return None, "invalid:not-object"
    if doc.get("schema") != DEFAULT_APPLY_MANIFEST_SCHEMA:
        return None, "schema-mismatch"
    return doc, ""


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
        "watermark_projection": s.get("watermark_projection"),
        "retention_source": (s.get("retention") or {}).get("source"),
        "shadow_exit_date": (s.get("shadow") or {}).get("exit_date"),
        "shadow_owner": (s.get("shadow") or {}).get("owner"),
        "limit_hits": s.get("limit_hits"),
        "manifest_path": s.get("manifest_path"),
        "plan_sha256": s.get("plan_sha256"),
    }


def _write_shadow_records(path, policy, tier, now, plans, mode="dry-run",
                          projection=None):
    """Persist the dry-run would-delete list + amount (shadow records).

    The shadow mode has an explicit exit: policy.shadow.exit_date and
    policy.shadow.cutover_condition; until then each dry-run round records
    exactly what apply would delete, with checkable per-item bytes/reasons.
    """
    parent = os.path.dirname(os.path.abspath(path)) or "."
    os.makedirs(parent, exist_ok=True)
    would = []
    total = 0
    for item in plans:
        if item.get("action") == "skip":
            continue
        nbytes = int(item.get("bytes") or 0)
        total += nbytes
        would.append({"data_class": item.get("data_class"),
                      "path": item.get("path"),
                      "action": item.get("action"),
                      "bytes": nbytes,
                      "reason": item.get("reason")})
    shadow = (policy or {}).get("shadow", {}) if isinstance(policy, dict) else {}
    doc = {
        "schema": "bridge-disk-retention-shadow/v1",
        "ts": int(now),
        "ts_iso": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(int(now))),
        "mode": mode,
        "tier": tier,
        "would_delete": would,
        "would_delete_count": len(would),
        "would_reclaim_bytes": int(total),
        "watermark_projection": projection,
        "exit_date": shadow.get("exit_date", "2026-12-28"),
        "verify_within_hours": int(shadow.get("verify_within_hours", 24)),
        "halt_rollback_within_hours": int(
            shadow.get("halt_rollback_within_hours", 24)),
        "cutover_condition": shadow.get("cutover_condition", ""),
        "owner": shadow.get("owner", "keeper/main-session"),
        "policy_source": shadow.get("records_path", path),
    }
    _write_state_atomic(path, doc)
    return doc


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


def _shadow_exit_state(policy, now):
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
    doc["expired"] = bool(now is not None and float(now) >= expires_at)
    return doc


def _attach_policy_metadata(s, policy, policy_path, roots, cap, cap_source,
                            now=None):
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
        glimits = _session_git_limits(gcfg)
        retention.update({
            "roots": {k: roots[k] for k in
                      ("transcripts", "pi", "backups", "session_git",
                       "lane_inbox", "bridge_db")},
            "transcripts": {
                "archive_after_days": tcfg.get("archive_after_days", 14),
                "archive_retention_days": tcfg.get("archive_retention_days", 90),
                "settle_seconds": tcfg.get("settle_seconds", 1.0),
            },
            "session_backups": {
                "max_count": bcfg.get("max_count", 3),
                "max_age_hours": bcfg.get("max_age_hours", 24),
                "max_total_bytes": bcfg.get("max_total_bytes", 1 << 30),
                "migration_gate": bcfg.get("migration_gate", "SETTLED-SESSIONS-MIGRATED"),
            },
            "session_git": {
                "keep_per_session": glimits["keep_per_session"],
                "history_max_bytes": glimits["history_max_bytes"],
                "settled_after_hours": glimits["settled_after_hours"],
                "latest_max_age_hours": glimits["latest_max_age_hours"],
                "source_gone_after_hours": glimits["source_gone_after_hours"],
                "source_gone_keep_per_session":
                    glimits["source_gone_keep_per_session"],
                "session_max_age_hours": glimits["session_max_age_hours"],
            },
            "lane_inbox": {
                "settled_after_hours": (policy.get("lane_inbox", {}) or {}).get(
                    "settled_after_hours", 72),
                "alert_lanes": (policy.get("lane_inbox", {}) or {}).get(
                    "alert_lanes", []),
            },
            "bridge_db": {
                "lane_events": (policy.get("bridge_db", {}) or {}).get(
                    "lane_events", {}),
                "lane_inbox": (policy.get("bridge_db", {}) or {}).get(
                    "lane_inbox", {}),
                "wal_checkpoint_mode": (policy.get("bridge_db", {}) or {}).get(
                    "wal_checkpoint_mode", "TRUNCATE"),
            },
            "apply_manifest": {
                "schema": DEFAULT_APPLY_MANIFEST_SCHEMA,
                "path": roots.get("manifest"),
                "rollback_required": True,
                "reconcile": (
                    "apply verifies a prior dry-run manifest at the same "
                    "--apply-manifest path (or --expect-manifest) and "
                    "refuses on plan drift with zero data mutation"),
            },
        })
    s["retention"] = retention
    s["protection"] = protection
    shadow = (policy.get("shadow") or {}) if isinstance(policy, dict) else {}
    exit_state = _shadow_exit_state(policy, now)
    s["shadow"] = {
        "records_path": shadow.get("records_path"),
        "exit_date": shadow.get("exit_date"),
        "verify_within_hours": shadow.get("verify_within_hours", 24),
        "halt_rollback_within_hours": shadow.get(
            "halt_rollback_within_hours", 24),
        "cutover_condition": shadow.get("cutover_condition"),
        "owner": shadow.get("owner"),
        "enforced": True,
        "expired": exit_state["expired"],
        "expires_at": exit_state["expires_at"],
    }
    s["retention_exit"] = exit_state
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
    parser.add_argument("--bridge-db", default=None,
                        help="override bridge.db path (default: policy bridge_db.path)")
    parser.add_argument("--bridge-bin", default=None,
                        help="bridge CLI path for db prune/checkpoint "
                             "(default: env BRIDGE_BIN / PATH / ~/.local/bin/bridge)")
    parser.add_argument("--alert-cooldown-seconds", type=int, default=None,
                        help="minimum seconds between watermark alerts")
    parser.add_argument("--no-alert", action="store_true",
                        help="do not emit a watermark alert event")
    parser.add_argument("--heartbeat", default=None,
                        help="write a per-run heartbeat JSON (mode/tier/"
                             "watermark/alert) for freshness checks")
    parser.add_argument("--shadow-records", default=None,
                        help="dry-run shadow records JSON path (would-delete "
                             "list + amount + shadow exit metadata)")
    parser.add_argument("--apply-manifest", default=None,
                        help="apply manifest JSON path (dry-run and apply "
                             "same-caliber plan digest + per-item rollback "
                             "instructions; apply default is sibling of state)")
    parser.add_argument("--expect-manifest", default=None,
                        help="apply only: require this dry-run manifest to "
                             "match the current plan before any data mutation")
    parser.add_argument("--disabled", action="store_true",
                        help="escape switch: halt all actions")
    parser.add_argument("--disabled-file", default=None,
                        help="escape switch: halt all actions when this file "
                             "exists (default: env "
                             "BRIDGE_DISK_RETENTION_DISABLED_FILE or "
                             "~/.local/state/bridge/disk-retention.disabled)")
    args = parser.parse_args(argv)
    now = time.time() if args.now is None else args.now
    policy_path = args.config
    policy, perr = _load_policy(policy_path)
    escape_env = (policy or {}).get("defaults", {}).get(
        "escape_env", DEFAULT_ESCAPE_ENV)
    escape_file = _expand(args.disabled_file or os.environ.get(
        "BRIDGE_DISK_RETENTION_DISABLED_FILE") or DEFAULT_ESCAPE_FILE)
    escape_file_on = os.path.lexists(escape_file)
    escape_on = args.disabled or escape_file_on \
        or _truthy(os.environ.get(escape_env)) \
        or _truthy(os.environ.get(DEFAULT_ESCAPE_ENV))
    mode = "apply" if (args.apply and not escape_on) else "dry-run"
    if perr:
        actions = _tier_actions({}, "normal")
        s = _summary_base(mode, args.apply, "unknown", None, perr, actions,
                          escape_on, 0,
                          _actions_log(actions, escape_on, "unknown"))
        s["config"] = perr
        _attach_policy_metadata(s, {}, policy_path, None, 0, "config:%s" % perr, now)
        if escape_on:
            _emit(out, "escape", action="halt", escape="on",
                  reason="escape-switch", config=perr)
        else:
            _emit(out, "config_missing" if perr == "missing" else "config_error",
                  config=perr, path=policy_path)
        # Escape is fully inert: no heartbeat/state write.
        _emit_summary(out, s, None)
        return 0 if perr == "missing" else 2

    roots = _resolve_roots(policy, args)
    if args.bridge_db:
        roots["bridge_db"] = _expand(args.bridge_db)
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
        _attach_policy_metadata(s, policy, policy_path, roots, cap, cap_source, now)
        fields = {"action": "halt", "escape": "on",
                  "reason": "escape-switch:file" if escape_file_on
                  else "escape-switch",
                  "tier": tier, "actions_log": s["actions_log"]}
        if escape_file_on:
            fields["escape_file"] = escape_file
        _emit(out, "escape", **fields)
        # Escape is fully inert: no lock, no heartbeat/state/alert write.
        _emit_summary(out, s, None)
        return 0

    # Apply gate: --apply is inert until the policy acknowledgement is given.
    # Checked before the lock is created so a blocked apply writes nothing.
    gate_ok, gate_info = _apply_gate(policy, args)
    if not gate_ok:
        s = _summary_base("dry-run", args.apply, tier, free_bytes,
                          probe_source, actions, False, cap,
                          _actions_log(actions, False, tier))
        _attach_policy_metadata(s, policy, policy_path, roots, cap, cap_source, now)
        s.update(gate_info)
        s["mode"] = "dry-run"
        s["apply_requested"] = True
        s["halted"] = True
        _emit(out, "apply_gate", state="blocked",
              reason=gate_info.get("apply_gate_reason"),
              env=gate_info.get("apply_gate_source"))
        # Blocked apply is inert: no lock, no state/heartbeat write.
        _emit_summary(out, s, None)
        return 2

    # Retention exit (hard expiry): after policy shadow.exit_date, apply is
    # refused before any lock/state/heartbeat/tree write. Re-registering a
    # new policy with new evidence is the only way to extend the window.
    exit_state = _shadow_exit_state(policy, now)
    if args.apply and exit_state.get("expired"):
        s = _summary_base("dry-run", args.apply, tier, free_bytes,
                          probe_source, actions, False, cap,
                          _actions_log(actions, False, tier))
        _attach_policy_metadata(s, policy, policy_path, roots, cap, cap_source,
                                now)
        s.update(gate_info)
        s["mode"] = "dry-run"
        s["apply_requested"] = True
        s["halted"] = True
        s["skipped"] = "retention-exit-expired"
        s["retention_exit"].update({
            "state": "expired",
            "reason": "retention-exit-expired",
        })
        _emit(out, "retention_exit", state="expired", action="halt",
              exit_date=exit_state.get("exit_date"),
              expires_at=exit_state.get("expires_at"),
              owner=exit_state.get("owner"), reason="retention-exit-expired")
        _emit_summary(out, s, None)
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
        _attach_policy_metadata(s, policy, policy_path, roots, cap, cap_source, now)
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
            _attach_policy_metadata(s, policy, policy_path, roots, cap, cap_source, now)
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
                       "delete_expired_archives": False,
                       "lane_inbox_cleanup": False,
                       "bridge_db_maintenance": False}
        _plan_transcripts(policy, roots, now, tier, actions, plans, summary)
        _plan_backups(policy, roots, now, tier, actions, plans, summary)
        _plan_session_git(policy, roots, now, tier, actions, plans, summary)
        _plan_lane_inbox(policy, roots, now, tier, actions, plans, summary)
        _plan_bridge_db(policy, roots, tier, actions, plans, summary, args)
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
        # Only the explicit reclaimable allowlist may reach apply; an item
        # without a rollback instruction is downgraded before cap selection.
        rollback_missing = 0
        for item in plans:
            if item["action"] == "skip":
                continue
            if item.get("op") not in APPLY_ROLLBACK_BY_OP:
                item["would_action"] = item["action"]
                item["action"] = "skip"
                item["reason"] = "no-rollback-instruction:op=%s" % item.get("op")
                item["bytes"] = 0
                item["op"] = None
                rollback_missing += 1
        planned_before_cap = sum(int(it["bytes"]) for it in plans
                                 if it["action"] != "skip")
        cap_hits = _apply_cap(plans, cap, out)
        wm = policy.get("watermark", {}) if isinstance(policy, dict) else {}
        projection = _watermark_projection(
            free_bytes, planned_before_cap, cap,
            wm.get("low_below_gib", 9.5), wm.get("critical_below_gib", 8.5),
            applied=args.apply, cap_hits=cap_hits,
            missing_roots=summary["missing_roots"], errors=summary["errors"])
        _emit(out, "watermark_projection",
              state=("reachable" if projection.get("single_round_can_reach_low")
                     else "deficit"),
              free_bytes=projection.get("free_bytes"),
              planned_reclaim_bytes=projection.get("planned_reclaim_bytes"),
              reclaimable_this_round_bytes=projection.get(
                  "reclaimable_this_round_bytes"),
              cap_bytes=projection.get("cap_bytes"),
              projected_free_bytes=projection.get("projected_free_bytes"),
              deficit_to_low_bytes=projection.get("deficit_to_low_bytes"),
              rounds_to_low=projection.get("rounds_to_low"),
              next_round_required=projection.get("next_round_required"),
              blockers=projection.get("blockers"))
        shadow_doc = None
        if args.shadow_records and not args.apply:
            try:
                shadow_doc = _write_shadow_records(
                    args.shadow_records, policy, tier, now, plans,
                    projection=projection)
            except Exception as exc:
                summary["errors"] += 1
                _emit(out, "error", error="shadow-records-failed:%s" % exc)

        manifest_out = roots.get("manifest") \
            if (args.apply or args.apply_manifest) else None
        manifest_items = []
        manifest_by_id = {}
        planned_bytes = 0
        for item in plans:
            if item["action"] == "skip":
                continue
            rec = _manifest_item_record(item)
            manifest_items.append(rec)
            manifest_by_id[id(item)] = rec
            planned_bytes += int(item["bytes"])
        plan_sha256 = _manifest_plan_sha256(manifest_items)
        safety = _manifest_safety(plans, rollback_missing)
        reconcile = {
            "source": "self-plan",
            "expected_plan_sha256": None,
            "actual_plan_sha256": plan_sha256,
            "matched": None,
            "same_caliber": True,
            "outcome_matched": None,
            "mismatches": [],
            "note": ("dry-run and apply share one planner; pass the "
                     "dry-run --apply-manifest path or --expect-manifest "
                     "to gate apply on plan digest"),
        }
        if args.apply:
            expected_path = args.expect_manifest
            expected_doc = None
            blocked_reason = ""
            blocked_mismatches = []
            if expected_path:
                expected_doc, err = _load_manifest_file(expected_path)
                if err:
                    blocked_reason = "manifest-%s" % err
                elif expected_doc.get("mode") != "dry-run":
                    blocked_reason = "manifest-not-dryrun"
            elif manifest_out and os.path.exists(manifest_out):
                doc0, err0 = _load_manifest_file(manifest_out)
                if err0:
                    blocked_reason = "manifest-%s" % err0
                elif doc0.get("mode") == "dry-run":
                    expected_path = manifest_out
                    expected_doc = doc0
                # An existing apply manifest is just the previous round.
            if expected_doc is not None:
                expected_sha = str(expected_doc.get("plan_sha256") or "")
                expected_ident = _manifest_identity(expected_doc.get("items"))
                actual_ident = _manifest_identity(manifest_items)
                reconcile["source"] = expected_path
                reconcile["expected_plan_sha256"] = expected_sha
                if expected_sha != plan_sha256:
                    blocked_mismatches.append("plan-sha256-mismatch")
                if expected_ident != actual_ident:
                    exp_set = set(expected_ident)
                    act_set = set(actual_ident)
                    for row in sorted(exp_set - act_set)[:10]:
                        blocked_mismatches.append("missing-planned:%s" % (row,))
                    for row in sorted(act_set - exp_set)[:10]:
                        blocked_mismatches.append("unplanned:%s" % (row,))
                if blocked_mismatches:
                    blocked_reason = "plan-drift"
            elif blocked_reason:
                reconcile["source"] = expected_path or (manifest_out or "")
            if blocked_reason:
                reconcile["matched"] = False
                reconcile["outcome_matched"] = False
                reconcile["mismatches"] = blocked_mismatches
                s = _summary_base("dry-run", args.apply, tier, free_bytes,
                                  probe_source, actions, False, cap,
                                  _actions_log(actions, False, tier))
                _attach_policy_metadata(s, policy, policy_path, roots, cap,
                                        cap_source, now)
                s.update(gate_info)
                s.update({
                    "mode": "dry-run",
                    "apply_requested": True,
                    "halted": True,
                    "skipped": blocked_reason,
                    "reclaimed_bytes": 0,
                    "manifest_path": manifest_out,
                    "manifest_schema": DEFAULT_APPLY_MANIFEST_SCHEMA,
                    "plan_sha256": plan_sha256,
                    "reconcile": reconcile,
                    "apply_manifest": {
                        "path": manifest_out,
                        "schema": DEFAULT_APPLY_MANIFEST_SCHEMA,
                        "plan_sha256": plan_sha256,
                        "reconcile": reconcile,
                    },
                })
                _emit(out, "reconcile", state="blocked",
                      reason=blocked_reason,
                      expected_plan_sha256=reconcile.get(
                          "expected_plan_sha256"),
                      actual_plan_sha256=plan_sha256,
                      source=reconcile.get("source"),
                      mismatches=blocked_mismatches[:10])
                _emit_summary(out, s, None)
                return 2
            if expected_doc is not None:
                reconcile["matched"] = True

        manifest_summary = _manifest_summary(
            manifest_items, planned_bytes,
            skipped_count=sum(1 for it in plans if it["action"] == "skip"),
            cap_hits=cap_hits, protected_hits=protected_hits,
            rollback_missing=rollback_missing)
        manifest_doc = _manifest_doc(
            policy_path, mode, "planned", tier, now, manifest_items,
            plan_sha256, reconcile, safety, manifest_summary)
        manifest_error = None
        if manifest_out:
            try:
                _write_state_atomic(manifest_out, manifest_doc)
            except Exception as exc:
                manifest_error = "apply-manifest-write-failed:%s" % exc
                if args.apply:
                    s = _summary_base("dry-run", args.apply, tier, free_bytes,
                                      probe_source, actions, False, cap,
                                      _actions_log(actions, False, tier))
                    _attach_policy_metadata(s, policy, policy_path, roots, cap,
                                            cap_source, now)
                    s.update(gate_info)
                    s.update({
                        "mode": "dry-run", "apply_requested": True,
                        "halted": True,
                        "skipped": "manifest-write-failed",
                        "reclaimed_bytes": 0,
                        "manifest_path": manifest_out,
                        "manifest_error": manifest_error,
                        "plan_sha256": plan_sha256,
                        "reconcile": reconcile,
                    })
                    _emit(out, "error", error=manifest_error)
                    _emit_summary(out, s, None)
                    return 1
                summary["errors"] += 1
                _emit(out, "error", error=manifest_error)

        settle = float(policy.get("transcripts", {}).get(
            "settle_seconds", 1.0))
        if args.apply and not escape_on and settle > 0 and any(
                p["action"] != "skip" and p.get("op") == "transcript_archive"
                for p in plans):
            time.sleep(settle)

        reclaimed = 0
        action_count = 0
        failed_count = 0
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
                elif item["op"] == "delete_lane_inbox":
                    ok, actual, detail = _apply_delete_lane_inbox(item)
                elif item["op"] == "prune_lane_events":
                    ok, actual, detail = _apply_prune_lane_events(
                        item, policy, args)
                elif item["op"] == "prune_lane_inbox":
                    ok, actual, detail = _apply_prune_lane_inbox(
                        item, policy, args)
                elif item["op"] == "checkpoint_wal":
                    ok, actual, detail = _apply_checkpoint_wal(
                        item, policy, args)
                else:
                    ok, actual, detail = False, 0, "unknown-op"
            except Exception as exc:
                ok, actual, detail = False, 0, "apply-error:%s" % exc
            rec = manifest_by_id.get(id(item))
            if not ok:
                failed_count += 1
                if rec is not None:
                    rec["applied"] = False
                    rec["actual_bytes"] = 0
                    rec["detail"] = detail
                    rec["result"] = "failed"
                item["action"] = "skip"
                item["reason"] = "apply-failed:%s" % detail
                item["bytes"] = 0
                _emit_item(out, item, "apply", applied=False)
                continue
            item["bytes"] = int(actual)
            item["reason"] = "%s:%s" % (item["reason"], detail)
            reclaimed += int(actual)
            action_count += 1
            if rec is not None:
                rec["applied"] = True
                rec["actual_bytes"] = int(actual)
                rec["detail"] = detail
                rec["result"] = "applied"
                rec["reason"] = item["reason"]
            _emit_item(out, item, "apply", applied=True)

        if not args.apply:
            reclaimed = sum(int(it["bytes"]) for it in plans
                            if it["action"] != "skip")
            action_count = sum(1 for it in plans if it["action"] != "skip")
        if args.apply and manifest_out and not manifest_error:
            reconcile["outcome_matched"] = (failed_count == 0)
            if reconcile.get("expected_plan_sha256") is not None:
                reconcile["matched"] = bool(reconcile.get("matched")) \
                    and failed_count == 0
            manifest_summary = _manifest_summary(
                manifest_items, planned_bytes,
                applied_count=action_count, applied_bytes=reclaimed,
                failed_count=failed_count,
                skipped_count=sum(1 for it in plans
                                  if it["action"] == "skip"),
                cap_hits=cap_hits, protected_hits=protected_hits,
                rollback_missing=rollback_missing)
            manifest_doc = _manifest_doc(
                policy_path, "apply",
                "completed" if failed_count == 0 else "partial",
                tier, now, manifest_items, plan_sha256, reconcile, safety,
                manifest_summary)
            try:
                _write_state_atomic(manifest_out, manifest_doc)
            except Exception as exc:
                manifest_error = "apply-manifest-final-write-failed:%s" % exc
                summary["errors"] += 1
                _emit(out, "error", error=manifest_error)
        s = _summary_base(mode, args.apply, tier, free_bytes, probe_source,
                          actions, False, cap,
                          _actions_log(actions, False, tier))
        _attach_policy_metadata(s, policy, policy_path, roots, cap, cap_source, now)
        s.update(gate_info)
        manifest_ref = {
            "path": manifest_out,
            "schema": DEFAULT_APPLY_MANIFEST_SCHEMA,
            "phase": manifest_doc.get("phase") if manifest_doc else None,
            "plan_sha256": plan_sha256,
            "reconcile": reconcile,
        }
        s.update({
            "shadow_records": args.shadow_records,
            "shadow_would_delete_count": len((shadow_doc or {}).get(
                "would_delete") or []) if shadow_doc else None,
            "shadow_would_reclaim_bytes": (shadow_doc or {}).get(
                "would_reclaim_bytes") if shadow_doc else None,
            "shadow_exit_date": ((policy.get("shadow") or {}).get(
                "exit_date") if isinstance(policy, dict) else None),
            "shadow_verify_within_hours": ((policy.get("shadow") or {}).get(
                "verify_within_hours") if isinstance(policy, dict) else None),
            "shadow_halt_rollback_within_hours": ((
                policy.get("shadow") or {}).get(
                    "halt_rollback_within_hours")
                if isinstance(policy, dict) else None),
            "shadow_owner": ((policy.get("shadow") or {}).get(
                "owner") if isinstance(policy, dict) else None),
            "manifest_path": manifest_out,
            "manifest_schema": DEFAULT_APPLY_MANIFEST_SCHEMA,
            "plan_sha256": plan_sha256,
            "reconcile": reconcile,
            "apply_manifest": manifest_ref,
            "reclaimed_bytes": int(reclaimed),
            "actions": int(action_count),
            "skipped": sum(1 for it in plans if it["action"] == "skip"),
            "missing_roots": summary["missing_roots"],
            "roots_scanned": summary["roots_scanned"],
            "errors": summary["errors"],
            "session_git": summary.get("session_git") or {},
            "items": len(plans),
            "now": int(now),
            "watermark_projection": projection,
            "limit_hits": {
                "round_cap": int(cap_hits),
                "protected_paths": int(protected_hits),
                "total": int(cap_hits + protected_hits),
            },
        })
        if manifest_error:
            s["manifest_error"] = manifest_error
        _maybe_alert(s, policy, args, now)
        _emit_summary(out, s, args.heartbeat)
        if args.apply:
            try:
                _write_state_atomic(roots["state"], s)
            except OSError:
                pass
        return 1 if (manifest_error and not args.apply) else 0
    finally:
        try:
            fcntl.flock(lock_fd, fcntl.LOCK_UN)
        except OSError:
            pass
        os.close(lock_fd)


if __name__ == "__main__":
    sys.exit(main())
