#!/usr/bin/python3
"""Reference reader for the lane inbox (LANE-NOTIFY-INBOX).

The inbox is a *hint channel*, not a source of truth:

  ~/.local/state/bridge/lane-inbox/<lane_id>/<seq>-<kind>-<ts>.json

Written by the `lane_notify` MCP tool (deploy/codeg-mcp-workspace.py) and,
optionally later, by the acp-remote marker tap. This module implements the
reader convention documented in docs/lane-notify-inbox.md so keeper /
supervisor crons (and tests) share one interpretation:

  * one event per file, sequence numbers are per lane, starting at 1;
  * duplicate seq (two files with the same seq) => keep the first, warn;
  * missing seq inside [1, max] => gap warning (a lost event);
  * unseen cursor lives in <lane_dir>/.keeper-seen.json (opt-in --commit);
  * a `done` event is only a claim: the writer (codeg-mcp-workspace.py)
    refuses `done` without branch+commit+marker or with a commit that does
    not look like a pushed head (7-40 hex) or whose branch head is absent on
    origin; this reader applies the field gate to legacy/manual files and
    downgrades them to `unknown` (an explicit report_only=true event is the
    documented exemption).
    `blocked` when tasks.jsonl has an error_code / non-zero exit for the
    event's trace. Facts still come from git ls-remote, receipts and
    tasks.jsonl — never from the summary text.
  * settlement backfill: when a lane pushed its branch but turn_end ended
    without a `done` inbox event, write one idempotently with
    `--backfill-done` (same lane+commit done is deduped, no second file):

        python3 deploy/lane_inbox.py --backfill-done --lane <lane_id> \
            --done-branch <pushed branch> --done-commit <pushed head sha> \
            --done-marker <DONE marker> [--summary ...] [--external-id ...]
            [--trace ...]

    (Or re-call lane_notify(kind='done', ...) with the same fields.)

CLI:

    python3 deploy/lane_inbox.py                     # JSON report, no writes
    python3 deploy/lane_inbox.py --commit            # advance seen cursors
    python3 deploy/lane_inbox.py --lane my-lane --json
    python3 deploy/lane_inbox.py --backfill-done ... # idempotent done补写
"""
import argparse
import fcntl
import json
import os
import re
import subprocess
import sys
import time

EVENT_RE = re.compile(r"^(\d+)-([a-z]+)-(\d{8}T\d{6}Z)\.json$")
KINDS = ("start", "milestone", "done", "blocked")
# done 字段门（与 codeg-mcp-workspace.py 保持同口径）；远端头检查见
# verify_done_remote（写时门，不在 classify 的纯读路径里跑网络）。
COMMIT_RE = re.compile(r"^[0-9a-f]{7,40}$")
LANE_ID_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$")
SEEN_FILE = ".keeper-seen.json"

DEFAULT_ROOT = os.path.join(os.path.expanduser("~"), ".local", "state",
                            "bridge", "lane-inbox")
DEFAULT_TASKS = os.path.join(os.path.expanduser("~"), ".local", "state",
                             "bridge", "tasks.jsonl")


def list_lanes(root):
    try:
        names = os.listdir(root)
    except OSError:
        return []
    return sorted(n for n in names
                  if not n.startswith(".") and os.path.isdir(os.path.join(root, n)))


def load_lane(root, lane_id):
    """Load one lane directory: events, duplicates, gaps, malformed files."""
    lane_dir = os.path.join(root, lane_id)
    events, duplicates, malformed = [], [], []
    by_seq = {}
    try:
        names = sorted(os.listdir(lane_dir))
    except OSError:
        names = []
    for name in names:
        if name.startswith("."):
            continue
        path = os.path.join(lane_dir, name)
        m = EVENT_RE.match(name)
        if not m:
            if name.endswith(".json"):
                malformed.append({"file": name, "reason": "bad filename"})
            continue
        seq, kind = int(m.group(1)), m.group(2)
        try:
            with open(path, "r", encoding="utf-8") as f:
                doc = json.load(f)
        except Exception as exc:
            malformed.append({"file": name, "reason": "%s: %s" %
                              (type(exc).__name__, exc)})
            continue
        if not isinstance(doc, dict):
            malformed.append({"file": name, "reason": "not a JSON object"})
            continue
        if doc.get("seq") not in (None, seq) or doc.get("kind") not in (None, kind):
            malformed.append({"file": name,
                              "reason": "filename/payload seq-kind mismatch"})
            continue
        if kind not in KINDS:
            malformed.append({"file": name, "reason": "unknown kind %r" % kind})
            continue
        event = dict(doc)
        event.setdefault("lane_id", lane_id)
        event["seq"] = seq
        event["kind"] = kind
        event["_file"] = name
        event["_path"] = path
        event["_file_ts"] = m.group(3)
        if seq in by_seq:
            duplicates.append({"seq": seq, "kept": by_seq[seq]["_file"],
                               "ignored": name})
            continue
        by_seq[seq] = event
    events = [by_seq[k] for k in sorted(by_seq)]
    max_seq = max(by_seq) if by_seq else 0
    gaps = [i for i in range(1, max_seq + 1) if i not in by_seq]
    return {
        "lane_id": lane_id,
        "dir": lane_dir,
        "events": events,
        "duplicates": duplicates,
        "gaps": gaps,
        "malformed": malformed,
    }


