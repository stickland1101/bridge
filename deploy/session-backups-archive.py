#!/usr/bin/python3
"""Incremental zstd archive for colab-lab session-backup snapshots.

The snapshot writer (outside this repo) keeps full copies under
``<root>/YYYYMMDD-HHMMSS/``. Keeping every copy is expensive, while deleting
old copies loses recovery history. This tool stores snapshots in a
content-addressed zstd store instead:

  * every regular file is hashed (sha256) and compressed once into
    ``blobs/<sha[:2]>/<sha>.zst``; identical content in later snapshots is
    reused, not recompressed (incremental archive);
  * each snapshot gets one manifest ``snapshots/<name>.json`` with relative
    path, type, mode, mtime and (for files) size/sha256/blob id;
  * ``restore`` rebuilds a snapshot from its manifest, verifying size+sha256
    of every blob before writing, and refuses non-empty destinations unless
    ``--force`` is given;
  * ``gc`` is the retention exit: manifests expire by count/age/total bytes
    (newest always protected) and only then are unreferenced blobs deleted.
    Dry-run is the default and writes nothing.

Safety rules:
  * snapshot/archive paths must be real directories, never symlinks, and
    ``/`` is refused; relative manifest paths are validated (no absolute or
    ``..`` components, no writes through symlinked parents) on restore;
  * blobs are written atomically (tmp + fsync + rename), decompressed and
    sha256-verified before they become visible; a reused blob must still be
    a regular non-symlink file;
  * a snapshot whose content changes while archiving is rejected, and the
    retention governor keeps the snapshot when archiving fails;
  * escape switch ``BRIDGE_SESSION_BACKUPS_ARCHIVE_DISABLED=1|true|yes|on``
    or ``--disabled`` performs zero writes and exits 0.

zstd backends are tried in order: the ``zstandard`` Python module, the
system ``libzstd`` through ctypes, then the ``zstd`` CLI. No gzip fallback:
the archive format is zstd or the command fails closed.

Exit codes: 0 ok (including dry-run/disabled), 2 bad arguments/root,
3 archive integrity or restore verification failure.
"""
import argparse
import contextlib
import ctypes
import ctypes.util
import fcntl
import hashlib
import json
import os
import re
import shutil
import stat as statmod
import subprocess
import sys
import time

SCHEMA = "bridge-session-backups-archive/v1"
MANIFEST_SCHEMA = "bridge-session-backups-archive-manifest/v1"
INDEX_SCHEMA = "bridge-session-backups-archive-index/v1"
ZSTD_MAGIC = b"\x28\xb5\x2f\xfd"
DEFAULT_LEVEL = 10
MIN_LEVEL = 1
MAX_LEVEL = 19
DEFAULT_MAX_COUNT = 30
DEFAULT_MAX_AGE_HOURS = 90 * 24.0
DEFAULT_MAX_TOTAL_BYTES = 10 << 30
MAX_COUNT_LIMIT = 1_000_000
MAX_AGE_HOURS_LIMIT = 3650 * 24.0
MAX_TOTAL_BYTES_LIMIT = 1 << 50
MAX_IN_MEMORY_FILE = 512 << 20
CHUNK = 1 << 20

ENV_ROOT = "BRIDGE_SESSION_BACKUPS_ARCHIVE_ROOT"
ENV_DISABLED = "BRIDGE_SESSION_BACKUPS_ARCHIVE_DISABLED"
ENV_LEVEL = "BRIDGE_SESSION_BACKUPS_ARCHIVE_LEVEL"
DEFAULT_ARCHIVE_ROOT = "~/.local/state/colab-lab/session-backups-archive"

_NAME_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]*$")
_BLOB_RE = re.compile(r"^[0-9a-f]{64}$")
_UNITS = {"": 1, "b": 1, "k": 1 << 10, "kb": 1 << 10, "kib": 1 << 10,
          "m": 1 << 20, "mb": 1 << 20, "mib": 1 << 20,
          "g": 1 << 30, "gb": 1 << 30, "gib": 1 << 30,
          "t": 1 << 40, "tb": 1 << 40, "tib": 1 << 40}


class ArchiveError(RuntimeError):
    """Fail-closed archive/restore/retention error."""


class ArchiveUsageError(ArchiveError):
    """Bad arguments or an unsafe destination (exit 2)."""


class ZstdUnavailable(ArchiveError):
    """No zstandard module, libzstd or zstd CLI is available."""


def _truthy(raw):
    return str(raw or "").strip().lower() in ("1", "true", "yes", "on")


# ---------------------------------------------------------------------------
# zstd backends (module -> ctypes libzstd -> CLI), no gzip fallback
# ---------------------------------------------------------------------------
_BACKEND = None


def _ctypes_lib():
    name = ctypes.util.find_library("zstd") or "libzstd.so.1"
    lib = ctypes.CDLL(name)
    lib.ZSTD_compressBound.argtypes = [ctypes.c_size_t]
    lib.ZSTD_compressBound.restype = ctypes.c_size_t
    lib.ZSTD_compress.argtypes = [ctypes.c_void_p, ctypes.c_size_t,
                                 ctypes.c_void_p, ctypes.c_size_t,
                                 ctypes.c_int]
    lib.ZSTD_compress.restype = ctypes.c_size_t
    lib.ZSTD_decompress.argtypes = [ctypes.c_void_p, ctypes.c_size_t,
                                   ctypes.c_void_p, ctypes.c_size_t]
    lib.ZSTD_decompress.restype = ctypes.c_size_t
    lib.ZSTD_isError.argtypes = [ctypes.c_size_t]
    lib.ZSTD_isError.restype = ctypes.c_uint
    lib.ZSTD_getErrorName.argtypes = [ctypes.c_size_t]
    lib.ZSTD_getErrorName.restype = ctypes.c_char_p
    lib.ZSTD_getFrameContentSize.argtypes = [ctypes.c_void_p,
                                            ctypes.c_size_t]
    lib.ZSTD_getFrameContentSize.restype = ctypes.c_ulonglong
    return lib


