#!/usr/bin/env python3
"""Single source-level sync mechanism for pi-acp patched dist -> consumers.

Canonical source: deploy/docker/pi-acp-mcp-patched-dist.js
Manifest:        deploy/pi-acp-dist-sync.json (dist sha, bundle sha, 5 consumer pins)
Bundle build:    scripts/build-pi-acp-pkg.sh (must produce manifest bundle sha)
Consumers:       Docker runtime (COPY + sha gate), bridge-artifacts bundle+sidecar,
                 bridge/colab manifest pins (five-pin set), and the live executor
                 runtime copy (/work/pi-acp-pkg.cjs, manifest runtime_consumers).

No ad-hoc one-off copy is allowed: `publish` stages/pushes the bundle+sidecar
and `check-published` fails loudly when the online bundle is stale; `sync`
verifies/builds the bundle from the canonical dist, atomically installs the
bundle+sidecar and updates all pins (optionally requiring published proof),
then re-checks all five consumer pins.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import queue
import re
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import urllib.parse
import urllib.request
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


def sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def read_location(location: str, timeout: float = 20.0) -> bytes:
    """Read a published bundle from http(s)/file URL or a local path."""
    if location.startswith(("http://", "https://", "file://")):
        try:
            with urllib.request.urlopen(location, timeout=timeout) as resp:
                return resp.read()
        except Exception as e:
            die(f"cannot read published location {location}: {e}")
    path = Path(location)
    if not path.is_file():
        die(f"published source not found: {path}")
    return path.read_bytes()


def sidecar_location(bundle_location: str, manifest: dict, explicit: str | None = None) -> str:
    if explicit:
        return explicit
    name = manifest["bundle"]["sidecar"]
    if bundle_location.startswith(("http://", "https://", "file://")):
        parsed = urllib.parse.urlsplit(bundle_location)
        base = parsed.path.rsplit("/", 1)[0]
        return urllib.parse.urlunsplit((parsed.scheme, parsed.netloc, f"{base}/{name}", "", ""))
    return str(Path(bundle_location).with_name(name))


def verify_published(
    manifest: dict,
    *,
    url: str | None = None,
    published_root: Path | None = None,
    sidecar_url: str | None = None,
    timeout: float = 20.0,
) -> str:
    """Fail loudly when the published bundle/sidecar is stale vs the manifest pin."""
    want = manifest["bundle"]["sha256"]
    if published_root is not None:
        ab = manifest["artifacts_bundle"]
        bundle_loc = str(published_root / ab["path"])
        sidecar_loc = str(published_root / manifest["bundle"]["sidecar"])
    else:
        bundle_loc = url or manifest["bundle"]["url"]
        sidecar_loc = sidecar_location(bundle_loc, manifest, sidecar_url)

    data = read_location(bundle_loc, timeout)
    got = sha256_bytes(data)
    text = data.decode("utf-8", errors="replace")
    missing = [m for m in manifest["dist"].get("markers", []) if m not in text]
    side_fields = read_location(sidecar_loc, timeout).decode("utf-8", errors="replace").split()
    sidecar_sha = side_fields[0] if side_fields else ""

    errors: list[str] = []
    if got != want:
        errors.append(f"bundle stale: expected={want} actual={got} source={bundle_loc}")
    if sidecar_sha != want:
        errors.append(f"sidecar stale: expected={want} actual={sidecar_sha or '<empty>'} source={sidecar_loc}")
    if missing:
        errors.append(f"bundle missing markers {missing} source={bundle_loc}")
    if errors:
        for e in errors:
            print(f"FAIL published {e}", file=sys.stderr)
        raise SystemExit(1)
    print(f"PASS published: sha256={got} sidecar={sidecar_sha} source={bundle_loc}")
    return got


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
    runtime_consumers = m.get("runtime_consumers") or []
    runtime_ids = [r.get("id") for r in runtime_consumers]
    if len(set(runtime_ids)) != len(runtime_ids) or any(not x for x in runtime_ids):
        die("manifest runtime_consumers ids must be unique non-empty ids")
    for r in runtime_consumers:
        if r.get("kind") != "bundle-file":
            die(f"unsupported runtime_consumers kind: {r.get('kind')!r}")
        if not r.get("root") or not r.get("path"):
            die(f"runtime_consumers entry missing root/path: {r}")
        try:
            mode = int(str(r.get("mode", "0755")), 8)
        except ValueError:
            die(f"runtime_consumers entry has invalid octal mode: {r}")
        if mode < 0 or mode > 0o7777:
            die(f"runtime_consumers entry mode out of range: {r}")
    publish = m.get("publish")
    if publish is not None:
        if not publish.get("git_remote") or not publish.get("branch"):
            die("manifest publish.git_remote and publish.branch are required")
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


def root_paths(args, manifest: dict | None = None) -> dict[str, Path]:
    repo_root = Path(args.repo_root).resolve() if getattr(args, "repo_root", None) else REPO_ROOT
    runtime_root = getattr(args, "runtime_root", None) or os.environ.get("PI_ACP_RUNTIME_ROOT")
    if runtime_root:
        runtime_path = Path(runtime_root).resolve()
    elif manifest and manifest.get("runtime_consumers"):
        runtime_path = Path("/work")
    else:
        runtime_path = None
    bridge_root = getattr(args, "bridge_root", None)
    roots = {
        "bridge": Path(bridge_root).resolve() if bridge_root else repo_root,
        "colab": Path(args.colab_root).resolve() if getattr(args, "colab_root", None) else None,
        "artifacts": Path(args.artifacts_root).resolve() if getattr(args, "artifacts_root", None) else None,
        "runtime": runtime_path,
    }
    return roots


def pin_file(roots: dict[str, Path], pin: dict) -> Path:
    root = roots.get(pin["root"])
    if root is None:
        die(f"missing --{pin['root']}-root for pin {pin['id']}")
    return root / pin["path"]


def _runtime_errors(manifest: dict, roots: dict[str, Path]) -> list[str]:
    want = manifest["bundle"]["sha256"]
    errors: list[str] = []
    for rc in manifest.get("runtime_consumers", []):
        root = roots.get(rc["root"])
        if root is None:
            errors.append(f"{rc['id']}: missing --{rc['root']}-root for runtime consumer")
            continue
        path = root / rc["path"]
        if not path.is_file():
            errors.append(f"{rc['id']}: missing {path}")
            continue
        got = sha256_file(path)
        if got != want:
            errors.append(f"{rc['id']}: {path} sha={got} != bundle={want}")
    return errors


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
    errors.extend(_runtime_errors(manifest, roots))
    if errors:
        for e in errors:
            print(f"FAIL {e}", file=sys.stderr)
        raise SystemExit(1)
    rc_count = len(manifest.get("runtime_consumers", []))
    print(f"PASS consumers: five_pins=5 runtime_consumers={rc_count} bundle_sha256={want}")


def preflight_sync(manifest: dict, roots: dict[str, Path]) -> None:
    root_names = ["bridge", "colab", "artifacts"]
    for rc in manifest.get("runtime_consumers", []):
        if rc["root"] not in root_names:
            root_names.append(rc["root"])
    for root_name in root_names:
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
    for rc in manifest.get("runtime_consumers", []):
        rp = roots[rc["root"]] / rc["path"]
        if not rp.parent.is_dir():
            die(f"missing runtime consumer parent for {rc['id']}: {rp.parent}")
        if rp.exists() and rp.is_dir():
            die(f"runtime consumer path is a directory: {rp}")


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


def materialize_bundle(args, repo_root: Path, manifest_path: Path, manifest: dict):
    """Return (bundle path, tempdir-or-None) for --bundle or a fresh build."""
    if getattr(args, "bundle", None):
        bundle = Path(args.bundle).resolve()
        if not bundle.is_file():
            die(f"bundle not found: {bundle}")
        return bundle, None
    tmpdir_obj = tempfile.TemporaryDirectory(prefix="pi-acp-dist-bundle-")
    bundle = build_bundle(repo_root, manifest_path, manifest, Path(tmpdir_obj.name))
    return bundle, tmpdir_obj


def _run_initialize_probe(adapter: Path, cwd: Path, label: str, timeout_s: float = 20.0) -> None:
    """Call real ACP initialize over NDJSON stdio and require a valid result."""
    node = shutil.which("node")
    if not node:
        die(f"initialize smoke requires node (missing from PATH) for {label}")
    if not adapter.is_file():
        die(f"initialize smoke adapter missing: {adapter}")
    proc = subprocess.Popen(
        [node, str(adapter)],
        cwd=str(cwd),
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        bufsize=1,
    )
    lines: queue.Queue = queue.Queue()
    err: list[str] = []

    def pump_out() -> None:
        assert proc.stdout is not None
        for line in proc.stdout:
            lines.put(line)
        lines.put(None)

    def pump_err() -> None:
        assert proc.stderr is not None
        for line in proc.stderr:
            err.append(line)

    threading.Thread(target=pump_out, daemon=True).start()
    threading.Thread(target=pump_err, daemon=True).start()
    req = {
        "jsonrpc": "2.0",
        "id": 1,
        "method": "initialize",
        "params": {"protocolVersion": 1, "clientCapabilities": {}},
    }
    assert proc.stdin is not None
    proc.stdin.write(json.dumps(req) + "\n")
    proc.stdin.flush()
    deadline = time.monotonic() + timeout_s
    response = None
    while time.monotonic() < deadline:
        try:
            line = lines.get(timeout=max(0.05, deadline - time.monotonic()))
        except queue.Empty:
            break
        if line is None:
            break
        if not line.strip():
            continue
        try:
            msg = json.loads(line)
        except json.JSONDecodeError:
            continue
        if msg.get("id") == 1:
            response = msg
            break
    was_alive = proc.poll() is None
    if was_alive:
        proc.kill()
    try:
        rc = proc.wait(timeout=5)
    except Exception:
        rc = proc.poll()
    if not err:
        time.sleep(0.05)
    stderr_text = "".join(err).strip()
    response_text = (
        json.dumps(response, ensure_ascii=False, separators=(",", ":"))
        if response is not None
        else "<none>"
    )
    result = (response or {}).get("result") or {}
    info = result.get("agentInfo") or {}
    ok = (
        response is not None
        and response.get("jsonrpc") == "2.0"
        and result.get("protocolVersion") == 1
        and info.get("name") == "pi-acp"
    )
    print(
        f"INITIALIZE-SMOKE label={label} adapter={adapter} "
        f"rc={0 if ok else (rc if isinstance(rc, int) and rc != 0 else 1)} "
        f"response={response_text}"
    )
    if stderr_text:
        print(f"INITIALIZE-SMOKE stderr={stderr_text[:2000]}")
    if not ok:
        die(f"initialize smoke failed for {label}: response={response_text} rc={rc}")


def smoke_package_layout(repo_root: Path, manifest: dict) -> None:
    """Reproduce the Docker runtime shape: npm pi-acp tree + overlaid patched dist."""
    npm = shutil.which("npm")
    if not npm:
        die("initialize smoke requires npm (missing from PATH)")
    version = manifest["pi_acp_version"]
    dist_path = repo_root / manifest["dist"]["path"]
    want_dist = manifest["dist"]["sha256"]
    with tempfile.TemporaryDirectory(prefix="pi-acp-init-pkg-") as td:
        tmp = Path(td)
        r = subprocess.run(
            [npm, "install", "--prefix", td, "--no-audit", "--no-fund", f"pi-acp@{version}"],
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
        )
        if r.returncode != 0:
            sys.stdout.write(r.stdout[-4000:])
            die(f"npm install pi-acp@{version} failed rc={r.returncode}")
        dest = tmp / "node_modules" / "pi-acp" / "dist" / "index.js"
        if not dest.is_file():
            die(f"npm pi-acp@{version} did not install dist/index.js at {dest}")
        shutil.copyfile(dist_path, dest)
        got_sha = sha256_file(dest)
        if got_sha != want_dist:
            die(f"overlaid dist sha mismatch: manifest={want_dist} actual={got_sha}")
        sdk_dir = tmp / "node_modules" / "@agentclientprotocol" / "sdk"
        if not sdk_dir.is_dir():
            die(f"production package layout missing dependency: {sdk_dir}")
        node = shutil.which("node")
        r = subprocess.run(
            [node, "--input-type=module", "-e",
             "import('@agentclientprotocol/sdk').then(()=>console.log('SDK-IMPORT-OK'))"],
            cwd=td,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
        )
        if r.returncode != 0 or "SDK-IMPORT-OK" not in r.stdout:
            sys.stdout.write(r.stdout[-4000:])
            die(f"@agentclientprotocol/sdk import check failed rc={r.returncode}")
        print(f"PASS package-deps: @agentclientprotocol/sdk importable from npm pi-acp@{version} layout")
        _run_initialize_probe(dest, tmp, f"production-package-layout(pi-acp@{version})")


def cmd_smoke(args) -> int:
    if args.adapter:
        adapter = Path(args.adapter).resolve()
        cwd = Path(args.cwd).resolve() if args.cwd else Path.cwd()
        _run_initialize_probe(adapter, cwd, "explicit-adapter")
        print("PASS initialize smoke (explicit adapter)")
        return 0
    repo_root, manifest_path = resolve_manifest(args)
    manifest = load_manifest(manifest_path)
    check_source(repo_root, manifest)
    smoke_package_layout(repo_root, manifest)
    with tempfile.TemporaryDirectory(prefix="pi-acp-init-bundle-") as td:
        tmp = Path(td)
        bundle = build_bundle(repo_root, manifest_path, manifest, tmp)
        got = sha256_file(bundle)
        want = manifest["bundle"]["sha256"]
        if got != want:
            die(f"bundle sha mismatch: manifest={want} built={got}")
        cwd = tmp / "cwd"
        cwd.mkdir(parents=True, exist_ok=True)
        _run_initialize_probe(bundle, cwd, "built-bundle(pi-acp-pkg.cjs)")
    print("PASS initialize smoke (production package layout + built bundle)")
    return 0

def cmd_check(args) -> int:
    repo_root, manifest_path = resolve_manifest(args)
    manifest = load_manifest(manifest_path)
    check_source(repo_root, manifest)
    return 0


def cmd_check_consumers(args) -> int:
    repo_root, manifest_path = resolve_manifest(args)
    manifest = load_manifest(manifest_path)
    check_source(repo_root, manifest)
    check_consumers(repo_root, manifest, root_paths(args, manifest))
    return 0


def cmd_check_runtime(args) -> int:
    repo_root, manifest_path = resolve_manifest(args)
    manifest = load_manifest(manifest_path)
    check_source(repo_root, manifest)
    roots = root_paths(args, manifest)
    errors = _runtime_errors(manifest, roots)
    if errors:
        for e in errors:
            print(f"FAIL {e}", file=sys.stderr)
        raise SystemExit(1)
    print(
        f"PASS runtime: runtime_consumers={len(manifest.get('runtime_consumers', []))} "
        f"bundle_sha256={manifest['bundle']['sha256']}"
    )
    return 0


def cmd_check_published(args) -> int:
    _, manifest_path = resolve_manifest(args)
    manifest = load_manifest(manifest_path)
    verify_published(
        manifest,
        url=args.url,
        published_root=Path(args.published_root).resolve() if args.published_root else None,
        sidecar_url=args.sidecar_url,
        timeout=args.timeout,
    )
    return 0


def verify_remote_bundle(root: Path, remote: str, branch: str, relpath: str, want: str) -> None:
    r = subprocess.run(
        ["git", "-C", str(root), "fetch", "--quiet", remote, branch],
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
    )
    if r.returncode != 0:
        die(f"remote verify fetch failed rc={r.returncode}: {r.stdout.strip()}")
    r = subprocess.run(
        ["git", "-C", str(root), "cat-file", "blob", f"FETCH_HEAD:{relpath}"],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    )
    if r.returncode != 0:
        die(f"remote verify missing {relpath} on {branch}: {r.stderr.decode(errors='replace').strip()}")
    got = sha256_bytes(r.stdout)
    if got != want:
        die(f"remote bundle stale after push: expected={want} actual={got} remote={remote} branch={branch}")
    print(f"PASS remote published: branch={branch} sha256={got}")


def cmd_publish(args) -> int:
    repo_root, manifest_path = resolve_manifest(args)
    manifest = load_manifest(manifest_path)
    check_source(repo_root, manifest)
    pub = manifest.get("publish") or {}
    artifacts_root = Path(args.artifacts_root).resolve()
    if not artifacts_root.is_dir():
        die(f"artifacts root does not exist: {artifacts_root}")
    is_git = subprocess.run(
        ["git", "-C", str(artifacts_root), "rev-parse", "--is-inside-work-tree"],
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    ).returncode == 0
    if not is_git and not args.allow_non_git:
        die(f"artifacts root is not a git checkout: {artifacts_root} (use --allow-non-git to stage only)")

    ab = manifest["artifacts_bundle"]
    sidecar_name = manifest["bundle"]["sidecar"]
    target = artifacts_root / ab["path"]
    sidecar_path = artifacts_root / sidecar_name
    want = manifest["bundle"]["sha256"]

    bundle, tmpdir_obj = materialize_bundle(args, repo_root, manifest_path, manifest)
    try:
        got = sha256_file(bundle)
        if got != want:
            die(f"bundle sha mismatch: manifest={want} built={got} ({bundle})")
        data = bundle.read_bytes()
    finally:
        if tmpdir_obj is not None:
            tmpdir_obj.cleanup()

    changed: list[str] = []
    if not target.is_file() or sha256_file(target) != want:
        write_bytes_atomic(target, data, 0o755)
        changed.append(ab["path"])
    sidecar_text = f"{want}  {ab['path']}\n"
    if not sidecar_path.is_file() or sidecar_path.read_text(encoding="utf-8") != sidecar_text:
        write_text_atomic(sidecar_path, sidecar_text)
        changed.append(sidecar_name)
    verify_published(manifest, published_root=artifacts_root, timeout=args.timeout)
    print(f"PUBLISH-STAGE artifacts_root={artifacts_root} changed={len(changed)} bundle={want}")

    branch = args.branch or pub.get("branch") or "main"
    remote = args.remote or pub.get("git_remote") or "origin"
    if not args.push:
        print("not pushed; main-session publish commands:")
        print(f"  git -C {artifacts_root} add -- {ab['path']} {sidecar_name}")
        print(f"  git -C {artifacts_root} commit -m {json.dumps(args.message or ('publish pi-acp-pkg ' + want[:12]))}")
        print(f"  git -C {artifacts_root} push {remote} HEAD:{branch}")
        print(f"  python3 scripts/sync_pi_acp_dist.py check-published --url {manifest['bundle']['url']}")
        return 0

    r = subprocess.run(
        ["git", "-C", str(artifacts_root), "add", "--", ab["path"], sidecar_name],
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
    )
    if r.returncode != 0:
        sys.stdout.write(r.stdout)
        die(f"git add failed rc={r.returncode}")
    r = subprocess.run(
        ["git", "-C", str(artifacts_root), "diff", "--cached", "--quiet", "--", ab["path"], sidecar_name]
    )
    if r.returncode != 0:
        msg = args.message or f"publish pi-acp-pkg {want[:12]}"
        r = subprocess.run(
            ["git", "-C", str(artifacts_root), "commit", "-m", msg, "--", ab["path"], sidecar_name],
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
        )
        if r.returncode != 0:
            sys.stdout.write(r.stdout)
            die(f"git commit failed rc={r.returncode}")
        print(r.stdout.strip().splitlines()[0] if r.stdout.strip() else "committed")

    push_cmd = ["git", "-C", str(artifacts_root), "push", remote, f"HEAD:{branch}"]
    print("PUSH: " + " ".join(push_cmd))
    r = subprocess.run(push_cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    if r.returncode != 0:
        sys.stdout.write(r.stdout)
        die(f"publish push failed rc={r.returncode}; rerun after credentials: {' '.join(push_cmd)}")
    print(r.stdout.strip())
    verify_remote_bundle(artifacts_root, remote, branch, ab["path"], want)
    if args.verify_url:
        verify_published(
            manifest,
            url=args.url or manifest["bundle"]["url"],
            sidecar_url=args.sidecar_url,
            timeout=args.timeout,
        )
    return 0


def cmd_sync(args) -> int:
    repo_root, manifest_path = resolve_manifest(args)
    manifest = load_manifest(manifest_path)
    check_source(repo_root, manifest)
    if args.require_published or args.published_root or args.published_url:
        verify_published(
            manifest,
            url=args.published_url,
            published_root=Path(args.published_root).resolve() if args.published_root else None,
            sidecar_url=args.published_sidecar_url,
            timeout=args.timeout,
        )
    roots = root_paths(args, manifest)
    preflight_sync(manifest, roots)
    want = manifest["bundle"]["sha256"]

    bundle, tmpdir_obj = materialize_bundle(args, repo_root, manifest_path, manifest)
    try:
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
    for rc in manifest.get("runtime_consumers", []):
        target = roots[rc["root"]] / rc["path"]
        mode = int(str(rc.get("mode", "0755")), 8)
        if not target.is_file() or sha256_file(target) != want:
            write_bytes_atomic(target, data, mode)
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
    p.add_argument("--runtime-root", default=None, help="runtime bundle root (default: /work or $PI_ACP_RUNTIME_ROOT)")
    p.set_defaults(func=cmd_check_consumers)

    p = sub.add_parser("check-runtime", help="verify manifest runtime_consumers match the bundle pin")
    add_common(p)
    p.add_argument("--runtime-root", default=None, help="runtime bundle root (default: /work or $PI_ACP_RUNTIME_ROOT)")
    p.set_defaults(func=cmd_check_runtime)

    p = sub.add_parser("smoke", help="real ACP initialize smoke (package layout + built bundle)")
    add_common(p)
    p.add_argument("--adapter", default=None, help="run initialize against one adapter (no npm build)")
    p.add_argument("--cwd", default=None, help="cwd for --adapter initialize probe")
    p.set_defaults(func=cmd_smoke)

    p = sub.add_parser("check-published", help="verify published bundle+sidecar match the manifest pin")
    add_common(p)
    p.add_argument("--url", default=None, help="published bundle URL/path (default: manifest bundle.url)")
    p.add_argument("--published-root", default=None, help="local published artifacts root (overrides --url)")
    p.add_argument("--sidecar-url", default=None)
    p.add_argument("--timeout", type=float, default=20.0)
    p.set_defaults(func=cmd_check_published)

    p = sub.add_parser("publish", help="stage/push bundle+sidecar to bridge-artifacts and verify")
    add_common(p)
    p.add_argument("--artifacts-root", required=True)
    p.add_argument("--bundle", default=None, help="prebuilt bundle to verify instead of building")
    p.add_argument("--push", action="store_true", help="commit and push the staged bundle")
    p.add_argument("--remote", default=None, help="git remote name/URL (default: manifest publish.git_remote)")
    p.add_argument("--branch", default=None, help="target branch (default: manifest publish.branch)")
    p.add_argument("--message", default=None)
    p.add_argument("--allow-non-git", action="store_true", help="stage into a non-git directory")
    p.add_argument("--verify-url", action="store_true", help="also verify the public URL after push")
    p.add_argument("--url", default=None)
    p.add_argument("--sidecar-url", default=None)
    p.add_argument("--timeout", type=float, default=20.0)
    p.set_defaults(func=cmd_publish)

    p = sub.add_parser("sync", help="build/verify bundle and atomically sync bundle+five pins")
    add_common(p)
    p.add_argument("--bridge-root", default=None)
    p.add_argument("--colab-root", default=None)
    p.add_argument("--artifacts-root", default=None)
    p.add_argument("--runtime-root", default=None, help="runtime bundle root (default: /work or $PI_ACP_RUNTIME_ROOT)")
    p.add_argument("--bundle", default=None, help="prebuilt bundle to verify instead of building")
    p.add_argument("--require-published", action="store_true", help="verify the published bundle before changing pins")
    p.add_argument("--published-url", default=None)
    p.add_argument("--published-root", default=None)
    p.add_argument("--published-sidecar-url", default=None)
    p.add_argument("--timeout", type=float, default=20.0)
    p.set_defaults(func=cmd_sync)

    args = ap.parse_args()
    return args.func(args)


if __name__ == "__main__":
    raise SystemExit(main())
