#!/usr/bin/env python3
"""把控制面镜像里的 acp-remote 同步到 codeg 的远端 agent 二进制缓存。

背景：acp-remote 实际由 codeg 从 ``~/.local/share/codeg/acp-binaries/
<agent>/<version>/<platform>/acp-remote`` 拉起，升级 bridge-control 镜像不会
自动更新这个缓存。本脚本是部署链里的持久化入口：

  1. 从镜像 ``/usr/local/bin/acp-remote`` 提取二进制到隔离临时目录并校验
     ``--help``；
  2. 发现（或按 ``--agent`` 指定）codeg 缓存中所有匹配的 remote agent 路径，
     至少覆盖 ``pi-remote``；
  3. 替换前按日期备份旧文件并记录 sha256/大小，随后同目录临时文件 +
     os.replace 原子替换；中途失败自动回滚本次已替换文件；
  4. 写出唯一 manifest（记录旧/新镜像 ID 与每个目标的备份路径、sha256、大小），
     供 ``--rollback`` 把镜像标签与缓存二进制一起回退。

用法：
  python3 deploy/sync-acp-remote-from-image.py \\
      --image bridge-control:local \\
      --manifest-out ~/.local/state/bridge/acp-remote-sync-$(date +%s).json

  # 回滚镜像 tag + 所有已同步的 acp-remote 缓存文件
  python3 deploy/sync-acp-remote-from-image.py --rollback <manifest.json>

这是 deploy/docker/run-control-compose.sh 的部署/回滚链的一部分；不修改
gate/migrate 逻辑。
"""
from __future__ import annotations

import argparse
import datetime as dt
import hashlib
import json
import os
import shlex
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

SCHEMA = 1
IMAGE_BINARY = "/usr/local/bin/acp-remote"
DEFAULT_IMAGE = "bridge-control:local"
DEFAULT_PLATFORM = "linux-x86_64"


class SyncError(RuntimeError):
    pass


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def file_size(path: Path) -> int:
    return path.stat().st_size


