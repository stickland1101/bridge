#!/usr/bin/python3
"""ACP transcript retention governor: gzip settled transcripts, list (and
optionally delete) long-expired archives.

Background (2026-12-15): control-plane disk was down to ~9.5G free with
~3.3GB of codeg transcripts in ~/.local/share/codeg/acp-transcripts/
(~359MB/185 files added in 12h, largest single file 23.7MB). Transcripts
are the main growth source, so settled ones are gzip-compressed after a
retention window and archives past a longer window become deletion
candidates. This tool is the ops-side governor; the bridge binary side
stays compatible because:

  * internal/dispatch.InspectTranscript transparently reads `<id>.jsonl.gz`
    (same lines/turns/tail-sha as the plain file);
  * cmd/acp-remote findTranscript falls back to `<id>.jsonl.gz`;
  * cmd/bridge liveFromTranscripts never treats `.jsonl.gz` as live.

Keeper contract (filesystem level, for external keepers that judge
liveness by transcript growth and settlement by the transcript tail):
`.jsonl.gz` existing next to / instead of `.jsonl` means "settled and
archived" -- never "active". A plain `.jsonl` that stops growing is
quiet; a `.jsonl.gz` is archived by definition.

Rules (conservative, in order):
  * Only regular files directly under <root>/<agent>/ are considered;
    symlinks and other types are skipped. Nothing outside --root.
  * ACTIVE / GROWING files are never touched: age is judged by mtime,
    and every candidate is re-stat'ed after a settle window -- if size,
    mtime_ns or inode changed, the file is skipped (double judge).
  * SETTLED means all of: mtime older than --compress-after-days,
    unchanged across the settle window, and the tail is not
    mid-first-turn (see below). A file whose last parseable record is
    not `turn_end` and which has no `turn_end` in its tail window is
    skipped as unsettled at any age. A file older than
    --delete-after-days that completed at least one turn (a `turn_end`
    exists in the tail window) counts as settled-by-age even if its
    last record is a trailing update: 30d without growth is abandoned,
    not active.
  * Compression is atomic: stream to `<id>.jsonl.gz.tmp-<pid>` in the
    same directory, re-stat the source (abort if changed), verify the
    gzip by decompressing it and comparing size+sha256, refuse to
    overwrite an existing `.jsonl.gz`, os.replace into place, set the
    archive mtime to the *original* mtime (aging is by last activity,
    not compression date), re-stat once more, and only then unlink the
    plain file. If the plain file reappears (session resumed), the
    archive sibling blocks every further action on both files.
  * Deletion only ever removes `.jsonl.gz` archives older than
    --delete-after-days with no plain sibling, only under the explicit
    --apply-delete flag, and only after the same double-stat check.
    Plain `.jsonl` files are never deleted directly.

Modes:
  * default: dry-run. Prints would-compress / delete-candidate lines,
    writes nothing (not even temp files).
  * --apply: gzip settled expired transcripts. Deletion candidates are
    still only listed.
  * --apply-delete: additionally delete expired archives listed as
    delete-candidates. Deliberately a separate flag from --apply so
    compressing (reversible) and deleting (irreversible) need two
    distinct operator decisions.

Config (days): CLI --compress-after-days / --delete-after-days >
env BRIDGE_TRANSCRIPT_COMPRESS_DAYS / BRIDGE_TRANSCRIPT_DELETE_DAYS >
defaults 7 / 30. Invalid config (non-numeric, compress < 1,
delete <= compress, absurd values) does NOT abort: it warns on stderr
and falls back to the 7/30 defaults, so a typo in a timer unit degrades
to safe defaults instead of compressing everything or nothing.
--settle-seconds (env BRIDGE_TRANSCRIPT_SETTLE_SECONDS, default 1.0,
0 allowed) is the double-stat window; invalid values fall back to 1.0.

Examples:
  python3 deploy/transcript-retention.py                 # dry-run report
  python3 deploy/transcript-retention.py --apply         # compress only
  python3 deploy/transcript-retention.py --apply --apply-delete
  python3 deploy/transcript-retention.py --check ~/.local/share/codeg/acp-transcripts/pi-remote/<id>.jsonl

Exit codes: 0 ok (including dry-run), 1 --check found nothing,
2 usage / bad --root.
"""
import argparse
import gzip
import hashlib
import os
import stat as statmod
import sys
import time

