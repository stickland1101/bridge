#!/usr/bin/python3
"""Session archive retention for codeg ACP transcripts and pi (.pi) sessions.

Independent, dependency-free governor added on top of the existing
deploy/transcript-retention.py (which only handles codeg acp-transcripts with
7d/30d defaults). This tool covers both roots under one fail-safe contract:

  * default archive_after_days = 14 (CLI > env > default); hard guard: files
    touched within the last 7 days are NEVER touched even if configured lower;
  * in-flight files are never touched: tail event must be an explicit settled
    marker (ACP: last event kind == "turn_end"; pi: last significant message
    is an assistant record with stopReason == "stop", trailing metadata such
    as session_info ignored), tail must be complete parseable JSONL; unknown
    or unparseable tail => skip (fail-safe);
  * double-stat settle window before apply (inode/size/mtime_ns unchanged);
  * default mode "archive": atomic gzip to <path>.gz (verify decompress
    size+sha256, preserve original mtime, twice-check source), unlink plain
    only after gzip verified + index written; never overwrite existing .gz;
  * explicit --mode delete: unlink old settled plain file only after index
    record is written; default is archive (measured compression 26.6% on a
    real pi session sample, 2.98% on a repetitive synthetic ACP sample);
  * every action appends one JSON line to the index (conversation/file id,
    lane id and compact header fields when available, marker when available,
    original path, archive path, bytes in/out, mtime, action, timestamp);
  * escape switch: BRIDGE_SESSION_ARCHIVE_DISABLED=1|true|yes|on or
    --disabled stops everything (zero filesystem writes, exit 0);
  * default mode is dry-run unless --apply is passed. The disk watermark
    governor invokes this script with --apply when disk free < 9.5 GiB.

Exit codes: 0 ok (including dry-run/disabled), 2 bad args/unsafe root.
"""
import argparse
import gzip
import hashlib
import json
import os
import re
import stat as statmod
import sys
import time

RECENT_GUARD_DAYS = 7
DEFAULT_ARCHIVE_DAYS = 14
DEFAULT_SETTLE_SECONDS = 1.0
MAX_DAYS = 3650
TAIL_WINDOW = 128 << 10
HEAD_WINDOW = 64 << 10
GZIP_LEVEL = 6
ENV_DISABLED = "BRIDGE_SESSION_ARCHIVE_DISABLED"
ENV_DAYS = "BRIDGE_SESSION_ARCHIVE_DAYS"
ENV_SETTLE = "BRIDGE_SESSION_ARCHIVE_SETTLE_SECONDS"
INDEX_SCHEMA = "bridge-session-archive-index/v1"
MARKER_RE = re.compile(r"\b[A-Z][A-Z0-9]*(?:-[A-Z0-9]+)*-(?:DONE|BLOCKED)\b")
SAFE_HEADER_KEYS = (
    "id", "sessionId", "session_id", "laneId", "lane_id", "conversationId",
    "conversation_id", "trace", "traceId", "cwd", "version", "timestamp",
    "type", "v", "schema", "marker",
)
PI_TRAILING_METADATA = {"session_info", "model_change", "thinking_level_change"}


def _truthy(raw):
    return str(raw or "").strip().lower() in ("1", "true", "yes", "on")


def _parse_int(raw, fallback, name, warnings, lo=1, hi=MAX_DAYS):
    if raw is None or (isinstance(raw, str) and raw.strip() == ""):
        return fallback
    try:
        value = int(str(raw).strip(), 10)
    except ValueError:
        warnings.append("config-warning: %s=%r is not an integer; using %d"
                        % (name, raw, fallback))
        return fallback
    if value < lo or value > hi:
        warnings.append("config-warning: %s=%d out of range [%d,%d]; using %d"
                        % (name, value, lo, hi, fallback))
        return fallback
    return value


