#!/usr/bin/env python3
"""Regression tests for deploy/collect-dash-cron/install.sh.

Run: python3 deploy/test_collect_dash_cron_install.py
"""
import hashlib
import os
import shlex
import subprocess
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
INSTALLER = ROOT / "deploy/collect-dash-cron/install.sh"
CRON = ROOT / "deploy/cron/bridge-collect-dash.cron"


def sha256(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def schedule_lines(path):
    lines = []
    for line in Path(path).read_text(encoding="utf-8").splitlines():
        stripped = line.strip()
        if not stripped or stripped.startswith("#") or "=" in stripped.split(None, 1)[0]:
            continue
        lines.append(line)
    return lines


class CollectDashCronInstallTest(unittest.TestCase):
    def fake_crontab(self, root, listing, *, rc=0, stderr="", writable=False):
        """A crontab stand-in: -l prints the fixture listing, other args fail.

        With writable=True, `crontab -` replaces the listing with stdin so the
        adopt/migration path can be tested without touching a real crontab.
        """
        payload = root / "crontab.txt"
        payload.write_text(listing, encoding="utf-8")
        script = root / "crontab"
        install_branch = (
            "elif [ \"${1:-}\" = - ]; then\n"
            f"  cat > {shlex.quote(str(payload))}\n"
            "  exit 0\n"
            if writable
            else ""
        )
        script.write_text(
            "#!/usr/bin/env bash\n"
            "set -euo pipefail\n"
            "if [ \"${1:-}\" = -l ]; then\n"
            f"  cat {shlex.quote(str(payload))}\n"
            f"  [ -n {shlex.quote(stderr)} ] && printf '%s\\n' {shlex.quote(stderr)} >&2\n"
            f"  exit {rc}\n"
            f"{install_branch}"
            "fi\n"
            "echo \"fake crontab: unexpected $*\" >&2; exit 2\n",
            encoding="utf-8",
        )
        script.chmod(0o755)
        return payload

    def fake_systemctl(self, root, *, show_env=0, enable=0, active=0):
        """A systemctl --user stand-in; every call is logged for assertions."""
        args_log = root / "systemctl-args.log"
        script = root / "systemctl"
        script.write_text(
            "#!/usr/bin/env bash\n"
            "set -u\n"
            "[ \"${1:-}\" = --user ] && shift\n"
            f"printf '%s\\n' \"$*\" >> {shlex.quote(str(args_log))}\n"
            "case \"${1:-}\" in\n"
            f"  show-environment) exit {show_env} ;;\n"
            "  daemon-reload) exit 0 ;;\n"
            f"  enable) exit {enable} ;;\n"
            f"  is-active) exit {active} ;;\n"
            "  disable|list-timers|daemon-reexec) exit 0 ;;\n"
            "  *) exit 0 ;;\n"
            "esac\n",
            encoding="utf-8",
        )
        script.chmod(0o755)
        return args_log

    def path_with(self, root):
        return {"PATH": f"{root}:{os.environ['PATH']}"}

    def fake_docker(self, root, *, running="true", exec_rc=0):
        """A docker stand-in: inspect reports state, exec records its argv."""
        args_log = root / "docker-args.log"
        script = root / "fake-docker"
        script.write_text(
            "#!/usr/bin/env bash\n"
            "set -euo pipefail\n"
            "case \"${1:-}\" in\n"
            f"  inspect) echo {running} ;;\n"
            "  exec) shift; printf '%s\\n' \"$*\" >> "
            f"{shlex.quote(str(args_log))}; exit {exec_rc} ;;\n"
            "  *) echo \"fake docker: unexpected $*\" >&2; exit 2 ;;\n"
            "esac\n",
            encoding="utf-8",
        )
        script.chmod(0o755)
        return script, args_log

    def run_installer(self, *args, env=None):
        run_env = None
        if env is not None:
            run_env = dict(os.environ)
            run_env.update(env)
        return subprocess.run(
            ["bash", str(INSTALLER), *map(str, args)],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            check=False,
            env=run_env,
        )

    def test_source_has_single_expected_schedule_line(self):
        lines = schedule_lines(CRON)
        self.assertEqual(len(lines), 1)
        self.assertIn("flock", lines[0])
        self.assertIn("docker exec bridge-dash", lines[0])
        self.assertIn("collect-dash -once", lines[0])

    def test_dry_run_is_write_free_and_previews_enable(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cron_dir = root / "etc/cron.d"
            log = root / "state/collect-dash.cron.log"
            proc = self.run_installer(
                "--enable", "--dry-run", "--cron-dir", cron_dir, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("[dry-run] would create:", proc.stdout)
            self.assertIn("collect-dash -once", proc.stdout)
            self.assertFalse(cron_dir.exists())
            self.assertFalse(log.exists())

    def test_enable_is_idempotent_and_disable_removes_only_managed_file(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cron_dir = root / "cron.d"
            log = root / "state/collect-dash.cron.log"
            cron_dir.mkdir()
            unrelated = cron_dir / "keep-me"
            unrelated.write_text("keep\n", encoding="utf-8")
            target = cron_dir / "bridge-collect-dash"

            for _ in range(2):
                proc = self.run_installer(
                    "--enable", "--cron-dir", cron_dir, "--log", log)
                self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertEqual(sha256(target), sha256(CRON))
            self.assertEqual(len(schedule_lines(target)), 1)
            self.assertTrue(log.exists())

            proc = self.run_installer(
                "--status", "--cron-dir", cron_dir, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("与仓库源一致", proc.stdout)

            # dry-run disable must not remove the installed file
            proc = self.run_installer(
                "--disable", "--dry-run", "--cron-dir", cron_dir, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertTrue(target.exists())
            self.assertIn("[dry-run] would remove:", proc.stdout)

            proc = self.run_installer(
                "--disable", "--cron-dir", cron_dir, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertFalse(target.exists())
            self.assertTrue(unrelated.exists())
            self.assertTrue(log.exists())

    def test_ensure_three_states_then_explicit_enable_adopts(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cron_dir = root / "cron.d"
            log = root / "state/collect-dash.cron.log"
            target = cron_dir / "bridge-collect-dash"

            # State 1: missing -> create once.
            proc = self.run_installer(
                "--ensure", "--cron-dir", cron_dir, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("已确保（新建）", proc.stdout)
            self.assertEqual(sha256(target), sha256(CRON))
            self.assertTrue(log.exists())

            # State 2: already matching -> silent and write-free.
            before = target.stat().st_mtime_ns
            proc = self.run_installer(
                "--ensure", "--cron-dir", cron_dir, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertEqual(proc.stdout, "")
            self.assertEqual(proc.stderr, "")
            self.assertEqual(target.stat().st_mtime_ns, before)

            # State 3: conflicting content -> error, never overwritten.
            conflict = "# hand-installed\n" + target.read_text(encoding="utf-8")
            target.write_text(conflict, encoding="utf-8")
            before = sha256(target)
            proc = self.run_installer(
                "--ensure", "--cron-dir", cron_dir, "--log", log)
            self.assertEqual(proc.returncode, 1)
            self.assertIn("冲突", proc.stderr)
            self.assertEqual(sha256(target), before)

            # Explicit --enable is the audited adopt/overwrite path.
            proc = self.run_installer(
                "--enable", "--cron-dir", cron_dir, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertEqual(sha256(target), sha256(CRON))

    def test_ensure_escape_env_disables_and_reverses(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cron_dir = root / "cron.d"
            log = root / "state/collect-dash.cron.log"
            target = cron_dir / "bridge-collect-dash"
            disabled = {"BRIDGE_COLLECT_DASH_CRON_DISABLED": "1"}

            # Enabled by default: create.
            self.assertEqual(self.run_installer(
                "--ensure", "--cron-dir", cron_dir, "--log", log).returncode, 0)
            self.assertTrue(target.exists())

            # Escape removes the managed target; a second run is silent.
            for _ in range(2):
                proc = self.run_installer(
                    "--ensure", "--cron-dir", cron_dir, "--log", log,
                    env=disabled)
                self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertFalse(target.exists())

            # Escape also wins over explicit --enable.
            proc = self.run_installer(
                "--enable", "--cron-dir", cron_dir, "--log", log,
                env=disabled)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertFalse(target.exists())

            # 0/off is not the escape: ensure installs again.
            proc = self.run_installer(
                "--ensure", "--cron-dir", cron_dir, "--log", log,
                env={"BRIDGE_COLLECT_DASH_CRON_DISABLED": "0"})
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertTrue(target.exists())

    def test_unusable_cron_dir_fails_loud_for_ensure_and_enable(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            not_a_dir = root / "not-a-dir"
            not_a_dir.write_text("x\n", encoding="utf-8")
            log = root / "state/collect-dash.cron.log"
            for action in ("--ensure", "--enable"):
                proc = self.run_installer(
                    action, "--cron-dir", not_a_dir, "--log", log)
                self.assertNotEqual(proc.returncode, 0,
                                    f"{action} must fail: {proc.stdout}")
                self.assertNotIn("已确保（新建）", proc.stdout)
                self.assertNotIn("已安装", proc.stdout)
                self.assertFalse((not_a_dir / "bridge-collect-dash").exists())
                self.assertFalse(log.exists())

    def test_crontab_dual_write_detection(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cron_dir = root / "cron.d"
            log = root / "state/collect-dash.cron.log"
            self.assertEqual(self.run_installer(
                "--ensure", "--cron-dir", cron_dir, "--log", log).returncode, 0)
            entry = ("* * * * * root /usr/bin/docker exec bridge-dash "
                     "/usr/local/bin/bridge db collect-dash -once\n")
            self.fake_crontab(root, entry)
            env = self.path_with(root)

            proc = self.run_installer(
                "--status", "--crontab-check", "--cron-dir", cron_dir,
                "--log", log, env=env)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("dual-write", proc.stdout)
            self.assertIn("collect-dash -once", proc.stdout)

            proc = self.run_installer(
                "--check", "--no-db-check", "--crontab-check",
                "--cron-dir", cron_dir, "--log", log, env=env)
            self.assertEqual(proc.returncode, 1)
            self.assertIn("dual-write", proc.stdout + proc.stderr)

            # ensure still installs the managed file, but warns loudly.
            proc = self.run_installer(
                "--ensure", "--crontab-check", "--cron-dir", cron_dir,
                "--log", log, env=env)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("dual-write", proc.stderr)

            # An unreadable crontab is UNKNOWN, never a silent pass.
            self.fake_crontab(root, "", rc=1, stderr="crontab: permission denied")
            proc = self.run_installer(
                "--status", "--crontab-check", "--cron-dir", cron_dir,
                "--log", log, env=env)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("UNKNOWN", proc.stdout)

    def test_enable_overwrites_stale_duplicate_lines(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            target = root / "tmp-crontab"
            target.write_text(
                (CRON.read_text(encoding="utf-8").splitlines()[-1] + "\n") * 2,
                encoding="utf-8",
            )
            proc = self.run_installer(
                "--enable", "--cron-dir", root, "--log", root / "state/log")
            self.assertEqual(proc.returncode, 0, proc.stderr)
            target = root / "bridge-collect-dash"
            self.assertEqual(sha256(target), sha256(CRON))
            self.assertEqual(len(schedule_lines(target)), 1)

    def test_check_requires_matching_cron_and_reads_dash_db(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cron_file = root / "crontab.tmp"
            log = root / "state/collect-dash.cron.log"
            proc = self.run_installer(
                "--enable", "--cron-file", cron_file, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            docker, args_log = self.fake_docker(root)

            proc = self.run_installer(
                "--check", "--cron-file", cron_file, "--docker", docker,
                "--dash-db", "/container/state/bridge.db",
                "--dash-bridge", "/usr/local/bin/bridge")
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("installed:", proc.stdout)
            self.assertIn("dash db read: ok", proc.stdout)
            called = args_log.read_text(encoding="utf-8")
            self.assertIn(
                "bridge-dash /usr/local/bin/bridge db health "
                "-db /container/state/bridge.db -json", called)

            # Drift must fail before any dash DB access.
            with cron_file.open("a", encoding="utf-8") as f:
                f.write("\n# drift\n")
            proc = self.run_installer(
                "--check", "--cron-file", cron_file, "--docker", docker)
            self.assertEqual(proc.returncode, 1)
            self.assertIn("drift:", proc.stderr)

    def test_check_fails_when_dash_container_is_not_running(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cron_file = root / "crontab.tmp"
            log = root / "state/collect-dash.cron.log"
            self.assertEqual(self.run_installer(
                "--enable", "--cron-file", cron_file, "--log", log).returncode, 0)
            docker, _ = self.fake_docker(root, running="false")
            proc = self.run_installer(
                "--check", "--cron-file", cron_file, "--docker", docker)
            self.assertEqual(proc.returncode, 1)
            self.assertIn("dash 容器未运行", proc.stderr)

    def test_check_no_db_check_skips_docker(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cron_file = root / "crontab.tmp"
            log = root / "state/collect-dash.cron.log"
            self.assertEqual(self.run_installer(
                "--enable", "--cron-file", cron_file, "--log", log).returncode, 0)
            proc = self.run_installer(
                "--check", "--no-db-check", "--cron-file", cron_file,
                "--docker", root / "does-not-exist")
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertNotIn("dash db read", proc.stdout)

    def test_deploy_scripts_and_makefile_wire_collect_cron(self):
        compose = (ROOT / "deploy/docker/run-control-compose.sh").read_text(encoding="utf-8")
        docker = (ROOT / "deploy/docker/run-control-docker.sh").read_text(encoding="utf-8")
        makefile = (ROOT / "Makefile").read_text(encoding="utf-8")
        for text in (compose, docker):
            # One entrypoint selects systemd timer first, cron only as fallback.
            self.assertIn("deploy/collect-dash-cron/deploy-ensure.sh", text)
            self.assertNotIn("deploy/collect-dash-cron/install.sh --ensure", text)
            self.assertNotIn("deploy/collect-dash-cron/install.sh --enable", text)
        self.assertIn("bash deploy/collect-dash-cron/install.sh --ensure", makefile)
        self.assertIn("deploy/collect-dash-cron/deploy-ensure.sh --check", compose)
        for target in ("test-collect-cron", "collect-cron-install",
                       "collect-cron-check", "collect-cron-verify"):
            self.assertIn(f"{target}:", makefile)

    def test_systemd_ensure_twice_installs_one_timer_and_no_duplicate(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            unit_dir = root / "systemd/user"
            log = root / "state/collect-dash.cron.log"
            outs = []
            for _ in range(2):
                proc = self.run_installer(
                    "--ensure", "--systemd-dir", unit_dir, "--no-activate",
                    "--log", log)
                self.assertEqual(proc.returncode, 0, proc.stderr)
                outs.append(proc.stdout)
            self.assertEqual(outs[1], "")
            files = sorted(p.name for p in unit_dir.iterdir())
            self.assertEqual(files, ["bridge-collect-dash.service",
                                     "bridge-collect-dash.timer"])
            service = (unit_dir / "bridge-collect-dash.service").read_text(encoding="utf-8")
            cron_cmd = schedule_lines(CRON)[0]
            for token in ("flock", "docker exec bridge-dash", "collect-dash -once"):
                self.assertIn(token, service)
                self.assertIn(token, cron_cmd)
            timer = (unit_dir / "bridge-collect-dash.timer").read_text(encoding="utf-8")
            self.assertIn("Unit=bridge-collect-dash.service", timer)
            self.assertIn("OnUnitActiveSec=60s", timer)

    def test_systemd_activation_failure_is_loud(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            unit_dir = root / "systemd/user"
            log = root / "state/collect-dash.cron.log"
            self.fake_systemctl(root, enable=1)
            proc = self.run_installer(
                "--ensure", "--systemd-dir", unit_dir, "--log", log,
                env=self.path_with(root))
            self.assertNotEqual(proc.returncode, 0)
            self.assertIn("失败", proc.stdout + proc.stderr)
            self.assertNotIn("已确保", proc.stdout)

    def test_systemd_check_fails_when_timer_is_not_active(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            unit_dir = root / "systemd/user"
            log = root / "state/collect-dash.cron.log"
            self.assertEqual(self.run_installer(
                "--ensure", "--systemd-dir", unit_dir, "--no-activate",
                "--log", log).returncode, 0)
            self.fake_systemctl(root, active=3)
            proc = self.run_installer(
                "--check", "--systemd-dir", unit_dir, "--no-db-check",
                "--log", log, env=self.path_with(root))
            self.assertNotEqual(proc.returncode, 0)
            self.assertIn("timer", (proc.stdout + proc.stderr).lower())

    def test_systemd_check_rejects_cron_dual_scheduler(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            unit_dir = root / "systemd/user"
            cron_dir = root / "cron.d"
            log = root / "state/collect-dash.cron.log"
            self.assertEqual(self.run_installer(
                "--ensure", "--systemd-dir", unit_dir, "--no-activate",
                "--log", log).returncode, 0)
            self.assertEqual(self.run_installer(
                "--ensure", "--cron-dir", cron_dir, "--log", log).returncode, 0)
            self.fake_systemctl(root, active=0)
            proc = self.run_installer(
                "--check", "--systemd-dir", unit_dir, "--cron-dir", cron_dir,
                "--no-db-check", "--log", log, env=self.path_with(root))
            self.assertNotEqual(proc.returncode, 0)
            self.assertIn("双调度", proc.stdout + proc.stderr)

    def test_adopt_crontab_requires_installed_target_and_keeps_unrelated(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cron_dir = root / "cron.d"
            log = root / "state/collect-dash.cron.log"
            backup = root / "crontab.backup"
            original = (
                "MAILTO=keep\n"
                "* * * * * root /usr/bin/docker exec bridge-dash /usr/local/bin/bridge db collect-dash -once\n"
                "*/5 * * * * root /usr/bin/echo unrelated\n")
            payload = self.fake_crontab(root, original, writable=True)
            env = self.path_with(root)

            # New scheduler not installed: refuse before touching crontab.
            proc = self.run_installer(
                "--adopt-crontab", "--cron-dir", cron_dir, "--log", log,
                "--crontab-backup", backup, env=env)
            self.assertNotEqual(proc.returncode, 0)
            self.assertEqual(payload.read_text(encoding="utf-8"), original)

            self.assertEqual(self.run_installer(
                "--ensure", "--cron-dir", cron_dir, "--log", log).returncode, 0)
            proc = self.run_installer(
                "--adopt-crontab", "--cron-dir", cron_dir, "--log", log,
                "--crontab-backup", backup, env=env)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            after = payload.read_text(encoding="utf-8")
            self.assertNotIn("collect-dash -once", after)
            self.assertIn("unrelated", after)
            self.assertIn("MAILTO=keep", after)
            self.assertEqual(backup.read_text(encoding="utf-8"), original)

    def test_deploy_ensure_prefers_systemd_then_falls_back_to_cron(self):
        wrapper = ROOT / "deploy/collect-dash-cron/deploy-ensure.sh"
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            log = root / "state/collect-dash.cron.log"
            self.fake_systemctl(root, show_env=0, enable=0, active=0)
            unit_dir = root / "systemd/user"
            cron_dir = root / "cron.d"
            proc = subprocess.run(
                ["bash", str(wrapper), "--systemd-dir", str(unit_dir),
                 "--cron-dir", str(cron_dir), "--log", str(log),
                 "--sudo", ""],
                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                env={**os.environ, **self.path_with(root)}, check=False)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertTrue((unit_dir / "bridge-collect-dash.timer").exists())
            self.assertFalse((cron_dir / "bridge-collect-dash").exists())

            # No user manager: fall back to the checked-in cron file.
            self.fake_systemctl(root, show_env=1)
            unit_dir2 = root / "systemd2"
            cron_dir2 = root / "cron2"
            proc = subprocess.run(
                ["bash", str(wrapper), "--systemd-dir", str(unit_dir2),
                 "--cron-dir", str(cron_dir2), "--log", str(log),
                 "--sudo", ""],
                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                env={**os.environ, **self.path_with(root)}, check=False)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertTrue((cron_dir2 / "bridge-collect-dash").exists())
            self.assertFalse((unit_dir2 / "bridge-collect-dash.timer").exists())

    def test_deploy_ensure_cron_rebuild_and_escape_through_sudo(self):
        wrapper = ROOT / "deploy/collect-dash-cron/deploy-ensure.sh"
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            log = root / "state/collect-dash.cron.log"
            unit_dir = root / "systemd/user"
            cron_dir = root / "cron.d"
            target = cron_dir / "bridge-collect-dash"
            # Rebuilt host: user systemd manager is unavailable, so the wrapper
            # must install the checked-in cron file (no scheduler exists yet).
            self.fake_systemctl(root, show_env=1)
            sudo = root / "sudo"
            # Stand-in for sudo's env_reset: it clears the escape variable
            # before running the command. Only an explicit `env VAR=...`
            # passed after sudo can preserve the deploy-time escape.
            sudo.write_text(
                "#!/usr/bin/env bash\n"
                "set -euo pipefail\n"
                "unset BRIDGE_COLLECT_DASH_CRON_DISABLED\n"
                "exec \"$@\"\n",
                encoding="utf-8",
            )
            sudo.chmod(0o755)
            env = {**os.environ, **self.path_with(root)}
            args = ["bash", str(wrapper), "--systemd-dir", str(unit_dir),
                    "--cron-dir", str(cron_dir), "--log", str(log),
                    "--sudo", str(sudo)]

            proc = subprocess.run(args, stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE, text=True,
                                  env=env, check=False)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertTrue(target.exists())
            self.assertEqual(sha256(target), sha256(CRON))
            self.assertEqual(len(schedule_lines(target)), 1)

            # Idempotent reinstall on the rebuilt host: still one file/line.
            proc = subprocess.run(args, stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE, text=True,
                                  env=env, check=False)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertEqual(len(schedule_lines(target)), 1)

            # Escape through the same wrapper/sudo path must remove it.
            disabled_env = {**env, "BRIDGE_COLLECT_DASH_CRON_DISABLED": "1"}
            for _ in range(2):
                proc = subprocess.run(args, stdout=subprocess.PIPE,
                                      stderr=subprocess.PIPE, text=True,
                                      env=disabled_env, check=False)
                self.assertEqual(proc.returncode, 0, proc.stderr)
                self.assertFalse(target.exists())

            # Unset restores the single managed schedule.
            proc = subprocess.run(args, stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE, text=True,
                                  env=env, check=False)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertTrue(target.exists())

    def test_deploy_ensure_cron_check_does_not_require_sudo(self):
        wrapper = ROOT / "deploy/collect-dash-cron/deploy-ensure.sh"
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            log = root / "state/collect-dash.cron.log"
            unit_dir = root / "systemd/user"
            cron_dir = root / "cron.d"
            self.fake_systemctl(root, show_env=1)
            self.assertEqual(self.run_installer(
                "--ensure", "--cron-dir", cron_dir, "--log", log).returncode, 0)
            bad_sudo = root / "sudo"
            bad_sudo.write_text(
                "#!/usr/bin/env bash\necho 'sudo must not be called for --check' >&2\nexit 99\n",
                encoding="utf-8",
            )
            bad_sudo.chmod(0o755)
            proc = subprocess.run(
                ["bash", str(wrapper), "--check", "--no-db-check",
                 "--systemd-dir", str(unit_dir), "--cron-dir", str(cron_dir),
                 "--log", str(log), "--sudo", str(bad_sudo)],
                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
                env={**os.environ, **self.path_with(root)}, check=False)
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            self.assertIn("installed:", proc.stdout)

    def test_temp_crontab_file_two_installs_disable_and_uninstall(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cron_file = root / "crontab.tmp"
            log = root / "state/collect-dash.cron.log"
            sums = []
            for _ in range(2):
                proc = self.run_installer(
                    "--enable", "--cron-file", cron_file, "--log", log)
                self.assertEqual(proc.returncode, 0, proc.stderr)
                sums.append(sha256(cron_file))
            self.assertEqual(sums[0], sums[1])
            self.assertEqual(sha256(cron_file), sha256(CRON))
            self.assertEqual(len(schedule_lines(cron_file)), 1)

            proc = self.run_installer(
                "--enable", "--dry-run", "--cron-file", cron_file, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("[dry-run] would unchanged:", proc.stdout)

            proc = self.run_installer(
                "--uninstall", "--cron-file", cron_file, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertFalse(cron_file.exists())
            self.assertTrue(log.exists())
            self.assertEqual(len(schedule_lines(log)), 0)

            # second uninstall is a harmless no-op
            proc = self.run_installer(
                "--disable", "--cron-file", cron_file, "--log", log)
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertIn("未安装", proc.stdout)


if __name__ == "__main__":
    unittest.main()
