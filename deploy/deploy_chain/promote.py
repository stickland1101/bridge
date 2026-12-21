"""beta -> main promotion gate.

GitHub is the source of truth.  The gate refuses to promote unless beta is a
fast-forward of main (the current long-lived shape: main has zero unique
commits), the checkout is clean, and the configured verification commands pass.
"""

from __future__ import annotations

import shlex
from pathlib import Path

from .common import (
    ChainError,
    Checks,
    default_state_dir,
    git,
    new_run_dir,
    run_cmd,
    short_sha,
    tail,
    utcnow,
    write_json,
)


def promote_gate_checks(
    *,
    repo: Path,
    main_ref: str = "origin/main",
    beta_ref: str = "origin/beta",
    expect_beta: str | None = None,
    max_ahead: int = 500,
    allow_main_ahead: bool = False,
    require_clean: bool = True,
    test_cmds: list[str] | None = None,
    test_timeout: float = 3600,
    max_subjects: int = 50,
) -> tuple[Checks, dict]:
    checks = Checks()
    repo = repo.resolve()
    manifest: dict = {
        "repo": str(repo),
        "main_ref": main_ref,
        "beta_ref": beta_ref,
        "generated_at": None,
    }
    if not (repo / ".git").exists():
        checks.add("repo-is-git", False, f"{repo} has no .git")
        return checks, manifest
    checks.add("repo-is-git", True, str(repo))

    def rev(ref: str) -> str:
        return git(repo, "rev-parse", "--verify", "--quiet", f"{ref}^{{commit}}", check=False)

    main_sha = rev(main_ref)
    beta_sha = rev(beta_ref)
    checks.add("main-ref-resolves", bool(main_sha), f"{main_ref}={main_sha or '-'}")
    checks.add("beta-ref-resolves", bool(beta_sha), f"{beta_ref}={beta_sha or '-'}")
    manifest.update({"main": main_sha or None, "beta": beta_sha or None})
    if not main_sha or not beta_sha:
        return checks, manifest

    # A stale remote-tracking ref is how a promotion gate can lie: main may
    # have moved after the last fetch.  Compare the refs we are about to use
    # with ls-remote, and refuse to continue until the operator fetches.
    if main_ref.startswith("origin/") or beta_ref.startswith("origin/"):
        remote_out = git(
            repo,
            "ls-remote",
            "origin",
            "refs/heads/main",
            "refs/heads/beta",
            check=False,
        )
        remote: dict[str, str] = {}
        for line in remote_out.splitlines():
            if "\t" not in line:
                continue
            sha, ref = line.split("\t", 1)
            if ref.startswith("refs/heads/"):
                remote[ref[len("refs/heads/") :]] = sha
        for name, ref, sha in (("main", main_ref, main_sha), ("beta", beta_ref, beta_sha)):
            if not ref.startswith("origin/"):
                continue
            branch = ref[len("origin/") :]
            actual = remote.get(branch)
            checks.add(
                f"{name}-ref-fresh",
                bool(actual) and actual == sha,
                f"local {ref}={sha} remote={actual or '?'}; run git fetch origin",
            )

    if expect_beta:
        checks.add(
            "expected-beta",
            beta_sha == expect_beta or beta_sha.startswith(expect_beta),
            f"expected {expect_beta}, got {beta_sha}",
        )

    counts = git(repo, "rev-list", "--left-right", "--count", f"{main_sha}...{beta_sha}")
    try:
        main_only, beta_only = (int(x) for x in counts.split())
    except ValueError as exc:
        raise ChainError(f"cannot parse rev-list counts: {counts!r}") from exc
    manifest.update({"main_only_commits": main_only, "beta_only_commits": beta_only})

    checks.add("beta-has-new-commits", beta_only > 0, f"beta ahead by {beta_only}")
    checks.add(
        "ahead-within-limit",
        beta_only <= max_ahead,
        f"beta ahead by {beta_only} (limit {max_ahead})",
    )
    if allow_main_ahead:
        checks.add("main-not-ahead", True, f"main has {main_only} unique commit(s) (allowed)", fatal=False)
    else:
        checks.add(
            "main-not-ahead",
            main_only == 0,
            f"main has {main_only} unique commit(s); fast-forward promotion impossible",
        )
    ff_only = main_only == 0
    checks.add("fast-forward-possible", ff_only, "beta is a descendant of main" if ff_only else "merge required")

    if require_clean:
        dirty = git(repo, "status", "--porcelain", check=False)
        checks.add("checkout-clean", not dirty, tail(dirty.replace("\n", "; "), 300) or "clean")

    diff_check = run_cmd(
        ["git", "-C", str(repo), "diff", "--check", f"{main_sha}..{beta_sha}"],
        check=False,
    )
    diff_detail = ((diff_check.stdout or "") + (diff_check.stderr or "")).strip()
    conflict_markers = [
        line for line in diff_detail.splitlines() if "leftover conflict marker" in line
    ]
    checks.add(
        "diff-check-conflict-markers",
        not conflict_markers,
        tail("; ".join(conflict_markers), 500) or "no leftover conflict markers in main..beta",
    )
    if diff_detail and not conflict_markers:
        # Historical reports may contain trailing whitespace.  That is not a
        # reason to block an already-committed promotion; surface it as a
        # non-fatal warning instead of making the gate permanently red.
        checks.add(
            "diff-check-whitespace",
            True,
            tail(diff_detail.replace("\n", "; "), 500),
            fatal=False,
        )

    cnb = repo / ".cnb.yml"
    cnb_text = cnb.read_text() if cnb.is_file() else ""
    checks.add("cnb-config-present", cnb.is_file(), str(cnb))
    for needle in ("docker-images-main-push", "sha-${SHORT7}", "for target in control relay executor"):
        checks.add(
            f"cnb-main-build:{needle}",
            needle in cnb_text,
            "found" if needle in cnb_text else "missing from .cnb.yml main push pipeline",
        )

    for idx, raw_cmd in enumerate(test_cmds or [], start=1):
        argv = shlex.split(raw_cmd)
        if not argv:
            checks.add(f"test-{idx}", False, "empty test command")
            continue
        proc = run_cmd(
            argv,
            cwd=repo,
            check=False,
            timeout=test_timeout,
            env={"GIT_TERMINAL_PROMPT": "0"},
        )
        output = ((proc.stdout or "") + (proc.stderr or "")).strip()
        checks.add(
            f"test-{idx}",
            proc.returncode == 0,
            f"{raw_cmd} -> exit {proc.returncode}" + (f"; {tail(output, 800)}" if output else ""),
        )

    subjects = ""
    if beta_only:
        subjects = git(repo, "log", f"-{max_subjects}", "--format=%h%x09%s", f"{main_sha}..{beta_sha}")
    manifest.update(
        {
            "candidate_sha": beta_sha if ff_only else None,
            "candidate_short": short_sha(beta_sha) if ff_only else None,
            "ff_only": ff_only,
            "subjects": subjects.splitlines() if subjects else [],
            "subjects_truncated": beta_only > max_subjects,
        }
    )
    return checks, manifest