def resolve_config(archive_days_raw=None, settle_raw=None, env=None):
    env = os.environ if env is None else env
    warnings = []
    raw_days = archive_days_raw if archive_days_raw is not None \
        else env.get(ENV_DAYS)
    days = _parse_int(raw_days, DEFAULT_ARCHIVE_DAYS,
                      "archive_after_days", warnings)
    if days < RECENT_GUARD_DAYS:
        warnings.append(
            "config-warning: archive_after_days=%d < recent guard %d; "
            "floored to %d (last %d days are never touched)"
            % (days, RECENT_GUARD_DAYS, RECENT_GUARD_DAYS,
               RECENT_GUARD_DAYS))
        days = RECENT_GUARD_DAYS
    settle = DEFAULT_SETTLE_SECONDS
    raw_settle = settle_raw if settle_raw is not None else env.get(ENV_SETTLE)
    if raw_settle is not None and str(raw_settle).strip() != "":
        try:
            settle = float(str(raw_settle).strip())
            if settle < 0 or settle > 3600:
                raise ValueError
        except ValueError:
            warnings.append("config-warning: settle_seconds=%r invalid; using %s"
                            % (raw_settle, DEFAULT_SETTLE_SECONDS))
            settle = DEFAULT_SETTLE_SECONDS
    return {"archive_after_days": days, "settle_seconds": settle,
            "warnings": warnings}


def snapshot(path):
    st = os.lstat(path)
    return (st.st_ino, st.st_size, st.st_mtime_ns)


def _fsync_dir(path):
    try:
        fd = os.open(path or ".", os.O_RDONLY)
    except OSError:
        return
    try:
        os.fsync(fd)
    except OSError:
        pass
    finally:
        os.close(fd)


def _read_head_tail(path):
    """Return (first_raw_line, tail_lines_text). Never reads whole huge file."""
    size = os.path.getsize(path)
    with open(path, "rb") as f:
        head = f.readline(HEAD_WINDOW)
        if size > TAIL_WINDOW:
            f.seek(size - TAIL_WINDOW)
        tail = f.read()
    return head, tail.decode("utf-8", "replace")


def _parse_json_line(line):
    try:
        rec = json.loads(line)
    except Exception:
        return None
    return rec if isinstance(rec, dict) else None


def _tail_state(path, source):
    """Fail-safe liveness from the last complete JSONL line of the tail."""
    try:
        _, tail_text = _read_head_tail(path)
    except OSError as exc:
        return {"settled": False, "reason": "tail-read-error:%s" % exc,
                "last_kind": "", "marker": ""}
    lines = [ln.strip() for ln in tail_text.splitlines() if ln.strip()]
    if not lines:
        return {"settled": False, "reason": "tail-empty",
                "last_kind": "", "marker": ""}
    marker = ""
    m = MARKER_RE.search(tail_text)
    if m:
        marker = m.group(0)
    for idx, line in enumerate(lines):
        rec = _parse_json_line(line)
        if rec is None:
            if idx == len(lines) - 1:
                # Trailing partial/corrupt line means a writer may be active.
                return {"settled": False, "reason": "tail-partial-or-unparseable",
                        "last_kind": "", "marker": marker}
    # Find last significant record (skip trailing pi metadata records).
    recs = []
    for line in lines:
        rec = _parse_json_line(line)
        if rec is not None:
            recs.append(rec)
    if not recs:
        return {"settled": False, "reason": "tail-no-json-object",
                "last_kind": "", "marker": marker}
    if source == "transcripts":
        last = recs[-1]
        kind = last.get("kind") if isinstance(last.get("kind"), str) \
            else last.get("k")
        if not isinstance(kind, str):
            kind = ""
        return {"settled": kind == "turn_end",
                "reason": "settled-tail-turn_end" if kind == "turn_end"
                else "tail-not-turn_end:%s" % (kind or "unknown"),
                "last_kind": kind, "marker": marker}
    # .pi sessions
    significant = None
    for rec in reversed(recs):
        typ = rec.get("type")
        if typ in PI_TRAILING_METADATA:
            continue
        significant = rec
        break
    if significant is None:
        return {"settled": False, "reason": "pi-only-metadata",
                "last_kind": "", "marker": marker}
    typ = significant.get("type") or ""
    if typ != "message":
        return {"settled": False, "reason": "pi-last-type-%s" % (typ or "unknown"),
                "last_kind": "pi:%s" % (typ or "unknown"), "marker": marker}
    msg = significant.get("message")
    if not isinstance(msg, dict):
        return {"settled": False, "reason": "pi-message-malformed",
                "last_kind": "pi:message", "marker": marker}
    role = msg.get("role") or ""
    stop = msg.get("stopReason") or msg.get("stop_reason") or ""
    detail = "pi:message:%s:%s" % (role or "-", stop or "-")
    settled = role == "assistant" and stop in ("stop", "end_turn")
    return {"settled": settled,
            "reason": "settled-pi-assistant-stop" if settled
            else "pi-not-settled:%s" % detail,
            "last_kind": detail, "marker": marker}