def seen_key(event):
    return "%s|%s" % (event.get("external_id") or event.get("lane_id") or "",
                      event.get("seq"))


def load_seen(path):
    try:
        with open(path, "r", encoding="utf-8") as f:
            doc = json.load(f)
        seen = doc.get("seen") if isinstance(doc, dict) else None
        if isinstance(seen, list):
            return set(str(x) for x in seen)
    except Exception:
        pass
    return set()


def save_seen(path, seen):
    payload = {"updated_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
               "seen": sorted(seen)}
    tmp = path + ".tmp"
    with open(tmp, "w", encoding="utf-8") as f:
        json.dump(payload, f, ensure_ascii=False)
        f.write("\n")
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, path)


def load_tasks(path):
    """Index tasks.jsonl by trace (last record wins)."""
    idx = {}
    if not path or not os.path.exists(path):
        return idx
    try:
        with open(path, "r", encoding="utf-8", errors="replace") as f:
            for line in f:
                line = line.strip()
                if not line:
                    continue
                try:
                    doc = json.loads(line)
                except Exception:
                    continue
                if not isinstance(doc, dict):
                    continue
                trace = doc.get("trace")
                if trace:
                    idx[str(trace)] = doc
    except OSError:
        pass
    return idx


def validate_done_fields(branch, commit, marker):
    """Problems with a done event's branch/commit/marker ([] == ok).

    Format-only: branch/marker non-empty (branch without whitespace or a
    leading '-') and commit looks like a pushed head (7-40 hex chars).
    No network access; keeper still verifies with git ls-remote.
    """
    problems = []
    branch = "" if branch is None else str(branch).strip()
    if not branch:
        problems.append("branch is required (non-empty)")
    elif re.search(r"[\s\x00-\x1f\x7f]", branch) or branch.startswith("-"):
        problems.append("branch %r is not a plausible ref name" % branch)
    marker = "" if marker is None else str(marker).strip()
    if not marker:
        problems.append("marker is required (non-empty)")
    commit_s = "" if commit is None else str(commit).strip().lower()
    if not commit_s:
        problems.append("commit is required (non-empty)")
    elif not COMMIT_RE.match(commit_s):
        problems.append(
            "commit %r must look like a pushed head sha (7-40 hex chars)"
            % (str(commit).strip(),))
    return problems


DONE_GATE_ENV = "LANE_NOTIFY_DONE_GATE"
DONE_GIT_DIR_ENV = "LANE_NOTIFY_GIT_DIR"
DONE_GATE_TIMEOUT_ENV = "LANE_NOTIFY_DONE_TIMEOUT"


def _done_gate_mode():
    mode = str(os.environ.get(DONE_GATE_ENV) or "enforce").strip().lower()
    return mode if mode in ("enforce", "shadow") else "enforce"


def _find_done_repo():
    override = os.environ.get(DONE_GIT_DIR_ENV)
    if override is not None:
        base = override.strip()
        if not base or base.lower() in ("none", "off", "0"):
            return ""
    else:
        base = os.environ.get("CODEG_REMOTE_CWD") or os.getcwd()
    if not base or not os.path.isdir(base):
        return ""
    cur = os.path.abspath(base)
    while True:
        dotgit = os.path.join(cur, ".git")
        if os.path.isdir(dotgit) or os.path.isfile(dotgit):
            return cur
        parent = os.path.dirname(cur)
        if parent == cur:
            return ""
        cur = parent