DEFAULT_COMPRESS_DAYS = 7
DEFAULT_DELETE_DAYS = 30
DEFAULT_SETTLE_SECONDS = 1.0
MAX_DAYS = 3650
TAIL_WINDOW = 128 << 10
ENV_COMPRESS = "BRIDGE_TRANSCRIPT_COMPRESS_DAYS"
ENV_DELETE = "BRIDGE_TRANSCRIPT_DELETE_DAYS"
ENV_SETTLE = "BRIDGE_TRANSCRIPT_SETTLE_SECONDS"


class Config:
    def __init__(self, compress_days, delete_days, settle_seconds, warnings):
        self.compress_days = compress_days
        self.delete_days = delete_days
        self.settle_seconds = settle_seconds
        self.warnings = warnings

    def __repr__(self):
        return ("Config(compress_days=%r, delete_days=%r, settle_seconds=%r)"
                % (self.compress_days, self.delete_days, self.settle_seconds))


def _parse_days(raw, fallback, name, warnings):
    """Parse one day count; invalid -> fallback + warning (never raises)."""
    if raw is None or (isinstance(raw, str) and raw.strip() == ""):
        return fallback
    try:
        value = int(str(raw).strip(), 10)
    except ValueError:
        warnings.append("config-warning: %s=%r is not an integer; "
                        "falling back to %d" % (name, raw, fallback))
        return fallback
    if value < 1 or value > MAX_DAYS:
        warnings.append("config-warning: %s=%d out of range [1,%d]; "
                        "falling back to %d" % (name, value, MAX_DAYS, fallback))
        return fallback
    return value


def resolve_config(compress_raw=None, delete_raw=None, settle_raw=None,
                   env=None):
    """Resolve CLI > env > defaults; any invalid pair falls back to 7/30."""
    env = os.environ if env is None else env
    warnings = []
    compress = _parse_days(
        compress_raw if compress_raw is not None else env.get(ENV_COMPRESS),
        DEFAULT_COMPRESS_DAYS, "--compress-after-days", warnings)
    delete = _parse_days(
        delete_raw if delete_raw is not None else env.get(ENV_DELETE),
        DEFAULT_DELETE_DAYS, "--delete-after-days", warnings)
    if delete <= compress:
        warnings.append(
            "config-warning: delete_after_days (%d) must be > "
            "compress_after_days (%d); falling back to %d/%d"
            % (delete, compress, DEFAULT_COMPRESS_DAYS, DEFAULT_DELETE_DAYS))
        compress, delete = DEFAULT_COMPRESS_DAYS, DEFAULT_DELETE_DAYS
    settle = DEFAULT_SETTLE_SECONDS
    raw_settle = settle_raw if settle_raw is not None else env.get(ENV_SETTLE)
    if raw_settle is not None and str(raw_settle).strip() != "":
        try:
            settle = float(str(raw_settle).strip())
            if settle < 0 or settle > 3600:
                raise ValueError
        except ValueError:
            warnings.append("config-warning: --settle-seconds=%r invalid; "
                            "falling back to %s" % (raw_settle, DEFAULT_SETTLE_SECONDS))
            settle = DEFAULT_SETTLE_SECONDS
    return Config(compress, delete, settle, warnings)


def snapshot(path):
    st = os.lstat(path)
    return (st.st_ino, st.st_size, st.st_mtime_ns)


