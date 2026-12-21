#!/usr/bin/env python3
"""把本地后端的 allowed_roots 白名单写入 bridge backends.json（可重复执行）。

背景：internal/router 的 allowed_roots 未配置时 fail-open。本地执行路径
（cmd/bridge/exec.go runLocalExec）原先没有任何 cwd 限制，2026-12-02 的
安全加固把本地 cwd 收进白名单，但线上 backends.json 的 allowed_roots
仍是 null（数据改动不属于代码仓库）。本脚本把这一步变成可审计、可重复、
带备份的部署动作。

行为：
  - 只改 allowed_roots[backend] 这一个键，其它键原样保留；
  - 先写 <config>.bak.<unix-ts> 备份，再用同目录临时文件原子替换；
  - 保留原文件权限（线上 backends.json 为 0600）；
  - --dry-run 只打印当前值与目标值，不落盘；已一致时不做任何写入。

用法：
  deploy/security/apply-allowed-roots.py --dry-run
  deploy/security/apply-allowed-roots.py
  deploy/security/apply-allowed-roots.py --backend local \
      --root /srv/app --root /tmp
  deploy/security/apply-allowed-roots.py --config /path/backends.json --dry-run
"""

import argparse
import json
import os
import shutil
import sys
import tempfile
import time

# 线上白名单（reports/security-hardening-lane-20261202.md 第 4 节）。
DEFAULT_ROOTS = [
    "/home/collin/bridge",
    "/home/collin/colab-lab",
    "/home/collin/newapi",
    "/home/collin/okx",
    "/home/collin/one-agent",
    "/home/collin/management",
    "/tmp",
]


def default_config() -> str:
    return os.path.expanduser(
        os.environ.get("BRIDGE_BACKENDS", "~/.config/bridge/backends.json")
    )


def normalize_root(raw: str) -> str:
    root = raw.strip()
    if not root.startswith("/"):
        raise ValueError(f"allowed_roots 必须是绝对路径: {raw!r}")
    parts = root.split("/")
    if ".." in parts:
        raise ValueError(f"allowed_roots 不允许包含 '..': {raw!r}")
    if root != "/":
        root = root.rstrip("/")
    return root or "/"


def load_config(path: str) -> tuple[dict, bytes, int]:
    with open(path, "rb") as fh:
        raw = fh.read()
    mode = os.stat(path).st_mode & 0o777
    try:
        doc = json.loads(raw)
    except json.JSONDecodeError as exc:
        raise SystemExit(f"ERROR: {path} 不是合法 JSON: {exc}") from exc
    if not isinstance(doc, dict):
        raise SystemExit(f"ERROR: {path} 顶层必须是 JSON 对象")
    return doc, raw, mode


def write_atomic(path: str, doc: dict, mode: int) -> None:
    directory = os.path.dirname(os.path.abspath(path))
    fd, tmp = tempfile.mkstemp(prefix=".backends.", suffix=".tmp", dir=directory)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            json.dump(doc, fh, ensure_ascii=False, indent=2)
            fh.write("\n")
            fh.flush()
            os.fsync(fh.fileno())
        os.chmod(tmp, mode)
        os.replace(tmp, path)
    except BaseException:
        try:
            os.unlink(tmp)
        except FileNotFoundError:
            pass
        raise


def main(argv: list[str]) -> int:
    ap = argparse.ArgumentParser(
        description="写入 bridge backends.json 的 allowed_roots 白名单（幂等）"
    )
    ap.add_argument("--config", default=default_config(),
                    help=f"backends.json 路径（默认 {default_config()}）")
    ap.add_argument("--backend", default="local",
                    help="要收紧的后端名（默认 local）")
    ap.add_argument("--root", action="append", default=None,
                    help="白名单根目录，可重复；缺省用线上 7 条白名单")
    ap.add_argument("--dry-run", action="store_true",
                    help="只打印当前值与目标值，不写文件")
    ap.add_argument("--force", action="store_true",
                    help="后端名不在 backends[] 里也继续写入")
    args = ap.parse_args(argv)

    config = os.path.abspath(os.path.expanduser(args.config))
    if not os.path.isfile(config):
        print(f"ERROR: 找不到 {config}", file=sys.stderr)
        return 2

    try:
        roots = [normalize_root(r) for r in (args.root or DEFAULT_ROOTS)]
    except ValueError as exc:
        print(f"ERROR: {exc}", file=sys.stderr)
        return 2
    roots = list(dict.fromkeys(roots))  # 去重且保序

    doc, _raw, mode = load_config(config)
    backends = doc.get("backends") or []
    names = [b.get("name") for b in backends if isinstance(b, dict)]
    if args.backend not in names and not args.force:
        print(
            f"ERROR: backends[] 里没有名为 {args.backend!r} 的后端"
            f"（现有: {', '.join(str(n) for n in names)}）；"
            "确认后端名或加 --force",
            file=sys.stderr,
        )
        return 2

    allowed = doc.get("allowed_roots")
    if allowed is None:
        allowed = {}
    if not isinstance(allowed, dict):
        print("ERROR: allowed_roots 不是 JSON 对象", file=sys.stderr)
        return 2

    current = allowed.get(args.backend)
    print(f"config : {config}")
    print(f"backend: {args.backend}")
    print(f"before : {json.dumps(current, ensure_ascii=False)}")
    print(f"target : {json.dumps(roots, ensure_ascii=False)}")

    if current == roots:
        print("status : already up to date (no write)")
        return 0

    if args.dry_run:
        print("status : dry-run (no write)")
        return 0

    backup = f"{config}.bak.{int(time.time())}"
    shutil.copy2(config, backup)
    allowed[args.backend] = roots
    doc["allowed_roots"] = allowed
    write_atomic(config, doc, mode)
    print(f"backup : {backup}")
    print(f"status : written ({oct(mode)})")
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv[1:]))
