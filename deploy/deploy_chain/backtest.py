"""Post-deploy backtest checklist.

The checklist is intentionally about *evidence*, not vibes:

- a fresh credential lease is capability-only and unexpired;
- Gate0 passes at the lane landing point (/work exists, not the control host);
- the four (or more) /work repos have real .git directories;
- a multi-repo clone through cred-git-helper works;
- live sessions return to the expected number (13);
- dash's session registry and three-source reconciliation agree.
"""

from __future__ import annotations

import os
import re
import shutil
import socket
import tempfile
import time
import urllib.error
from datetime import datetime, timezone
from pathlib import Path

from .common import (
    ChainError,
    Checks,
    default_state_dir,
    emit,
    http_json,
    read_json,
    run_cmd,
    tail,
    which,
    write_json,
)

TOKEN_RE = re.compile(r"(gh[pousr]_[A-Za-z0-9]{20,}|cbt_[A-Za-z0-9._-]{20,}|github_pat_[A-Za-z0-9_]{20,})")


def redact(text: str) -> str:
    return TOKEN_RE.sub("<redacted>", text or "")


def parse_expiry(value: str) -> datetime | None:
    value = (value or "").strip()
    if not value:
        return None
    try:
        if value.isdigit():
            return datetime.fromtimestamp(int(value), tz=timezone.utc)
        return datetime.fromisoformat(value.replace("Z", "+00:00"))
    except (ValueError, OSError):
        return None


def lease_checks(
    *,
    bridge_bin: str = "bridge",
    expect_lease: str | None = None,
    require_broker: bool = True,
) -> tuple[Checks, dict]:
    checks = Checks()
    extra: dict = {}
    bridge = which(bridge_bin) or (bridge_bin if Path(bridge_bin).is_file() else None)
    checks.add("lease:bridge-binary", bool(bridge), bridge or f"{bridge_bin} not found")
    if not bridge:
        return checks, extra
    proc = run_cmd(
        [bridge, "cred", "doctor", "-json", "-capability-only"]
        + ([] if require_broker else ["-no-broker"]),
        check=False,
        timeout=60,
    )
    output = (proc.stdout or "").strip()
    if proc.returncode != 0 and not output:
        checks.add(
            "lease:doctor",
            False,
            f"exit {proc.returncode}; {redact(tail((proc.stderr or ''), 600))}",
        )
        return checks, extra
    try:
        import json

        report = json.loads(output)
    except ValueError:
        checks.add("lease:doctor-json", False, redact(tail(output or (proc.stderr or ""), 600)))
        return checks, extra
    checks.add("lease:doctor-json", True, "parsed")
    checks.add("lease:ready", report.get("ready") is True, f"ready={report.get('ready')!r}")
    checks.add(
        "lease:no-missing-keys",
        not (report.get("missing_keys") or []),
        f"missing={report.get('missing_keys') or []}",
    )
    bad = [
        c.get("name")
        for c in (report.get("checks") or [])
        if c.get("fatal", True) and not c.get("ok", False)
    ]
    checks.add("lease:all-fatal-checks-ok", not bad, f"failed={bad}")
    lease = os.environ.get("BRIDGE_CRED_LEASE", "")
    lane = os.environ.get("BRIDGE_CRED_LANE", "")
    expires_raw = os.environ.get("BRIDGE_CRED_EXPIRES", "")
    extra.update({"lease": lease, "lane": lane, "expires": expires_raw})
    checks.add("lease:id-present", bool(lease), lease or "BRIDGE_CRED_LEASE empty")
    if expect_lease:
        checks.add(
            "lease:expected",
            lease == expect_lease or lease.startswith(expect_lease),
            f"expected={expect_lease} got={lease}",
        )
    expiry = parse_expiry(expires_raw)
    if expires_raw:
        checks.add(
            "lease:unexpired",
            expiry is not None and expiry > datetime.now(timezone.utc),
            f"expires={expires_raw} parsed={expiry}",
        )
    else:
        checks.add("lease:unexpired", False, "BRIDGE_CRED_EXPIRES missing")
    return checks, extra