def tail_info(path):
    """(last_kind, has_turn_end, parseable) from the last TAIL_WINDOW bytes."""
    import json
    try:
        size = os.path.getsize(path)
        with open(path, "rb") as f:
            if size > TAIL_WINDOW:
                f.seek(size - TAIL_WINDOW)
            data = f.read()
    except OSError:
        return "", False, False
    last_kind = ""
    has_turn_end = False
    parseable = False
    for line in data.decode("utf-8", "replace").splitlines()[::-1]:
        line = line.strip()
        if not line:
            continue
        try:
            rec = json.loads(line)
        except ValueError:
            continue
        if not isinstance(rec, dict):
            continue
        kind = rec.get("kind") or rec.get("k") or ""
        if not isinstance(kind, str):
            continue
        parseable = True
        if not last_kind:
            last_kind = kind
        if kind == "turn_end":
            has_turn_end = True
            if last_kind:
                break
    return last_kind, has_turn_end, parseable


def transcript_state(path):
    """Keeper contract: 'archived' if <path>.gz (or path itself .gz) exists
    as a file, 'plain' if the plain transcript exists, else 'missing'."""
    if path.endswith(".jsonl.gz"):
        return "archived" if os.path.isfile(path) else "missing"
    if not path.endswith(".jsonl"):
        # Bare <id> form: <id>.jsonl.gz / <id>.jsonl
        if os.path.isfile(path + ".jsonl.gz"):
            return "archived"
        return "plain" if os.path.isfile(path + ".jsonl") else "missing"
    sibling = path + ".gz"
    if os.path.isfile(sibling):
        return "archived"
    if os.path.isfile(path):
        return "plain"
    return "missing"


def is_archived_transcript(path):
    return transcript_state(path) == "archived"