def _backend():
    global _BACKEND
    if _BACKEND is not None:
        return _BACKEND
    try:
        import zstandard  # noqa: F401
        _BACKEND = ("module", zstandard)
        return _BACKEND
    except ImportError:
        pass
    try:
        _BACKEND = ("ctypes", _ctypes_lib())
        return _BACKEND
    except OSError:
        pass
    if shutil.which("zstd"):
        _BACKEND = ("cli", None)
        return _BACKEND
    raise ZstdUnavailable(
        "zstd backend unavailable: install the zstandard Python module, "
        "libzstd, or the zstd CLI (gzip is intentionally not a fallback)")


def zstd_available():
    try:
        _backend()
        return True
    except ZstdUnavailable:
        return False


def is_zstd_frame(data):
    return bytes(data[:4]) == ZSTD_MAGIC


def zstd_compress(data, level=DEFAULT_LEVEL):
    data = bytes(data)
    kind, impl = _backend()
    if kind == "module":
        return impl.ZstdCompressor(level=level).compress(data)
    if kind == "ctypes":
        src = ctypes.create_string_buffer(data, len(data))
        bound = impl.ZSTD_compressBound(len(data))
        dst = ctypes.create_string_buffer(bound)
        n = impl.ZSTD_compress(dst, bound, src, len(data), int(level))
        if impl.ZSTD_isError(n):
            raise ArchiveError("zstd compress: %s" % impl.ZSTD_getErrorName(n)
                               .decode("utf-8", "replace"))
        return dst.raw[:n]
    proc = subprocess.run(["zstd", "-q", "-c", "-%d" % int(level)],
                          input=data, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE)
    if proc.returncode != 0:
        raise ArchiveError("zstd cli compress rc=%d: %s"
                           % (proc.returncode,
                              proc.stderr.decode("utf-8", "replace")[:200]))
    return proc.stdout


def zstd_decompress(data, max_output_size=None):
    data = bytes(data)
    if not is_zstd_frame(data):
        raise ArchiveError("not a zstd frame")
    kind, impl = _backend()
    if kind == "module":
        kwargs = {}
        if max_output_size:
            kwargs["max_output_size"] = int(max_output_size)
        return impl.ZstdDecompressor().decompress(data, **kwargs)
    if kind == "ctypes":
        src = ctypes.create_string_buffer(data, len(data))
        size = impl.ZSTD_getFrameContentSize(src, len(data))
        unknown = 0xFFFFFFFFFFFFFFFF
        err = 0xFFFFFFFFFFFFFFFE
        if size not in (unknown, err):
            cap = int(size)
        else:
            cap = int(max_output_size or max(1 << 20, len(data) * 8))
        while True:
            dst = ctypes.create_string_buffer(cap)
            n = impl.ZSTD_decompress(dst, cap, src, len(data))
            if not impl.ZSTD_isError(n):
                return dst.raw[:n]
            msg = impl.ZSTD_getErrorName(n).decode("utf-8", "replace")
            if "Destination buffer is too small" in msg and cap < (1 << 31):
                cap *= 2
                continue
            raise ArchiveError("zstd decompress: %s" % msg)
    proc = subprocess.run(["zstd", "-d", "-q", "-c"], input=data,
                          stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if proc.returncode != 0:
        raise ArchiveError("zstd cli decompress rc=%d: %s"
                           % (proc.returncode,
                              proc.stderr.decode("utf-8", "replace")[:200]))
    return proc.stdout


# ---------------------------------------------------------------------------
# paths, parsing and atomic writes
# ---------------------------------------------------------------------------
def _safe_component(name):
    return bool(_NAME_RE.match(name or "")) and name not in (".", "..")


def _check_archive_root(path, create=False):
    if not path:
        raise ArchiveError("archive root is empty")
    path = os.path.abspath(os.path.expanduser(path))
    if path == "/":
        raise ArchiveError("refusing archive root '/'")
    if os.path.islink(path):
        raise ArchiveError("archive root is a symlink: %s" % path)
    if os.path.exists(path):
        if not os.path.isdir(path):
            raise ArchiveError("archive root is not a directory: %s" % path)
    elif create:
        os.makedirs(path, exist_ok=True)
    return path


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


def _atomic_write(path, data, mode=0o644):
    parent = os.path.dirname(path) or "."
    os.makedirs(parent, exist_ok=True)
    tmp = "%s.tmp-%d-%s" % (path, os.getpid(),
                           hashlib.sha256(os.urandom(16)).hexdigest()[:8])
    try:
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, mode)
        with os.fdopen(fd, "wb") as fh:
            fh.write(data)
            fh.flush()
            os.fsync(fh.fileno())
        os.replace(tmp, path)
        _fsync_dir(parent)
    except BaseException:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise


def _load_json(path):
    with open(path, "r", encoding="utf-8") as fh:
        return json.load(fh)


@contextlib.contextmanager
def _root_lock(root, exclusive=True):
    """flock the archive root: archive/gc-apply serialize, readers share."""
    path = os.path.join(root, ".lock")
    if exclusive:
        fd = os.open(path, os.O_RDWR | os.O_CREAT, 0o644)
        mode = fcntl.LOCK_EX
    else:
        try:
            fd = os.open(path, os.O_RDONLY)
        except FileNotFoundError:
            yield
            return
        mode = fcntl.LOCK_SH
    try:
        fcntl.flock(fd, mode)
        yield
    finally:
        try:
            fcntl.flock(fd, fcntl.LOCK_UN)
        finally:
            os.close(fd)


def _manifest_path(root, name):
    return os.path.join(root, "snapshots", name + ".json")


