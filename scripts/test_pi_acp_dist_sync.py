#!/usr/bin/env python3
"""Offline fixtures for scripts/sync_pi_acp_dist.py (no network / no real repos)."""
from __future__ import annotations

import hashlib
import http.server
import json
import subprocess
import sys
import tempfile
import threading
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
    bundle.write_bytes(b"#!/usr/bin/env node\n// mcp.json --approve turnLength max_tokens\n")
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
        "publish": {
            "git_remote": "https://example.invalid/bridge-artifacts.git",
            "branch": "main",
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
        original_dist = dist.read_text()
        dist.write_text(original_dist + "// drift\n")
        r = run("check", "--repo-root", str(repo), "--manifest", str(manifest_path))
        assert r.returncode != 0 and "dist sha mismatch" in r.stdout, r.stdout
        dist.write_text(original_dist)

        # 6) smoke runs a real initialize round trip against an explicit adapter
        good = tmp / "fake_adapter.js"
        write(good, """
const readline = require("readline");
const rl = readline.createInterface({ input: process.stdin });
rl.on("line", (line) => {
  const req = JSON.parse(line);
  process.stdout.write(JSON.stringify({
    jsonrpc: "2.0", id: req.id,
    result: { protocolVersion: 1, agentInfo: { name: "pi-acp" } }
  }) + "\\n");
  process.exit(0);
});
""")
        r = run("smoke", "--adapter", str(good), "--cwd", str(tmp))
        assert r.returncode == 0, r.stdout
        assert "INITIALIZE-SMOKE label=explicit-adapter " in r.stdout, r.stdout
        assert 'rc=0 response={"jsonrpc":"2.0","id":1' in r.stdout, r.stdout
        assert "PASS initialize smoke" in r.stdout, r.stdout

        # 7) smoke fails closed when initialize gets no valid response
        bad = tmp / "bad_adapter.js"
        write(bad, "process.stderr.write('boom\\n'); process.exit(7);\n")
        r = run("smoke", "--adapter", str(bad), "--cwd", str(tmp))
        assert r.returncode != 0 and "initialize smoke failed" in r.stdout, r.stdout

        # 8) published stale bundle fails loudly; fresh bundle passes (root + URL form)
        pub = tmp / "published"
        pub.mkdir()
        (pub / "pi-acp-pkg.cjs").write_bytes(b"old bundle")
        write(pub / "pi-acp-pkg.cjs.sha256", f"{OLD}  pi-acp-pkg.cjs\n")
        pub_args = ["--repo-root", str(repo), "--manifest", str(manifest_path)]
        r = run("check-published", *pub_args, "--published-root", str(pub))
        assert r.returncode != 0 and "bundle stale" in r.stdout, r.stdout
        (pub / "pi-acp-pkg.cjs").write_bytes(bundle.read_bytes())
        write(pub / "pi-acp-pkg.cjs.sha256", f"{want}  pi-acp-pkg.cjs\n")
        r = run("check-published", *pub_args, "--published-root", str(pub))
        assert r.returncode == 0 and f"sha256={want}" in r.stdout, r.stdout
        r = run("check-published", *pub_args, "--url", (pub / "pi-acp-pkg.cjs").as_uri())
        assert r.returncode == 0, r.stdout

        # 9) sync --require-published refuses to move pins while published bundle is stale
        p = roots["bridge"] / "internal/artifact/agents.json"
        doc = json.loads(p.read_text())
        doc["artifacts"][0]["sha256"] = OLD
        p.write_text(json.dumps(doc))
        (pub / "pi-acp-pkg.cjs").write_bytes(b"old bundle")
        write(pub / "pi-acp-pkg.cjs.sha256", f"{OLD}  pi-acp-pkg.cjs\n")
        r = run("sync", *common, "--bundle", str(bundle),
                "--require-published", "--published-root", str(pub))
        assert r.returncode != 0 and "bundle stale" in r.stdout, r.stdout
        assert json.loads(p.read_text())["artifacts"][0]["sha256"] == OLD, "pin moved before publish proof"
        (pub / "pi-acp-pkg.cjs").write_bytes(bundle.read_bytes())
        write(pub / "pi-acp-pkg.cjs.sha256", f"{want}  pi-acp-pkg.cjs\n")
        r = run("sync", *common, "--bundle", str(bundle),
                "--require-published", "--published-root", str(pub))
        assert r.returncode == 0, r.stdout
        assert json.loads(p.read_text())["artifacts"][0]["sha256"] == want

        # 10) publish stages/pushes to a local bare remote, verifies remote bytes, repeat is a no-op
        work = tmp / "publish-work"
        work.mkdir()
        subprocess.run(["git", "init", "-q", "-b", "main", str(work)], check=True)
        subprocess.run(["git", "-C", str(work), "config", "user.email", "lane@example.invalid"], check=True)
        subprocess.run(["git", "-C", str(work), "config", "user.name", "lane"], check=True)
        write(work / "README.md", "bridge-artifacts fixture\n")
        subprocess.run(["git", "-C", str(work), "add", "README.md"], check=True)
        subprocess.run(["git", "-C", str(work), "commit", "-q", "-m", "init"], check=True)
        bare = tmp / "publish-remote.git"
        subprocess.run(["git", "init", "-q", "--bare", str(bare)], check=True)
        subprocess.run(["git", "-C", str(work), "remote", "add", "origin", str(bare)], check=True)
        publish_cmd = ["publish", *pub_args, "--artifacts-root", str(work),
                       "--bundle", str(bundle), "--push", "--remote", "origin", "--branch", "main"]
        r = run(*publish_cmd)
        assert r.returncode == 0, r.stdout
        assert "PASS remote published" in r.stdout, r.stdout
        remote_blob = subprocess.run(
            ["git", "--git-dir", str(bare), "show", "main:pi-acp-pkg.cjs"],
            stdout=subprocess.PIPE, check=True).stdout
        assert sha(remote_blob) == want
        r = run(*publish_cmd)
        assert r.returncode == 0 and "changed=0" in r.stdout, r.stdout
        assert "PASS remote published" in r.stdout, r.stdout

        # 11) a 403 remote is classified as credential scope before any staging
        deny_work = tmp / "publish-deny-work"
        deny_work.mkdir()
        subprocess.run(["git", "init", "-q", "-b", "main", str(deny_work)], check=True)
        subprocess.run(["git", "-C", str(deny_work), "config", "user.email", "lane@example.invalid"], check=True)
        subprocess.run(["git", "-C", str(deny_work), "config", "user.name", "lane"], check=True)
        write(deny_work / "README.md", "deny fixture\n")
        subprocess.run(["git", "-C", str(deny_work), "add", "README.md"], check=True)
        subprocess.run(["git", "-C", str(deny_work), "commit", "-q", "-m", "init"], check=True)
        head_before = subprocess.run(
            ["git", "-C", str(deny_work), "rev-parse", "HEAD"],
            stdout=subprocess.PIPE, check=True, text=True).stdout.strip()

        class DenyGit(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_response(403)
                self.end_headers()
                self.wfile.write(b"denied")

            def log_message(self, *args):
                pass

        deny_srv = http.server.HTTPServer(("127.0.0.1", 0), DenyGit)
        deny_thread = threading.Thread(target=deny_srv.serve_forever, daemon=True)
        deny_thread.start()
        try:
            denied_remote = f"http://user:fake-credential@127.0.0.1:{deny_srv.server_port}/bridge-artifacts.git"
            r = run("publish", *pub_args, "--artifacts-root", str(deny_work),
                    "--bundle", str(bundle), "--push", "--remote", denied_remote,
                    "--branch", "main")
        finally:
            deny_srv.shutdown()
            deny_srv.server_close()
            deny_thread.join(timeout=5)
        assert r.returncode != 0, r.stdout
        assert "credential-scope" in r.stdout, r.stdout
        assert "fake-credential" not in r.stdout, f"credential leaked: {r.stdout}"
        head_after = subprocess.run(
            ["git", "-C", str(deny_work), "rev-parse", "HEAD"],
            stdout=subprocess.PIPE, check=True, text=True).stdout.strip()
        status_after = subprocess.run(
            ["git", "-C", str(deny_work), "status", "--porcelain"],
            stdout=subprocess.PIPE, check=True, text=True).stdout
        assert head_after == head_before, f"denied publish committed: {head_before} -> {head_after}"
        assert status_after == "", f"denied publish left changes: {status_after}"
        assert not (deny_work / "pi-acp-pkg.cjs").exists(), "denied publish staged bundle"

    print("PASS test_pi_acp_dist_sync (11 scenarios)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