def gate0_checks(
    *,
    work_root: Path,
    control_host: str = "hcss-ecs-47d5",
    allow_control_host: bool = False,
    min_free_gb: float = 10.0,
    allow_empty_checkout: bool = False,
    hostname: str | None = None,
) -> Checks:
    checks = Checks()
    host = hostname or socket.gethostname()
    checks.add(
        "gate0:not-control-host",
        allow_control_host or host != control_host,
        f"hostname={host} control_host={control_host}",
    )
    checks.add("gate0:work-root-exists", work_root.is_dir(), str(work_root))
    if work_root.is_dir():
        checks.add("gate0:work-root-writable", os.access(work_root, os.W_OK), f"writable={os.access(work_root, os.W_OK)}")
        usage = shutil.disk_usage(work_root)
        free_gb = usage.free / (1024**3)
        checks.add("gate0:disk-free", free_gb >= min_free_gb, f"{free_gb:.2f} GiB free (min {min_free_gb})")
        checkouts = [p for p in work_root.iterdir() if p.is_dir() and (p / ".git").exists()]
        checks.add(
            "gate0:checkout-with-git",
            allow_empty_checkout or bool(checkouts),
            f"checkouts={[p.name for p in checkouts]}",
        )
        try:
            probe = tempfile.mkdtemp(prefix=".gate0-probe-", dir=work_root)
            os.rmdir(probe)
            writable = True
        except OSError:
            writable = False
        checks.add("gate0:tmp-writable", writable, "mkdtemp under /work")
    return checks


def work_repo_checks(
    *,
    work_root: Path,
    expected: list[str] | None = None,
    min_count: int = 4,
) -> tuple[Checks, list[str]]:
    checks = Checks()
    found: list[str] = []
    if expected:
        for name in expected:
            path = work_root / name
            ok = (path / ".git").exists()
            checks.add(f"work:{name}:git", ok, str(path / ".git"))
            if ok:
                found.append(name)
    else:
        for path in sorted(work_root.iterdir()) if work_root.is_dir() else []:
            if path.is_dir() and (path / ".git").exists():
                found.append(path.name)
        checks.add(
            "work:min-repos",
            len(found) >= min_count,
            f"found {len(found)} ({found}); want >= {min_count}",
        )
    for name in found:
        proc = run_cmd(["git", "-C", str(work_root / name), "rev-parse", "--is-inside-work-tree"], check=False)
        checks.add(
            f"work:{name}:git-valid",
            proc.returncode == 0 and (proc.stdout or "").strip() == "true",
            tail((proc.stdout or "") + (proc.stderr or ""), 200),
        )
    return checks, found


def clone_repos_checks(
    *,
    repos: list[str],
    owner: str = "stickland1101",
    url_base: str = "https://code.stickland.top/v1/cred/v1/git/git/github",
    keep: bool = False,
    timeout: float = 180,
    credential_helper: str = "cred-git-helper",
) -> tuple[Checks, dict]:
    checks = Checks()
    extra: dict = {"repos": repos, "url_base": url_base, "owner": owner}
    if not repos:
        checks.add("clone:repos", True, "no repos requested", fatal=False)
        return checks, extra
    tmp = Path(tempfile.mkdtemp(prefix="deploy-chain-clone-"))
    extra["dir"] = str(tmp)
    extra["kept"] = keep
    try:
        for repo in repos:
            dest = tmp / repo
            url = f"{url_base.rstrip('/')}/{owner}/{repo}.git"
            proc = run_cmd(
                ["git", "-c", f"credential.helper=!{credential_helper}", "clone", "--depth", "1", "--quiet", url, str(dest)],
                check=False,
                timeout=timeout,
                env={"GIT_TERMINAL_PROMPT": "0"},
            )
            out = redact(((proc.stdout or "") + (proc.stderr or "")).strip())
            ok = proc.returncode == 0 and (dest / ".git").exists()
            checks.add(f"clone:{repo}", ok, f"exit {proc.returncode}" + (f"; {tail(out, 500)}" if out else ""))
            if ok:
                head = run_cmd(["git", "-C", str(dest), "rev-parse", "HEAD"], check=False)
                checks.add(f"clone:{repo}:head", head.returncode == 0, (head.stdout or "").strip()[:12])
    finally:
        if not keep:
            shutil.rmtree(tmp, ignore_errors=True)
    return checks, extra