def _blob_path(root, digest):
    return os.path.join(root, "blobs", digest[:2], digest + ".zst")


def _regular_nonsymlink(path):
    try:
        st = os.lstat(path)
    except OSError:
        return False
    return statmod.S_ISREG(st.st_mode) and not statmod.S_ISLNK(st.st_mode)


def _require_safe_manifest(root, name):
    path = _manifest_path(root, name)
    if not _regular_nonsymlink(path):
        raise ArchiveError("manifest missing or not a regular file: %s"
                           % path)
    real_root = os.path.realpath(os.path.join(root, "snapshots"))
    if os.path.commonpath([real_root, os.path.realpath(path)]) != real_root:
        raise ArchiveError("manifest escapes archive root: %s" % path)
    return path


def _append_index(root, record):
    path = os.path.join(root, "index.jsonl")
    os.makedirs(root, exist_ok=True)
    line = json.dumps(record, ensure_ascii=False, sort_keys=True) + "\n"
    with open(path, "a", encoding="utf-8") as fh:
        fh.write(line)
        fh.flush()
        os.fsync(fh.fileno())
    _fsync_dir(root)


def _parse_int(raw, fallback, name, lo, hi, warnings):
    if raw is None or (isinstance(raw, str) and raw.strip() == ""):
        return fallback
    try:
        value = int(str(raw).strip(), 10)
    except ValueError:
        warnings.append("config-warning: %s=%r is not an integer; using %r"
                        % (name, raw, fallback))
        return fallback
    if value < lo or value > hi:
        warnings.append("config-warning: %s=%d out of range [%d,%d]; "
                        "using %r" % (name, value, lo, hi, fallback))
        return fallback
    return value


def _parse_float(raw, fallback, name, lo, hi, warnings):
    if raw is None or (isinstance(raw, str) and raw.strip() == ""):
        return fallback
    try:
        value = float(str(raw).strip())
    except ValueError:
        warnings.append("config-warning: %s=%r is not a number; using %r"
                        % (name, raw, fallback))
        return fallback
    if value < lo or value > hi:
        warnings.append("config-warning: %s=%r out of range [%r,%r]; "
                        "using %r" % (name, value, lo, hi, fallback))
        return fallback
    return value


def _parse_bytes(raw, fallback, name, lo, hi, warnings):
    if raw is None or (isinstance(raw, str) and raw.strip() == ""):
        return fallback
    text = str(raw).strip().lower()
    m = re.match(r"^([0-9]+(?:\.[0-9]+)?)\s*([a-z]*)$", text)
    if not m or m.group(2) not in _UNITS:
        warnings.append("config-warning: %s=%r is not a byte size; using %r"
                        % (name, raw, fallback))
        return fallback
    value = int(float(m.group(1)) * _UNITS[m.group(2)])
    if value < lo or value > hi:
        warnings.append("config-warning: %s=%d out of range [%d,%d]; "
                        "using %r" % (name, value, lo, hi, fallback))
        return fallback
    return value


# ---------------------------------------------------------------------------
# snapshot scanning and blob storage
# ---------------------------------------------------------------------------
def _sha256_file(path):
    h = hashlib.sha256()
    size = 0
    with open(path, "rb") as fh:
        while True:
            chunk = fh.read(CHUNK)
            if not chunk:
                break
            h.update(chunk)
            size += len(chunk)
    return h.hexdigest(), size


def _stat_key(st):
    return (st.st_dev, st.st_ino, st.st_size, st.st_mtime_ns)


def _scan_entries(snapshot_path):
    """Return entries with type/path/metadata, files carrying sha256+blob."""
    entries = []
    stack = [("", snapshot_path)]
    while stack:
        rel_dir, abs_dir = stack.pop()
        try:
            with os.scandir(abs_dir) as it:
                children = sorted(it, key=lambda e: e.name)
        except OSError as exc:
            raise ArchiveError("scan failed: %s: %s" % (abs_dir, exc))
        for child in children:
            rel = os.path.join(rel_dir, child.name) if rel_dir else child.name
            try:
                st = child.stat(follow_symlinks=False)
            except OSError as exc:
                raise ArchiveError("lstat failed: %s: %s" % (child.path, exc))
            if statmod.S_ISLNK(st.st_mode):
                entries.append({"path": rel, "type": "symlink",
                                "target": os.readlink(child.path),
                                "mtime_ns": st.st_mtime_ns})
            elif statmod.S_ISDIR(st.st_mode):
                entries.append({"path": rel, "type": "dir",
                                "mode": statmod.S_IMODE(st.st_mode),
                                "mtime_ns": st.st_mtime_ns})
                stack.append((rel, child.path))
            elif statmod.S_ISREG(st.st_mode):
                before = _stat_key(st)
                digest, size = _sha256_file(child.path)
                after_st = os.lstat(child.path)
                if _stat_key(after_st) != before or size != st.st_size:
                    raise ArchiveError("changed during archive: %s"
                                       % child.path)
                entries.append({"path": rel, "type": "file", "size": size,
                                "sha256": digest, "blob": digest,
                                "mode": statmod.S_IMODE(st.st_mode),
                                "mtime_ns": st.st_mtime_ns})
            else:
                raise ArchiveError("unsupported file type (fail closed): %s"
                                   % child.path)
    rank = {"dir": 0, "file": 1, "symlink": 2}
    entries.sort(key=lambda e: (rank[e["type"]], e["path"]))
    return entries