def _header_meta(path):
    meta = {"header": {}, "conversation_id": "", "lane_id": "", "marker": ""}
    try:
        head, tail = _read_head_tail(path)
    except OSError:
        return meta
    text = head.decode("utf-8", "replace").strip()
    rec = _parse_json_line(text) if text else None
    if rec:
        safe = {}
        for key in SAFE_HEADER_KEYS:
            if key in rec and isinstance(rec[key], (str, int, float, bool)):
                val = rec[key]
                if isinstance(val, str):
                    val = val[:512]
                safe[key] = val
        meta["header"] = safe
        for key in ("id", "sessionId", "session_id", "conversationId",
                    "conversation_id"):
            val = rec.get(key)
            if isinstance(val, str) and val.strip():
                meta["conversation_id"] = val.strip()[:256]
                break
        for key in ("laneId", "lane_id"):
            val = rec.get(key)
            if isinstance(val, str) and val.strip():
                meta["lane_id"] = val.strip()[:256]
                break
        marker = rec.get("marker")
        if isinstance(marker, str) and MARKER_RE.fullmatch(marker.strip()):
            meta["marker"] = marker.strip()
    if not meta["conversation_id"]:
        meta["conversation_id"] = os.path.splitext(os.path.basename(path))[0][:256]
    if not meta["marker"]:
        m = MARKER_RE.search(tail)
        if m:
            meta["marker"] = m.group(0)
    return meta


def discover_plain(root):
    """Recursively list regular *.jsonl files; never follow symlinks."""
    out = []
    if not os.path.exists(root):
        return out, False
    if os.path.islink(root) or not os.path.isdir(root):
        raise ValueError("unsafe root (symlink/not a directory): %s" % root)
    stack = [root]
    while stack:
        cur = stack.pop()
        try:
            entries = sorted(os.scandir(cur), key=lambda e: e.name)
        except OSError:
            continue
        for entry in entries:
            path = entry.path
            try:
                if entry.is_symlink():
                    continue
                if entry.is_dir(follow_symlinks=False):
                    stack.append(path)
                elif entry.is_file(follow_symlinks=False) \
                        and entry.name.endswith(".jsonl"):
                    out.append(path)
            except OSError:
                continue
    out.sort()
    return out, True


def append_index(index_path, record):
    if not index_path:
        return
    if os.path.islink(index_path):
        raise RuntimeError("index-is-symlink")
    parent = os.path.dirname(os.path.abspath(index_path)) or "."
    os.makedirs(parent, exist_ok=True)
    line = json.dumps(record, ensure_ascii=False, sort_keys=True) + "\n"
    fd = os.open(index_path,
                 os.O_WRONLY | os.O_CREAT | os.O_APPEND | os.O_NOFOLLOW,
                 0o600)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write(line)
            fh.flush()
            os.fsync(fh.fileno())
    finally:
        _fsync_dir(parent)