def dash_session_checks(
    state: dict,
    *,
    expect_live: int = 13,
    max_delta: int = 0,
    allow_degraded: bool = False,
) -> Checks:
    checks = Checks()
    overview = state.get("overview") or {}
    sessions = overview.get("sessions")
    checks.add("dash:sessions-present", sessions is not None, f"sessions={sessions!r}")
    if sessions is not None:
        try:
            live = int(sessions)
        except (TypeError, ValueError):
            live = None
        checks.add("dash:live=expected", live == expect_live, f"live={live} expected={expect_live}")
    pools = overview.get("pools") or []
    if pools:
        pool_sum = sum(int(p.get("sessions") or 0) for p in pools)
        checks.add(
            "dash:pool-sum",
            sessions is not None and pool_sum == int(sessions),
            f"sum(pools)={pool_sum} overview={sessions}",
        )
    registry = state.get("session_registry") or {}
    checks.add("dash:registry-known", registry.get("known") is True, f"known={registry.get('known')!r}")
    if registry.get("known") is True:
        reg_live = int(registry.get("live") or 0)
        checks.add(
            "dash:registry-live=expected",
            abs(reg_live - expect_live) <= max_delta,
            f"registry={reg_live} expected={expect_live} max_delta={max_delta}",
        )
    reconcile = overview.get("session_reconcile") or state.get("session_reconcile") or {}
    checks.add("dash:reconcile-present", bool(reconcile), "session_reconcile in /api/state")
    if reconcile:
        checks.add(
            "dash:reconcile-ok",
            reconcile.get("ok") is True,
            f"ok={reconcile.get('ok')!r} mismatch={reconcile.get('mismatch')!r} degraded={reconcile.get('degraded')!r}",
        )
        checks.add(
            "dash:reconcile-no-mismatch",
            not reconcile.get("mismatch"),
            f"mismatch={reconcile.get('mismatch')!r}",
        )
        if not allow_degraded:
            checks.add(
                "dash:reconcile-not-degraded",
                not reconcile.get("degraded"),
                f"degraded={reconcile.get('degraded')!r}",
            )
        for check in reconcile.get("checks") or []:
            key = check.get("key") or "?"
            status = check.get("status")
            checks.add(
                f"dash:check:{key}",
                status == "ok" or (allow_degraded and status == "degraded"),
                f"status={status} delta={check.get('delta')} msg={check.get('message')}",
            )
        reg_codeg = [
            c
            for c in (reconcile.get("checks") or [])
            if "registry" in (c.get("key") or "") and "codeg" in (c.get("key") or "")
        ]
        for check in reg_codeg:
            checks.add(
                f"dash:registry-vs-codeg:{check.get('key')}",
                check.get("status") == "ok" and not check.get("delta"),
                f"status={check.get('status')} delta={check.get('delta')}",
            )
    return checks


def collect_dash_state(url: str, timeout: float = 10) -> dict:
    return http_json(url.rstrip("/") + "/api/state?full=1", timeout=timeout)