def verify_done_remote(branch, commit):
    """Check the task branch head on origin (ok, detail, remote_head)."""
    branch = "" if branch is None else str(branch).strip()
    commit = "" if commit is None else str(commit).strip().lower()
    ref = branch if branch.startswith("refs/") else "refs/heads/" + branch
    if not ref.startswith("refs/heads/"):
        return False, "done branch must be a heads ref, got %r" % branch, ""
    if ref.endswith("-wip") or ref.startswith("refs/heads/wip/") or "/wip/" in ref:
        return False, ("done must name the task branch, not a WIP checkpoint (%s)"
                       % ref), ""
    repo = _find_done_repo()
    if not repo:
        return False, ("no git repository found to verify origin; run in the "
                       "task workspace or set %s" % DONE_GIT_DIR_ENV), ""
    try:
        timeout = int(os.environ.get(DONE_GATE_TIMEOUT_ENV) or "20")
    except ValueError:
        timeout = 20
    env = dict(os.environ)
    env["GIT_TERMINAL_PROMPT"] = "0"
    try:
        proc = subprocess.run(
            ["git", "-C", repo, "ls-remote", "--heads", "origin", ref],
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=timeout,
            env=env, universal_newlines=True)
    except subprocess.TimeoutExpired:
        return False, "git ls-remote timed out after %ds" % timeout, ""
    except OSError as exc:
        return False, "git ls-remote could not run: %s" % exc, ""
    if proc.returncode != 0:
        err = (proc.stderr or proc.stdout or "").strip().splitlines()
        return False, ("git ls-remote failed: %s"
                       % (err[-1] if err else "exit %d" % proc.returncode)), ""
    heads = {}
    for line in (proc.stdout or "").splitlines():
        fields = line.split()
        if len(fields) >= 2 and fields[1].startswith("refs/heads/"):
            heads[fields[1]] = fields[0].lower()
    head = heads.get(ref, "")
    if not head:
        return False, ("remote branch %s does not exist on origin; push it first"
                       % ref), ""
    if not head.startswith(commit):
        return False, ("remote %s head is %s, not %s; push the reported head "
                       "or report the real one" % (ref, head, commit)), head
    return True, "origin %s @ %s" % (ref, head), head


def classify(event, tasks=None):
    """Return (decision, reason). decision: board|done|blocked|unknown."""
    kind = event.get("kind")
    tasks = tasks or {}
    if kind in ("start", "milestone"):
        return "board", "progress event"
    if kind == "blocked":
        return "blocked", (event.get("summary") or "lane reported blocked")[:300]
    if kind != "done":
        return "unknown", "unknown kind %r" % (kind,)
    branch = event.get("branch") or ""
    commit = event.get("commit") or ""
    if event.get("report_only") is True:
        if not str(event.get("marker") or "").strip():
            return "unknown", "report-only done still requires a marker"
        return "done", "report-only exemption (explicit); no remote branch check"
    problems = validate_done_fields(branch, commit, event.get("marker") or "")
    if problems:
        return "unknown", ("done event lacks/invalid fields (%s); "
                            "verify with git ls-remote"
                            % "; ".join(problems))
    trace = event.get("trace") or ""
    rec = tasks.get(trace) if trace else None
    if rec:
        code = rec.get("error_code") or ""
        if code:
            return "blocked", "tasks.jsonl error_code=%s (inbox said done)" % code
        if rec.get("phase") == "end" and rec.get("exit_code") not in (0, None):
            return "blocked", "tasks.jsonl exit_code=%s (inbox said done)" % \
                rec.get("exit_code")
    return "done", "claim only: verify branch %s commit %s" % (branch, commit[:12])


