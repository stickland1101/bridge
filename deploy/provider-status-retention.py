#!/usr/bin/python3
"""Provider-status retention governor.

Separates provider-status current state from history and prunes only history:
  * events older than --retention-days (and caps the array at --max-events)
  * duplicate backend rows in the current-state array (same instance_id UUID,
    falling back to same name only for legacy rows without instance_id; keeps
    the best row)

Dry-run is the default; --apply rewrites files atomically. Symlinks are never
followed, files changed while being inspected are skipped, and current state
outside events/backends is preserved byte-for-byte in meaning.
"""
import argparse
import json
import os
import stat
import sys
import time
from datetime import datetime, timezone

DEFAULT_RETENTION_DAYS = 14
DEFAULT_MAX_EVENTS = 0  # 0 = unlimited; only an explicit --max-events / env caps history
MAX_DAYS = 3650
ENV_RETENTION_DAYS = "BRIDGE_PROVIDER_STATUS_RETENTION_DAYS"
ENV_MAX_EVENTS = "BRIDGE_PROVIDER_STATUS_MAX_EVENTS"


def _parse_int(raw):
    if isinstance(raw, bool):
        return None
    try:
        return int(str(raw).strip())
    except (TypeError, ValueError):
        return None


def resolve_config(retention_raw=None, max_events_raw=None, env=None):
    env = os.environ if env is None else env
    warnings = []
    if retention_raw is None:
        retention_raw = env.get(ENV_RETENTION_DAYS)
    days = _parse_int(retention_raw)
    if days is None:
        if retention_raw not in (None, ""):
            warnings.append(f"invalid {ENV_RETENTION_DAYS}={retention_raw!r}; using {DEFAULT_RETENTION_DAYS}")
        days = DEFAULT_RETENTION_DAYS
    elif days <= 0 or days > MAX_DAYS:
        warnings.append(f"out-of-range retention days {days}; using {DEFAULT_RETENTION_DAYS}")
        days = DEFAULT_RETENTION_DAYS

    if max_events_raw is None:
        max_events_raw = env.get(ENV_MAX_EVENTS)
    max_events = _parse_int(max_events_raw)
    if max_events is None:
        if max_events_raw not in (None, ""):
            warnings.append(f"invalid {ENV_MAX_EVENTS}={max_events_raw!r}; using {DEFAULT_MAX_EVENTS}")
        max_events = DEFAULT_MAX_EVENTS
    elif max_events < 0:
        # 只有负值无意义（回退不限）；显式正数不设自设上界。
        warnings.append(f"negative max events {max_events}; using {DEFAULT_MAX_EVENTS}")
        max_events = DEFAULT_MAX_EVENTS
    return {"retention_days": days, "max_events": max_events, "warnings": warnings}


def default_roots(env=None):
    env = os.environ if env is None else env
    for key in ("BRIDGE_PROVIDER_STATUS_DIR", "COLAB_LAB_PROVIDER_STATUS_DIR"):
        value = (env.get(key) or "").strip()
        if value:
            return [value]
    home = os.path.expanduser("~")
    roots = [os.path.join(home, ".config", "bridge", "provider-status")]
    state = (env.get("COLAB_LAB_STATE") or "").strip()
    if state:
        roots.append(os.path.join(state, "provider-status"))
    else:
        roots.append(os.path.join(home, ".local", "state", "colab-lab", "provider-status"))
    roots.append(os.path.join(home, ".config", "bridge", "provider-status.d"))
    seen = set()
    out = []
    for root in roots:
        if root not in seen:
            seen.add(root)
            out.append(root)
    return out


def safe_root(root):
    if not root or os.path.abspath(root) == os.path.sep:
        return False
    try:
        st = os.lstat(root)
    except OSError:
        return False
    return stat.S_ISDIR(st.st_mode) and not stat.S_ISLNK(st.st_mode)


def event_ts(raw):
    if isinstance(raw, bool) or raw is None:
        return None
    if isinstance(raw, (int, float)):
        return float(raw)
    text = str(raw).strip()
    if not text:
        return None
    try:
        return float(text)
    except ValueError:
        pass
    try:
        dt = datetime.fromisoformat(text.replace("Z", "+00:00"))
    except ValueError:
        return None
    if dt.tzinfo is None:
        dt = dt.replace(tzinfo=timezone.utc)
    return dt.timestamp()


def prune_events(events, cutoff, max_events):
    if not isinstance(events, list):
        return events, 0
    kept = []
    dropped = 0
    for event in events:
        ts = event_ts(event.get("ts")) if isinstance(event, dict) else None
        if ts is not None and ts < cutoff:
            dropped += 1
            continue
        kept.append(event)
    if max_events > 0 and len(kept) > max_events:
        dropped += len(kept) - max_events
        kept = kept[-max_events:]
    return kept, dropped


