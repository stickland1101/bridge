#!/usr/bin/env bash
# deploy_agent 真 Docker 冒烟（不经测试替身，直接调用真实 docker 与真实 CLI）。
#
# 用法：
#   bash deploy/docker/smoke-test-deploy-agent.sh
#   DEPLOY_AGENT_SMOKE_IMAGE=busybox:1.36 \
#     bash deploy/docker/smoke-test-deploy-agent.sh
#
# 前置：可访问 Docker daemon 的宿主机（有 docker 二进制 + daemon 可用），
# 且镜像已在本地或可 pull。脚本只会创建一个临时容器，退出时清理；不碰
# 生产 DB、生产 state、不读凭据、不部署生产服务。
#
# 校验项（全部走真实 deploy_agent.py CLI / Docker 包装器 + 真实 docker）：
#   1) 真实 docker image inspect / run / inspect_container；
#   2) 真实 `deploy_agent.py serve --once` 对真实容器做 stable_reconcile，
#      无漂移；同时验证 PIPELINE_ENABLED=0 即使 AUTO_CLAIM=1 也阻止自动
#      claim（pending request 保留，不进入部署）；
#   3) 真实 docker stop / rm / inspect_container 确认容器已消失。
#
# 没有 docker 二进制、daemon 不可用或冒烟镜像不可得时，脚本如实打印
# DEPLOY-AGENT-DOCKER-SMOKE=UNKNOWN 并以 rc=2 退出，绝不伪造 PASS。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
DOCKER_BIN="${DOCKER_BIN:-docker}"
PYTHON_BIN="${PYTHON_BIN:-python3}"
IMAGE="${DEPLOY_AGENT_SMOKE_IMAGE:-${SMOKE_IMAGE:-busybox:1.36}}"

unknown() {
  echo "DEPLOY-AGENT-DOCKER-SMOKE=UNKNOWN $*" >&2
  exit 2
}

fail() {
  echo "DEPLOY-AGENT-DOCKER-SMOKE=FAIL $*" >&2
  exit 1
}

if ! command -v "$DOCKER_BIN" >/dev/null 2>&1; then
  unknown "reason=docker-binary-absent docker_bin=$DOCKER_BIN"
fi
if ! "$DOCKER_BIN" info >/dev/null 2>&1; then
  unknown "reason=docker-daemon-unavailable docker_bin=$DOCKER_BIN"
fi

if ! "$DOCKER_BIN" image inspect "$IMAGE" >/dev/null 2>&1; then
  if ! PULL_OUT="$("$DOCKER_BIN" pull "$IMAGE" 2>&1)"; then
    LAST_LINE="$(printf '%s\n' "$PULL_OUT" | tail -n 1)"
    unknown "reason=smoke-image-unavailable image=$IMAGE detail=$LAST_LINE"
  fi
fi

TMP="$(mktemp -d "${TMPDIR:-/tmp}/deploy-agent-smoke.XXXXXX")"
CTR="bridge-deploy-agent-smoke-$$"

cleanup() {
  "$DOCKER_BIN" rm -f "$CTR" >/dev/null 2>&1 || true
  rm -rf "$TMP"
}
trap cleanup EXIT

if ! "$PYTHON_BIN" - "$ROOT" "$DOCKER_BIN" "$IMAGE" "$TMP" "$CTR" <<'PY'
import hashlib
import json
import os
import subprocess
import sys
from pathlib import Path

root = Path(sys.argv[1]).resolve()
docker_bin = sys.argv[2]
image = sys.argv[3]
tmp = Path(sys.argv[4])
ctr = sys.argv[5]

sys.path.insert(0, str(root / "deploy"))
import deploy_agent as da  # noqa: E402


def check(cond, message):
    if not cond:
        raise RuntimeError(message)


d = da.Docker(docker_bin)
image_info = d.inspect_image(image)
check(bool(image_info and image_info.get("id")), f"real docker image inspect failed for {image}")
image_id = image_info["id"]
print(f"REAL_DOCKER_IMAGE_INSPECT=PASS image={image} id={image_id[:19]}")

label_hash = hashlib.sha256(f"{image_id}:{ctr}".encode("utf-8")).hexdigest()
proc = d.run([
    "run", "-d", "--name", ctr,
    "--label", f"bridge.deploy.spec_hash={label_hash}",
    "--entrypoint", "sh", image, "-c", "sleep 120",
], timeout=120)
check(proc.returncode == 0, f"real docker run failed rc={proc.returncode}: {proc.stderr[-400:]}")
live = d.inspect_container(ctr)
check(live is not None, "real docker inspect could not see started container")
check(live.get("running") is True, f"container not running after real run: {live}")
check(live.get("image_id") == image_id, "container image id mismatch after real run")
check((live.get("labels") or {}).get("bridge.deploy.spec_hash") == label_hash,
      "container spec hash label missing after real run")
print(f"REAL_DOCKER_RUN_INSPECT=PASS container={ctr} running=true")

