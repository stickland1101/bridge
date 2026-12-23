#!/usr/bin/env python3
"""Single-repo direct-fetch canary acceptance (fail-first).

Caliber is the existing spec, not a new one:
  docs/cred-direct-fetch-canary-20261222.md
  * flag BRIDGE_CRED_DIRECT_FETCH on, GitHub fetch expands to github.com
  * broker direct-fetch route mounted for one repo, installation token
    narrowed to {contents:read, metadata:read}, cached, revocable
  * eth0 rx traffic evaluated by scripts/cred-direct-traffic-evidence.py
  * nft rate limit removed
  * flag off is the rollback path: broker insteadOf restored, direct-only
    git keys removed

Checks are read-only against production (two unauthenticated POSTs, no
token is minted). A disposable loopback broker smoke proves the mint chain.
Credential values are never read, printed or written by this script.

Exit codes: 0 PASS, 1 FAIL, 2 UNKNOWN (never PASS when evidence is absent).
On the current production shape (flag off) this script is expected to FAIL:
fetch still resolves to the broker and the direct-fetch route is absent.
"""
import argparse
import json
import os
import re
import subprocess
import sys
import tempfile
import urllib.error
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
DEFAULT_BROKER = "https://code.stickland.top/v1/cred"
FLAG = "BRIDGE_CRED_DIRECT_FETCH"
GITHUB = "https://github.com/stickland1101/bridge.git"
DIRECT_FETCH = "/v1/capability/direct-fetch"
DIRECT_MINT = "/v1/git/mint"
TRAFFIC = ROOT / "scripts" / "cred-direct-traffic-evidence.py"
SMOKE = ROOT / "scripts" / "smoke-cred-direct-fetch.sh"

results = []


def record(name, status, detail):
    results.append({"check": name, "status": status, "detail": detail})
    print("CHECK %-34s %-7s %s" % (name, status, detail))


def run(cmd, env=None, timeout=300):
    return subprocess.run(cmd, cwd=ROOT, env=env, text=True, timeout=timeout,
                          stdout=subprocess.PIPE, stderr=subprocess.STDOUT)


def git_values(path, key):
    p = run(["git", "config", "--file", str(path), "--get-all", key], timeout=30)
    return p.stdout.split() if p.returncode == 0 else []


def git_url(path, url):
    env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "HOME": str(path.parent),
           "GIT_CONFIG_GLOBAL": str(path), "GIT_CONFIG_NOSYSTEM": "1",
           "GIT_CONFIG_COUNT": "0", "GIT_CONFIG_PARAMETERS": ""}
    p = run(["git", "ls-remote", "--get-url", url], env=env, timeout=30)
    return p.stdout.strip() if p.returncode == 0 else ""


def install(bridge, tmp, broker, flag):
    path = tmp / ("gitconfig-" + (flag or "unset"))
    env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "HOME": str(tmp / "home"),
           "GIT_CONFIG_GLOBAL": str(path), "GIT_CONFIG_NOSYSTEM": "1",
           "GIT_CONFIG_COUNT": "0", "GIT_CONFIG_PARAMETERS": "",
           "BRIDGE_CRED_URL": broker}
    if flag is not None:
        env[FLAG] = flag
    p = run([str(bridge), "cred", "install", "-dir", str(tmp / "bin"),
             "-bridge", str(bridge), "-force"], env=env, timeout=120)
    return path, p


def probe(url):
    """POST without credentials. Returns HTTP status or None on transport error."""
    req = urllib.request.Request(url, data=b'{"repo":"stickland1101/bridge"}',
                                 method="POST", headers={"Content-Type": "application/json"})
    opener = urllib.request.build_opener(urllib.request.HTTPHandler)
    try:
        with opener.open(req, timeout=6) as resp:
            return resp.status
    except urllib.error.HTTPError as exc:
        return exc.code
    except (urllib.error.URLError, OSError):
        return None