def _store_blob(root, entry, file_path, level):
    """Store one file as a verified zstd blob. Returns (new, bytes_reused)."""
    digest = entry["sha256"]
    final = _blob_path(root, digest)
    if os.path.lexists(final):
        if not _regular_nonsymlink(final):
            raise ArchiveError("blob path is not a regular file: %s" % final)
        with open(final, "rb") as fh:
            if not is_zstd_frame(fh.read(4)):
                raise ArchiveError("existing blob is not zstd: %s" % final)
        return False, os.path.getsize(final)
    if entry["size"] > MAX_IN_MEMORY_FILE:
        raise ArchiveError("file too large for this archive backend (%d > "
                           "%d): %s" % (entry["size"], MAX_IN_MEMORY_FILE,
                                        file_path))
    with open(file_path, "rb") as fh:
        data = fh.read()
    if len(data) != entry["size"] or \
            hashlib.sha256(data).hexdigest() != digest:
        raise ArchiveError("changed during archive: %s" % file_path)
    packed = zstd_compress(data, level)
    if zstd_decompress(packed) != data:
        raise ArchiveError("zstd round-trip verification failed: %s"
                           % file_path)
    _atomic_write(final, packed)
    return True, len(packed)


# ---------------------------------------------------------------------------
# archive / restore / verify / gc
# ---------------------------------------------------------------------------
def archive_snapshot(snapshot_path, archive_root, level=DEFAULT_LEVEL,
                     now=None, index=True, disabled=False):
    """Archive one snapshot dir incrementally (flock-serialized)."""
    if disabled:
        return {"disabled": True, "snapshot": os.path.basename(
            os.path.abspath(snapshot_path or "."))}
    root = _check_archive_root(archive_root, create=True)
    with _root_lock(root, exclusive=True):
        return _archive_locked(snapshot_path, archive_root, level=level,
                               now=now, index=index)


def _archive_locked(snapshot_path, archive_root, level=DEFAULT_LEVEL,
                    now=None, index=True, disabled=False):
    if disabled:
        return {"disabled": True, "snapshot": os.path.basename(
            os.path.abspath(snapshot_path or "."))}
    if level is None:
        level = _parse_int(os.environ.get(ENV_LEVEL), DEFAULT_LEVEL,
                           ENV_LEVEL, MIN_LEVEL, MAX_LEVEL, [])
    if not MIN_LEVEL <= int(level) <= MAX_LEVEL:
        raise ArchiveError("zstd level out of range: %r" % (level,))
    snapshot_path = os.path.abspath(os.path.expanduser(snapshot_path))
    try:
        st = os.lstat(snapshot_path)
    except OSError as exc:
        raise ArchiveError("snapshot missing: %s: %s" % (snapshot_path, exc))
    if statmod.S_ISLNK(st.st_mode) or not statmod.S_ISDIR(st.st_mode):
        raise ArchiveError("snapshot is not a real directory: %s"
                           % snapshot_path)
    name = os.path.basename(snapshot_path.rstrip(os.sep))
    if not _safe_component(name):
        raise ArchiveError("unsafe snapshot name: %r" % name)
    root = _check_archive_root(archive_root, create=True)
    if not zstd_available():
        raise ZstdUnavailable("zstd backend unavailable")

    manifest = _manifest_path(root, name)
    if os.path.lexists(manifest):
        if not _regular_nonsymlink(manifest):
            raise ArchiveError("manifest is not a regular file: %s"
                               % manifest)
        doc = _load_json(manifest)
        if doc.get("source") != snapshot_path:
            raise ArchiveError(
                "snapshot %r already archived from a different source: %r"
                % (name, doc.get("source")))
        refs = {e["blob"] for e in doc.get("entries", [])
                if e.get("type") == "file"}
        return {"snapshot": name, "already_archived": True,
                "manifest": manifest, "files": len(refs),
                "blobs_new": 0, "blobs_reused": len(refs),
                "blob_bytes_new": 0,
                "blob_bytes_reused": sum(
                    os.path.getsize(_blob_path(root, d)) for d in refs
                    if _regular_nonsymlink(_blob_path(root, d))),
                "bytes_in": int(doc.get("totals", {}).get("bytes", 0))}

    entries = _scan_entries(snapshot_path)
    blobs_new = 0
    blobs_reused = 0
    blob_bytes_new = 0
    blob_bytes_reused = 0
    bytes_in = 0
    for entry in entries:
        if entry["type"] != "file":
            continue
        bytes_in += entry["size"]
        new, nbytes = _store_blob(root, entry, os.path.join(
            snapshot_path, entry["path"]), int(level))
        if new:
            blobs_new += 1
            blob_bytes_new += nbytes
        else:
            blobs_reused += 1
            blob_bytes_reused += nbytes
    doc = {
        "v": 1,
        "schema": MANIFEST_SCHEMA,
        "store_schema": SCHEMA,
        "snapshot": name,
        "source": snapshot_path,
        "created_at": float(now if now is not None else time.time()),
        "level": int(level),
        "entries": entries,
        "totals": {
            "files": sum(1 for e in entries if e["type"] == "file"),
            "dirs": sum(1 for e in entries if e["type"] == "dir"),
            "symlinks": sum(1 for e in entries if e["type"] == "symlink"),
            "bytes": bytes_in,
            "blob_bytes_new": blob_bytes_new,
            "blob_bytes_reused": blob_bytes_reused,
        },
    }
    _atomic_write(manifest, (json.dumps(doc, ensure_ascii=False,
                                        sort_keys=True) + "\n").encode())
    if index:
        try:
            _append_index(root, {
                "v": 1, "schema": INDEX_SCHEMA, "store_schema": SCHEMA,
                "ts": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
                "action": "archive", "snapshot": name,
                "source": snapshot_path, "manifest": manifest,
                "files": doc["totals"]["files"], "bytes_in": bytes_in,
                "blobs_new": blobs_new, "blob_bytes_new": blob_bytes_new,
                "blobs_reused": blobs_reused,
                "blob_bytes_reused": blob_bytes_reused,
            })
        except OSError:
            pass
    return {"snapshot": name, "already_archived": False,
            "manifest": manifest, "files": doc["totals"]["files"],
            "dirs": doc["totals"]["dirs"],
            "symlinks": doc["totals"]["symlinks"],
            "bytes_in": bytes_in, "blobs_new": blobs_new,
            "blobs_reused": blobs_reused,
            "blob_bytes_new": blob_bytes_new,
            "blob_bytes_reused": blob_bytes_reused}


