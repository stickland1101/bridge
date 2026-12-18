#!/usr/bin/env python3
"""Single source-level sync mechanism for pi-acp patched dist -> consumers.

Canonical source: deploy/docker/pi-acp-mcp-patched-dist.js
Manifest:        deploy/pi-acp-dist-sync.json (dist sha, bundle sha, 5 consumer pins)
Bundle build:    scripts/build-pi-acp-pkg.sh (must produce manifest bundle sha)
Consumers:       Docker runtime (COPY + sha gate), bridge-artifacts bundle+sidecar,
                 bridge/colab manifest pins (five-pin set).

No ad-hoc one-off copy is allowed: `sync` verifies/builds the bundle from the
canonical dist, atomically installs the bundle+sidecar and updates all pins,
then re-checks all five consumer pins.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import subprocess
import sys
import tempfile
from pathlib import Path

SHA_RE = re.compile(r"^[0-9a-f]{64}$")
REPO_ROOT = Path(__file__).resolve().parent.parent


def die(msg: str) -> None:
    print(f"ERROR: {msg}", file=sys.stderr)
    raise SystemExit(1)


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def load_manifest(manifest_path: Path) -> dict:
    if not manifest_path.is_file():
        die(f"manifest not found: {manifest_path}")
    try:
        m = json.loads(manifest_path.read_text(encoding="utf-8"))
    except Exception as e:
        die(f"invalid manifest JSON {manifest_path}: {e}")
    if m.get("version") != 1:
        die("manifest version must be 1")
    dist = m.get("dist") or {}
    bundle = m.get("bundle") or {}
    pins = m.get("consumer_pins") or []
    if not SHA_RE.match(str(dist.get("sha256", ""))):
        die("manifest dist.sha256 must be 64-hex")
    if not SHA_RE.match(str(bundle.get("sha256", ""))):
        die("manifest bundle.sha256 must be 64-hex")
    if len(pins) != 5:
        die(f"manifest consumer_pins must be the five-piece set (got {len(pins)})")
    ids = [p.get("id") for p in pins]
    if len(set(ids)) != 5 or any(not x for x in ids):
        die("manifest consumer_pins ids must be 5 unique non-empty ids")
    if not m.get("artifacts_bundle"):
        die("manifest artifacts_bundle missing")
    return m


def resolve_manifest(args) -> tuple[Path, Path]:
    repo_root = Path(args.repo_root).resolve() if args.repo_root else REPO_ROOT
    manifest_path = Path(args.manifest)
    if not manifest_path.is_absolute():
        manifest_path = repo_root / manifest_path
    return repo_root, manifest_path


def check_source(repo_root: Path, manifest: dict) -> None:
    dist = manifest["dist"]
    dist_path = repo_root / dist["path"]
    if not dist_path.is_file():
        die(f"canonical dist missing: {dist_path}")
    actual = sha256_file(dist_path)
    if actual != dist["sha256"]:
        die(f"dist sha mismatch: manifest={dist['sha256']} actual={actual} path={dist_path}")
    text = dist_path.read_text(encoding="utf-8", errors="replace")
    for marker in dist.get("markers", []):
        if marker not in text:
            die(f"dist missing required marker {marker!r}")
    mt = text.count("max_tokens")
    min_mt = int(dist.get("min_max_tokens", 0))
    if mt < min_mt:
        die(f"dist max_tokens occurrences {mt} < required {min_mt}")

    docker = manifest["docker_runtime"]
    dockerfile = repo_root / docker["dockerfile"]
    if not dockerfile.is_file():
        die(f"Dockerfile missing: {dockerfile}")
    dtext = dockerfile.read_text(encoding="utf-8", errors="replace")
    arg_line = f"ARG {docker['arg']}={dist['sha256']}"
    if arg_line not in dtext:
        die(f"Dockerfile missing canonical dist sha arg: {arg_line}")
    copy_line = f"COPY {docker['source']} {docker['container_path']}"
    if copy_line not in dtext:
        die(f"Dockerfile missing source-level COPY: {copy_line}")
    if "sha256sum -c -" not in dtext or docker["container_path"] not in dtext:
        die("Dockerfile runtime consumer must sha256sum -c the copied dist")
    print(
        f"PASS source: dist_sha256={actual} max_tokens={mt} "
        f"five_pins={len(manifest['consumer_pins'])}"
    )


def _json_artifact_sha(path: Path, artifact_name: str) -> str:
    doc = json.loads(path.read_text(encoding="utf-8"))
    for item in doc.get("artifacts", []):
        if item.get("name") == artifact_name:
            return str(item.get("sha256", ""))
    raise KeyError(f"artifact {artifact_name!r} missing in {path}")


def _set_json_artifact_sha(path: Path, artifact_name: str, sha: str) -> None:
    doc = json.loads(path.read_text(encoding="utf-8"))
    found = False
    for item in doc.get("artifacts", []):
        if item.get("name") == artifact_name:
            item["sha256"] = sha
            found = True
            break
    if not found:
        raise KeyError(f"artifact {artifact_name!r} missing in {path}")
    write_text_atomic(path, json.dumps(doc, ensure_ascii=False, indent=2) + "\n")


def _executor_manifest_shas(path: Path) -> list[str]:
    doc = json.loads(path.read_text(encoding="utf-8"))
    return [
        str(doc.get("sha256", "")),
        str((doc.get("health_check") or {}).get("sha256", "")),
        str((doc.get("artifact") or {}).get("sha256", "")),
    ]


def _set_executor_manifest_sha(path: Path, sha: str) -> None:
    doc = json.loads(path.read_text(encoding="utf-8"))
    doc["sha256"] = sha
    health = doc.setdefault("health_check", {})
    health["sha256"] = sha
    artifact = doc.setdefault("artifact", {})
    artifact["sha256"] = sha
    write_text_atomic(path, json.dumps(doc, ensure_ascii=False, indent=2) + "\n")


def _python_constant_match(text: str, symbol: str):
    pats = [
        re.compile(r"(" + re.escape(symbol) + r"\s*=\s*\(\s*\n?\s*\")([0-9a-f]{64})(\")"),
        re.compile(r"(" + re.escape(symbol) + r"\s*=\s*\")([0-9a-f]{64})(\")"),
    ]
    matches = []
    for pat in pats:
        matches.extend(pat.finditer(text))
    if len(matches) != 1:
        raise ValueError(f"expected exactly one {symbol} assignment, found {len(matches)}")
    return matches[0]


def _python_constant_sha(path: Path, symbol: str) -> str:
    text = path.read_text(encoding="utf-8")
    return _python_constant_match(text, symbol).group(2)


def _set_python_constant_sha(path: Path, symbol: str, sha: str) -> None:
    text = path.read_text(encoding="utf-8")
    m = _python_constant_match(text, symbol)
    text = text[: m.start(2)] + sha + text[m.end(2) :]
    write_text_atomic(path, text)


def _sidecar_sha(path: Path) -> str:
    fields = path.read_text(encoding="utf-8").split()
    if not fields or not SHA_RE.match(fields[0]):
        raise ValueError(f"invalid sha256 sidecar: {path}")
    return fields[0]


def _set_sidecar_sha(path: Path, sha: str) -> None:
    fields = path.read_text(encoding="utf-8").split()
    if len(fields) >= 2:
        write_text_atomic(path, f"{sha}  {fields[1]}\n")
    else:
        write_text_atomic(path, f"{sha}\n")


def pin_get(path: Path, pin: dict) -> list[str]:
    kind = pin["kind"]
    if kind == "json-artifact":
        return [_json_artifact_sha(path, pin["artifact_name"])]
    if kind == "executor-manifest":
        return _executor_manifest_shas(path)
    if kind == "python-constant":
        return [_python_constant_sha(path, pin["symbol"])]
    if kind == "sha256-sidecar":
        return [_sidecar_sha(path)]
    raise ValueError(f"unknown pin kind {kind!r}")


def pin_set(path: Path, pin: dict, sha: str) -> None:
    kind = pin["kind"]
    if kind == "json-artifact":
        _set_json_artifact_sha(path, pin["artifact_name"], sha)
    elif kind == "executor-manifest":
        _set_executor_manifest_sha(path, sha)
    elif kind == "python-constant":
        _set_python_constant_sha(path, pin["symbol"], sha)
    elif kind == "sha256-sidecar":
        _set_sidecar_sha(path, sha)
    else:
        raise ValueError(f"unknown pin kind {kind!r}")


def write_text_atomic(path: Path, text: str) -> None:
    mode = path.stat().st_mode & 0o777 if path.exists() else 0o644
    fd, tmp = tempfile.mkstemp(prefix=f".{path.name}.", dir=str(path.parent))
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            f.write(text)
        os.chmod(tmp, mode)
        os.replace(tmp, path)
    except BaseException:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise


def write_bytes_atomic(path: Path, data: bytes, mode: int) -> None:
    fd, tmp = tempfile.mkstemp(prefix=f".{path.name}.", dir=str(path.parent))
    try:
        with os.fdopen(fd, "wb") as f:
            f.write(data)
        os.chmod(tmp, mode)
        os.replace(tmp, path)
    except BaseException:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise


def root_paths(args) -> dict[str, Path]:
    repo_root = Path(args.repo_root).resolve() if getattr(args, "repo_root", None) else REPO_ROOT
    roots = {
        "bridge": Path(args.bridge_root).resolve() if args.bridge_root else repo_root,
        "colab": Path(args.colab_root).resolve() if getattr(args, "colab_root", None) else None,
        "artifacts": Path(args.artifacts_root).resolve() if getattr(args, "artifacts_root", None) else None,
    }
    return roots


def pin_file(roots: dict[str, Path], pin: dict) -> Path:
    root = roots.get(pin["root"])
    if root is None:
        die(f"missing --{pin['root']}-root for pin {pin['id']}")
    return root / pin["path"]


def check_consumers(repo_root: Path, manifest: dict, roots: dict[str, Path]) -> None:
    want = manifest["bundle"]["sha256"]
    errors: list[str] = []
    for pin in manifest["consumer_pins"]:
        path = pin_file(roots, pin)
        if not path.is_file():
            errors.append(f"{pin['id']}: missing {path}")
            continue
        try:
            got = pin_get(path, pin)
        except Exception as e:
            errors.append(f"{pin['id']}: {path}: {e}")
            continue
        for val in got:
            if val != want:
                errors.append(f"{pin['id']}: {path} sha={val} != bundle={want}")
    ab = manifest["artifacts_bundle"]
    bundle_path = roots.get(ab["root"])
    if bundle_path is None:
        errors.append("missing --artifacts-root for artifacts bundle")
    else:
        bp = bundle_path / ab["path"]
        if not bp.is_file():
            errors.append(f"artifacts bundle missing: {bp}")
        else:
            got = sha256_file(bp)
            if got != want:
                errors.append(f"artifacts bundle: {bp} sha={got} != bundle={want}")
    if errors:
        for e in errors:
            print(f"FAIL {e}", file=sys.stderr)
        raise SystemExit(1)
    print(f"PASS consumers: five_pins=5 bundle_sha256={want}")


def preflight_sync(manifest: dict, roots: dict[str, Path]) -> None:
    for root_name in ("bridge", "colab", "artifacts"):
        if roots.get(root_name) is None:
            die(f"sync requires --{root_name}-root")
        if not roots[root_name].is_dir():
            die(f"root {root_name} does not exist: {roots[root_name]}")
    for pin in manifest["consumer_pins"]:
        path = pin_file(roots, pin)
        if not path.is_file():
            die(f"missing pin target {pin['id']}: {path}")
        try:
            pin_get(path, pin)
        except Exception as e:
            die(f"cannot parse pin {pin['id']} {path}: {e}")
    ab = manifest["artifacts_bundle"]
    bp = roots[ab["root"]] / ab["path"]
    if bp.exists() and bp.is_dir():
        die(f"artifacts bundle path is a directory: {bp}")


def build_bundle(repo_root: Path, manifest_path: Path, manifest: dict, tmpdir: Path) -> Path:
    script = repo_root / "scripts" / "build-pi-acp-pkg.sh"
    if not script.is_file():
        die(f"build script missing: {script}")
    env = os.environ.copy()
    env["PI_ACP_DIST_MANIFEST"] = str(manifest_path.resolve())
    r = subprocess.run(
        ["bash", str(script), str(tmpdir)],
        cwd=str(repo_root),
        env=env,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
    )
    if r.returncode != 0:
        sys.stdout.write(r.stdout)
        die(f"bundle build failed rc={r.returncode}")
    built = tmpdir / manifest["bundle"]["name"]
    if not built.is_file():
        die(f"build script did not emit {built}")
    return built


def cmd_check(args) -> int:
    repo_root, manifest_path = resolve_manifest(args)
    manifest = load_manifest(manifest_path)
    check_source(repo_root, manifest)
    return 0


def cmd_check_consumers(args) -> int:
    repo_root, manifest_path = resolve_manifest(args)
    manifest = load_manifest(manifest_path)
    check_source(repo_root, manifest)
    check_consumers(repo_root, manifest, root_paths(args))
    return 0


def cmd_sync(args) -> int:
    repo_root, manifest_path = resolve_manifest(args)
    manifest = load_manifest(manifest_path)
    check_source(repo_root, manifest)
    roots = root_paths(args)
    preflight_sync(manifest, roots)
    want = manifest["bundle"]["sha256"]

    tmpdir_obj = None
    try:
        if args.bundle:
            bundle = Path(args.bundle).resolve()
            if not bundle.is_file():
                die(f"bundle not found: {bundle}")
        else:
            tmpdir_obj = tempfile.TemporaryDirectory(prefix="pi-acp-dist-sync-")
            bundle = build_bundle(repo_root, manifest_path, manifest, Path(tmpdir_obj.name))
        got = sha256_file(bundle)
        if got != want:
            die(f"bundle sha mismatch: manifest={want} built={got} ({bundle})")
        data = bundle.read_bytes()
    finally:
        if tmpdir_obj is not None:
            tmpdir_obj.cleanup()

    ab = manifest["artifacts_bundle"]
    artifacts_root = roots[ab["root"]]
    write_bytes_atomic(artifacts_root / ab["path"], data, 0o755)
    sidecar_pin = next(p for p in manifest["consumer_pins"] if p["kind"] == "sha256-sidecar")
    write_text_atomic(artifacts_root / sidecar_pin["path"], f"{want}  {ab['path']}\n")
    for pin in manifest["consumer_pins"]:
        if pin["kind"] == "sha256-sidecar":
            continue
        pin_set(pin_file(roots, pin), pin, want)
    check_consumers(repo_root, manifest, roots)
    return 0


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    sub = ap.add_subparsers(dest="cmd", required=True)

    def add_common(p):
        p.add_argument("--repo-root", default=None, help="bridge repo root (default: script parent)")
        p.add_argument("--manifest", default="deploy/pi-acp-dist-sync.json")

    p = sub.add_parser("check", help="verify canonical dist sha/markers + Dockerfile runtime gate")
    add_common(p)
    p.set_defaults(func=cmd_check)

    p = sub.add_parser("check-consumers", help="verify all five consumer pins + artifacts bundle")
    add_common(p)
    p.add_argument("--bridge-root", default=None)
    p.add_argument("--colab-root", default=None)
    p.add_argument("--artifacts-root", default=None)
    p.set_defaults(func=cmd_check_consumers)

    p = sub.add_parser("sync", help="build/verify bundle and atomically sync bundle+five pins")
    add_common(p)
    p.add_argument("--bridge-root", default=None)
    p.add_argument("--colab-root", default=None)
    p.add_argument("--artifacts-root", default=None)
    p.add_argument("--bundle", default=None, help="prebuilt bundle to verify instead of building")
    p.set_defaults(func=cmd_sync)

    args = ap.parse_args()
    return args.func(args)


if __name__ == "__main__":
    raise SystemExit(main())
