#!/usr/bin/python3
"""staged git 凭据的作用域门禁 + 指纹对账（LANE-GITCRED-HYGIENE-20261214）。

背景（docs/lane-gitcred-internal-20261214.md §0/§3A 的 P0 + Step1-2）：
今天的 staged 凭据（`/work/gitcred-stage/.git-credentials`，0600）是"整文件搬运"，
与"这次任务该推哪个仓/哪个分支"没有绑定；门禁只看"非空 + ls-remote rc=0"，
换成别人的凭据也能过；bootstrap 还会再复制一份到 `~/.config/git/credentials`，
租约死亡不清理。relay 侧虽有"staged 凭据指纹对账"（`CredentialGuard` /
`verify_staged_credential`），但默认关闭、只认环境变量、没有生产接线。

本模块只做三件事，输出一律不含凭据值：
  1. 指纹对账：issue 时记 sha256 + 来源 + repo/branch 作用域 + 到期时间；
     verify 时逐项比对，不一致 / 过期 / 作用域不符一律拒绝（fail-closed）。
  2. helper 作用域化：渲染 `credential.<url>.helper`（单仓，可选单分支）+
     `credential.useHttpPath=true`，并清掉全局兜底 helper。
  3. scrub：单副本（只保留 staged 那一份）、起手清历史残留、会话结束 scrub，
     并自证"没有副本残留"（residual 列表为空）。

铁律：
  - 任何输出（审计行 / 异常 / CLI JSON）只含 sha256 / 字节数 / 权限位 / 路径，
    绝不含凭据值；
  - 不读凭据文件"以外"的东西，也不做任何网络请求；
  - 不删除白名单之外的路径（scrub 只动"已知副本候选 + 显式扫描根里的
    *credentials* 文件"）。

声明文件（relay 生产接线读同一份，schema version 1）：
  ~/.local/state/bridge/gitcred-fingerprint.json  (0600)
  {
    "version": 1,
    "source": "/work/gitcred-stage/.git-credentials",
    "sha256": "<hex>",
    "bytes": 128,
    "mode": "0600",
    "repo": "stickland1101/bridge",
    "branch": "fix/xxx",            # 单分支模式；"*" = 该仓任意分支
    "host": "github.com",
    "issued_at": "2026-12-14T00:00:00Z",
    "max_age_s": 28800,
    "expires_at": "2026-12-14T08:00:00Z"
  }

CLI：
  gitcred_guard.py fingerprint   --staged <path>
  gitcred_guard.py issue         --staged <path> --repo <owner/name> [--branch <b>]
  gitcred_guard.py verify        [--staged <path>] [--decl <file>] [--now <iso>]
  gitcred_guard.py scrub         [--staged <path>] [--dry-run] [--scan-root <dir>]...
  gitcred_guard.py end-session   [--staged <path>] [--gitconfig <path>]... [--dry-run]
  gitcred_guard.py render-gitconfig --staged <path> --repo <owner/name> [--branch <b>]
"""
from __future__ import annotations

import argparse
import hashlib
import hmac
import json
import os
import re
import stat
import sys
import tempfile
from datetime import datetime, timedelta, timezone

STATE_DIR_ENV = "BRIDGE_STATE_DIR"
# 副本候选：环境里给了 GITCRED_COPY_CANDIDATES（os.pathsep 分隔）就**整体覆盖**
# 默认候选。测试与非常规布局必须用它，避免测试去删宿主上真实存在的副本。
COPY_CANDIDATES_ENV = "GITCRED_COPY_CANDIDATES"
# 可选：控制面签名密钥（0600 文件，内容即 HMAC key）。配了就要求声明带 sig，
# 于是"换掉 staged 凭据 + 重写一份自洽声明"也过不了门禁（签名只认控制面）。
HMAC_KEY_ENV = "GITCRED_HMAC_KEY_FILE"
DEFAULT_STATE_DIR = os.path.join(os.path.expanduser("~"), ".local/state/bridge")
DECL_NAME = "gitcred-fingerprint.json"
AUDIT_NAME = "gitcred-audit.jsonl"
DEFAULT_STAGED = "/work/gitcred-stage/.git-credentials"
DECL_VERSION = 1
DEFAULT_MAX_AGE_S = 8 * 3600  # 租约寿命量级；P1 的 1h token 会更短
REPO_RE = re.compile(r"^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$")
BRANCH_RE = re.compile(r"^(?:\*|[A-Za-z0-9._/*+-]+)$")