def scan(root=None, lanes=None, tasks_path=None, commit=False):
    root = root or DEFAULT_ROOT
    tasks = load_tasks(tasks_path or DEFAULT_TASKS)
    wanted = list(lanes) if lanes else list_lanes(root)
    report = {"root": root, "tasks": tasks_path or DEFAULT_TASKS,
              "lanes": {}, "unseen": [], "warnings": []}
    for lane_id in wanted:
        info = load_lane(root, lane_id)
        seen_path = os.path.join(info["dir"], SEEN_FILE)
        seen = load_seen(seen_path)
        new_keys = set()
        for event in info["events"]:
            key = seen_key(event)
            if key in seen:
                continue
            decision, reason = classify(event, tasks)
            report["unseen"].append({
                "lane_id": lane_id,
                "seq": event["seq"],
                "kind": event["kind"],
                "external_id": event.get("external_id") or "",
                "marker": event.get("marker") or "",
                "summary": event.get("summary") or "",
                "branch": event.get("branch") or "",
                "commit": event.get("commit") or "",
                "decision": decision,
                "reason": reason,
                "file": event["_file"],
            })
            new_keys.add(key)
        if info["gaps"]:
            report["warnings"].append({
                "lane_id": lane_id, "type": "seq-gap",
                "missing": info["gaps"],
                "hint": "an event was lost; cross-check turn-retry.log/tasks.jsonl",
            })
        for dup in info["duplicates"]:
            report["warnings"].append(dict(dup, lane_id=lane_id,
                                           type="duplicate-seq"))
        for bad in info["malformed"]:
            report["warnings"].append(dict(bad, lane_id=lane_id,
                                           type="malformed-event"))
        if commit and new_keys:
            save_seen(seen_path, seen | new_keys)
        report["lanes"][lane_id] = {
            "count": len(info["events"]),
            "gaps": info["gaps"],
            "duplicates": info["duplicates"],
            "malformed": info["malformed"],
        }
    return report


def _atomic_write_json(path, payload):
    tmp = path + ".tmp"
    with open(tmp, "w", encoding="utf-8") as f:
        json.dump(payload, f, ensure_ascii=False, sort_keys=True)
        f.write("\n")
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, path)