def _gzip_archive(path, snap):
    """Atomically create verified <path>.gz; plain file is left in place."""
    gz_path = path + ".gz"
    if os.path.exists(gz_path):
        raise RuntimeError("archived-sibling-exists")
    st = os.lstat(path)
    tmp_path = "%s.tmp-%d" % (gz_path, os.getpid())
    hasher = hashlib.sha256()
    bytes_in = 0
    try:
        with open(path, "rb") as src, open(tmp_path, "wb") as raw_dst, \
                gzip.GzipFile(filename="", fileobj=raw_dst, mode="wb",
                              compresslevel=GZIP_LEVEL,
                              mtime=int(st.st_mtime)) as dst:
            while True:
                chunk = src.read(1 << 20)
                if not chunk:
                    break
                hasher.update(chunk)
                dst.write(chunk)
                bytes_in += len(chunk)
        if snapshot(path) != snap:
            raise RuntimeError("changed-during-compress")
        verify = hashlib.sha256()
        seen = 0
        with gzip.open(tmp_path, "rb") as fh:
            while True:
                chunk = fh.read(1 << 20)
                if not chunk:
                    break
                verify.update(chunk)
                seen += len(chunk)
        if seen != bytes_in or verify.hexdigest() != hasher.hexdigest():
            raise RuntimeError("verify-failed")
        os.utime(tmp_path, ns=(st.st_atime_ns, st.st_mtime_ns))
        if os.path.exists(gz_path):
            raise RuntimeError("archived-sibling-exists")
        os.replace(tmp_path, gz_path)
        _fsync_dir(os.path.dirname(path) or ".")
        if snapshot(path) != snap:
            # Source changed while replacing: do not keep a stale archive.
            try:
                os.unlink(gz_path)
            except OSError:
                pass
            _fsync_dir(os.path.dirname(path) or ".")
            raise RuntimeError("changed-during-compress")
        return gz_path, bytes_in, os.path.getsize(gz_path)
    except BaseException:
        try:
            os.unlink(tmp_path)
        except OSError:
            pass
        raise


class _CountingWriter:
    def __init__(self):
        self.count = 0

    def write(self, data):
        self.count += len(data)
        return len(data)

    def flush(self):
        pass


def measure_gzip_size(path, mtime):
    """Return exact gzip-6 byte size without writing to disk (dry-run)."""
    sink = _CountingWriter()
    with open(path, "rb") as src, \
            gzip.GzipFile(filename="", fileobj=sink, mode="wb",
                          compresslevel=GZIP_LEVEL, mtime=int(mtime)) as dst:
        shutil_copyfileobj(src, dst)
    return sink.count


def shutil_copyfileobj(src, dst):
    while True:
        chunk = src.read(1 << 20)
        if not chunk:
            return
        dst.write(chunk)


def _classify(path, source, cfg, now):
    try:
        st = os.lstat(path)
    except OSError as exc:
        return "skip-error", "lstat-failed:%s" % exc, None, None
    if statmod.S_ISLNK(st.st_mode) or not statmod.S_ISREG(st.st_mode):
        return "skip-not-regular", "not-regular", st, None
    if os.path.exists(path + ".gz"):
        return "skip-archived-sibling", "gz-sibling-exists", st, None
    age_days = (now - st.st_mtime) / 86400.0
    if age_days < RECENT_GUARD_DAYS:
        return ("skip-recent-guard",
                "age=%.2fd<%dd" % (age_days, RECENT_GUARD_DAYS), st, None)
    if age_days < cfg["archive_after_days"]:
        return ("skip-not-expired",
                "age=%.2fd<%dd" % (age_days, cfg["archive_after_days"]),
                st, None)
    tail = _tail_state(path, source)
    if not tail["settled"]:
        return "skip-inflight", tail["reason"], st, tail
    return "candidate", tail["reason"], st, tail