# 已知的历史/并行副本候选（只这些路径会被 scrub 直接删除）。
COPY_CANDIDATES = (
    "~/.config/git/credentials",
    "~/.git-credentials",
    "~/.git-credential",
    "~/.config/git/.git-credentials",
    "/root/.config/git/credentials",
    "/root/.git-credentials",
    "/tmp/.config/git/credentials",
    "/tmp/.git-credentials",
    "/work/.git-credentials",
    "/work/credstage/.git-credentials",
    "/work/gitcred-stage-legacy/.git-credentials",
    "/home/collin/.git-credentials",
)


# --------------------------------------------------------------------------- utils

def _now(now=None):
    if now is None:
        return datetime.now(timezone.utc).replace(microsecond=0)
    if isinstance(now, datetime):
        return now.astimezone(timezone.utc)
    return parse_iso(str(now))


def parse_iso(text):
    raw = str(text).strip()
    if raw.endswith("Z"):
        raw = raw[:-1] + "+00:00"
    dt = datetime.fromisoformat(raw)
    if dt.tzinfo is None:
        dt = dt.replace(tzinfo=timezone.utc)
    return dt.astimezone(timezone.utc)


def iso(dt):
    return dt.astimezone(timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z")


def state_dir(explicit=None):
    return os.path.abspath(
        explicit or os.environ.get(STATE_DIR_ENV) or DEFAULT_STATE_DIR)


def decl_path(state=None, explicit=None):
    return os.path.abspath(explicit or os.path.join(state_dir(state), DECL_NAME))


def fingerprint(path):
    """只读地算指纹与元数据；不返回、不打印内容。"""
    path = os.path.abspath(path)
    st = os.stat(path)
    digest = hashlib.sha256()
    with open(path, "rb") as fh:
        for chunk in iter(lambda: fh.read(1 << 16), b""):
            digest.update(chunk)
    return {
        "source": path,
        "sha256": digest.hexdigest(),
        "bytes": st.st_size,
        "mode": "%04o" % stat.S_IMODE(st.st_mode),
        "mtime": iso(datetime.fromtimestamp(st.st_mtime, timezone.utc)),
    }


def audit(kind, state=None, **fields):
    """审计行：只有指纹/路径/决定，没有凭据值；写失败不阻塞主流程。"""
    if os.environ.get("GITCRED_AUDIT_DISABLE", "").strip():
        return None
    directory = state_dir(state)
    try:
        os.makedirs(directory, mode=0o700, exist_ok=True)
        path = os.path.join(directory, AUDIT_NAME)
        rec = {"ts": iso(datetime.now(timezone.utc)), "kind": kind}
        for key, value in fields.items():
            if value is not None:
                rec[key] = value
        line = json.dumps(rec, ensure_ascii=False, sort_keys=True)
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600)
        try:
            os.write(fd, (line + "\n").encode())
        finally:
            os.close(fd)
        return rec
    except Exception as exc:  # 审计不是主路径，失败只警告
        print("warning: gitcred audit write failed: %s" % exc, file=sys.stderr)
        return None


# --------------------------------------------------------------------------- decl

def read_hmac_key(path=None):
    """读签名密钥（只用于本地 HMAC；不打印、不写日志）。"""
    target = path or os.environ.get(HMAC_KEY_ENV, "").strip()
    if not target:
        return None
    with open(os.path.abspath(os.path.expanduser(target)), "rb") as fh:
        key = fh.read().strip()
    if not key:
        raise ValueError("hmac-key-empty: %s" % target)
    return key


def decl_message(decl):
    """签名覆盖的规范化内容：来源/指纹/作用域/到期（换任一项都要重签）。"""
    return "|".join([
        "gitcred-decl-v1",
        os.path.abspath(str(decl.get("source") or "")),
        str(decl.get("sha256") or "").strip().lower(),
        str(decl.get("repo") or "").strip(),
        str(decl.get("branch") or "*").strip(),
        str(decl.get("expires_at") or "").strip(),
    ])