def _split_rel(rel):
    if not isinstance(rel, str) or not rel or rel.startswith("/") or \
            rel.startswith("\\") or "\x00" in rel:
        raise ArchiveError("unsafe manifest path: %r" % (rel,))
    parts = rel.replace("\\", "/").split("/")
    if any(p in ("", ".", "..") for p in parts):
        raise ArchiveError("unsafe manifest path: %r" % (rel,))
    return parts


def _safe_dest(root, rel):
    parts = _split_rel(rel)
    root_real = os.path.realpath(root)
    cur = root
    for part in parts[:-1]:
        cur = os.path.join(cur, part)
        if os.path.islink(cur):
            raise ArchiveError("refusing write through symlink: %s" % cur)
    target = os.path.join(root, *parts)
    parent = os.path.dirname(target) or root
    os.makedirs(parent, exist_ok=True)
    if os.path.commonpath([root_real, os.path.realpath(parent)]) != root_real:
        raise ArchiveError("path escapes destination: %r" % (rel,))
    return target


def _validate_manifest(doc):
    if not isinstance(doc, dict) or doc.get("schema") != MANIFEST_SCHEMA:
        raise ArchiveError("bad manifest schema")
    entries = doc.get("entries")
    if not isinstance(entries, list):
        raise ArchiveError("bad manifest entries")
    seen = set()
    for e in entries:
        if not isinstance(e, dict) or e.get("type") not in (
                "file", "dir", "symlink"):
            raise ArchiveError("bad manifest entry: %r" % (e,))
        rel = e.get("path")
        _split_rel(rel)
        if rel in seen:
            raise ArchiveError("duplicate manifest path: %r" % (rel,))
        seen.add(rel)
        if e["type"] == "file":
            if not _BLOB_RE.match(str(e.get("blob") or "")) or \
                    not _BLOB_RE.match(str(e.get("sha256") or "")) or \
                    e.get("blob") != e.get("sha256"):
                raise ArchiveError("bad file entry: %r" % (e,))
            try:
                size = int(e.get("size", -1))
                int(e.get("mode", 0o644))
                int(e.get("mtime_ns", 0))
            except (TypeError, ValueError):
                raise ArchiveError("bad file numeric fields: %r" % (e,))
            if size < 0:
                raise ArchiveError("bad file size: %r" % (e,))
        elif e["type"] == "dir":
            try:
                int(e.get("mode", 0o755))
                int(e.get("mtime_ns", 0))
            except (TypeError, ValueError):
                raise ArchiveError("bad dir numeric fields: %r" % (e,))
        elif e["type"] == "symlink":
            if not isinstance(e.get("target"), str):
                raise ArchiveError("bad symlink entry: %r" % (e,))
    by_path = {e["path"]: e for e in entries}
    for e in entries:
        parts = _split_rel(e["path"])
        for i in range(1, len(parts)):
            parent = "/".join(parts[:i])
            if parent in by_path and by_path[parent]["type"] != "dir":
                raise ArchiveError("manifest path under non-dir %r: %r"
                                   % (parent, e["path"]))
    return entries


def _read_blob(root, digest, expected_size=None):
    path = _blob_path(root, digest)
    if not _regular_nonsymlink(path):
        raise ArchiveError("blob missing or not regular: %s" % path)
    blobs_root = os.path.realpath(os.path.join(root, "blobs"))
    if os.path.commonpath([blobs_root, os.path.realpath(path)]) != blobs_root:
        raise ArchiveError("blob escapes archive root: %s" % path)
    with open(path, "rb") as fh:
        packed = fh.read()
    data = zstd_decompress(packed, max_output_size=expected_size)
    return data


def restore_snapshot(archive_root, name, dest, force=False, out=None):
    root = _check_archive_root(archive_root)
    if not _safe_component(name):
        raise ArchiveError("unsafe snapshot name: %r" % name)
    doc = _load_json(_require_safe_manifest(root, name))
    entries = _validate_manifest(doc)
    dest = os.path.abspath(os.path.expanduser(dest))
    if os.path.islink(dest):
        raise ArchiveUsageError("destination is a symlink: %s" % dest)
    if os.path.exists(dest):
        if not os.path.isdir(dest):
            raise ArchiveUsageError(
                "destination is not a directory: %s" % dest)
        if os.listdir(dest) and not force:
            raise ArchiveUsageError(
                "destination not empty (use --force): %s" % dest)
    else:
        os.makedirs(dest)

    files = 0
    total = 0
    dirs = [e for e in entries if e["type"] == "dir"]
    regular = [e for e in entries if e["type"] == "file"]
    links = [e for e in entries if e["type"] == "symlink"]

    for e in dirs:
        target = _safe_dest(dest, e["path"])
        if os.path.islink(target):
            raise ArchiveError("refusing dir over symlink: %s" % target)
        os.makedirs(target, exist_ok=True)
    for e in regular:
        target = _safe_dest(dest, e["path"])
        if os.path.islink(target):
            raise ArchiveError("refusing file over symlink: %s" % target)
        data = _read_blob(root, e["blob"], expected_size=e["size"])
        if len(data) != e["size"] or \
                hashlib.sha256(data).hexdigest() != e["sha256"]:
            raise ArchiveError("blob verification failed: %s" % e["blob"])
        _atomic_write(target, data, mode=int(e.get("mode", 0o644)) or 0o644)
        try:
            os.chmod(target, int(e.get("mode", 0o644)))
            os.utime(target, ns=(int(e.get("mtime_ns", 0)),
                                 int(e.get("mtime_ns", 0))))
        except OSError:
            pass
        files += 1
        total += len(data)
    for e in links:
        target = _safe_dest(dest, e["path"])
        if os.path.lexists(target):
            os.unlink(target)
        os.symlink(e["target"], target)
    for e in sorted(dirs, key=lambda x: x["path"].count("/"), reverse=True):
        try:
            os.chmod(os.path.join(dest, e["path"]), int(e.get("mode", 0o755)))
            os.utime(os.path.join(dest, e["path"]),
                     ns=(int(e.get("mtime_ns", 0)),
                         int(e.get("mtime_ns", 0))))
        except OSError:
            pass
    summary = {"snapshot": name, "dest": dest, "files": files,
               "dirs": len(dirs), "symlinks": len(links), "bytes": total}
    if out:
        out("session-backups-archive restore snapshot=%s dest=%s files=%d "
            "dirs=%d symlinks=%d bytes=%d verified=1 rc=0"
            % (name, dest, files, len(dirs), len(links), total))
    return summary