def run_promote_gate(args) -> int:
    from .common import emit

    state = default_state_dir(getattr(args, "state_dir", None))
    report = Path(args.report).expanduser() if getattr(args, "report", None) else None
    if report is None and not getattr(args, "no_state", False):
        run_dir = new_run_dir(state, "promote-gate")
        report = run_dir / "gate.json"
    checks, manifest = promote_gate_checks(
        repo=Path(args.repo),
        main_ref=args.main,
        beta_ref=args.beta,
        expect_beta=args.expect_beta,
        max_ahead=args.max_ahead,
        allow_main_ahead=args.allow_main_ahead,
        require_clean=not args.allow_dirty,
        test_cmds=[] if args.no_tests else args.test_cmd,
        test_timeout=args.test_timeout,
    )
    manifest["generated_at"] = utcnow()
    if report is not None:
        write_json(report, manifest)
    extra = {"manifest": manifest, "manifest_path": str(report) if report else None}
    summary = None
    if manifest.get("candidate_short"):
        summary = (
            f"[deploy-chain] candidate=sha-{manifest['candidate_short']} "
            f"({manifest['candidate_sha']}); images do not exist until main is built by CNB"
        )
    return emit("promote-gate", checks, extra=extra, json_out=args.json, report=None, summary=summary)


def run_promote(args) -> int:
    checks, manifest = promote_gate_checks(
        repo=Path(args.repo),
        main_ref=args.main,
        beta_ref=args.beta,
        expect_beta=args.expect_beta,
        max_ahead=args.max_ahead,
        allow_main_ahead=args.allow_main_ahead,
        require_clean=not args.allow_dirty,
        test_cmds=[] if args.no_tests else args.test_cmd,
        test_timeout=args.test_timeout,
    )
    checks.print()
    if not checks.ok():
        print("[deploy-chain] promote: REFUSED by gate", flush=True)
        return 1
    beta_sha = manifest["beta"]
    push = ["git", "-C", str(Path(args.repo).resolve()), "push", "origin", f"{beta_sha}:refs/heads/main"]
    if not args.execute:
        print(f"[deploy-chain] DRY-RUN: {shlex.join(push)}")
        print("[deploy-chain] promotion is fast-forward only; no force, no local main checkout")
        return 0
    # Double-check the remote main has not moved since the gate read it.
    current = git(
        Path(args.repo).resolve(),
        "ls-remote",
        "origin",
        "refs/heads/main",
        check=False,
    ).split()
    if current and current[0] != manifest["main"]:
        raise ChainError(
            f"origin/main moved from {manifest['main']} to {current[0]} after the gate; re-run the gate"
        )
    run_cmd(push)
    print(f"[deploy-chain] promoted {beta_sha} -> main; wait for CNB, then run image-smoke")
    return 0