def run_source(source, root, cfg, mode, apply, index_path, out, now,
               sleep_fn):
    stats = {"scanned": 0, "candidates": 0, "archived": 0, "deleted": 0,
             "skipped": 0, "bytes_in": 0, "bytes_out": 0, "bytes_saved": 0,
             "missing_root": False}
    try:
        files, exists = discover_plain(root)
    except ValueError as exc:
        out("error: %s" % exc)
        return stats, 2
    if not exists:
        stats["missing_root"] = True
        out("skip-missing-root source=%s root=%s" % (source, root))
        return stats, 0
    jobs = []
    for path in files:
        stats["scanned"] += 1
        action, reason, st, tail = _classify(path, source, cfg, now)
        if action != "candidate":
            stats["skipped"] += 1
            out("%s source=%s path=%s reason=%s"
                % (action, source, path, reason))
            continue
        jobs.append((path, snapshot(path), st, tail, reason))
        stats["candidates"] += 1
        out("candidate source=%s path=%s age_days=%.2f bytes=%d last_kind=%s"
            % (source, path, (now - st.st_mtime) / 86400.0, st.st_size,
               tail.get("last_kind") or "-"))
    if cfg["settle_seconds"] > 0 and jobs:
        sleep_fn(cfg["settle_seconds"])
    for path, snap, st, tail, reason in jobs:
        try:
            cur = os.lstat(path)
        except OSError:
            stats["skipped"] += 1
            out("skip-vanished source=%s path=%s" % (source, path))
            continue
        if snapshot(path) != snap:
            stats["skipped"] += 1
            out("skip-changed-during-settle source=%s path=%s"
                % (source, path))
            continue
        age_days = (now - cur.st_mtime) / 86400.0
        if age_days < RECENT_GUARD_DAYS or age_days < cfg["archive_after_days"]:
            stats["skipped"] += 1
            out("skip-age-recheck source=%s path=%s age_days=%.2f"
                % (source, path, age_days))
            continue
        meta = _header_meta(path)
        base_record = {
            "v": 1,
            "schema": INDEX_SCHEMA,
            "ts": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now)),
            "source": source,
            "root": root,
            "conversation_id": meta["conversation_id"],
            "file_id": os.path.splitext(os.path.basename(path))[0],
            "lane_id": meta["lane_id"] or None,
            "marker": tail.get("marker") or meta["marker"] or None,
            "header": meta["header"],
            "original_path": path,
            "bytes_in": st.st_size,
            "mtime_ns": st.st_mtime_ns,
            "age_days": round(age_days, 4),
            "last_kind": tail.get("last_kind") or "",
            "reason": reason,
        }
        if mode == "delete":
            record = dict(base_record)
            record.update({"action": "delete", "archive_path": None,
                           "bytes_out": 0, "bytes_saved": st.st_size})
            if not apply:
                out("would-delete source=%s path=%s bytes=%d conversation_id=%s"
                    % (source, path, st.st_size, meta["conversation_id"]))
                continue
            try:
                append_index(index_path, record)
            except Exception as exc:
                stats["skipped"] += 1
                out("skip-index-error source=%s path=%s error=%s"
                    % (source, path, exc))
                continue
            try:
                if snapshot(path) != snap:
                    stats["skipped"] += 1
                    out("skip-changed-before-unlink source=%s path=%s"
                        % (source, path))
                    continue
                os.unlink(path)
                _fsync_dir(os.path.dirname(path) or ".")
            except OSError as exc:
                stats["skipped"] += 1
                out("skip-unlink-error source=%s path=%s error=%s"
                    % (source, path, exc))
                continue
            stats["deleted"] += 1
            stats["bytes_in"] += st.st_size
            stats["bytes_saved"] += st.st_size
            out("deleted source=%s path=%s bytes=%d conversation_id=%s"
                % (source, path, st.st_size, meta["conversation_id"]))
            continue
        # archive mode
        if not apply:
            out("would-archive source=%s path=%s bytes=%d conversation_id=%s"
                % (source, path, st.st_size, meta["conversation_id"]))
            continue
        try:
            gz_path, bytes_in, bytes_out = _gzip_archive(path, snap)
        except (RuntimeError, OSError) as exc:
            stats["skipped"] += 1
            out("skip-compress source=%s path=%s reason=%s"
                % (source, path, exc))
            continue
        record = dict(base_record)
        record.update({"action": "archive", "archive_path": gz_path,
                       "bytes_in": bytes_in, "bytes_out": bytes_out,
                       "bytes_saved": max(0, bytes_in - bytes_out)})
        try:
            append_index(index_path, record)
        except Exception as exc:
            # Index is mandatory for archive action: drop gz and keep plain.
            try:
                os.unlink(gz_path)
                _fsync_dir(os.path.dirname(path) or ".")
            except OSError:
                pass
            stats["skipped"] += 1
            out("skip-index-error source=%s path=%s error=%s"
                % (source, path, exc))
            continue
        try:
            if snapshot(path) != snap:
                # Source grew after archive: keep both? Fail-safe is keep plain
                # and remove stale archive so next round can retry.
                try:
                    os.unlink(gz_path)
                    _fsync_dir(os.path.dirname(path) or ".")
                except OSError:
                    pass
                stats["skipped"] += 1
                out("skip-changed-before-unlink source=%s path=%s"
                    % (source, path))
                continue
            os.unlink(path)
            _fsync_dir(os.path.dirname(path) or ".")
        except OSError as exc:
            stats["skipped"] += 1
            out("skip-unlink-error source=%s path=%s error=%s"
                % (source, path, exc))
            continue
        stats["archived"] += 1
        stats["bytes_in"] += bytes_in
        stats["bytes_out"] += bytes_out
        stats["bytes_saved"] += max(0, bytes_in - bytes_out)
        out("archived source=%s path=%s archive=%s bytes=%d->%d conversation_id=%s"
            % (source, path, gz_path, bytes_in, bytes_out,
               meta["conversation_id"]))
    return stats, 0