def _positive_number(raw):
    if isinstance(raw, bool):
        return False
    if isinstance(raw, (int, float)):
        return raw > 0
    try:
        return float(str(raw).strip()) > 0
    except (TypeError, ValueError):
        return False


def backend_score(backend):
    if not isinstance(backend, dict):
        return -1
    score = 0
    if backend.get("health_ok") is True:
        score += 8
    state = str(backend.get("state") or "").strip().lower()
    if state and state != "offline":
        score += 4
    sessions = backend.get("sessions")
    if isinstance(sessions, dict):
        if _positive_number(sessions.get("active")):
            score += 2
        if _positive_number(sessions.get("max")):
            score += 1
    return score


def backend_identity(backend):
    """Dedupe key: instance UUID first, legacy name fallback only when UUID absent."""
    if not isinstance(backend, dict):
        return ""
    instance_id = str(backend.get("instance_id") or "").strip().lower()
    if instance_id:
        return "instance:" + instance_id
    name = str(backend.get("name") or "").strip().lower()
    if name:
        return "name:" + name
    return ""


def dedupe_backends(backends):
    if not isinstance(backends, list) or len(backends) < 2:
        return backends, 0
    out = []
    index = {}
    dropped = 0
    for backend in backends:
        key = backend_identity(backend)
        if not key:
            out.append(backend)
            continue
        if key in index:
            pos = index[key]
            if backend_score(backend) >= backend_score(out[pos]):
                out[pos] = backend
            dropped += 1
            continue
        index[key] = len(out)
        out.append(backend)
    return out, dropped


def prepare_document(doc, cfg, now, dedupe=True):
    if not isinstance(doc, dict):
        return None, 0, 0
    events_pruned = 0
    backends_pruned = 0
    cutoff = now - cfg["retention_days"] * 86400
    if isinstance(doc.get("events"), list):
        new_events, events_pruned = prune_events(doc["events"], cutoff, cfg["max_events"])
        doc["events"] = new_events
    if dedupe and isinstance(doc.get("backends"), list):
        new_backends, backends_pruned = dedupe_backends(doc["backends"])
        doc["backends"] = new_backends
    return doc, events_pruned, backends_pruned


def _dump(doc, pretty):
    if pretty:
        return (json.dumps(doc, ensure_ascii=False, indent=1) + "\n").encode("utf-8")
    return json.dumps(doc, ensure_ascii=False, separators=(",", ":")).encode("utf-8")


def serialize_document(doc, raw):
    pretty = b"\n" in raw
    new = _dump(doc, pretty)
    if len(new) >= len(raw):
        compact = _dump(doc, False)
        if len(compact) < len(new):
            new = compact
    return new


def snapshot(path):
    st = os.lstat(path)
    return (st.st_ino, st.st_size, st.st_mtime_ns)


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


def write_atomic(path, data, mode):
    tmp = f"{path}.tmp-{os.getpid()}"
    try:
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "wb") as fh:
            fh.write(data)
            fh.flush()
            os.fsync(fh.fileno())
        os.chmod(tmp, stat.S_IMODE(mode))
        os.replace(tmp, path)
        _fsync_dir(os.path.dirname(path) or ".")
    finally:
        try:
            os.unlink(tmp)
        except OSError:
            pass