def write_done(root=None, lane_id=None, branch=None, commit=None, marker=None,
               summary="", external_id="", trace="", seq=None,
               report_only=False):
    """Idempotently补写 one `done` event (settlement-side backfill interface).

    For lanes that pushed their branch but whose turn_end ended without a
    done inbox event. Validates branch+commit+marker and verifies the task
    branch head on origin (report_only=True is the explicit report-lane
    exemption; shadow mode records done_gate=shadow-unverified) and raises
    ValueError with a readable message — writing nothing — on any problem.
    Same lane+commit done already present => returns the existing event with
    dedup=True and writes nothing new.
    Returns {ok, lane_id, seq, kind, path, dedup, ...}.
    """
    root = root or DEFAULT_ROOT
    lane_id = str(lane_id or "").strip()
    if not LANE_ID_RE.match(lane_id):
        raise ValueError("invalid lane_id %r (must match %s)"
                         % (lane_id, LANE_ID_RE.pattern))
    branch = str(branch or "").strip()
    marker = str(marker or "").strip()
    commit = str(commit or "").strip().lower()
    report_only = bool(report_only)
    done_gate = ""
    done_gate_detail = ""
    if report_only:
        if not marker:
            raise ValueError("report-only done still requires a marker")
        done_gate = "report-exempt"
        done_gate_detail = "explicit report_only; remote head not checked"
    else:
        problems = validate_done_fields(branch, commit, marker)
        if problems:
            raise ValueError(
                "done requires branch+commit+marker (commit must look like a "
                "pushed head: 7-40 hex chars): "
                + "; ".join(problems)
                + ". Nothing written; push the branch, then backfill with "
                  "--lane %s --done-branch <pushed branch> "
                  "--done-commit <pushed head sha> --done-marker <marker>."
                  % lane_id)
        ok, detail, _head = verify_done_remote(branch, commit)
        done_gate_detail = detail
        if ok:
            done_gate = "verified"
        elif _done_gate_mode() == "shadow":
            done_gate = "shadow-unverified"
        else:
            raise ValueError(
                "done refused: %s. Nothing written; push the task branch "
                "(or its head), then retry, or use --done-report-only for a "
                "report-only lane." % detail)
    if seq is not None:
        try:
            seq = int(seq)
        except (TypeError, ValueError):
            raise ValueError("seq must be an integer >= 1")
        if seq < 1:
            raise ValueError("seq must be an integer >= 1")
    lane_dir = os.path.join(root, lane_id)
    os.makedirs(lane_dir, mode=0o700, exist_ok=True)
    if os.path.islink(lane_dir) or os.path.realpath(lane_dir) != os.path.join(
            os.path.realpath(root), lane_id):
        raise ValueError("lane dir escapes inbox root (symlink/not a dir): %s"
                         % lane_id)
    try:
        lock_fd = os.open(os.path.join(lane_dir, ".lock"),
                          os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o600)
    except OSError as exc:
        raise ValueError("unsafe lock file for %s: %s" % (lane_id, exc))
    try:
        with os.fdopen(lock_fd, "a+") as lockf:
            fcntl.flock(lockf.fileno(), fcntl.LOCK_EX)
            try:
                if os.path.islink(lane_dir) or os.path.realpath(lane_dir) != os.path.join(
                        os.path.realpath(root), lane_id):
                    raise ValueError(
                        "lane dir escapes inbox root (symlink): %s" % lane_id)
                info = load_lane(root, lane_id)
                for event in info["events"]:
                    if (event.get("kind") == "done"
                            and str(event.get("commit") or "").strip().lower() == commit):
                        return {"ok": True, "lane_id": lane_id,
                                "external_id": event.get("external_id") or "",
                                "seq": event["seq"], "kind": "done",
                                "path": event["_path"], "dedup": True,
                                "dedup_reason": "same lane+commit done already recorded"}
                taken = {e["seq"] for e in info["events"]}
                if seq is None or seq in taken:
                    seq = (max(taken) if taken else 0) + 1
                now = time.time()
                ts_compact = time.strftime("%Y%m%dT%H%M%SZ", time.gmtime(now))
                path = os.path.join(lane_dir, "%d-done-%s.json" % (seq, ts_compact))
                payload = {
                    "v": 1,
                    "lane_id": lane_id,
                    "external_id": (str(external_id or "").strip()
                                    or lane_id),
                    "seq": seq,
                    "kind": "done",
                    "marker": marker,
                    "summary": str(summary or "")[:4000],
                    "summary_truncated": len(str(summary or "")) > 4000,
                    "trace": str(trace or "").strip(),
                    "branch": branch,
                    "commit": commit,
                    "ts": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now)),
                    "ts_compact": ts_compact,
                    "host": os.uname().nodename,
                    "report_only": report_only,
                    "done_gate": done_gate,
                }
                if done_gate_detail:
                    payload["done_gate_detail"] = done_gate_detail[:500]
                _atomic_write_json(path, payload)
                return {"ok": True, "lane_id": lane_id,
                        "external_id": payload["external_id"],
                        "seq": seq, "kind": "done", "path": path,
                        "dedup": False}
            finally:
                fcntl.flock(lockf.fileno(), fcntl.LOCK_UN)
    except ValueError:
        raise
    except OSError as exc:
        raise ValueError("unsafe lock file for %s: %s" % (lane_id, exc))


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--root", default=DEFAULT_ROOT)
    ap.add_argument("--lane", action="append", default=None)
    ap.add_argument("--tasks", default=DEFAULT_TASKS)
    ap.add_argument("--commit", action="store_true",
                    help="advance .keeper-seen.json cursors")
    ap.add_argument("--json", action="store_true", default=True)
    ap.add_argument("--backfill-done", action="store_true",
                    help="idempotently write a done event for --lane "
                         "(settlement backfill); requires --branch/--commit/--marker")
    # NB: --commit 已被占用（advance seen cursors），故补写参数带 done- 前缀。
    ap.add_argument("--done-branch", default="")
    ap.add_argument("--done-commit", default="")
    ap.add_argument("--done-marker", default="")
    ap.add_argument("--summary", default="")
    ap.add_argument("--external-id", default="")
    ap.add_argument("--trace", default="")
    ap.add_argument("--seq", type=int, default=None)
    ap.add_argument("--done-report-only", action="store_true",
                    help="explicit exemption: report-only lane, no remote "
                         "branch head check")
    args = ap.parse_args(argv)
    if args.backfill_done:
        if not args.lane or len(args.lane) != 1:
            sys.stderr.write("lane_inbox: --backfill-done requires exactly "
                             "one --lane <lane_id>\n")
            return 2
        try:
            result = write_done(args.root, lane_id=args.lane[0],
                                branch=args.done_branch,
                                commit=args.done_commit,
                                marker=args.done_marker, summary=args.summary,
                                external_id=args.external_id,
                                trace=args.trace, seq=args.seq,
                                report_only=args.done_report_only)
        except ValueError as exc:
            sys.stdout.write(json.dumps(
                {"ok": False, "error": str(exc)}, ensure_ascii=False) + "\n")
            return 2
        sys.stdout.write(json.dumps(result, ensure_ascii=False, indent=2) + "\n")
        return 0
    report = scan(args.root, args.lane, args.tasks, args.commit)
    sys.stdout.write(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