def sign_declaration(decl, key):
    return hmac.new(key, decl_message(decl).encode(), hashlib.sha256).hexdigest()


def verify_signature(decl, key):
    """配了密钥就必须验签；缺失/不符都拒（不静默降级成"只看指纹"）。"""
    if not key:
        return None
    want = sign_declaration(decl, key)
    got = str(decl.get("sig") or "").strip().lower()
    if not got:
        return ("credential-signature-missing", "",
                "declaration has no signature but the control plane key is configured")
    if not hmac.compare_digest(got, want):
        return ("credential-signature-invalid", got,
                "signature does not cover this source/sha256/scope/expiry")
    return None


def build_declaration(staged_path, repo, branch=None, host="github.com",
                      max_age_s=DEFAULT_MAX_AGE_S, now=None, hmac_key=None):
    """签发：算出声明 dict（不落盘）。校验失败抛 ValueError（带 code）。"""
    if not REPO_RE.match(str(repo or "")):
        raise ValueError("repo-scope-invalid: expected owner/name, got %r" % (repo,))
    branch = "*" if branch in (None, "", "*") else str(branch)
    if not BRANCH_RE.match(branch):
        raise ValueError("branch-scope-invalid: %r" % (branch,))
    try:
        max_age = int(max_age_s)
    except Exception:
        raise ValueError("max-age-invalid: %r" % (max_age_s,))
    if max_age <= 0:
        raise ValueError("max-age-invalid: must be > 0")
    if not os.path.exists(staged_path):
        raise ValueError("credential-missing: %s" % os.path.abspath(staged_path))
    fp = fingerprint(staged_path)
    if fp["bytes"] <= 0:
        raise ValueError("credential-empty: %s" % fp["source"])
    issued = _now(now)
    decl = {
        "version": DECL_VERSION,
        "source": fp["source"],
        "sha256": fp["sha256"],
        "bytes": fp["bytes"],
        "mode": fp["mode"],
        "repo": str(repo),
        "branch": branch,
        "host": str(host or "github.com"),
        "issued_at": iso(issued),
        "max_age_s": max_age,
        "expires_at": iso(issued + timedelta(seconds=max_age)),
    }
    if hmac_key:
        decl["sig"] = sign_declaration(decl, hmac_key)
    return decl


