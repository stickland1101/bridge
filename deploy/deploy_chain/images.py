"""Immutable candidate-image smoke.

CNB builds ``ghcr.io/stickland1101/bridge-{control,relay,executor}:sha-<7>``
from main.  This module only checks/pulls those tags; it never builds.
"""

from __future__ import annotations

import json
import os
import secrets
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path

from .common import (
    ChainError,
    Checks,
    default_state_dir,
    emit,
    new_run_dir,
    run_cmd,
    short_sha,
    tail,
    which,
)

ACCEPT_MANIFEST = ", ".join(
    [
        "application/vnd.oci.image.index.v1+json",
        "application/vnd.docker.distribution.manifest.list.v2+json",
        "application/vnd.oci.image.manifest.v1+json",
        "application/vnd.docker.distribution.manifest.v2+json",
    ]
)

DEFAULT_IMAGES = "bridge-relay,bridge-executor,bridge-control"


def token_url(registry: str, repo: str) -> str:
    query = urllib.parse.urlencode({"service": registry, "scope": f"repository:{repo}:pull"})
    return f"https://{registry}/token?{query}"


def fetch_manifest(
    api_base: str,
    token_endpoint: str,
    repo: str,
    tag: str,
    *,
    timeout: float = 30,
) -> dict:
    """Fetch one manifest.  Returns status/digest/body; never raises on 404."""
    try:
        with urllib.request.urlopen(token_endpoint, timeout=timeout) as resp:  # noqa: S310
            token_payload = json.loads(resp.read().decode("utf-8", "replace"))
    except (urllib.error.URLError, OSError, json.JSONDecodeError) as exc:
        return {"status": None, "digest": None, "error": f"token: {exc}", "body": ""}
    token = token_payload.get("token") or token_payload.get("access_token")
    if not token:
        return {"status": None, "digest": None, "error": "token response has no token", "body": ""}
    req = urllib.request.Request(
        f"{api_base.rstrip('/')}/v2/{repo}/manifests/{tag}",
        headers={"Authorization": f"Bearer {token}", "Accept": ACCEPT_MANIFEST},
    )
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:  # noqa: S310
            body = resp.read()
            return {
                "status": resp.status,
                "digest": resp.headers.get("Docker-Content-Digest"),
                "media_type": resp.headers.get("Content-Type"),
                "body": body.decode("utf-8", "replace")[:200],
            }
    except urllib.error.HTTPError as exc:
        return {
            "status": exc.code,
            "digest": None,
            "error": exc.read()[:400].decode("utf-8", "replace"),
            "body": "",
        }
    except (urllib.error.URLError, OSError) as exc:
        return {"status": None, "digest": None, "error": str(exc), "body": ""}


def _docker_image_inspect(docker: str, ref: str) -> dict:
    proc = run_cmd([docker, "image", "inspect", ref], check=False)
    if proc.returncode != 0:
        raise ChainError(f"docker image inspect failed for {ref}: {tail(proc.stderr, 500)}")
    data = json.loads(proc.stdout)
    if not data:
        raise ChainError(f"docker image inspect returned nothing for {ref}")
    return data[0]


def _docker_run(docker: str, ref: str, extra: list[str], *, timeout: float = 120):
    name = f"bridge-deploy-smoke-{os.getpid()}-{secrets.token_hex(3)}"
    argv = [docker, "run", "--rm", "--name", name, "--network", "none", *extra, ref]
    try:
        return run_cmd(argv, check=False, timeout=timeout)
    finally:
        run_cmd([docker, "rm", "-f", name], check=False)


