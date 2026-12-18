#!/usr/bin/env python3
"""Offline fixtures for scripts/sync_pi_acp_dist.py (no network / no real repos)."""
from __future__ import annotations

import hashlib
import json
import subprocess
import sys
import tempfile
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent / "sync_pi_acp_dist.py"
REPO = Path(__file__).resolve().parent.parent
OLD = "0" * 64


def sha(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def run(*args: str) -> subprocess.CompletedProcess:
    return subprocess.run(
        [sys.executable, str(SCRIPT), *args],
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
    )


def write(p: Path, text: str) -> None:
    p.parent.mkdir(parents=True, exist_ok=True)
    p.write_text(text, encoding="utf-8")


def fixture(tmp: Path) -> tuple[Path, Path, dict[str, Path], Path]:
    repo = tmp / "bridge"
    dist_text = "// mcp.json --approve turnLength max_tokens max_tokens max_tokens max_tokens\n"
    dist = repo / "deploy/docker/pi-acp-mcp-patched-dist.js"
    write(dist, dist_text)
    dist_sha = sha(dist.read_bytes())
    write(
        repo / "deploy/docker/Dockerfile",
        f"ARG PI_ACP_PATCHED_DIST_SHA256={dist_sha}\n"
        "COPY deploy/docker/pi-acp-mcp-patched-dist.js /opt/bridge/pi-acp-pkg/dist/index.js\n"
        'RUN echo "${PI_ACP_PATCHED_DIST_SHA256}  /opt/bridge/pi-acp-pkg/dist/index.js" | sha256sum -c -\n',
    )
    bundle = tmp / "prebuilt.cjs"
    bundle.write_bytes(b"#!/usr/bin/env node\n// reproducible fixture bundle\n")
    bundle_sha = sha(bundle.read_bytes())
    manifest = {
        "version": 1,
        "pi_acp_version": "0.0.35",
        "esbuild_version": "0.28.2",
        "dist": {
            "path": "deploy/docker/pi-acp-mcp-patched-dist.js",
            "sha256": dist_sha,
            "markers": ["mcp.json", "--approve", "turnLength", "max_tokens"],
            "min_max_tokens": 4,
        },
        "bundle": {
            "name": "pi-acp-pkg.cjs",
            "sha256": bundle_sha,
            "sidecar": "pi-acp-pkg.cjs.sha256",
            "url": "https://example.invalid/pi-acp-pkg.cjs",
        },
        "docker_runtime": {
            "dockerfile": "deploy/docker/Dockerfile",
            "arg": "PI_ACP_PATCHED_DIST_SHA256",
            "source": "deploy/docker/pi-acp-mcp-patched-dist.js",
            "container_path": "/opt/bridge/pi-acp-pkg/dist/index.js",
        },
        "consumer_pins": [
            {"id": "bridge-agents", "root": "bridge", "path": "internal/artifact/agents.json",
             "kind": "json-artifact", "artifact_name": "pi-acp-pkg"},
            {"id": "colab-artifacts", "root": "colab", "path": "harness/artifacts-colab.json",
             "kind": "json-artifact", "artifact_name": "pi-acp-pkg"},
            {"id": "colab-executor-manifest", "root": "colab",
             "path": "harness/executor/manifests/artifacts/pi-acp-pkg.json",
             "kind": "executor-manifest"},
            {"id": "colab-modelscope", "root": "colab", "path": "harness/modelscope_lease.py",
             "kind": "python-constant", "symbol": "PI_ACP_PKG_SHA256"},
            {"id": "artifacts-sidecar", "root": "artifacts", "path": "pi-acp-pkg.cjs.sha256",
             "kind": "sha256-sidecar"},
        ],
        "artifacts_bundle": {"root": "artifacts", "path": "pi-acp-pkg.cjs"},
    }
    manifest_path = repo / "deploy/pi-acp-dist-sync.json"
    write(manifest_path, json.dumps(manifest, indent=2) + "\n")

    roots = {
        "bridge": tmp / "bridge",
        "colab": tmp / "colab",
        "artifacts": tmp / "artifacts",
    }
    write(roots["bridge"] / "internal/artifact/agents.json",
          json.dumps({"version": 1, "artifacts": [{"name": "pi-acp-pkg", "sha256": OLD}]}))
    write(roots["colab"] / "harness/artifacts-colab.json",
          json.dumps({"version": 1, "artifacts": [{"name": "pi-acp-pkg", "sha256": OLD}]}))
    write(roots["colab"] / "harness/executor/manifests/artifacts/pi-acp-pkg.json",
          json.dumps({"name": "pi-acp-pkg", "sha256": OLD,
                      "health_check": {"path": "/work/pi-acp-pkg.cjs", "sha256": OLD},
                      "artifact": {"name": "pi-acp-pkg", "sha256": OLD}}, indent=2))
    write(roots["colab"] / "harness/modelscope_lease.py",
          f'PI_ACP_PKG_SHA256 = (\n    "{OLD}"\n)\n')
    (roots["artifacts"]).mkdir(parents=True)
    (roots["artifacts"] / "pi-acp-pkg.cjs").write_bytes(b"old bundle")
    write(roots["artifacts"] / "pi-acp-pkg.cjs.sha256", f"{OLD}  pi-acp-pkg.cjs\n")
    return repo, manifest_path, roots, bundle


def main() -> int:
    # 1) real repo source gate
    r = run("check", "--repo-root", str(REPO))
    assert r.returncode == 0, r.stdout
    assert "five_pins=5" in r.stdout and "max_tokens=4" in r.stdout, r.stdout

    with tempfile.TemporaryDirectory() as td:
        tmp = Path(td)
        repo, manifest_path, roots, bundle = fixture(tmp)
        m = json.loads(manifest_path.read_text())
        want = m["bundle"]["sha256"]
        common = [
            "--repo-root", str(repo), "--manifest", str(manifest_path),
            "--bridge-root", str(roots["bridge"]),
            "--colab-root", str(roots["colab"]),
            "--artifacts-root", str(roots["artifacts"]),
        ]
        # 2) sync updates bundle+sidecar+all five pins
        r = run("sync", *common, "--bundle", str(bundle))
        assert r.returncode == 0, r.stdout
        assert f"bundle_sha256={want}" in r.stdout, r.stdout
        assert sha((roots["artifacts"] / "pi-acp-pkg.cjs").read_bytes()) == want
        assert (roots["artifacts"] / "pi-acp-pkg.cjs.sha256").read_text().split()[0] == want
        assert "PI_ACP_PKG_SHA256" in (roots["colab"] / "harness/modelscope_lease.py").read_text()
        assert want in (roots["colab"] / "harness/modelscope_lease.py").read_text()
        ex = json.loads((roots["colab"] / "harness/executor/manifests/artifacts/pi-acp-pkg.json").read_text())
        assert {ex["sha256"], ex["health_check"]["sha256"], ex["artifact"]["sha256"]} == {want}
        # 3) check-consumers passes after sync
        r = run("check-consumers", *common)
        assert r.returncode == 0, r.stdout
        # 4) tampered pin fails closed
        p = roots["bridge"] / "internal/artifact/agents.json"
        doc = json.loads(p.read_text())
        doc["artifacts"][0]["sha256"] = OLD
        p.write_text(json.dumps(doc))
        r = run("check-consumers", *common)
        assert r.returncode != 0 and "bridge-agents" in r.stdout, r.stdout
        # 5) source dist drift fails source check
        dist = repo / "deploy/docker/pi-acp-mcp-patched-dist.js"
        dist.write_text(dist.read_text() + "// drift\n")
        r = run("check", "--repo-root", str(repo), "--manifest", str(manifest_path))
        assert r.returncode != 0 and "dist sha mismatch" in r.stdout, r.stdout

    print("PASS test_pi_acp_dist_sync (5 scenarios)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
