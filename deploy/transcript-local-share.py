#!/usr/bin/env python3
"""读取转录目录并统计“本地占比”（transcript local share）。

A0 最小载荷：只读扫描、不写任何文件、不压缩/删除/同步转录。
“本地”指 --local-root（默认 CODEG_ACP_TRANSCRIPTS 或
~/.local/share/codeg/acp-transcripts）中的转录；可选 --remote-root 表示
其它副本根（例如执行端转录根或对照根）。同一转录按 id（去掉目录与
.jsonl/.jsonl.gz 后缀）合并，避免明文/归档兄弟重复计数。

输出：
  - 默认打印一行稳定 summary（key=value），含 local_share / local_bytes_share；
  - --json 输出 bridge-transcript-local-share/v1 JSON；
  - --list 在 summary/JSON 里附带逐转录分类（local_only/shared/remote_only）。

退出码：0 有转录可统计；1 所有根合计 0 个转录（UNKNOWN，不报 PASS）；
2 参数/根目录错误。
"""
from __future__ import annotations

import argparse
import json
import os
import sys
from pathlib import Path

SCHEMA = "bridge-transcript-local-share/v1"
DEFAULT_ENV_ROOT = "CODEG_ACP_TRANSCRIPTS"
DEFAULT_HOME_SUFFIX = Path(".local/share/codeg/acp-transcripts")


def default_local_root() -> Path:
    env = os.environ.get(DEFAULT_ENV_ROOT, "").strip()
    if env:
        return Path(env).expanduser()
    return Path.home() / DEFAULT_HOME_SUFFIX


def transcript_id(path: Path) -> str | None:
    name = path.name.lower()
    if name.endswith(".jsonl.gz"):
        return path.name[: -len(".jsonl.gz")]
    if name.endswith(".jsonl"):
        return path.name[: -len(".jsonl")]
    return None


def scan_root(root: Path) -> tuple[dict[str, Path], dict[str, int]]:
    """返回 {id: path} 与每个 id 的文件字节数；跳过 symlink。

    同一根内若同一 id 既有明文又有 .gz，优先明文（与 bridge 透明读契约一致）。
    """
    found: dict[str, Path] = {}
    sizes: dict[str, int] = {}
    for dirpath, dirnames, filenames in os.walk(root, followlinks=False):
        dirnames.sort()
        for fn in sorted(filenames):
            p = Path(dirpath) / fn
            tid = transcript_id(p)
            if tid is None:
                continue
            try:
                if p.is_symlink() or not p.is_file():
                    continue
                st = p.stat()
            except OSError:
                continue
            prev = found.get(tid)
            if prev is not None:
                # 明文优先于归档，避免同 id 双计。
                if prev.name.lower().endswith(".jsonl.gz") and not fn.lower().endswith(".gz"):
                    found[tid] = p
                    sizes[tid] = st.st_size
                continue
            found[tid] = p
            sizes[tid] = st.st_size
    return found, sizes


def build_report(local_root: Path, remote_roots: list[Path], include_list: bool = False) -> dict:
    local, local_sizes = scan_root(local_root)
    remote: dict[str, Path] = {}
    remote_sizes: dict[str, int] = {}
    for rr in remote_roots:
        rfiles, rsizes = scan_root(rr)
        for tid, p in rfiles.items():
            prev = remote.get(tid)
            if prev is None or (
                prev.name.lower().endswith(".jsonl.gz") and not p.name.lower().endswith(".gz")
            ):
                remote[tid] = p
                remote_sizes[tid] = rsizes[tid]

    all_ids = sorted(set(local) | set(remote))
    local_only = [tid for tid in all_ids if tid in local and tid not in remote]
    shared = [tid for tid in all_ids if tid in local and tid in remote]
    remote_only = [tid for tid in all_ids if tid not in local and tid in remote]

    local_bytes = sum(local_sizes[tid] for tid in local)
    remote_only_bytes = sum(remote_sizes[tid] for tid in remote_only)
    total_bytes = local_bytes + remote_only_bytes
    total_files = len(all_ids)
    local_share = (len(local) / total_files) if total_files else None
    local_bytes_share = (local_bytes / total_bytes) if total_bytes else None

    rep: dict = {
        "v": 1,
        "schema": SCHEMA,
        "local_root": str(local_root),
        "remote_roots": [str(p) for p in remote_roots],
        "total_files": total_files,
        "local_files": len(local),
        "local_only_files": len(local_only),
        "shared_files": len(shared),
        "remote_only_files": len(remote_only),
        "local_bytes": local_bytes,
        "remote_only_bytes": remote_only_bytes,
        "total_bytes": total_bytes,
        "local_share": local_share,
        "local_bytes_share": local_bytes_share,
    }
    if include_list:
        files = []
        for tid in all_ids:
            if tid in local and tid in remote:
                cls, size, path = "shared", local_sizes[tid], local[tid]
            elif tid in local:
                cls, size, path = "local_only", local_sizes[tid], local[tid]
            else:
                cls, size, path = "remote_only", remote_sizes[tid], remote[tid]
            files.append({"id": tid, "class": cls, "bytes": size, "path": str(path)})
        rep["files"] = files
    return rep


def fmt_ratio(v: float | None) -> str:
    if v is None:
        return "n/a"
    return f"{v:.6f}"


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(
        description="统计转录本地占比（只读；同一 id 合并；A0 最小载荷）"
    )
    ap.add_argument(
        "--local-root",
        default=str(default_local_root()),
        help=f"本地转录根（默认 ${DEFAULT_ENV_ROOT} 或 ~/{DEFAULT_HOME_SUFFIX}）",
    )
    ap.add_argument(
        "--remote-root",
        action="append",
        default=[],
        help="其它转录根，可重复；用于计算 local_share = 本地存在 id / 全部唯一 id",
    )
    ap.add_argument("--json", action="store_true", help="输出 JSON")
    ap.add_argument("--list", action="store_true", help="附带逐文件分类")
    args = ap.parse_args(argv)

    local_root = Path(args.local_root).expanduser()
    remote_roots = [Path(p).expanduser() for p in args.remote_root]
    for root in [local_root, *remote_roots]:
        if not root.exists():
            print(f"transcript-local-share: root not found: {root}", file=sys.stderr)
            return 2
        if not root.is_dir():
            print(f"transcript-local-share: root not a directory: {root}", file=sys.stderr)
            return 2

    rep = build_report(local_root, remote_roots, include_list=args.list)
    if rep["total_files"] == 0:
        print(
            "transcript-local-share: no .jsonl/.jsonl.gz transcripts under roots "
            f"local={local_root} remote={len(remote_roots)}",
            file=sys.stderr,
        )
        return 1

    if args.json:
        print(json.dumps(rep, ensure_ascii=False, sort_keys=True))
        return 0

    print(
        "transcript-local-share "
        f"schema={SCHEMA} "
        f"local_root={rep['local_root']} "
        f"remote_roots={len(remote_roots)} "
        f"total_files={rep['total_files']} "
        f"local_files={rep['local_files']} "
        f"local_only_files={rep['local_only_files']} "
        f"shared_files={rep['shared_files']} "
        f"remote_only_files={rep['remote_only_files']} "
        f"local_bytes={rep['local_bytes']} "
        f"remote_only_bytes={rep['remote_only_bytes']} "
        f"total_bytes={rep['total_bytes']} "
        f"local_share={fmt_ratio(rep['local_share'])} "
        f"local_bytes_share={fmt_ratio(rep['local_bytes_share'])}"
    )
    if args.list:
        for f in rep["files"]:
            print(f"file class={f['class']} bytes={f['bytes']} id={f['id']} path={f['path']}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