def verify_archive(archive_root, snapshot=None, out=None):
    root = _check_archive_root(archive_root)
    snapdir = os.path.join(root, "snapshots")
    names = [snapshot] if snapshot else [
        p[:-5] for p in (sorted(os.listdir(snapdir))
                         if os.path.isdir(snapdir) else [])
        if p.endswith(".json")]
    errors = []
    files = 0
    total = 0
    seen = {}
    for name in names:
        try:
            if not _safe_component(name):
                raise ArchiveError("unsafe snapshot name: %r" % name)
            doc = _load_json(_require_safe_manifest(root, name))
            for e in _validate_manifest(doc):
                if e["type"] != "file":
                    continue
                digest = e["blob"]
                if digest not in seen:
                    data = _read_blob(root, digest, expected_size=e["size"])
                    if hashlib.sha256(data).hexdigest() != digest:
                        raise ArchiveError("blob sha mismatch: %s" % digest)
                    seen[digest] = len(data)
                files += 1
                total += int(e["size"])
        except Exception as exc:  # report all failures, fail closed at exit
            errors.append("%s: %s" % (name, exc))
    summary = {"manifests": len(names), "files": files, "bytes": total,
               "blobs": len(seen), "errors": errors}
    if out:
        out("session-backups-archive verify manifests=%d files=%d blobs=%d "
            "bytes=%d errors=%d%s"
            % (len(names), files, len(seen), total, len(errors),
               "" if not errors else " detail=" + " | ".join(errors[:3])))
    return summary


def _manifest_refs(doc):
    return {e["blob"] for e in doc.get("entries", [])
            if e.get("type") == "file"}


def _unique_blob_bytes(root, refsets):
    refs = set()
    for s in refsets:
        refs |= s
    total = 0
    for d in refs:
        p = _blob_path(root, d)
        try:
            st = os.lstat(p)
        except OSError:
            continue
        if statmod.S_ISREG(st.st_mode) and not statmod.S_ISLNK(st.st_mode):
            total += st.st_size
    return total


def gc(archive_root, max_count=DEFAULT_MAX_COUNT,
       max_age_hours=DEFAULT_MAX_AGE_HOURS,
       max_total_bytes=DEFAULT_MAX_TOTAL_BYTES, apply=False, now=None,
       out=None, disabled=False):
    """Retention exit for archive manifests + unreferenced blobs (locked)."""
    missing = not os.path.exists(os.path.expanduser(archive_root or ""))
    if disabled or missing:
        return _gc_locked(archive_root, max_count=max_count,
                          max_age_hours=max_age_hours,
                          max_total_bytes=max_total_bytes, apply=apply,
                          now=now, out=out, disabled=disabled)
    root = _check_archive_root(archive_root)
    with _root_lock(root, exclusive=bool(apply)):
        return _gc_locked(archive_root, max_count=max_count,
                          max_age_hours=max_age_hours,
                          max_total_bytes=max_total_bytes, apply=apply,
                          now=now, out=out, disabled=disabled)


