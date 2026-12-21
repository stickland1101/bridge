"""argparse front-end for the deploy chain."""

from __future__ import annotations

import argparse
import sys

from .backtest import run_post_backtest
from .common import ChainError, DEFAULT_SWITCH_ORDER, eprint
from .images import DEFAULT_IMAGES, run_image_smoke
from .preflight import run_preflight
from .promote import run_promote, run_promote_gate
from .snapshot import run_snapshot
from .switch import run_rollback, run_switch


def add_report_args(p: argparse.ArgumentParser) -> None:
    p.add_argument("--json", action="store_true", help="machine-readable output")
    p.add_argument("--report", help="write the JSON report here")
    p.add_argument("--state-dir", help="deploy-chain state directory")
    p.add_argument("--no-state", action="store_true", help="do not write a state report")


def add_promote_args(p: argparse.ArgumentParser) -> None:
    p.add_argument("--repo", default=".", help="git checkout used for the gate")
    p.add_argument("--main", default="origin/main")
    p.add_argument("--beta", default="origin/beta")
    p.add_argument("--expect-beta", help="fail unless beta is this sha (prefix accepted)")
    p.add_argument("--max-ahead", type=int, default=500)
    p.add_argument("--allow-main-ahead", action="store_true")
    p.add_argument("--allow-dirty", action="store_true")
    p.add_argument("--test-cmd", action="append", default=[], help="verification command (repeatable)")
    p.add_argument("--no-tests", action="store_true")
    p.add_argument("--test-timeout", type=float, default=3600)


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="deploy-chain",
        description="One-click Bridge deploy chain: promote gate -> CNB image smoke -> switch -> backtest -> rollback.",
    )
    sub = parser.add_subparsers(dest="command", required=True)

    p = sub.add_parser("promote-gate", help="check beta can be promoted to main")
    add_promote_args(p)
    add_report_args(p)
    p.set_defaults(func=run_promote_gate)

    p = sub.add_parser("promote", help="fast-forward main to beta (dry-run unless --execute)")
    add_promote_args(p)
    p.add_argument("--execute", action="store_true")
    p.set_defaults(func=run_promote)

    p = sub.add_parser("image-smoke", help="verify immutable sha-<7> images and optional docker smoke")
    p.add_argument("--candidate", required=True)
    p.add_argument("--registry", default="ghcr.io")
    p.add_argument("--owner", default="stickland1101")
    p.add_argument("--images", default=DEFAULT_IMAGES)
    p.add_argument("--no-latest-check", action="store_true")
    p.add_argument("--docker", action="store_true", help="pull and run the image (no local build)")
    p.add_argument("--allow-version-mismatch", action="store_true")
    p.add_argument("--timeout", type=float, default=30)
    add_report_args(p)
    p.set_defaults(func=run_image_smoke)

    p = sub.add_parser("preflight", help="read-only host/compose/permission checks")
    p.add_argument("--repo-root", default=".")
    p.add_argument("--compose", default="deploy/docker/compose.control.yml")
    p.add_argument("--relay-env", default="deploy/docker/relay.env")
    p.add_argument("--control-env", default="deploy/docker/control.env")
    p.add_argument("--relay-mode", choices=["auto", "control", "standalone"], default="auto")
    p.add_argument("--broker-config")
    p.add_argument("--executors-dir")
    p.add_argument("--no-docker", action="store_true")
    p.add_argument("--allow-mcp-override-drop", action="store_true")
    p.add_argument("--min-free-gb", type=float, default=10.0)
    add_report_args(p)
    p.set_defaults(func=run_preflight)

    p = sub.add_parser("snapshot", help="sanitized rollback snapshot")
    p.add_argument("--repo-root", default=".")
    p.add_argument("--compose", default="deploy/docker/compose.control.yml")
    p.add_argument("--containers", help="comma-separated container names")
    p.add_argument("--file", action="append", default=[], help="file whose hash rollback must verify")
    p.add_argument("--db", help="bridge.db to snapshot (online WAL-consistent backup)")
    p.add_argument("--db-snapshot", help="destination file for the DB snapshot")
    p.add_argument("--manifest", help="candidate manifest preserved as snapshot context")
    p.add_argument("--manifest-out", help="write manifest copy with rollback.db_snapshot")
    p.add_argument("--out")
    add_report_args(p)
    p.set_defaults(func=run_snapshot)

    p = sub.add_parser("switch", help="pull/smoke then recreate services in order")
    p.add_argument("--repo-root", default=".")
    p.add_argument("--compose", default="deploy/docker/compose.control.yml")
    p.add_argument("--control-env", default="deploy/docker/control.env")
    p.add_argument("--relay-env", default="deploy/docker/relay.env")
    p.add_argument("--relay-mode", choices=["auto", "control", "standalone"], default="auto")
    p.add_argument("--broker-config")
    p.add_argument("--executors-dir")
    p.add_argument("--allow-mcp-override-drop", action="store_true")
    p.add_argument("--candidate", required=True)
    p.add_argument("--registry", default="ghcr.io")
    p.add_argument("--owner", default="stickland1101")
    p.add_argument("--images", default=DEFAULT_IMAGES)
    p.add_argument("--no-latest-check", action="store_true")
    p.add_argument("--allow-version-mismatch", action="store_true")
    p.add_argument("--docker-smoke", action=argparse.BooleanOptionalAction, default=True)
    p.add_argument("--services", help=f"comma-separated; default {','.join(DEFAULT_SWITCH_ORDER)}")
    p.add_argument("--include-missing", action="store_true", help="create services whose container is absent")
    p.add_argument("--max-live", type=int, default=0, help="-1 disables the drain check")
    p.add_argument("--drain-timeout", type=float, default=300)
    p.add_argument("--dash-url", default="http://127.0.0.1:8765")
    p.add_argument("--health-timeout", type=float, default=180)
    p.add_argument("--probe-timeout", type=float, default=10)
    p.add_argument("--snapshot", help="snapshot path (default: a new state dir)")
    p.add_argument("--db", help="bridge.db to auto-snapshot before switch (default control path)")
    p.add_argument("--no-db-snapshot", action="store_true", help="escape hatch: skip automatic DB snapshot")
    p.add_argument("--manifest", help="candidate manifest preserved as snapshot context")
    p.add_argument("--manifest-out", help="write manifest copy with rollback.db_snapshot")
    p.add_argument("--rollback-on-fail", action=argparse.BooleanOptionalAction, default=True)
    p.add_argument("--execute", action="store_true")
    p.add_argument("--yes", action="store_true")
    p.add_argument("--timeout", type=float, default=30)
    p.add_argument("--min-free-gb", type=float, default=10.0)
    add_report_args(p)
    p.set_defaults(func=run_switch)

    p = sub.add_parser("rollback", help="restore a switch snapshot in reverse order")
    p.add_argument("--repo-root", default=".")
    p.add_argument("--compose", default="deploy/docker/compose.control.yml")
    p.add_argument("--control-env", default="deploy/docker/control.env")
    p.add_argument("--snapshot", required=True)
    p.add_argument("--services")
    p.add_argument("--db", help="override bridge.db restore target (default: snapshot source_path)")
    p.add_argument("--force", action="store_true", help="rollback even if compose/env hashes drifted")
    p.add_argument("--health-timeout", type=float, default=180)
    p.add_argument("--execute", action="store_true")
    p.add_argument("--yes", action="store_true")
    p.add_argument("--json", action="store_true")
    p.set_defaults(func=run_rollback)

    p = sub.add_parser("post-backtest", help="post-deploy evidence checklist")
    p.add_argument("--dash-url", default="http://127.0.0.1:8765")
    p.add_argument("--dash-state-file", help="offline /api/state?full=1 fixture")
    p.add_argument("--expect-live", type=int, default=13)
    p.add_argument("--max-session-delta", type=int, default=0)
    p.add_argument("--allow-degraded", action="store_true")
    p.add_argument("--work-root", default="/work")
    p.add_argument("--work-repos", help="comma-separated expected repo names")
    p.add_argument("--min-work-repos", type=int, default=4)
    p.add_argument("--control-host", default="hcss-ecs-47d5")
    p.add_argument("--allow-control-host", action="store_true")
    p.add_argument("--min-free-gb", type=float, default=10.0)
    p.add_argument("--allow-empty-checkout", action="store_true")
    p.add_argument("--clone-repos", help="comma-separated repos to clone through cred-git-helper")
    p.add_argument("--clone-owner", default="stickland1101")
    p.add_argument("--clone-url-base", default="https://code.stickland.top/v1/cred/v1/git/git/github")
    p.add_argument("--keep-clone", action="store_true")
    p.add_argument("--bridge-bin", default="bridge")
    p.add_argument("--expect-lease")
    p.add_argument("--no-broker", action="store_true")
    p.add_argument("--skip-lease", action="store_true")
    p.add_argument("--skip-gate0", action="store_true")
    p.add_argument("--skip-work", action="store_true")
    p.add_argument("--skip-clone", action="store_true")
    p.add_argument("--skip-dash", action="store_true")
    p.add_argument("--timeout", type=float, default=180)
    add_report_args(p)
    p.set_defaults(func=run_post_backtest)

    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        return args.func(args)
    except ChainError as exc:
        eprint(f"[deploy-chain] ERROR: {exc}")
        return 2
    except KeyboardInterrupt:
        eprint("[deploy-chain] interrupted")
        return 130


if __name__ == "__main__":
    sys.exit(main())