def main(argv):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--broker-url", default=os.environ.get("BRIDGE_CRED_URL") or DEFAULT_BROKER)
    ap.add_argument("--traffic-log", help="eth0 timestamp/rx/tx sample log")
    ap.add_argument("--nft-ruleset", help="saved nft ruleset text (absent = UNKNOWN)")
    ap.add_argument("--skip-broker-smoke", action="store_true")
    ap.add_argument("--json", action="store_true")
    args = ap.parse_args(argv)

    broker = args.broker_url.rstrip("/")
    tmp = Path(tempfile.mkdtemp(prefix="cred-accept-0948-"))
    try:
        bridge, acp = tmp / "bridge", tmp / "acp-remote"
        b = run(["go", "build", "-o", str(bridge), "./cmd/bridge"])
        a = run(["go", "build", "-o", str(acp), "./cmd/acp-remote"])
        if b.returncode or a.returncode:
            record("setup.build", "FAIL", "bridge_rc=%d acp_remote_rc=%d" % (b.returncode, a.returncode))
            return finish(args)

        # 1. acp-remote is the delivery vehicle: the flag must be in its
        # default env whitelist or the lane env file never carries it.
        h = run([str(acp), "-h"], timeout=60)
        record("env.acp_remote_whitelist", "PASS" if FLAG in h.stdout else "FAIL",
               "flag %s default -env whitelist" % ("present in" if FLAG in h.stdout else "MISSING from"))

        # 2. credgate must read the sourced lane env, not only the serving
        # process env; the test uses real git config and covers rollback.
        t = run(["go", "test", "./internal/credgate", "-run",
                 "^TestSpawnEnvFileDirectFlagDrivesRewriteAndRollback$", "-count=1"], timeout=300)
        record("env.credgate_sourced_flag", "PASS" if t.returncode == 0 else "FAIL",
               "real-git direct+rollback test rc=%d" % t.returncode)

        # 3. Real CLI: flag off installs the legacy broker rewrite.
        off_cfg, off = install(bridge, tmp, broker, None)
        prefix = broker + "/v1/git/git/github/"
        legacy = git_values(off_cfg, "url." + prefix + ".insteadOf")
        direct_helper = git_values(off_cfg, "credential.https://github.com.helper")
        record("env.install_off_legacy",
               "PASS" if off.returncode == 0 and len(legacy) == 2 and not direct_helper else "FAIL",
               "install_rc=%d legacy_insteadOf=%d direct_helper=%d" % (off.returncode, len(legacy), len(direct_helper)))

        # 4. Real CLI: flag on installs the direct fetch contract.
        on_cfg, on = install(bridge, tmp, broker, "1")
        push = git_values(on_cfg, "url." + prefix + ".pushInsteadOf")
        helper = git_values(on_cfg, "credential.https://github.com.helper")
        use_http_path = git_values(on_cfg, "credential.https://github.com.useHttpPath")
        on_ok = (on.returncode == 0 and not git_values(on_cfg, "url." + prefix + ".insteadOf")
                 and len(push) == 2 and helper == ["!cred-git-helper", "--direct"]
                 and use_http_path == ["true"])
        record("env.install_on_direct", "PASS" if on_ok else "FAIL",
               "install_rc=%d pushInsteadOf=%d host_helper=%s useHttpPath=%s" % (
                   on.returncode, len(push), helper, use_http_path))

        # 5. Escape hatch measured before deployment: flag off again must
        # remove every direct-only key and restore the broker rewrite.
        back_cfg, back = install(bridge, tmp, broker, "0")
        back_ok = (back.returncode == 0 and len(git_values(back_cfg, "url." + prefix + ".insteadOf")) == 2
                   and not git_values(back_cfg, "url." + prefix + ".pushInsteadOf")
                   and not git_values(back_cfg, "credential.https://github.com.helper")
                   and not git_values(back_cfg, "credential.https://github.com.useHttpPath"))
        record("escape.off_restores", "PASS" if back_ok else "FAIL",
               "install_rc=%d legacy_insteadOf=%d direct_keys_removed=%s" % (
                   back.returncode, len(git_values(back_cfg, "url." + prefix + ".insteadOf")), back_ok))

        # 6. The fetch URL is the canary's traffic switch. With the flag off
        # it still expands to the broker, so direct fetch is unreachable.
        resolved = git_url(off_cfg, GITHUB)
        record("prod.fetch_url_direct", "PASS" if resolved.startswith("https://github.com/") else "FAIL",
               "flag-off fetch resolves to %s" % ("github.com" if resolved.startswith("https://github.com/") else "broker"))

        # 7. Production data-plane routes. 404 = flag off (fail-first);
        # 401/403 = mounted and asking for a capability.
        for name, path in (("prod.direct_fetch_route", DIRECT_FETCH), ("prod.mint_route", DIRECT_MINT)):
            code = probe(broker + path)
            if code in (401, 403):
                status, detail = "PASS", "route mounted http=%d" % code
            elif code == 404:
                status, detail = "FAIL", "route absent http=404 (flag off)"
            else:
                status, detail = "UNKNOWN", "http=%s" % (code if code is not None else "transport-error")
            record(name, status, detail)

        # 8. Disposable single-repo mint chain: narrow permissions, cache,
        # cross-repo denial, upstream revoke.
        if args.skip_broker_smoke:
            record("mint.single_repo_smoke", "UNKNOWN", "skipped by request")
        else:
            s = run(["bash", str(SMOKE)], timeout=300)
            record("mint.single_repo_smoke", "PASS" if s.returncode == 0 and "SMOKE_RC=0" in s.stdout else "FAIL",
                   "disposable broker smoke rc=%d" % s.returncode)

        # 9. Traffic caliber: reuse the existing evaluator; absent evidence is
        # UNKNOWN, never 0 and never PASS.
        if not args.traffic_log:
            record("prod.traffic_rx_90", "UNKNOWN", "no eth0 sample log supplied")
        else:
            e = run([sys.executable, str(TRAFFIC), "--json", "--baseline", "rate-limited", args.traffic_log], timeout=60)
            status = {0: "PASS", 1: "FAIL"}.get(e.returncode, "UNKNOWN")
            detail = "evaluator rc=%d" % e.returncode
            try:
                out = json.loads(e.stdout)
                detail += " samples=%s pass_samples=%s median_rx=%s" % (
                    out.get("samples"), out.get("pass_samples"), out.get("median_rx_mib_per_min"))
            except ValueError:
                pass
            record("prod.traffic_rx_90", status, detail)

        # 10. nft rate limit must be gone. No ruleset text = UNKNOWN.
        if args.nft_ruleset:
            text = Path(args.nft_ruleset).read_text(errors="replace")
            limited = bool(re.search(r"\blimit rate\b", text))
            record("prod.nft_rate_limit", "FAIL" if limited else "PASS",
                   "limit rate present" if limited else "no limit rate rule")
        else:
            record("prod.nft_rate_limit", "UNKNOWN", "no nft ruleset supplied/queryable")

        return finish(args)
    finally:
        import shutil
        shutil.rmtree(tmp, ignore_errors=True)


def finish(args):
    failed = [r for r in results if r["status"] == "FAIL"]
    unknown = [r for r in results if r["status"] == "UNKNOWN"]
    verdict = "FAIL" if failed else ("UNKNOWN" if unknown else "PASS")
    code = {"PASS": 0, "FAIL": 1, "UNKNOWN": 2}[verdict]
    if args.json:
        print(json.dumps({"verdict": verdict, "checks": results}, sort_keys=True))
    print("VERDICT=%s checks=%d fail=%d unknown=%d rc=%d" % (
        verdict, len(results), len(failed), len(unknown), code))
    return code


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
