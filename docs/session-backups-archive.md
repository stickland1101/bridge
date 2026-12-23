# Session-backups zstd incremental archive

`deploy/session-backups-archive.py` is the archive/restore/retention companion
to `deploy/session-backups-retention.py`. The backup writer keeps full
timestamped copies of sessions; this tool keeps recovery history as
content-addressed zstd blobs instead of either keeping every full copy or
deleting old copies outright.

## Store layout

```
<archive-root>/                       # default ~/.local/state/colab-lab/session-backups-archive
  blobs/<sha[:2]>/<sha>.zst            # zstd frame, content-addressed by sha256
  snapshots/<snapshot-name>.json      # one manifest per archived snapshot
  index.jsonl                         # append-only archive/restore/gc audit lines
```

Manifest schema `bridge-session-backups-archive-manifest/v1`: relative path,
type (`file|dir|symlink`), mode/mtime, and for files `size`, `sha256` and
`blob` (equal to the sha256). The archive does not invent paths: every entry
comes from a real snapshot directory scan and unsupported inodes fail closed.

## Incremental semantics

- A regular file is hashed (sha256, streamed) and stored once. A later
  snapshot with the same content reuses the existing blob; only changed/new
  content is compressed. `archive` reports `blobs_new`, `blobs_reused`,
  `blob_bytes_new`, `blob_bytes_reused`.
- Blobs are written atomically (tmp + fsync + rename) and are decompressed +
  sha256-verified before becoming visible. A reused blob must still be a
  regular non-symlink file with a zstd frame header.
- A snapshot whose file changes during the scan/hash/compress window is
  rejected (`changed during archive`) instead of storing a torn archive.
- Re-archiving the same snapshot name from the same source is idempotent
  (`already_archived=1`); the same name from a different source is refused.
- `archive` and `gc --apply` take an exclusive `flock` on
  `<archive-root>/.lock`, so concurrent writers serialize; `restore`/`verify`
  take a shared lock when the lock file already exists.

## Restore and verification

`restore` rebuilds dirs, files and symlinks from a manifest. Every blob is
decompressed with the expected size bound and checked against `size` +
sha256 before the file is written; permissions and mtimes are restored.
Destination rules: must not be a symlink, must be empty unless `--force`,
and no write may traverse a symlinked parent or escape the destination.
`verify` walks every manifest (or one `--snapshot`) and checks blob presence,
size and sha256 without writing anything.

## Retention exit (`gc`)

`gc` is the exit path for archived history. Manifests expire by:

- `--max-age-hours` (default 90 days),
- `--max-count` (default 30; newest manifest is always protected),
- `--max-total-bytes` (default 10 GiB of unique blob bytes).

Dry-run is the default and writes nothing. `--apply` deletes expired
manifests first, then deletes only blobs that no remaining manifest
references (revalidated as regular files under the blob root). The newest
manifest is never deleted, even when over every limit. Summary fields:
`deleted_by_age/count/bytes`, `blobs_deleted`, `blob_bytes_deleted`,
`blob_bytes_remaining`.

## Integration with the backup retention governor

`session-backups-retention.py --apply --archive-root DIR` archives each
planned snapshot immediately before deleting it, and keeps the snapshot if
archiving fails (fail closed). `--archive-gc` then runs the archive retention
exit with `--archive-max-count/--archive-max-age-hours/
--archive-max-total-bytes`. Without `--archive-root` the governor behaves
exactly as before.

## Environment / CLI / exit codes

| Surface | Value |
| --- | --- |
| `BRIDGE_SESSION_BACKUPS_ARCHIVE_ROOT` | archive root (CLI `--archive-root` wins) |
| `BRIDGE_SESSION_BACKUPS_ARCHIVE_LEVEL` | zstd level 1-19 (default 10) |
| `BRIDGE_SESSION_BACKUPS_ARCHIVE_DISABLED` | `1/true/yes/on` = zero-write escape |

Commands: `archive --snapshot DIR`, `restore --snapshot NAME --dest DIR
[--force]`, `ls`, `verify [--snapshot NAME]`, `gc [--apply]`.

Exit codes: `0` ok (including dry-run/disabled), `2` bad arguments/root,
`3` archive integrity or restore verification failure.

zstd backends are tried in order: `zstandard` Python module, system
`libzstd` via ctypes, then the `zstd` CLI. There is deliberately no gzip
fallback; without any zstd backend the command fails closed with rc 2.

## Acceptance

```
make test-session-backups-archive
bash scripts/verify-session-backups-zstd.sh
```

The Python test is fail-first: before the tool existed it was red
(`module missing`), and it asserts zstd frames (magic `28 b5 2f fd`), no
gzip output, zstd total smaller than the gzip-6 baseline, cross-snapshot blob
reuse, restore round-trip, gc retention exit, corrupt-blob/traversal refusal,
escape switch and retention integration. The shell script additionally runs
a real archive -> delete source -> restore -> checksum round in a temporary
directory and exits non-zero on any mismatch.