def compress_file(path, snap):
    """Atomically gzip `path` to `path + '.gz'`; source must still match
    snap. Returns (gz_path, bytes_in, bytes_out). Raises RuntimeError
    with a skip reason if the file changed or the archive exists."""
    gz_path = path + ".gz"
    if os.path.exists(gz_path):
        raise RuntimeError("archived-sibling-exists")
    st = os.lstat(path)
    hasher = hashlib.sha256()
    tmp_path = "%s.tmp-%d" % (gz_path, os.getpid())
    bytes_in = 0
    try:
        with open(path, "rb") as src, \
                gzip.GzipFile(filename=tmp_path, mode="wb", compresslevel=6,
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
        # Verify by decompressing: size + sha256 must match what we read.
        verify = hashlib.sha256()
        seen = 0
        with gzip.open(tmp_path, "rb") as f:
            while True:
                chunk = f.read(1 << 20)
                if not chunk:
                    break
                verify.update(chunk)
                seen += len(chunk)
        if seen != bytes_in or verify.hexdigest() != hasher.hexdigest():
            raise RuntimeError("verify-failed")
        if os.path.exists(gz_path):
            raise RuntimeError("archived-sibling-exists")
        # Archive aging is by last transcript activity, not compress date.
        os.utime(tmp_path, ns=(st.st_atime_ns, st.st_mtime_ns))
        os.replace(tmp_path, gz_path)
        _fsync_dir(os.path.dirname(path) or ".")
        if snapshot(path) != snap:
            # Appends landed while compressing: the archive is stale,
            # the plain file (with the new data) must survive.
            os.unlink(gz_path)
            _fsync_dir(os.path.dirname(path) or ".")
            raise RuntimeError("changed-during-compress")
        os.unlink(path)
        _fsync_dir(os.path.dirname(path) or ".")
        return gz_path, bytes_in, os.path.getsize(gz_path)
    except BaseException:
        try:
            os.unlink(tmp_path)
        except OSError:
            pass
        raise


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


def _classify_plain(path, st, cfg, now):
    """Return (action, reason, detail). action in
    compress|skip-active-recent|skip-unsettled|skip-not-regular|
    skip-archived-sibling."""
    if statmod.S_ISLNK(st.st_mode) or not statmod.S_ISREG(st.st_mode):
        return "skip-not-regular", "not a regular file", ""
    if os.path.exists(path + ".gz"):
        return "skip-archived-sibling", ".jsonl.gz sibling exists (resumed?)", ""
    age_days = (now - st.st_mtime) / 86400.0
    if age_days < cfg.compress_days:
        return ("skip-active-recent",
                "age %.2fd < %dd" % (age_days, cfg.compress_days), "")
    last_kind, has_turn_end, parseable = tail_info(path)
    if not parseable:
        return "skip-unsettled", "no parseable record in tail", ""
    if last_kind != "turn_end":
        if age_days >= cfg.delete_days and has_turn_end:
            return ("compress", "settled-by-age (completed turns, %.2fd idle)"
                    % age_days, last_kind or "-")
        return ("skip-unsettled",
                "last_kind=%s is not turn_end" % (last_kind or "-"), last_kind)
    return "compress", "settled (tail turn_end, %.2fd idle)" % age_days, last_kind


def run(root, cfg, apply=False, apply_delete=False, out=print, now=None,
        sleep_fn=None):
    now = time.time() if now is None else now
    if sleep_fn is None:
        sleep_fn = time.sleep
    summary = {
        "mode": "apply" if apply else "dry-run",
        "root": root,
        "compress_after_days": cfg.compress_days,
        "delete_after_days": cfg.delete_days,
        "compress_candidates": 0,
        "compressed": 0,
        "delete_candidates": 0,
        "deleted": 0,
        "skipped": 0,
        "archived_kept": 0,
        "reclaimed_estimate": 0,
    }
    plains = []   # (path, stat, snap)
    archives = []  # (path, stat, snap)
    try:
        agents = sorted(os.listdir(root))
    except OSError as exc:
        out("error: cannot list %s: %s" % (root, exc))
        return summary
    for agent in agents:
        agent_dir = os.path.join(root, agent)
        if not os.path.isdir(agent_dir) or os.path.islink(agent_dir):
            continue
        try:
            names = sorted(os.listdir(agent_dir))
        except OSError:
            continue
        for name in names:
            path = os.path.join(agent_dir, name)
            if name.endswith(".jsonl.gz"):
                archives.append(path)
            elif name.endswith(".jsonl"):
                plains.append(path)

    compress_jobs = []  # (path, snap, bytes, detail)
    for path in plains:
        try:
            st = os.lstat(path)
        except OSError:
            continue
        action, reason, detail = _classify_plain(path, st, cfg, now)
        if action == "compress":
            compress_jobs.append((path, snapshot(path), st.st_size, detail))
            summary["compress_candidates"] += 1
        else:
            summary["skipped"] += 1
            out("%s %s (%s)" % (action, path, reason))

    delete_jobs = []  # (path, snap, bytes)
    for path in archives:
        try:
            st = os.lstat(path)
        except OSError:
            continue
        if os.path.islink(path) or not statmod.S_ISREG(st.st_mode):
            summary["skipped"] += 1
            out("skip-not-regular %s (not a regular file)" % path)
            continue
        if os.path.exists(path[:-3]):  # plain sibling resumed
            summary["skipped"] += 1
            out("skip-archived-sibling %s (plain .jsonl exists)" % path)
            continue
        age_days = (now - st.st_mtime) / 86400.0
        if age_days >= cfg.delete_days:
            delete_jobs.append((path, snapshot(path), st.st_size))
            summary["delete_candidates"] += 1
        else:
            summary["archived_kept"] += 1
            out("keep-archived %s (age %.2fd < %dd)"
                % (path, age_days, cfg.delete_days))

    # Double judge: candidates must be byte-identical after the settle
    # window, and still old enough (mtime may have moved).
    if cfg.settle_seconds > 0 and (compress_jobs or delete_jobs):
        sleep_fn(cfg.settle_seconds)

    def still_stable(path, snap):
        try:
            cur = snapshot(path)
            st = os.lstat(path)
        except OSError:
            return False
        if cur != snap:
            return False
        return (now - st.st_mtime) / 86400.0 >= cfg.compress_days

    for path, snap, size, detail in compress_jobs:
        if not still_stable(path, snap):
            summary["skipped"] += 1
            out("skip-changed-during-settle %s (grew or touched)" % path)
            continue
        if not apply:
            summary["reclaimed_estimate"] += size
            out("would-compress %s bytes=%d last_kind=%s"
                % (path, size, detail or "turn_end"))
            continue
        try:
            gz_path, bytes_in, bytes_out = compress_file(path, snap)
        except RuntimeError as exc:
            summary["skipped"] += 1
            out("skip-%s %s" % (exc, path))
            continue
        except OSError as exc:
            summary["skipped"] += 1
            out("skip-error %s (%s)" % (path, exc))
            continue
        summary["compressed"] += 1
        summary["reclaimed_estimate"] += max(0, bytes_in - bytes_out)
        out("compressed %s -> %s bytes=%d->%d"
            % (path, gz_path, bytes_in, bytes_out))

    for path, snap, size in delete_jobs:
        if not apply_delete:
            summary["reclaimed_estimate"] += size
            out("delete-candidate %s bytes=%d age_days=%.2f"
                % (path, size, (now - os.lstat(path).st_mtime) / 86400.0
                   if os.path.exists(path) else -1))
            continue
        try:
            if snapshot(path) != snap:
                summary["skipped"] += 1
                out("skip-changed-during-settle %s" % path)
                continue
            os.unlink(path)
            _fsync_dir(os.path.dirname(path) or ".")
        except OSError as exc:
            summary["skipped"] += 1
            out("skip-error %s (%s)" % (path, exc))
            continue
        summary["deleted"] += 1
        summary["reclaimed_estimate"] += size
        out("deleted %s bytes=%d" % (path, size))

    out("summary mode=%s compress_candidates=%d compressed=%d "
        "delete_candidates=%d deleted=%d skipped=%d archived_kept=%d "
        "reclaimed_estimate=%d root=%s compress_after_days=%d "
        "delete_after_days=%d"
        % (summary["mode"], summary["compress_candidates"],
           summary["compressed"], summary["delete_candidates"],
           summary["deleted"], summary["skipped"],
           summary["archived_kept"], summary["reclaimed_estimate"],
           root, cfg.compress_days, cfg.delete_days))
    return summary


def main(argv=None, out=print):
    parser = argparse.ArgumentParser(
        description="Gzip settled ACP transcripts; list/delete expired "
                    "archives. Dry-run unless --apply.")
    parser.add_argument("--root",
                        default=os.environ.get("CODEG_ACP_TRANSCRIPTS")
                        or os.path.expanduser(
                            "~/.local/share/codeg/acp-transcripts"),
                        help="transcripts root (<root>/<agent>/*.jsonl)")
    parser.add_argument("--compress-after-days", default=None)
    parser.add_argument("--delete-after-days", default=None)
    parser.add_argument("--settle-seconds", default=None)
    parser.add_argument("--apply", action="store_true",
                        help="actually gzip (default is dry-run)")
    parser.add_argument("--apply-delete", action="store_true",
                        help="actually delete expired .jsonl.gz archives")
    parser.add_argument("--check", default=None, metavar="PATH",
                        help="print archived|plain|missing for PATH "
                             "(<id>.jsonl or <id>); for keeper compat checks")
    args = parser.parse_args(argv)

    cfg = resolve_config(args.compress_after_days, args.delete_after_days,
                         args.settle_seconds)
    for warning in cfg.warnings:
        print(warning, file=sys.stderr)

    if args.check:
        target = args.check
        if not (target.endswith(".jsonl") or target.endswith(".jsonl.gz")):
            target += ".jsonl"
        state = transcript_state(target)
        out(state)
        return 0 if state != "missing" else 1

    root = args.root
    if root != "/" and os.path.isdir(root) \
            and not os.path.islink(root):
        pass
    else:
        print("refusing bad --root: %r (must be an existing directory, "
              "not / or a symlink)" % root, file=sys.stderr)
        return 2
    run(root, cfg, apply=args.apply, apply_delete=args.apply_delete, out=out)
    return 0


if __name__ == "__main__":
    sys.exit(main())