def image_smoke_checks(
    *,
    candidate: str,
    registry: str = "ghcr.io",
    owner: str = "stickland1101",
    images: str = DEFAULT_IMAGES,
    latest_must_match: bool = True,
    docker_smoke: bool = False,
    require_version: bool = True,
    timeout: float = 30,
) -> tuple[Checks, dict]:
    checks = Checks()
    sha = (candidate or "").strip().lower()
    checks.add(
        "candidate-sha-shape",
        bool(sha) and all(ch in "0123456789abcdef" for ch in sha) and 7 <= len(sha) <= 40,
        sha or "empty",
    )
    short = short_sha(sha)
    extra = {"candidate": sha, "short": short, "registry": registry, "owner": owner, "images": {}}
    if not short:
        return checks, extra

    image_list = [x.strip() for x in images.split(",") if x.strip()]
    checks.add("image-list", bool(image_list), ",".join(image_list))
    docker = which("docker") if docker_smoke else None
    if docker_smoke:
        checks.add("docker-available", bool(docker), docker or "docker not in PATH")
        if not docker:
            return checks, extra

    for image in image_list:
        repo = f"{owner}/{image}"
        ref = f"{registry}/{repo}:sha-{short}"
        cand = fetch_manifest(
            f"https://{registry}", token_url(registry, repo), repo, f"sha-{short}", timeout=timeout
        )
        info = {"candidate_ref": ref, "candidate": cand}
        checks.add(
            f"{image}:candidate-exists",
            cand.get("status") == 200,
            f"{ref} -> {cand.get('status')}" + (f" ({cand.get('error')})" if cand.get("error") else ""),
        )
        if latest_must_match:
            latest = fetch_manifest(
                f"https://{registry}", token_url(registry, repo), repo, "latest", timeout=timeout
            )
            info["latest"] = latest
            same = (
                cand.get("status") == 200
                and latest.get("status") == 200
                and cand.get("digest") is not None
                and cand.get("digest") == latest.get("digest")
            )
            checks.add(
                f"{image}:latest-matches",
                same,
                f"candidate={cand.get('digest')} latest={latest.get('digest')}",
            )

        if docker_smoke and docker:
            run_cmd([docker, "pull", ref], timeout=timeout * 20)
            inspected = _docker_image_inspect(docker, ref)
            config = inspected.get("Config") or {}
            labels = config.get("Labels") or {}
            user = (config.get("User") or "").strip()
            info["user"] = user
            info["version_label"] = labels.get("org.opencontainers.image.version")
            if image == "bridge-relay":
                checks.add(
                    f"{image}:user-1000",
                    user in ("1000:1000", "1000"),
                    f"Config.User={user!r}",
                )
            if require_version:
                checks.add(
                    f"{image}:version-label",
                    str(info["version_label"] or "") == short,
                    f"label={info['version_label']!r} expected={short!r}",
                )
            proc = _docker_run(
                docker,
                ref,
                ["--entrypoint", "/usr/local/bin/bridge"],
                timeout=120,
            )
            output = (proc.stdout or "") + (proc.stderr or "")
            checks.add(
                f"{image}:version-runs",
                proc.returncode == 0 and short in output,
                f"exit {proc.returncode}; {tail(output, 300)}",
            )

        if docker_smoke and docker and image == "bridge-control":
            # 5630: broker entrypoint permission mismatch refuses startup.  The
            # candidate image must be able to exec the entrypoint as uid 1000.
            proc = _docker_run(
                docker,
                ref,
                ["--user", "1000:1000", "--entrypoint", "/usr/local/bin/cred-broker", "--help"],
                timeout=60,
            )
            output = (proc.stdout or "") + (proc.stderr or "")
            checks.add(
                "bridge-control:broker-entry-runs",
                proc.returncode == 0,
                f"exit {proc.returncode}; {tail(output, 300)}",
            )
            proc = _docker_run(
                docker,
                ref,
                ["--user", "1000:1000", "--entrypoint", "/usr/local/bin/cred-lease", "--help"],
                timeout=60,
            )
            output = (proc.stdout or "") + (proc.stderr or "")
            checks.add(
                "bridge-control:lease-entry-runs",
                proc.returncode == 0,
                f"exit {proc.returncode}; {tail(output, 300)}",
            )
        extra["images"][image] = info
    return checks, extra


def run_image_smoke(args) -> int:
    state = default_state_dir(getattr(args, "state_dir", None))
    report = Path(args.report).expanduser() if getattr(args, "report", None) else None
    if report is None and not getattr(args, "no_state", False):
        report = new_run_dir(state, "image-smoke") / "smoke.json"
    checks, extra = image_smoke_checks(
        candidate=args.candidate,
        registry=args.registry,
        owner=args.owner,
        images=args.images,
        latest_must_match=not args.no_latest_check,
        docker_smoke=args.docker,
        require_version=not args.allow_version_mismatch,
        timeout=args.timeout,
    )
    return emit(
        "image-smoke",
        checks,
        extra=extra,
        json_out=args.json,
        report=report,
        summary=f"[deploy-chain] immutable candidate tag: sha-{short_sha(args.candidate)}",
    )