def _gc_locked(archive_root, max_count=DEFAULT_MAX_COUNT,
               max_age_hours=DEFAULT_MAX_AGE_HOURS,
               max_total_bytes=DEFAULT_MAX_TOTAL_BYTES, apply=False, now=None,
               out=None, disabled=False):
    now = time.time() if now is None else now
    if not disabled and not os.path.exists(os.path.expanduser(
            archive_root or "")):
        summary = {"mode": "apply" if apply else "dry-run",
                   "root": archive_root, "manifests": 0, "kept": 0,
                   "deleted": 0, "would_delete": 0, "deleted_by_age": 0,
                   "deleted_by_count": 0, "deleted_by_bytes": 0,
                   "blobs_deleted": 0, "blob_bytes_before": 0,
                   "blob_bytes_deleted": 0, "blob_bytes_remaining": 0,
                   "max_count": max_count, "max_age_hours": max_age_hours,
                   "max_total_bytes": max_total_bytes, "disabled": False}
        if out:
            out("session-backups-archive gc mode=%s root=%s manifests=0 "
                "kept=0 deleted=0 would_delete=0 blobs_deleted=0 "
                "blob_bytes_remaining=0 rc=0" % (summary["mode"],
                                                 archive_root))
        return summary
    root = _check_archive_root(archive_root)
    snapdir = os.path.join(root, "snapshots")
    records = []
    corrupt = []
    try:
        names = sorted(os.listdir(snapdir))
    except OSError:
        names = []
    for fname in names:
        if not fname.endswith(".json"):
            continue
        path = os.path.join(snapdir, fname)
        try:
            st = os.lstat(path)
        except OSError:
            continue
        if statmod.S_ISLNK(st.st_mode) or not statmod.S_ISREG(st.st_mode):
            continue
        try:
            doc = _load_json(path)
            refs = _manifest_refs(doc)
        except Exception as exc:
            corrupt.append("%s: %s" % (fname, exc))
            continue
        records.append({"name": fname[:-5], "path": path,
                        "mtime_ns": st.st_mtime_ns, "mtime": st.st_mtime,
                        "dev": st.st_dev, "ino": st.st_ino, "refs": refs,
                        "bytes": len(refs)})
    records.sort(key=lambda r: (r["mtime_ns"], r["name"]))
    summary = {"mode": "apply" if apply else "dry-run", "root": root,
               "manifests": len(records), "kept": 0, "deleted": 0,
               "would_delete": 0, "deleted_by_age": 0,
               "deleted_by_count": 0, "deleted_by_bytes": 0,
               "blobs_deleted": 0, "blob_bytes_before": 0,
               "blob_bytes_deleted": 0, "blob_bytes_remaining": 0,
               "max_count": max_count, "max_age_hours": max_age_hours,
               "max_total_bytes": max_total_bytes, "disabled": False,
               "corrupt_manifests": len(corrupt)}
    if disabled and apply:
        summary["disabled"] = True
        if out:
            out("session-backups-archive gc mode=apply disabled=true "
                "manifests=%d deleted=0 rc=0" % len(records))
        return summary
    if not records:
        if out:
            out("session-backups-archive gc mode=%s root=%s manifests=0 "
                "kept=0 deleted=0 would_delete=0 blobs_deleted=0 "
                "blob_bytes_remaining=0 rc=0" % (summary["mode"], root))
        return summary

    protected = {records[-1]["path"]}
    reasons = {}
    for rec in records:
        if rec["path"] in protected:
            continue
        if (now - rec["mtime"]) / 3600.0 > max_age_hours:
            reasons[rec["path"]] = "age"
    live = [r for r in records if r["path"] not in reasons]
    while len(live) > max_count:
        victim = next((r for r in live if r["path"] not in protected), None)
        if victim is None:
            break
        reasons[victim["path"]] = "count"
        live.remove(victim)
    while _unique_blob_bytes(root, [r["refs"] for r in live]) > \
            max_total_bytes:
        victim = next((r for r in live if r["path"] not in protected), None)
        if victim is None:
            break
        reasons[victim["path"]] = "bytes"
        live.remove(victim)
    if corrupt and apply:
        raise ArchiveError("refusing gc apply with corrupt manifests: %s"
                           % "; ".join(corrupt[:3]))
    planned = [r for r in records if r["path"] in reasons]
    summary["would_delete"] = len(planned)
    summary["kept"] = len(records) - len(planned)
    summary["blob_bytes_before"] = _unique_blob_bytes(
        root, [r["refs"] for r in records])

    if apply:
        all_refs = set()
        for rec in records:
            all_refs |= rec["refs"]
        real_snapdir = os.path.realpath(snapdir)
        for rec in planned:
            try:
                st = os.lstat(rec["path"])
            except OSError:
                continue
            if statmod.S_ISLNK(st.st_mode) or not statmod.S_ISREG(st.st_mode) \
                    or (st.st_dev, st.st_ino) != (rec["dev"], rec["ino"]) \
                    or st.st_mtime_ns != rec["mtime_ns"]:
                continue
            if os.path.commonpath([real_snapdir, os.path.realpath(
                    rec["path"])]) != real_snapdir:
                continue
            try:
                os.unlink(rec["path"])
            except OSError:
                continue
            summary["deleted"] += 1
            summary["deleted_by_" + reasons[rec["path"]]] += 1
        _fsync_dir(snapdir)
        remaining_refs = set()
        for rec in records:
            if rec["path"] in reasons and reasons.get(rec["path"]):
                if not os.path.exists(rec["path"]):
                    continue
            remaining_refs |= rec["refs"]
        blobs_root = os.path.realpath(os.path.join(root, "blobs"))
        for digest in sorted(all_refs - remaining_refs):
            path = _blob_path(root, digest)
            try:
                st = os.lstat(path)
            except OSError:
                continue
            if statmod.S_ISLNK(st.st_mode) or not statmod.S_ISREG(st.st_mode):
                continue
            if os.path.commonpath([blobs_root, os.path.realpath(
                    path)]) != blobs_root:
                continue
            try:
                os.unlink(path)
            except OSError:
                continue
            summary["blobs_deleted"] += 1
            summary["blob_bytes_deleted"] += st.st_size
            try:
                os.rmdir(os.path.dirname(path))
            except OSError:
                pass
        _fsync_dir(os.path.join(root, "blobs"))
    else:
        remaining = [r for r in records if r["path"] not in reasons]
        summary["blob_bytes_remaining"] = _unique_blob_bytes(
            root, [r["refs"] for r in remaining])
    if apply:
        remaining = [r for r in records if os.path.exists(r["path"])]
        summary["blob_bytes_remaining"] = _unique_blob_bytes(
            root, [r["refs"] for r in remaining])
        try:
            _append_index(root, {
                "v": 1, "schema": INDEX_SCHEMA, "store_schema": SCHEMA,
                "ts": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
                "action": "gc", "deleted": summary["deleted"],
                "blobs_deleted": summary["blobs_deleted"],
                "blob_bytes_deleted": summary["blob_bytes_deleted"],
                "blob_bytes_remaining": summary["blob_bytes_remaining"]})
        except OSError:
            pass
    if out:
        out("session-backups-archive gc mode=%s root=%s manifests=%d "
            "kept=%d deleted=%d would_delete=%d deleted_by_age=%d "
            "deleted_by_count=%d deleted_by_bytes=%d blobs_deleted=%d "
            "blob_bytes_before=%d blob_bytes_deleted=%d "
            "blob_bytes_remaining=%d max_count=%d max_age_hours=%g "
            "max_total_bytes=%d"
            % (summary["mode"], root, summary["manifests"],
               summary["kept"], summary["deleted"],
               summary["would_delete"], summary["deleted_by_age"],
               summary["deleted_by_count"], summary["deleted_by_bytes"],
               summary["blobs_deleted"], summary["blob_bytes_before"],
               summary["blob_bytes_deleted"],
               summary["blob_bytes_remaining"], max_count, max_age_hours,
               max_total_bytes))
    return summary