def utc_now() -> str:
    return dt.datetime.now(dt.timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z")


def default_state_dir() -> Path:
    v = os.environ.get("BRIDGE_STATE_DIR", "").strip()
    if v:
        return Path(v).expanduser()
    return Path.home() / ".local" / "state" / "bridge"


def default_cache_root() -> Path:
    v = os.environ.get("CODEG_ACP_BINARIES", "").strip()
    if v:
        return Path(v).expanduser()
    return Path.home() / ".local" / "share" / "codeg" / "acp-binaries"


def default_backup_root() -> Path:
    return default_state_dir() / "acp-remote-backups"


def fsync_dir(path: Path) -> None:
    try:
        fd = os.open(str(path), os.O_RDONLY)
    except OSError:
        return
    try:
        os.fsync(fd)
    except OSError:
        pass
    finally:
        os.close(fd)


def atomic_install(src: Path, dst: Path) -> None:
    """同目录临时文件 + fsync + os.replace 原子替换。保留原属主（root 时）。"""
    dst.parent.mkdir(parents=True, exist_ok=True)
    old_stat = dst.stat() if dst.exists() else None
    fd, tmp_name = tempfile.mkstemp(prefix=".acp-remote-sync.", suffix=".tmp", dir=str(dst.parent))
    tmp = Path(tmp_name)
    try:
        with os.fdopen(fd, "wb") as out, src.open("rb") as inp:
            shutil.copyfileobj(inp, out)
            out.flush()
            os.fsync(out.fileno())
        os.chmod(tmp, 0o755)
        if old_stat is not None and hasattr(os, "chown") and os.geteuid() == 0:
            try:
                os.chown(tmp, old_stat.st_uid, old_stat.st_gid)
            except OSError:
                pass
        os.replace(tmp, dst)
        fsync_dir(dst.parent)
    except Exception:
        try:
            tmp.unlink()
        except FileNotFoundError:
            pass
        raise


def atomic_write_json(path: Path, data: dict) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp_name = tempfile.mkstemp(prefix=path.name + ".", suffix=".tmp", dir=str(path.parent))
    tmp = Path(tmp_name)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            json.dump(data, f, ensure_ascii=False, indent=2, sort_keys=True)
            f.write("\n")
            f.flush()
            os.fsync(f.fileno())
        os.chmod(tmp, 0o600)
        os.replace(tmp, path)
        fsync_dir(path.parent)
    except Exception:
        try:
            tmp.unlink()
        except FileNotFoundError:
            pass
        raise


class Docker:
    def __init__(self, cmd: str):
        argv = shlex.split(cmd or "docker")
        if not argv:
            argv = ["docker"]
        self.argv = argv

    def _run(self, *args: str, check: bool = True) -> subprocess.CompletedProcess:
        proc = subprocess.run([*self.argv, *args], capture_output=True, text=True)
        if check and proc.returncode != 0:
            detail = (proc.stderr or proc.stdout or "").strip()
            raise SyncError("docker %s 失败 (exit=%d): %s" % (
                " ".join(args[:3]), proc.returncode, detail[-800:]))
        return proc

    def image_id(self, ref: str) -> str:
        proc = self._run("image", "inspect", "--format", "{{.Id}}", ref)
        image_id = proc.stdout.strip().splitlines()[-1].strip() if proc.stdout.strip() else ""
        if not image_id:
            raise SyncError("docker image inspect 未返回镜像 ID: %s" % ref)
        return image_id

    def tag(self, source: str, target: str) -> None:
        self._run("tag", source, target)

    def extract_binary(self, image: str, dest_dir: Path) -> Path:
        proc = self._run("create", image)
        cid = proc.stdout.strip().splitlines()[-1].strip() if proc.stdout.strip() else ""
        if not cid:
            raise SyncError("docker create 未返回容器 ID: %s" % image)
        try:
            self._run("cp", "%s:%s" % (cid, IMAGE_BINARY), str(dest_dir))
        finally:
            # 清理提取容器；失败不掩盖上面的原始错误。
            self._run("rm", "-f", cid, check=False)
        extracted = dest_dir / "acp-remote"
        if not extracted.is_file():
            raise SyncError("镜像缺少 %s（提取后未找到 %s）" % (IMAGE_BINARY, extracted))
        return extracted


def validate_binary(path: Path) -> None:
    """--help 必须成功且确为 acp-remote，避免把空壳/坏二进制铺进缓存。"""
    try:
        os.chmod(path, 0o755)
    except OSError:
        pass
    try:
        proc = subprocess.run([str(path), "--help"], capture_output=True, text=True, timeout=30)
    except OSError as exc:
        raise SyncError("新二进制无法执行 --help: %s" % exc)
    except subprocess.TimeoutExpired:
        raise SyncError("新二进制 --help 超时")
    if proc.returncode != 0:
        detail = (proc.stderr or proc.stdout or "").strip()
        raise SyncError("新二进制 --help 校验失败 (exit=%d): %s" % (
            proc.returncode, detail[-500:]))
    output = ((proc.stdout or "") + "\n" + (proc.stderr or "")).lower()
    if "acp-remote" not in output:
        raise SyncError("新二进制 --help 输出不含 acp-remote，拒绝同步")


def resolve_targets(cache_root: Path, platform: str, agents: list[str]) -> list[Path]:
    if not cache_root.is_dir():
        raise SyncError("codeg acp-binaries 缓存目录不存在: %s" % cache_root)
    targets: list[Path] = []
    if agents:
        seen: set[str] = set()
        for raw in agents:
            agent = raw.strip()
            if not agent or agent in seen:
                continue
            seen.add(agent)
            found = sorted(p for p in (cache_root / agent).glob("*/%s/acp-remote" % platform)
                           if p.is_file())
            if not found:
                raise SyncError("未找到 agent %s 的 acp-remote 缓存: %s/*/%s/acp-remote"
                                % (agent, cache_root / agent, platform))
            targets.extend(found)
        return targets
    for agent_dir in sorted(cache_root.iterdir()):
        if not agent_dir.is_dir() or agent_dir.name.startswith("."):
            continue
        targets.extend(sorted(p for p in agent_dir.glob("*/%s/acp-remote" % platform)
                              if p.is_file()))
    if not targets:
        raise SyncError("在 %s 下未发现任何 */*/%s/acp-remote 缓存目标"
                        % (cache_root, platform))
    return targets


def resolve_manifest_path(raw: str | None) -> Path:
    if raw:
        return Path(raw).expanduser()
    env_path = os.environ.get("ACP_SYNC_MANIFEST", "").strip()
    if env_path:
        return Path(env_path).expanduser()
    stamp = dt.datetime.now().strftime("%Y%m%d-%H%M%S")
    return default_state_dir() / ("acp-remote-sync-%s-%d.json" % (stamp, os.getpid()))


def new_backup_run_dir(backup_root: Path) -> Path:
    backup_root.mkdir(parents=True, exist_ok=True)
    stamp = dt.datetime.now().strftime("%Y%m%d-%H%M%S")
    return Path(tempfile.mkdtemp(prefix=stamp + "-", dir=str(backup_root)))


def new_manifest(created_at: str, image_ref: str, new_image_id: str,
                 previous_image_id: str | None, platform: str,
                 cache_root: Path, backup_root: Path,
                 sha: str, size: int) -> dict:
    return {
        "schema": SCHEMA,
        "created_at": created_at,
        "image": {
            "ref": image_ref,
            "new_id": new_image_id,
            "previous_id": previous_image_id or None,
        },
        "platform": platform,
        "cache_root": str(cache_root),
        "backup_root": str(backup_root),
        "binary_sha256": sha,
        "binary_size": size,
        "targets": [],
    }


def run_sync(args: argparse.Namespace) -> int:
    cache_root = Path(args.cache_root).expanduser()
    backup_root = Path(args.backup_root).expanduser()
    manifest_path = resolve_manifest_path(args.manifest_out)
    if manifest_path.exists():
        raise SyncError("manifest 已存在，拒绝覆盖（需唯一 manifest）: %s" % manifest_path)

    targets = resolve_targets(cache_root, args.platform, args.agent or [])
    docker = Docker(args.docker)
    new_image_id = docker.image_id(args.image)
    previous_image_id = (args.previous_image_id or "").strip() or None

    tmp_dir = Path(tempfile.mkdtemp(prefix="acp-remote-sync-"))
    try:
        extracted = docker.extract_binary(args.image, tmp_dir)
        validate_binary(extracted)
        new_sha = sha256_file(extracted)
        new_size = file_size(extracted)

        created_at = utc_now()
        manifest = new_manifest(created_at, args.image, new_image_id,
                                previous_image_id, args.platform, cache_root,
                                backup_root, new_sha, new_size)
        backup_run_dir: Path | None = None
        replaced: list[tuple[Path, Path]] = []
        print("[sync-acp-remote] image=%s new_id=%s new_sha256=%s size=%d targets=%d"
              % (args.image, new_image_id, new_sha, new_size, len(targets)))
        print("[sync-acp-remote] extracted --help OK: %s" % extracted)
        if args.dry_run:
            print("[sync-acp-remote] dry-run=1 (no cache/manifest changes)")
        try:
            for target in targets:
                rel = target.relative_to(cache_root)
                parts = rel.parts
                agent = parts[0]
                version = parts[1] if len(parts) > 1 else ""
                platform = parts[2] if len(parts) > 2 else args.platform
                old_sha = sha256_file(target)
                old_size = file_size(target)
                rec = {
                    "agent": agent,
                    "version": version,
                    "platform": platform,
                    "path": str(target),
                    "old_sha256": old_sha,
                    "old_size": old_size,
                    "new_sha256": new_sha,
                    "new_size": new_size,
                    "backup": None,
                    "backup_sha256": None,
                    "backup_size": None,
                    "backup_at": None,
                    "action": "unchanged",
                }
                if old_sha == new_sha and old_size == new_size:
                    manifest["targets"].append(rec)
                    print("[sync-acp-remote] unchanged %s (%s)" % (rel, old_sha[:12]))
                    continue
                if args.dry_run:
                    rec["action"] = "would_update"
                    manifest["targets"].append(rec)
                    print("[sync-acp-remote] would_update %s (%s -> %s)"
                          % (rel, old_sha[:12], new_sha[:12]))
                    continue
                if backup_run_dir is None:
                    backup_run_dir = new_backup_run_dir(backup_root)
                backup_path = backup_run_dir / rel
                backup_path.parent.mkdir(parents=True, exist_ok=True)
                try:
                    os.link(target, backup_path)
                except OSError:
                    shutil.copy2(target, backup_path)
                if sha256_file(backup_path) != old_sha or file_size(backup_path) != old_size:
                    raise SyncError("备份校验失败: %s" % backup_path)
                backup_at = utc_now()
                atomic_install(extracted, target)
                if sha256_file(target) != new_sha or file_size(target) != new_size:
                    raise SyncError("替换后校验失败: %s" % target)
                replaced.append((target, backup_path))
                rec.update({
                    "backup": str(backup_path),
                    "backup_sha256": old_sha,
                    "backup_size": old_size,
                    "backup_at": backup_at,
                    "action": "updated",
                })
                manifest["targets"].append(rec)
                print("[sync-acp-remote] updated   %s (%s -> %s, backup=%s)"
                      % (rel, old_sha[:12], new_sha[:12], backup_path))
            if not args.dry_run:
                atomic_write_json(manifest_path, manifest)
        except Exception:
            # 本次已替换的文件按逆序从备份原子恢复；未完成的目标保持不变。
            for target, backup_path in reversed(replaced):
                try:
                    atomic_install(backup_path, target)
                    print("[sync-acp-remote] rollback-on-error restored %s" % target,
                          file=sys.stderr)
                except Exception as exc:  # pragma: no cover - 极端 IO 失败
                    print("[sync-acp-remote] rollback-on-error FAILED %s: %s"
                          % (target, exc), file=sys.stderr)
            raise
    finally:
        shutil.rmtree(tmp_dir, ignore_errors=True)

    if args.dry_run:
        would = sum(1 for t in manifest["targets"] if t["action"] == "would_update")
        unchanged = sum(1 for t in manifest["targets"] if t["action"] == "unchanged")
        print("[sync-acp-remote] dry-run plan targets=%d would_update=%d unchanged=%d manifest=%s"
              % (len(manifest["targets"]), would, unchanged, manifest_path))
        return 0
    updated = sum(1 for t in manifest["targets"] if t["action"] == "updated")
    print("[sync-acp-remote] manifest=%s updated=%d unchanged=%d"
          % (manifest_path, updated, len(manifest["targets"]) - updated))
    return 0


def restore_target(record: dict) -> None:
    backup = Path(record["backup"])
    target = Path(record["path"])
    if not backup.is_file():
        raise SyncError("回滚备份缺失: %s" % backup)
    if sha256_file(backup) != record.get("backup_sha256") or file_size(backup) != record.get("backup_size"):
        raise SyncError("回滚备份校验失败（sha256/大小与 manifest 不符）: %s" % backup)
    atomic_install(backup, target)
    if record.get("old_sha256") and (sha256_file(target) != record["old_sha256"]
                                     or file_size(target) != record.get("old_size")):
        raise SyncError("回滚后目标校验失败: %s" % target)


def run_rollback(args: argparse.Namespace) -> int:
    manifest_path = Path(args.rollback).expanduser()
    if not manifest_path.is_file():
        raise SyncError("manifest 不存在: %s" % manifest_path)
    try:
        manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
    except (OSError, ValueError) as exc:
        raise SyncError("manifest 解析失败 %s: %s" % (manifest_path, exc))
    if manifest.get("schema") != SCHEMA:
        raise SyncError("不支持的 manifest schema: %r" % manifest.get("schema"))

    image = manifest.get("image") or {}
    image_ref = image.get("ref") or ""
    prev_id = image.get("previous_id") or ""
    new_id = image.get("new_id") or ""
    plan = [t for t in manifest.get("targets", []) if t.get("action") == "updated"]

    # 先完整预检（备份 sha/大小、旧镜像 ID 存在），再落地修改。
    for rec in plan:
        backup = Path(rec.get("backup") or "")
        if not rec.get("backup") or not backup.is_file():
            raise SyncError("回滚备份缺失: %s" % backup)
        if sha256_file(backup) != rec.get("backup_sha256") or file_size(backup) != rec.get("backup_size"):
            raise SyncError("回滚备份校验失败: %s" % backup)

    docker = Docker(args.docker)
    need_image_tag = bool(image_ref and prev_id and prev_id != new_id)
    if need_image_tag:
        try:
            got = docker.image_id(prev_id)
        except SyncError as exc:
            raise SyncError("旧镜像不存在，拒绝半回滚: %s" % exc)
        if got and got != prev_id:
            raise SyncError("旧镜像 ID 解析不一致: want %s got %s" % (prev_id, got))

    if args.dry_run:
        print("[rollback-acp-remote] dry-run=1 preflight OK (no files/tags changed)")
        for rec in reversed(plan):
            print("[rollback-acp-remote] would_restore %s sha256=%s"
                  % (rec["path"], rec["old_sha256"][:12]))
        if need_image_tag:
            print("[rollback-acp-remote] would_tag %s -> %s" % (image_ref, prev_id))
        elif image_ref and not prev_id:
            print("[rollback-acp-remote] WARN: manifest 未记录旧镜像 ID，跳过镜像回滚",
                  file=sys.stderr)
        else:
            print("[rollback-acp-remote] image %s 无需回滚" % image_ref)
        print("[rollback-acp-remote] dry-run done manifest=%s targets=%d image_tag=%s"
              % (manifest_path, len(plan), "would_restore" if need_image_tag else "unchanged"))
        return 0

    for rec in reversed(plan):
        restore_target(rec)
        print("[rollback-acp-remote] restored %s sha256=%s"
              % (rec["path"], rec["old_sha256"][:12]))

    if need_image_tag:
        docker.tag(prev_id, image_ref)
        if docker.image_id(image_ref) != prev_id:
            raise SyncError("镜像标签回滚校验失败: %s != %s" % (image_ref, prev_id))
        print("[rollback-acp-remote] image %s -> %s" % (image_ref, prev_id))
    elif image_ref and not prev_id:
        print("[rollback-acp-remote] WARN: manifest 未记录旧镜像 ID，跳过镜像回滚",
              file=sys.stderr)
    else:
        print("[rollback-acp-remote] image %s 无需回滚" % image_ref)

    print("[rollback-acp-remote] done manifest=%s targets=%d image_tag=%s"
          % (manifest_path, len(plan), "restored" if need_image_tag else "unchanged"))
    return 0


def build_parser() -> argparse.ArgumentParser:
    ap = argparse.ArgumentParser(description=__doc__,
                                 formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--image", default=os.environ.get("ACP_SYNC_IMAGE", DEFAULT_IMAGE),
                    help="含 /usr/local/bin/acp-remote 的控制面镜像（默认 %(default)s）")
    ap.add_argument("--cache-root", default=str(default_cache_root()),
                    help="codeg acp-binaries 根目录（默认 %(default)s）")
    ap.add_argument("--backup-root", default=str(default_backup_root()),
                    help="旧二进制备份根目录（默认 %(default)s）")
    ap.add_argument("--agent", action="append", default=[],
                    help="指定 remote agent（可重复；默认自动发现所有含 acp-remote 的 agent，含 pi-remote）")
    ap.add_argument("--platform", default=DEFAULT_PLATFORM,
                    help="平台目录名（默认 %(default)s）")
    ap.add_argument("--docker", default=os.environ.get("ACP_SYNC_DOCKER", "docker"),
                    help="docker 命令（可含 sudo，如 'sudo docker'；默认 %(default)s）")
    ap.add_argument("--manifest-out", default=None,
                    help="唯一 manifest 输出路径（也可用环境变量 ACP_SYNC_MANIFEST）")
    ap.add_argument("--previous-image-id",
                    default=os.environ.get("ACP_SYNC_PREVIOUS_IMAGE_ID", ""),
                    help="部署前旧镜像 ID；回滚时把 image ref 标签切回它")
    ap.add_argument("--rollback", metavar="MANIFEST",
                    help="按 manifest 回滚 acp-remote 缓存二进制与镜像标签")
    ap.add_argument("--dry-run", action="store_true",
                    help="只预检并打印计划，不修改缓存二进制/manifest/镜像标签")
    return ap


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    try:
        if args.rollback:
            return run_rollback(args)
        return run_sync(args)
    except SyncError as exc:
        print("[sync-acp-remote] ERROR: %s" % exc, file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