def write_declaration(decl, state=None, path=None):
    """原子写 0600 声明文件（目录 0700）。"""
    target = decl_path(state, path)
    os.makedirs(os.path.dirname(target), mode=0o700, exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix=".gitcred-decl-", dir=os.path.dirname(target))
    try:
        os.fchmod(fd, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            json.dump(decl, fh, ensure_ascii=False, sort_keys=True, indent=2)
            fh.write("\n")
        os.replace(tmp, target)
    except Exception:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise
    audit("issue", state, decl=target, source=decl.get("source"),
          sha256=decl.get("sha256"), repo=decl.get("repo"),
          branch=decl.get("branch"), expires_at=decl.get("expires_at"))
    return target


def load_declaration(path):
    """读声明；任何形态问题都返回 violations（fail-closed），不猜。"""
    out = []
    try:
        with open(path, "r", encoding="utf-8") as fh:
            decl = json.load(fh)
    except FileNotFoundError:
        return None, [("credential-declaration-missing", os.path.abspath(path),
                       "declaration file does not exist")]
    except Exception as exc:
        return None, [("credential-declaration-unreadable", os.path.abspath(path),
                       "cannot parse declaration: %s" % exc)]
    if not isinstance(decl, dict):
        return None, [("credential-declaration-invalid", os.path.abspath(path),
                       "declaration is not a JSON object")]
    if decl.get("version") != DECL_VERSION:
        out.append(("credential-declaration-version", os.path.abspath(path),
                    "unsupported version %r" % (decl.get("version"),)))
    for field in ("source", "sha256", "repo"):
        if not str(decl.get(field) or "").strip():
            out.append(("credential-declaration-invalid", os.path.abspath(path),
                        "missing required field %s" % field))
    sha = str(decl.get("sha256") or "").strip().lower()
    if sha and not re.fullmatch(r"[0-9a-f]{64}", sha):
        out.append(("credential-declaration-invalid", os.path.abspath(path),
                    "sha256 is not 64 hex chars"))
    return decl, out


# --------------------------------------------------------------------------- verify

def verify(staged_path, decl, now=None, state=None, audit_decision=True,
           hmac_key=None):
    """门禁核心：指纹 + 来源 + 作用域 + 到期 + 权限。返回 violations（空=放行）。

    每次判定都写一行审计（kind=verify，只有 sha256/路径/判定）。
    """
    violations = _verify(staged_path, decl, now, hmac_key)
    if audit_decision:
        audit("verify", state,
              source=(decl or {}).get("source") if isinstance(decl, dict) else None,
              sha256=(decl or {}).get("sha256") if isinstance(decl, dict) else None,
              repo=(decl or {}).get("repo") if isinstance(decl, dict) else None,
              branch=(decl or {}).get("branch") if isinstance(decl, dict) else None,
              ok=not violations, violations=[v[0] for v in violations])
    return violations


def _verify(staged_path, decl, now=None, hmac_key=None):
    violations = []
    if not isinstance(decl, dict):
        return [("credential-declaration-missing", "", "no declaration loaded")]
    staged_path = os.path.abspath(staged_path or decl.get("source") or DEFAULT_STAGED)
    want_source = os.path.abspath(str(decl.get("source") or ""))
    want_sha = str(decl.get("sha256") or "").strip().lower()
    if not want_source or not want_sha:
        violations.append(("credential-declaration-invalid", staged_path,
                           "declared source/sha256 is empty"))
    sig = verify_signature(decl, hmac_key)
    if sig:
        violations.append(sig)
    try:
        actual = fingerprint(staged_path)
    except FileNotFoundError:
        return violations + [("credential-missing", staged_path,
                              "staged credential does not exist")]
    except Exception as exc:
        return violations + [("credential-unreadable", staged_path,
                              "cannot read staged credential: %s" % exc)]
    if actual["source"] != want_source:
        violations.append(("credential-source-mismatch", actual["source"],
                           "declared source=%s actual=%s" % (want_source, actual["source"])))
    if want_sha and actual["sha256"] != want_sha:
        violations.append(("credential-fingerprint-mismatch", actual["sha256"],
                           "declared sha256=%s actual=%s" % (want_sha, actual["sha256"])))
    # 换凭据不能蒙混过关的前提：必须声明作用域（单仓），否则视为声明无效。
    repo = str(decl.get("repo") or "").strip()
    if not REPO_RE.match(repo):
        violations.append(("credential-scope-missing", str(decl.get("repo") or ""),
                           "declaration must name exactly one repo (owner/name)"))
    branch = str(decl.get("branch") or "").strip()
    if branch and not BRANCH_RE.match(branch):
        violations.append(("credential-scope-invalid", branch, "branch scope is malformed"))
    expires = str(decl.get("expires_at") or "").strip()
    try:
        if not expires:
            raise ValueError("empty")
        if _now(now) >= parse_iso(expires):
            violations.append(("credential-expired", expires,
                               "declaration expired at %s" % expires))
    except Exception as exc:
        violations.append(("credential-expiry-invalid", expires,
                           "cannot parse expires_at: %s" % exc))
    mode = actual["mode"]
    if int(mode, 8) & 0o077:
        violations.append(("credential-mode-too-open", mode,
                           "staged credential must not be group/other readable"))
    if actual["bytes"] <= 0:
        violations.append(("credential-empty", actual["source"], "staged credential is empty"))
    return violations


def check_repo_allowed(decl, repo, branch=None):
    """工具调用时按声明核对"这次要动的仓/分支"。"""
    want_repo = str((decl or {}).get("repo") or "").strip()
    if not want_repo:
        return ("credential-scope-missing", "credential.repo", str(repo or ""),
                "declaration has no repo scope")
    if str(repo or "").strip().lower() != want_repo.lower():
        return ("credential-scope-mismatch", "credential.repo", str(repo or ""),
                "repo %r is outside declared scope %r" % (repo, want_repo))
    want_branch = str((decl or {}).get("branch") or "*").strip()
    if branch and want_branch not in ("", "*") and str(branch) != want_branch:
        return ("credential-scope-mismatch", "credential.branch", str(branch),
                "branch %r is outside declared scope %r" % (branch, want_branch))
    return None


# --------------------------------------------------------------------------- helper

def render_scoped_gitconfig(staged_path, repo, branch=None, host="github.com"):
    """单仓（可选单分支）helper：只对声明的 URL 应答，全局兜底清空。"""
    if not REPO_RE.match(str(repo or "")):
        raise ValueError("repo-scope-invalid: %r" % (repo,))
    host = str(host or "github.com")
    helper = "store --file=%s" % os.path.abspath(staged_path)
    lines = [
        "# LANE-GITCRED-HYGIENE-20261214: 作用域化 helper（单仓/单分支，单副本）。",
        "# 全局兜底必须先清空：否则任何 host/路径都能问出 staged 凭据。",
        '[credential]',
        '\tuseHttpPath = true',
        '\thelper =',
        '',
        '[credential "https://%s/%s"]' % (host, repo),
        '\thelper = "%s"' % helper,
    ]
    if branch and branch not in ("", "*"):
        lines += [
            '',
            '# 单分支模式：仅记录，helper 协议无分支概念，推送前由门禁比对。',
            '# branch = %s' % branch,
        ]
    return "\n".join(lines) + "\n"


def strip_helper_blocks(text, staged_path):
    """从 .gitconfig 文本里去掉引用 staged 凭据的 credential section。"""
    staged = os.path.abspath(staged_path)
    out, buf = [], []
    keep = True
    for line in text.splitlines():
        stripped = line.strip()
        if stripped.startswith("["):
            if buf and keep:
                out.extend(buf)
            buf = [line]
            keep = not stripped.lower().startswith("[credential")
            continue
        buf.append(line)
        if staged in line:
            keep = False
    if buf and keep:
        out.extend(buf)
    while out and not out[-1].strip():
        out.pop()
    return ("\n".join(out) + "\n") if out else ""


def install_gitconfig(gitconfig_path, staged_path, repo, branch=None, host="github.com"):
    """写作用域化 .gitconfig（保留非 credential 段），返回写入路径。"""
    target = os.path.abspath(gitconfig_path)
    existing = ""
    try:
        with open(target, "r", encoding="utf-8") as fh:
            existing = fh.read()
    except FileNotFoundError:
        existing = ""
    body = strip_helper_blocks(existing, staged_path).rstrip("\n")
    block = render_scoped_gitconfig(staged_path, repo, branch, host)
    text = (body + "\n\n" + block) if body else block
    os.makedirs(os.path.dirname(target) or ".", exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix=".gitconfig-", dir=os.path.dirname(target) or ".")
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write(text)
        os.replace(tmp, target)
    except Exception:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise
    

# --------------------------------------------------------------------------- scrub

def copy_candidates(staged_path=None):
    """副本候选（白名单；只删这些 + 显式扫描根里的 *credential* 文件）。"""
    keep = os.path.abspath(staged_path or DEFAULT_STAGED)
    override = os.environ.get(COPY_CANDIDATES_ENV, "").strip()
    if override:
        items = []
        for raw in override.split(os.pathsep):
            if raw.strip():
                items.append(os.path.abspath(os.path.expanduser(raw.strip())))
    else:
        items = [os.path.abspath(os.path.expanduser(raw)) for raw in COPY_CANDIDATES]
    extra = os.environ.get("GITCRED_EXTRA_COPY_CANDIDATES", "")
    for raw in re.split(r"[,\n]", extra):
        if raw.strip():
            items.append(os.path.abspath(os.path.expanduser(raw.strip())))
    out, seen = [], set()
    for item in items:
        if item in seen or item == keep:
            continue
        seen.add(item)
        out.append(item)
    return out


def _looks_like_credential(path):
    name = os.path.basename(path)
    if name in (".git-credentials", "git-credentials"):
        return True
    return name == "credentials" and os.path.basename(os.path.dirname(path)) == "git"


def residual_copies(staged_path=None, scan_roots=None, max_depth=4):
    """找剩余副本：白名单候选 + 扫描根里形如凭据文件的路径（不含 keep）。"""
    keep = os.path.abspath(staged_path or DEFAULT_STAGED)
    found, seen = [], set()

    def add(path):
        path = os.path.abspath(path)
        if path == keep or path in seen:
            return
        seen.add(path)
        if os.path.isfile(path) or os.path.islink(path):
            found.append(path)

    for cand in copy_candidates(keep):
        add(cand)
    roots = scan_roots or [r for r in os.environ.get("GITCRED_SCAN_ROOTS", "").split(os.pathsep) if r]
    for root in roots:
        root = os.path.abspath(os.path.expanduser(root))
        if not os.path.isdir(root):
            continue
        base_depth = root.rstrip(os.sep).count(os.sep)
        for dirpath, dirnames, filenames in os.walk(root, followlinks=False):
            depth = dirpath.rstrip(os.sep).count(os.sep) - base_depth
            if depth >= max_depth:
                dirnames[:] = []
            dirnames[:] = [d for d in dirnames if d not in (".git", "node_modules")]
            for name in filenames:
                candidate = os.path.join(dirpath, name)
                if _looks_like_credential(candidate):
                    add(candidate)
    return found


def scrub(staged_path=None, scan_roots=None, dry_run=False, state=None):
    """起手/会话中 scrub：删副本，保留唯一的 staged 文件，自证无残留。"""
    keep = os.path.abspath(staged_path or DEFAULT_STAGED)
    removed, errors = [], []
    for path in residual_copies(keep, scan_roots):
        if dry_run:
            removed.append(path)
            continue
        try:
            os.unlink(path)
            removed.append(path)
        except OSError as exc:
            errors.append({"path": path, "error": str(exc)})
    left = residual_copies(keep, scan_roots)
    report = {
        "kept": keep,
        "removed": removed,
        "errors": errors,
        "residual": left,
        "ok": not left and not errors,
        "dry_run": bool(dry_run),
    }
    audit("scrub", state, kept=keep, removed=len(removed), residual=left,
          errors=len(errors), dry_run=bool(dry_run))
    return report


def end_session(staged_path=None, gitconfigs=None, scan_roots=None,
                dry_run=False, state=None):
    """会话结束 scrub：删 staged + 声明 + 副本，并清掉 gitconfig 里的 helper。"""
    staged = os.path.abspath(staged_path or DEFAULT_STAGED)
    state_path = decl_path(state)
    removed, errors = [], []
    base = scrub(staged, scan_roots, dry_run=dry_run, state=state)
    removed.extend(base["removed"])
    errors.extend(base["errors"])
    for target in (staged, state_path):
        if not os.path.exists(target):
            continue
        if dry_run:
            removed.append(target)
            continue
        try:
            os.unlink(target)
            removed.append(target)
        except OSError as exc:
            errors.append({"path": target, "error": str(exc)})
    touched = []
    for cfg in (gitconfigs or []):
        cfg = os.path.abspath(os.path.expanduser(cfg))
        try:
            with open(cfg, "r", encoding="utf-8") as fh:
                text = fh.read()
        except FileNotFoundError:
            continue
        except OSError as exc:
            errors.append({"path": cfg, "error": str(exc)})
            continue
        if staged not in text:
            continue
        new = strip_helper_blocks(text, staged)
        if dry_run:
            touched.append(cfg)
            continue
        try:
            with open(cfg, "w", encoding="utf-8") as fh:
                fh.write(new)
            touched.append(cfg)
        except OSError as exc:
            errors.append({"path": cfg, "error": str(exc)})
    residual = [p for p in (staged, state_path) if os.path.exists(p)]
    report = {
        "staged": staged,
        "declaration": state_path,
        "removed": removed,
        "gitconfigs_stripped": touched,
        "errors": errors,
        "residual": residual,
        "ok": not residual and not errors and not base["residual"],
        "dry_run": bool(dry_run),
    }
    audit("session-end", state, staged=staged, removed=len(removed),
          residual=residual, errors=len(errors), dry_run=bool(dry_run))
    return report


# --------------------------------------------------------------------------- CLI

def _print(obj):
    print(json.dumps(obj, ensure_ascii=False, sort_keys=True, indent=2))


def main(argv=None):
    ap = argparse.ArgumentParser(description="staged git 凭据门禁（指纹/作用域/scrub）")
    ap.add_argument("--state-dir", default=None, help="声明与审计所在目录（默认 $BRIDGE_STATE_DIR）")
    sub = ap.add_subparsers(dest="cmd", required=True)

    p = sub.add_parser("fingerprint")
    p.add_argument("--staged", default=DEFAULT_STAGED)

    p = sub.add_parser("issue")
    p.add_argument("--staged", default=DEFAULT_STAGED)
    p.add_argument("--repo", required=True)
    p.add_argument("--branch", default=None)
    p.add_argument("--host", default="github.com")
    p.add_argument("--max-age-s", type=int, default=DEFAULT_MAX_AGE_S)
    p.add_argument("--hmac-key-file", default=None,
                   help="控制面签名密钥（默认 $GITCRED_HMAC_KEY_FILE）")
    p.add_argument("--decl", default=None)
    p.add_argument("--gitconfig", default=None, help="同时写入作用域化 .gitconfig")

    p = sub.add_parser("verify")
    p.add_argument("--staged", default=None)
    p.add_argument("--decl", default=None)
    p.add_argument("--now", default=None)
    p.add_argument("--hmac-key-file", default=None)

    p = sub.add_parser("scrub")
    p.add_argument("--staged", default=DEFAULT_STAGED)
    p.add_argument("--scan-root", action="append", default=None)
    p.add_argument("--dry-run", action="store_true")

    p = sub.add_parser("end-session")
    p.add_argument("--staged", default=DEFAULT_STAGED)
    p.add_argument("--gitconfig", action="append", default=None)
    p.add_argument("--scan-root", action="append", default=None)
    p.add_argument("--dry-run", action="store_true")

    p = sub.add_parser("render-gitconfig")
    p.add_argument("--staged", default=DEFAULT_STAGED)
    p.add_argument("--repo", required=True)
    p.add_argument("--branch", default=None)
    p.add_argument("--host", default="github.com")

    args = ap.parse_args(argv)

    if args.cmd == "fingerprint":
        _print(fingerprint(args.staged))
        return 0
    if args.cmd == "issue":
        try:
            key = read_hmac_key(args.hmac_key_file)
            decl = build_declaration(args.staged, args.repo, args.branch, args.host,
                                     args.max_age_s, hmac_key=key)
        except ValueError as exc:
            _print({"ok": False, "violations": [str(exc)]})
            return 2
        target = write_declaration(decl, args.state_dir, args.decl)
        if args.gitconfig:
            install_gitconfig(args.gitconfig, decl["source"], decl["repo"],
                              decl["branch"], decl["host"])
        _print({"ok": True, "declaration": target, **decl})
        return 0
    if args.cmd == "verify":
        target = decl_path(args.state_dir, args.decl)
        decl, violations = load_declaration(target)
        staged = args.staged or (decl or {}).get("source") or DEFAULT_STAGED
        violations = violations + verify(staged, decl, args.now, state=args.state_dir,
                                        hmac_key=read_hmac_key(args.hmac_key_file))
        _print({"ok": not violations, "staged": os.path.abspath(staged),
                "violations": [{"code": v[0], "value": v[1], "detail": v[2]}
                               for v in violations]})
        return 0 if not violations else 1
    if args.cmd == "scrub":
        report = scrub(args.staged, args.scan_root, args.dry_run, args.state_dir)
        _print(report)
        return 0 if report["ok"] or args.dry_run else 1
    if args.cmd == "end-session":
        report = end_session(args.staged, args.gitconfig, args.scan_root,
                             args.dry_run, args.state_dir)
        _print(report)
        return 0 if report["ok"] or args.dry_run else 1
    if args.cmd == "render-gitconfig":
        sys.stdout.write(render_scoped_gitconfig(args.staged, args.repo,
                                                 args.branch, args.host))
        return 0
    return 2


if __name__ == "__main__":
    try:
        sys.exit(main())
    except BrokenPipeError:  # `| head` 之类提前关管道时安静退出
        os._exit(0)
