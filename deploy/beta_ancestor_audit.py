#!/usr/bin/python3
"""Read-only beta ancestor audit with JSON tri-state output.

States:
  ancestor      - beta tip is reachable from main (main ahead / equal).
  not_ancestor  - both refs resolve, but beta is not an ancestor of main;
                  beta_only_commits lists commits reachable from beta only.
  missing       - a ref/commit/repository cannot be resolved, or git cannot
                  decide; beta_is_ancestor_of_main is null (UNKNOWN).

The helper only runs read-only git plumbing (rev-parse / merge-base / log /
rev-list). It never fetches, writes refs, checks out files, or inspects blobs.
It intentionally does not use --no-filter/--unshallow/batch blob comparisons.

Usage:
  python3 deploy/beta_ancestor_audit.py --repo . \
      --main origin/main --beta origin/beta
"""
import argparse
import json
import subprocess
import sys

STATE_ANCESTOR = "ancestor"
STATE_NOT_ANCESTOR = "not_ancestor"
STATE_MISSING = "missing"


def _run_git(repo, *args, timeout=20):
    """Run a read-only git command, returning (rc, stdout, stderr)."""
    try:
        r = subprocess.run(
            ["git", "-C", repo] + list(args),
            capture_output=True, text=True, timeout=timeout,
        )
        return r.returncode, r.stdout, r.stderr
    except (OSError, subprocess.SubprocessError) as exc:
        return 127, "", str(exc)


def _resolve_commit(repo, ref):
    if not ref:
        return None
    rc, out, _ = _run_git(repo, "rev-parse", "--verify", "--quiet",
                          "%s^{commit}" % ref)
    if rc != 0:
        return None
    sha = out.strip()
    return sha or None


def _commit_list(repo, rev_range):
    """Return [{commit, subject}] for commits in rev_range (oldest first)."""
    rc, out, _ = _run_git(repo, "log", "--reverse", "--format=%H%x09%s",
                          rev_range)
    if rc != 0:
        return []
    commits = []
    for line in out.splitlines():
        if not line:
            continue
        sha, _, subject = line.partition("\t")
        commits.append({"commit": sha, "subject": subject})
    return commits


def audit(repo=".", main_ref="origin/main", beta_ref="origin/beta"):
    """Audit beta ancestry against main using local git objects only."""
    main_sha = _resolve_commit(repo, main_ref)
    beta_sha = _resolve_commit(repo, beta_ref)

    result = {
        "schema": 1,
        "repo": repo,
        "state": STATE_MISSING,
        "beta_is_ancestor_of_main": None,
        "merge_base": None,
        "main": {"ref": main_ref, "commit": main_sha, "exists": main_sha is not None},
        "beta": {"ref": beta_ref, "commit": beta_sha, "exists": beta_sha is not None},
        "beta_only_commits": [],
        "beta_only_count": 0,
        "main_only_count": None,
        "reason": None,
    }

    if main_sha is None or beta_sha is None:
        missing = []
        if main_sha is None:
            missing.append("main:%s" % main_ref)
        if beta_sha is None:
            missing.append("beta:%s" % beta_ref)
        result["reason"] = "unresolved ref/commit: " + ", ".join(missing)
        return result

    anc_rc, _, anc_err = _run_git(
        repo, "merge-base", "--is-ancestor", beta_sha, main_sha)
    if anc_rc not in (0, 1):
        result["reason"] = "merge-base failed: %s" % anc_err.strip()
        return result

    is_ancestor = (anc_rc == 0)
    result["state"] = STATE_ANCESTOR if is_ancestor else STATE_NOT_ANCESTOR
    result["beta_is_ancestor_of_main"] = is_ancestor

    mb_rc, mb_out, _ = _run_git(repo, "merge-base", main_sha, beta_sha)
    if mb_rc == 0 and mb_out.strip():
        result["merge_base"] = mb_out.strip().splitlines()[0]
    elif is_ancestor:
        result["merge_base"] = beta_sha

    result["beta_only_commits"] = _commit_list(
        repo, "%s..%s" % (main_sha, beta_sha))
    result["beta_only_count"] = len(result["beta_only_commits"])

    count_rc, count_out, _ = _run_git(
        repo, "rev-list", "--count", "%s..%s" % (beta_sha, main_sha))
    if count_rc == 0 and count_out.strip().isdigit():
        result["main_only_count"] = int(count_out.strip())
    return result


def main(argv=None):
    parser = argparse.ArgumentParser(
        description="Read-only beta ancestor audit (JSON tri-state).")
    parser.add_argument("--repo", default=".",
                        help="git repository/worktree path (default: .)")
    parser.add_argument("--main", default="origin/main",
                        help="main ref/commit (default: origin/main)")
    parser.add_argument("--beta", default="origin/beta",
                        help="beta ref/commit (default: origin/beta)")
    args = parser.parse_args(argv)
    print(json.dumps(audit(args.repo, args.main, args.beta),
                     ensure_ascii=False, indent=2, sort_keys=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())