def post_backtest_checks(
    *,
    dash_url: str = "http://127.0.0.1:8765",
    dash_state: dict | None = None,
    expect_live: int = 13,
    max_session_delta: int = 0,
    allow_degraded: bool = False,
    work_root: Path = Path("/work"),
    work_repos: list[str] | None = None,
    min_work_repos: int = 4,
    control_host: str = "hcss-ecs-47d5",
    allow_control_host: bool = False,
    min_free_gb: float = 10.0,
    allow_empty_checkout: bool = False,
    clone_repos: list[str] | None = None,
    clone_owner: str = "stickland1101",
    clone_url_base: str = "https://code.stickland.top/v1/cred/v1/git/git/github",
    keep_clone: bool = False,
    bridge_bin: str = "bridge",
    expect_lease: str | None = None,
    require_broker: bool = True,
    skip_lease: bool = False,
    skip_gate0: bool = False,
    skip_work: bool = False,
    skip_clone: bool = False,
    skip_dash: bool = False,
    timeout: float = 180,
) -> tuple[Checks, dict]:
    checks = Checks()
    extra: dict = {}
    if not skip_lease:
        lease, lease_extra = lease_checks(
            bridge_bin=bridge_bin, expect_lease=expect_lease, require_broker=require_broker
        )
        checks.extend(lease)
        extra["lease"] = lease_extra
    else:
        checks.add("lease", True, "skipped", fatal=False)
    if not skip_gate0:
        checks.extend(
            gate0_checks(
                work_root=work_root,
                control_host=control_host,
                allow_control_host=allow_control_host,
                min_free_gb=min_free_gb,
                allow_empty_checkout=allow_empty_checkout,
            )
        )
    else:
        checks.add("gate0", True, "skipped", fatal=False)
    if not skip_work:
        work, found = work_repo_checks(work_root=work_root, expected=work_repos, min_count=min_work_repos)
        checks.extend(work)
        extra["work_repos_found"] = found
    else:
        checks.add("work", True, "skipped", fatal=False)
    if not skip_clone:
        clone, clone_extra = clone_repos_checks(
            repos=clone_repos or [],
            owner=clone_owner,
            url_base=clone_url_base,
            keep=keep_clone,
            timeout=timeout,
        )
        checks.extend(clone)
        extra["clone"] = clone_extra
    else:
        checks.add("clone", True, "skipped", fatal=False)
    if not skip_dash:
        try:
            state = dash_state if dash_state is not None else collect_dash_state(dash_url)
            checks.extend(
                dash_session_checks(
                    state,
                    expect_live=expect_live,
                    max_delta=max_session_delta,
                    allow_degraded=allow_degraded,
                )
            )
        except (urllib.error.URLError, OSError, ValueError) as exc:
            checks.add("dash:fetch", False, f"{dash_url}: {exc}")
    else:
        checks.add("dash", True, "skipped", fatal=False)
    return checks, extra


def run_post_backtest(args) -> int:
    report = Path(args.report).expanduser() if args.report else None
    if report is None and not args.no_state:
        report = default_state_dir(args.state_dir) / f"backtest-{int(time.time())}.json"
    dash_state = None
    if args.dash_state_file:
        path = Path(args.dash_state_file).expanduser()
        try:
            dash_state = read_json(path)
        except (OSError, ValueError) as exc:
            raise ChainError(f"cannot read dash state fixture {path}: {exc}") from exc
    checks, extra = post_backtest_checks(
        dash_url=args.dash_url,
        dash_state=dash_state,
        expect_live=args.expect_live,
        max_session_delta=args.max_session_delta,
        allow_degraded=args.allow_degraded,
        work_root=Path(args.work_root),
        work_repos=[x.strip() for x in args.work_repos.split(",") if x.strip()] if args.work_repos else None,
        min_work_repos=args.min_work_repos,
        control_host=args.control_host,
        allow_control_host=args.allow_control_host,
        min_free_gb=args.min_free_gb,
        allow_empty_checkout=args.allow_empty_checkout,
        clone_repos=[x.strip() for x in args.clone_repos.split(",") if x.strip()] if args.clone_repos else None,
        clone_owner=args.clone_owner,
        clone_url_base=args.clone_url_base,
        keep_clone=args.keep_clone,
        bridge_bin=args.bridge_bin,
        expect_lease=args.expect_lease,
        require_broker=not args.no_broker,
        skip_lease=args.skip_lease,
        skip_gate0=args.skip_gate0,
        skip_work=args.skip_work,
        skip_clone=args.skip_clone,
        skip_dash=args.skip_dash,
        timeout=args.timeout,
    )
    if report is not None:
        from .common import payload

        write_json(report, payload("post-backtest", checks, extra))
    return emit("post-backtest", checks, extra=extra, json_out=args.json)