# ---------------------------------------------------------------------------
# CLI
# ---------------------------------------------------------------------------
def _archive_root_arg(raw):
    return raw or os.environ.get(ENV_ROOT) or DEFAULT_ARCHIVE_ROOT


def main(argv=None, out=print):
    argv = sys.argv[1:] if argv is None else list(argv)
    parser = argparse.ArgumentParser(
        description="Incremental zstd archive/restore/retention for "
                    "session-backup snapshots.")
    sub = parser.add_subparsers(dest="cmd", required=True)

    def common(p):
        p.add_argument("--archive-root", default=None,
                       help="archive store root (env %s, default %s)"
                            % (ENV_ROOT, DEFAULT_ARCHIVE_ROOT))
        p.add_argument("--disabled", action="store_true",
                       help="escape switch: zero writes (env %s)"
                            % ENV_DISABLED)

    p = sub.add_parser("archive", help="archive one snapshot incrementally")
    common(p)
    p.add_argument("--snapshot", required=True,
                   help="snapshot directory to archive")
    p.add_argument("--level", default=None,
                   help="zstd level 1-19 (default %d)" % DEFAULT_LEVEL)
    p.add_argument("--no-index", action="store_true")

    p = sub.add_parser("restore", help="restore one archived snapshot")
    common(p)
    p.add_argument("--snapshot", required=True)
    p.add_argument("--dest", required=True)
    p.add_argument("--force", action="store_true",
                   help="allow restoring into a non-empty destination")

    p = sub.add_parser("ls", help="list archived snapshots")
    common(p)

    p = sub.add_parser("verify", help="verify manifests and blob integrity")
    common(p)
    p.add_argument("--snapshot", default=None)

    p = sub.add_parser("gc", help="retention exit for manifests+blobs")
    common(p)
    p.add_argument("--max-count", default=None)
    p.add_argument("--max-age-hours", default=None)
    p.add_argument("--max-total-bytes", default=None)
    p.add_argument("--apply", action="store_true",
                   help="actually expire manifests/blobs (default dry-run)")

    args = parser.parse_args(argv)
    disabled = bool(args.disabled or _truthy(os.environ.get(ENV_DISABLED)))
    root = _archive_root_arg(args.archive_root)
    warnings = []
    try:
        if args.cmd == "archive":
            level = _parse_int(args.level if args.level is not None
                               else os.environ.get(ENV_LEVEL),
                               DEFAULT_LEVEL, "--level", MIN_LEVEL, MAX_LEVEL,
                               warnings)
            for w in warnings:
                print(w, file=sys.stderr)
            s = archive_snapshot(args.snapshot, root, level=level,
                                 disabled=disabled, index=not args.no_index)
            if s.get("disabled"):
                out("session-backups-archive archive disabled=true rc=0")
            else:
                out("session-backups-archive archive snapshot=%s files=%d "
                    "bytes_in=%d blobs_new=%d blobs_reused=%d "
                    "blob_bytes_new=%d blob_bytes_reused=%d already=%d rc=0"
                    % (s["snapshot"], s.get("files", 0), s.get("bytes_in", 0),
                       s.get("blobs_new", 0), s.get("blobs_reused", 0),
                       s.get("blob_bytes_new", 0),
                       s.get("blob_bytes_reused", 0),
                       1 if s.get("already_archived") else 0))
            return 0
        if args.cmd == "restore":
            if disabled:
                out("session-backups-archive restore disabled=true rc=0")
                return 0
            restore_snapshot(root, args.snapshot, args.dest,
                             force=args.force, out=out)
            return 0
        if args.cmd == "ls":
            _check_archive_root(root)
            snapdir = os.path.join(root, "snapshots")
            names = sorted(f[:-5] for f in os.listdir(snapdir)
                           if f.endswith(".json")) if os.path.isdir(snapdir) \
                else []
            for n in names:
                out(n)
            return 0
        if args.cmd == "verify":
            if disabled:
                out("session-backups-archive verify disabled=true rc=0")
                return 0
            s = verify_archive(root, snapshot=args.snapshot, out=out)
            return 0 if not s["errors"] else 3
        if args.cmd == "gc":
            max_count = _parse_int(args.max_count, DEFAULT_MAX_COUNT,
                                   "--max-count", 1, MAX_COUNT_LIMIT,
                                   warnings)
            max_age = _parse_float(args.max_age_hours,
                                   DEFAULT_MAX_AGE_HOURS, "--max-age-hours",
                                   0.001, MAX_AGE_HOURS_LIMIT, warnings)
            max_bytes = _parse_bytes(args.max_total_bytes,
                                     DEFAULT_MAX_TOTAL_BYTES,
                                     "--max-total-bytes", 1,
                                     MAX_TOTAL_BYTES_LIMIT, warnings)
            for w in warnings:
                print(w, file=sys.stderr)
            gc(root, max_count=max_count, max_age_hours=max_age,
               max_total_bytes=max_bytes, apply=args.apply, out=out,
               disabled=disabled)
            return 0
    except ZstdUnavailable as exc:
        print("zstd unavailable: %s" % exc, file=sys.stderr)
        return 2
    except ArchiveUsageError as exc:
        print("archive usage error: %s" % exc, file=sys.stderr)
        return 2
    except ArchiveError as exc:
        print("archive error: %s" % exc, file=sys.stderr)
        return 3
    except OSError as exc:
        print("archive error: %s" % exc, file=sys.stderr)
        return 3
    return 2


if __name__ == "__main__":
    sys.exit(main())