def main(argv=None, out=print):
    parser = argparse.ArgumentParser(
        description="Archive/delete old settled ACP and .pi sessions with index; "
                    "dry-run unless --apply. Escape: BRIDGE_SESSION_ARCHIVE_DISABLED=1")
    parser.add_argument("--transcripts-root",
                        default=os.environ.get("CODEG_ACP_TRANSCRIPTS")
                        or os.path.expanduser(
                            "~/.local/share/codeg/acp-transcripts"))
    parser.add_argument("--pi-root",
                        default=os.environ.get("BRIDGE_PI_SESSIONS_ROOT")
                        or os.path.expanduser("~/.pi/agent/sessions"))
    parser.add_argument("--index",
                        default=os.environ.get("BRIDGE_SESSION_ARCHIVE_INDEX")
                        or os.path.expanduser(
                            "~/.local/state/bridge/session-archive-index.jsonl"))
    parser.add_argument("--archive-after-days", default=None)
    parser.add_argument("--settle-seconds", default=None)
    parser.add_argument("--mode", choices=("archive", "delete"),
                        default=os.environ.get("BRIDGE_SESSION_ARCHIVE_MODE",
                                               "archive"))
    parser.add_argument("--apply", action="store_true",
                        help="actually archive/delete (default dry-run)")
    parser.add_argument("--disabled", action="store_true",
                        help="escape switch: stop all work and write nothing")
    args = parser.parse_args(argv)
    disabled = args.disabled or _truthy(os.environ.get(ENV_DISABLED))
    cfg = resolve_config(args.archive_after_days, args.settle_seconds)
    for warning in cfg["warnings"]:
        print(warning, file=sys.stderr)
    mode_label = "apply" if args.apply else "dry-run"
    if disabled:
        out("summary mode=%s disabled=true scanned=0 archived=0 deleted=0 "
            "skipped=0 bytes_in=0 bytes_out=0 bytes_saved=0 "
            "archive_after_days=%d recent_guard_days=%d index=%s"
            % (mode_label, cfg["archive_after_days"], RECENT_GUARD_DAYS,
               args.index))
        return 0
    for root in (args.transcripts_root, args.pi_root):
        if os.path.abspath(root) == os.sep:
            print("refusing bad root: %r (must not be /)" % root,
                  file=sys.stderr)
            return 2
    now = time.time()
    total = {"scanned": 0, "candidates": 0, "archived": 0, "deleted": 0,
             "skipped": 0, "bytes_in": 0, "bytes_out": 0, "bytes_saved": 0}
    rc = 0
    for source, root in (("transcripts", args.transcripts_root),
                         ("pi", args.pi_root)):
        stats, src_rc = run_source(source, root, cfg, args.mode, args.apply,
                                   args.index, out, now, time.sleep)
        if src_rc != 0:
            rc = src_rc
        for key in total:
            total[key] += stats.get(key, 0)
    out("summary mode=%s disabled=false scanned=%d candidates=%d "
        "archived=%d deleted=%d skipped=%d bytes_in=%d bytes_out=%d "
        "bytes_saved=%d archive_after_days=%d recent_guard_days=%d "
        "index=%s"
        % (mode_label, total["scanned"], total["candidates"],
           total["archived"], total["deleted"], total["skipped"],
           total["bytes_in"], total["bytes_out"], total["bytes_saved"],
           cfg["archive_after_days"], RECENT_GUARD_DAYS, args.index))
    return rc


if __name__ == "__main__":
    sys.exit(main())
