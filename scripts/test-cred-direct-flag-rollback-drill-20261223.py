#!/usr/bin/env python3
"""Fail-first test for cred-direct-flag-rollback-drill-20261223.py.

Exercises the drill's pure gitconfig state validators against good and broken
configs: absent direct-on rewrite, stale broker insteadOf, missing push rewrite,
missing rollback insteadOf, and secret redaction. The real-binary three-state
run lives in the drill script itself (see reports/cred-direct-flag-rollback-drill-20261223.smoke.log).
"""
from __future__ import annotations

import importlib.util
import os
import subprocess
import sys
import tempfile
from pathlib import Path

HERE = Path(__file__).resolve().parent
DRILL = HERE / "cred-direct-flag-rollback-drill-20261223.py"

spec = importlib.util.spec_from_file_location("cred_direct_flag_rollback_drill", DRILL)
mod = importlib.util.module_from_spec(spec)
assert spec and spec.loader
spec.loader.exec_module(mod)

PREFIX = "http://127.0.0.1:41000/v1/cred/v1/git/git/github/"
CNB = "http://127.0.0.1:41000/v1/cred/v1/git/git/cnb/"


def write_cfg(dirpath: str, name: str, entries: list[tuple[str, str]]) -> str:
    path = os.path.join(dirpath, name)
    Path(path).write_text("", encoding="utf-8")
    for key, val in entries:
        subprocess.run(["git", "config", "--file", path, "--add", key, val], check=True)
    return path


def main() -> int:
    with tempfile.TemporaryDirectory(prefix="cred-rollback-drill-test-") as tmp:
        off_good = write_cfg(tmp, "off.good", [
            ("credential.helper", "!cred-git-helper"),
            (f"url.{PREFIX}.insteadOf", "https://github.com/"),
            (f"url.{PREFIX}.insteadOf", "git@github.com:"),
        ])
        assert mod.inspect_off_gitconfig(off_good, PREFIX) == []

        off_bad = write_cfg(tmp, "off.bad", [
            (f"url.{PREFIX}.insteadOf", "https://github.com/"),
            (f"url.{PREFIX}.insteadOf", "git@github.com:"),
            ("credential.https://github.com.helper", "!cred-git-helper --direct"),
            ("credential.https://github.com.useHttpPath", "true"),
        ])
        assert mod.inspect_off_gitconfig(off_bad, PREFIX), "stale direct-on keys must fail flag-off check"

        on_good = write_cfg(tmp, "on.good", [
            ("credential.helper", "!cred-git-helper"),
            (f"url.{PREFIX}.pushInsteadOf", "https://github.com/"),
            (f"url.{PREFIX}.pushInsteadOf", "git@github.com:"),
            ("credential.https://github.com.helper", "!cred-git-helper --direct"),
            ("credential.https://github.com.useHttpPath", "true"),
            (f"url.{CNB}.insteadOf", "https://cnb.cool/"),
            (f"url.{CNB}.insteadOf", "git@cnb.cool:"),
        ])
        assert mod.inspect_on_gitconfig(on_good, PREFIX, CNB) == []

        on_bad = write_cfg(tmp, "on.bad", [
            (f"url.{PREFIX}.insteadOf", "https://github.com/"),
            (f"url.{PREFIX}.insteadOf", "git@github.com:"),
            (f"url.{PREFIX}.pushInsteadOf", "https://github.com/"),
            (f"url.{PREFIX}.pushInsteadOf", "git@github.com:"),
            ("credential.https://github.com.helper", "!cred-git-helper --direct"),
            ("credential.https://github.com.useHttpPath", "true"),
            (f"url.{CNB}.insteadOf", "https://cnb.cool/"),
        ])
        assert mod.inspect_on_gitconfig(on_bad, PREFIX, CNB), "broker-rewritten GitHub fetch must fail flag-on check"

        rb_missing = write_cfg(tmp, "rb.missing", [
            (f"url.{PREFIX}.pushInsteadOf", "https://github.com/"),
        ])
        assert mod.inspect_rollback_gitconfig(rb_missing, PREFIX), "missing legacy insteadOf must fail rollback check"

        rb_good = write_cfg(tmp, "rb.good", [
            (f"url.{PREFIX}.insteadOf", "https://github.com/"),
            (f"url.{PREFIX}.insteadOf", "git@github.com:"),
        ])
        assert mod.inspect_rollback_gitconfig(rb_good, PREFIX) == []

    gate = mod.Gate()
    secret = "cbt_test_secret_never_print_123456"
    gate.add_secret(secret)
    red = gate.redact(f"failed {secret} ghs_fixture_token_abcdef PRIVATE KEY https://user:pw@example.test/")
    assert secret not in red
    assert "ghs_fixture_token_abcdef" not in red
    assert "PRIVATE KEY" not in red
    assert "user:pw" not in red

    print("TEST_PASS failfirst_gitconfig_states=off/on/rollback tampered_rejected=true token_redaction=true")
    return 0


if __name__ == "__main__":
    sys.exit(main())