# Minimal real sqlite fixture with the tables deploy_agent reuses.
db = tmp / "bridge.db"
conn = da.sqlite3.connect(str(db))
try:
    conn.executescript(
        """
        CREATE TABLE receipts (
            receipt_id TEXT PRIMARY KEY,
            dispatch_id TEXT NOT NULL UNIQUE,
            trace TEXT NOT NULL DEFAULT '',
            session_id TEXT NOT NULL DEFAULT '',
            transcript_path TEXT NOT NULL DEFAULT '',
            transcript_sha256 TEXT NOT NULL DEFAULT '',
            accepted INTEGER NOT NULL DEFAULT 1,
            received_at INTEGER NOT NULL,
            archived_at INTEGER NOT NULL DEFAULT 0,
            metadata_json TEXT NOT NULL DEFAULT '{}'
        );
        CREATE TABLE idempotency_keys (
            scope TEXT NOT NULL,
            key TEXT NOT NULL,
            request_hash TEXT NOT NULL,
            response_code INTEGER NOT NULL DEFAULT 0,
            response_json TEXT NOT NULL DEFAULT '{}',
            created_at INTEGER NOT NULL,
            expires_at INTEGER NOT NULL,
            PRIMARY KEY (scope, key)
        );
        CREATE TABLE advisory_locks (
            lock_name TEXT PRIMARY KEY,
            owner_instance_id TEXT NOT NULL,
            acquired_at INTEGER NOT NULL,
            heartbeat_at INTEGER NOT NULL,
            expires_at INTEGER NOT NULL
        );
        """
    )
    conn.commit()
finally:
    conn.close()

definition = {"image": "${BRIDGE_CONTROL_IMAGE}", "restart": "no", "environment": {}}
container_hash = da.spec_container_hash(definition)
spec_doc = {
    "schema": da.SPEC_SCHEMA,
    "min_agent_version": "0.1.0",
    "order": ["smoke-probe"],
    "default_order": ["smoke-probe"],
    "services": {
        "smoke-probe": {
            "service": "smoke-probe",
            "container_name": ctr,
            "definition": definition,
            "container_hash": container_hash,
            "env_files": [],
            "profiles": [],
            "default_enabled": True,
        }
    },
    "unknown": [],
}
spec_path = tmp / "containers.spec.json"
spec_path.write_text(json.dumps(spec_doc, indent=2, sort_keys=True) + "\n", encoding="utf-8")

sha = "d" * 40
conn = da.db_connect(str(db))
try:
    state = da.load_state(conn)
    state["current"] = {
        "sha": sha,
        "image_ref": image,
        "image_id": image_id,
        "digest": image_info.get("digest") or None,
        "spec_path": str(spec_path),
        "spec_hash": container_hash,
        "containers": {
            "smoke-probe": {
                "container": ctr,
                "hash": label_hash,
                "image_id": image_id,
                "digest": image_info.get("digest") or None,
            }
        },
        "applied_at": da.utcnow(),
        "agent_version": da.AGENT_VERSION,
        "epoch": 0,
    }
    da.save_state(conn, state)
    da.db_idem_put(conn, da.READY_SCOPE, sha, {
        "sha": sha,
        "state": "DEPLOY_READY",
        "requested_at": da.utcnow(),
        "requested_by": "real-docker-smoke",
    })
finally:
    conn.close()

env = os.environ.copy()
env["PIPELINE_ENABLED"] = "0"
env["BRIDGE_DEPLOY_AGENT_AUTO_CLAIM"] = "1"
cmd = [
    sys.executable, str(root / "deploy" / "deploy_agent.py"),
    "serve", "--once",
    "--db", str(db),
    "--state-dir", str(tmp / "state"),
    "--spec", str(spec_path),
    "--repo-root", str(root),
    "--docker", docker_bin,
    "--control-env", str(tmp / "missing-control.env"),
    "--df-path", str(tmp),
    "--acp-cache-root", str(tmp / "acp-cache"),
    "--acp-backup-root", str(tmp / "acp-backups"),
]
serve = subprocess.run(cmd, capture_output=True, text=True, env=env, timeout=60)
check(serve.returncode == 0,
      f"deploy_agent serve --once failed rc={serve.returncode}: {(serve.stderr or serve.stdout)[-800:]}")
try:
    out = json.loads(serve.stdout)
except json.JSONDecodeError as exc:
    raise RuntimeError(f"serve --once did not emit JSON: {exc}: {serve.stdout[-500:]}")
check(out.get("status") == "OK", f"unexpected serve status: {out}")
check(out.get("pipeline_enabled") is False, f"PIPELINE_ENABLED=0 not observed: {out}")
check(out.get("auto_claim") is False, f"auto_claim must stay false under kill switch: {out}")
check(out.get("claimed") is None, f"kill switch failed to block claim: {out}")
check((out.get("pending_request") or {}).get("sha") == sha,
      f"pending request missing from serve output: {out}")
recon = out.get("reconciled") or {}
check(recon.get("containers_checked") == 1,
      f"stable_reconcile did not inspect real container: {recon}")
check(recon.get("drift") is False, f"unexpected real container drift: {recon}")
print("REAL_DOCKER_SERVE_RECONCILE=PASS containers_checked=1 drift=false "
      "pipeline_enabled=false claimed=null")

stop = d.run(["stop", "-t", "1", ctr], timeout=60)
check(stop.returncode == 0, f"real docker stop failed rc={stop.returncode}: {stop.stderr[-400:]}")
stopped = d.inspect_container(ctr)
check(stopped is not None and stopped.get("running") is False,
      f"container still running after real stop: {stopped}")
rm = d.run(["rm", "-f", ctr], timeout=60)
check(rm.returncode == 0, f"real docker rm failed rc={rm.returncode}: {rm.stderr[-400:]}")
check(d.inspect_container(ctr) is None, "container still present after real rm")
print("REAL_DOCKER_STOP_RM=PASS container_absent=true")
PY
then
  fail "real docker smoke path failed (see detail above)"
fi

echo "DEPLOY-AGENT-DOCKER-SMOKE=OK image=$IMAGE container=$CTR"