def run(roots, cfg, apply=False, dedupe=True, settle_seconds=0.2, now=None,
        out=None, sleep_fn=time.sleep):
    out = out or (lambda line: print(line))
    now = time.time() if now is None else now
    summary = {
        "mode": "apply" if apply else "dry-run",
        "roots": list(roots),
        "files_seen": 0,
        "candidates": 0,
        "files_rewritten": 0,
        "events_pruned": 0,
        "backends_pruned": 0,
        "bytes_before": 0,
        "bytes_after": 0,
        "bytes_saved": 0,
        "skipped": 0,
    }
    candidates = []
    for root in roots:
        if not safe_root(root):
            out(f"skip-root {root} (missing, symlink, or unsafe root)")
            continue
        try:
            names = sorted(os.listdir(root))
        except OSError as exc:
            out(f"skip-root {root} ({exc})")
            continue
        for name in names:
            if not name.endswith(".json"):
                continue
            path = os.path.join(root, name)
            try:
                st = os.lstat(path)
            except OSError:
                continue
            if not stat.S_ISREG(st.st_mode) or stat.S_ISLNK(st.st_mode):
                summary["skipped"] += 1
                out(f"skip-nonregular {path}")
                continue
            summary["files_seen"] += 1
            snap = (st.st_ino, st.st_size, st.st_mtime_ns)
            try:
                with open(path, "rb") as fh:
                    raw = fh.read()
                doc = json.loads(raw.decode("utf-8"))
            except (OSError, UnicodeDecodeError, json.JSONDecodeError) as exc:
                summary["skipped"] += 1
                out(f"skip-invalid {path} ({exc})")
                continue
            if not isinstance(doc, dict):
                summary["skipped"] += 1
                out(f"skip-invalid {path} (top-level is not an object)")
                continue
            new_doc, ev_dropped, be_dropped = prepare_document(doc, cfg, now, dedupe)
            if not ev_dropped and not be_dropped:
                summary["skipped"] += 1
                out(f"skip-unchanged {path}")
                continue
            new_raw = serialize_document(new_doc, raw)
            if len(new_raw) >= len(raw):
                summary["skipped"] += 1
                out(f"skip-no-shrink {path} ({len(raw)} -> {len(new_raw)} bytes)")
                continue
            candidates.append({
                "path": path, "snap": snap, "raw_len": len(raw), "new_raw": new_raw,
                "events": ev_dropped, "backends": be_dropped,
                "mode": st.st_mode,
            })
    summary["candidates"] = len(candidates)
    if apply and candidates and settle_seconds > 0:
        sleep_fn(settle_seconds)
    for item in candidates:
        path = item["path"]
        if apply:
            try:
                if snapshot(path) != item["snap"]:
                    summary["skipped"] += 1
                    out(f"skip-changed {path}")
                    continue
                write_atomic(path, item["new_raw"], item["mode"])
            except OSError as exc:
                summary["skipped"] += 1
                out(f"skip-write-error {path} ({exc})")
                continue
            summary["events_pruned"] += item["events"]
            summary["backends_pruned"] += item["backends"]
            summary["files_rewritten"] += 1
            summary["bytes_before"] += item["raw_len"]
            summary["bytes_after"] += len(item["new_raw"])
            summary["bytes_saved"] += item["raw_len"] - len(item["new_raw"])
            out(f"pruned {path} events={item['events']} backends={item['backends']} "
                f"bytes={item['raw_len']}->{len(item['new_raw'])}")
        else:
            summary["events_pruned"] += item["events"]
            summary["backends_pruned"] += item["backends"]
            summary["bytes_before"] += item["raw_len"]
            summary["bytes_after"] += len(item["new_raw"])
            summary["bytes_saved"] += item["raw_len"] - len(item["new_raw"])
            out(f"would-prune {path} events={item['events']} backends={item['backends']} "
                f"bytes={item['raw_len']}->{len(item['new_raw'])}")
    out(
        f"summary mode={summary['mode']} files={summary['files_seen']} "
        f"candidates={summary['candidates']} rewritten={summary['files_rewritten']} "
        f"events_pruned={summary['events_pruned']} backends_pruned={summary['backends_pruned']} "
        f"bytes_saved={summary['bytes_saved']} skipped={summary['skipped']} "
        f"retention_days={cfg['retention_days']} max_events={cfg['max_events']}"
    )
    return summary


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", action="append", default=None,
                        help="provider-status directory (repeatable; default discovery)")
    parser.add_argument("--retention-days", default=None)
    parser.add_argument("--max-events", default=None)
    parser.add_argument("--no-dedupe-backends", action="store_true")
    parser.add_argument("--settle-seconds", type=float, default=0.2)
    parser.add_argument("--apply", action="store_true", help="rewrite files (default: dry-run)")
    parser.add_argument("--json", action="store_true", help="emit summary JSON only")
    args = parser.parse_args(argv)

    cfg = resolve_config(args.retention_days, args.max_events)
    for warning in cfg["warnings"]:
        print(f"warning: {warning}", file=sys.stderr)
    roots = args.root if args.root is not None else default_roots()
    if args.root is not None:
        bad = [r for r in roots if not safe_root(r)]
        if bad:
            for root in bad:
                print(f"error: unsafe or missing root {root}", file=sys.stderr)
            return 2

    lines = []
    summary = run(
        roots, cfg, apply=args.apply, dedupe=not args.no_dedupe_backends,
        settle_seconds=max(0.0, args.settle_seconds), out=lines.append,
    )
    if args.json:
        print(json.dumps(summary, ensure_ascii=False, sort_keys=True))
    else:
        for line in lines:
            print(line)
    return 0


if __name__ == "__main__":
    sys.exit(main())
