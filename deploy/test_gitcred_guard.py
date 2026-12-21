"""探针：staged 凭据作用域门禁 + 指纹对账 + scrub（LANE-GITCRED-HYGIENE-20261214）。

覆盖内部调研文档 docs/lane-gitcred-internal-20261214.md 的 Step1-2：
  - 指纹对账接线：匹配放行 / 换包拒绝 / 换源拒绝 / 未签发时惰性；
  - 作用域：单仓 + 可选单分支，越界拒绝；声明缺 repo 视为无效声明；
  - 寿命：声明到期即拒绝；
  - helper 作用域化：`credential.<url>.helper` + `useHttpPath` + 全局兜底清空；
  - scrub：副本删干净、只剩唯一 staged 一份、会话结束删 staged+声明；
  - 审计：行里有 sha256/路径/判定，**没有**凭据值。

凭据内容全部是测试占位串（fake-credential-vN），不含任何真实值；
真值永不进入本文件、日志或被打印。
"""
import importlib.util
import json
import os
import stat
import sys
import tempfile
import traceback

HERE = os.path.dirname(os.path.abspath(__file__))
LANE_TMP = tempfile.mkdtemp(prefix="lane-gitcred-hygiene-")
# 全部状态/审计都落临时目录：本测试绝不碰宿主的 state 与凭据副本。
os.environ["BRIDGE_STATE_DIR"] = os.path.join(LANE_TMP, "state")
sys.path.insert(0, HERE)

spec = importlib.util.spec_from_file_location("gitcred_guard",
                                              os.path.join(HERE, "gitcred_guard.py"))
g = importlib.util.module_from_spec(spec)
spec.loader.exec_module(g)

fails = []


def check(name, cond, detail=""):
    print(("PASS " if cond else "FAIL ") + name + ("" if cond else " :: " + str(detail)))
    if not cond:
        fails.append(name)


def codes(violations):
    return [v[0] for v in violations]


def make(tmp, name, content, mode=0o600):
    path = os.path.join(tmp, name)
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as fh:
        fh.write(content)
    os.chmod(path, mode)
    return path


# ---------------------------------------------------------------- 1. 指纹对账
work = os.path.join(LANE_TMP, "work")
state = os.path.join(LANE_TMP, "state")
staged = make(work, "gitcred-stage/.git-credentials",
              "https://fake-user:fake-credential-v1@github.com\n")

decl = g.build_declaration(staged, "stickland1101/bridge", "fix/lane-test",
                           max_age_s=3600)
check("issue-shape-no-secret",
      decl["sha256"] and "fake-credential" not in json.dumps(decl),
      json.dumps(decl))
check("issue-scope-single-repo", decl["repo"] == "stickland1101/bridge"
      and decl["branch"] == "fix/lane-test")
decl_path = g.write_declaration(decl, state)
check("decl-mode-0600", stat.S_IMODE(os.stat(decl_path).st_mode) == 0o600,
      oct(stat.S_IMODE(os.stat(decl_path).st_mode)))

loaded, load_v = g.load_declaration(decl_path)
check("decl-load-ok", loaded is not None and load_v == [], load_v)
check("verify-match-allows", g.verify(staged, loaded) == [],
      g.verify(staged, loaded))

# 换包：同一个路径换内容 -> 指纹不符拒绝。
make(work, "gitcred-stage/.git-credentials",
     "https://attacker:fake-credential-v2@github.com\n")
v = g.verify(staged, loaded)
check("verify-swapped-content-rejected",
      "credential-fingerprint-mismatch" in codes(v), v)

# 换源：内容还对但换了路径 -> 来源不符拒绝。
other = make(work, "elsewhere/.git-credentials", "https://fake-user:fake-credential-v1@github.com\n")
v = g.verify(other, loaded)
check("verify-swapped-source-rejected", "credential-source-mismatch" in codes(v), v)

# 恢复正确内容：放行（证明拒绝不是"一律拒"）。
make(work, "gitcred-stage/.git-credentials",
     "https://fake-user:fake-credential-v1@github.com\n")
check("verify-restored-allows", g.verify(staged, loaded) == [], g.verify(staged, loaded))

# 文件消失 -> credential-missing。
os.unlink(staged)
v = g.verify(staged, loaded)
check("verify-missing-rejected", codes(v) == ["credential-missing"], v)
make(work, "gitcred-stage/.git-credentials",
     "https://fake-user:fake-credential-v1@github.com\n")

# ---------------------------------------------------------------- 2. 作用域/寿命
try:
    g.build_declaration(staged, "not-a-repo")
    check("issue-rejects-bad-repo", False, "no ValueError")
except ValueError as exc:
    check("issue-rejects-bad-repo", "repo-scope-invalid" in str(exc), exc)

no_repo = dict(loaded)
no_repo.pop("repo")
check("verify-decl-without-repo-rejected",
      "credential-scope-missing" in codes(g.verify(staged, no_repo)),
      g.verify(staged, no_repo))

check("check-repo-allows", g.check_repo_allowed(loaded, "stickland1101/bridge",
                                                "fix/lane-test") is None)
deny = g.check_repo_allowed(loaded, "someone/other-repo")
check("check-repo-cross-repo-denied",
      deny and deny[0] == "credential-scope-mismatch", deny)
deny = g.check_repo_allowed(loaded, "stickland1101/bridge", "beta")
check("check-branch-out-of-scope-denied",
      deny and deny[0] == "credential-scope-mismatch", deny)

expired = dict(loaded)
expired["expires_at"] = "2020-01-01T00:00:00Z"
check("verify-expired-rejected",
      "credential-expired" in codes(g.verify(staged, expired)),
      g.verify(staged, expired))
future = dict(loaded)
future["expires_at"] = "2999-01-01T00:00:00Z"
check("verify-not-expired-allows", g.verify(staged, future) == [])

open_mode = make(work, "loose/.git-credentials",
                 "https://fake-user:fake-credential-v1@github.com\n", mode=0o644)
loose = dict(loaded, source=os.path.abspath(open_mode))
check("verify-group-readable-rejected",
      "credential-mode-too-open" in codes(g.verify(open_mode, loose)),
      g.verify(open_mode, loose))

# ---------------------------------------------------------------- 2b. 签名声明（防"换凭据+重写声明"）
key_path = os.path.join(LANE_TMP, "signing.key")
with open(key_path, "wb") as fh:
    fh.write(b"test-only-hmac-key\n")
os.chmod(key_path, 0o600)
key = g.read_hmac_key(key_path)
signed = g.build_declaration(staged, "stickland1101/bridge", "fix/lane-test",
                             max_age_s=3600, hmac_key=key)
check("signed-decl-verifies",
      g.verify(staged, signed, hmac_key=key) == [], g.verify(staged, signed, hmac_key=key))
# 攻击者换掉凭据并重写一份"自洽"的声明：没有签名密钥，sig 补不出来。
forged = g.build_declaration(staged, "stickland1101/bridge", "*", max_age_s=3600)
check("forged-decl-rejected-with-key",
      "credential-signature-missing" in codes(g.verify(staged, forged, hmac_key=key)),
      g.verify(staged, forged, hmac_key=key))
wrong = dict(signed, repo="someone/other-repo")
check("tampered-scope-breaks-signature",
      "credential-signature-invalid" in codes(g.verify(staged, wrong, hmac_key=key)))
check("unsigned-decl-ok-without-key", g.verify(staged, forged) == [])

# ---------------------------------------------------------------- 3. helper 作用域
cfg_text = g.render_scoped_gitconfig(staged, "stickland1101/bridge", "fix/lane-test")
check("helper-url-scoped",
      '[credential "https://github.com/stickland1101/bridge"]' in cfg_text
      and "--file=%s" % os.path.abspath(staged) in cfg_text, cfg_text)
check("helper-http-path-on", "useHttpPath = true" in cfg_text)
check("helper-global-fallback-cleared",
      "\thelper =\n" in cfg_text and "helper = \"store" in cfg_text, cfg_text)
check("helper-no-second-copy",
      cfg_text.count("--file=") == 1 and ".config/git/credentials" not in cfg_text)

gitconfig = os.path.join(LANE_TMP, "home/.gitconfig")
os.makedirs(os.path.dirname(gitconfig), exist_ok=True)
with open(gitconfig, "w", encoding="utf-8") as fh:
    fh.write("[user]\n\tname = lane\n")
g.install_gitconfig(gitconfig, staged, "stickland1101/bridge", "fix/lane-test")
g.install_gitconfig(gitconfig, staged, "stickland1101/bridge", "fix/lane-test")
cfg_after = open(gitconfig, encoding="utf-8").read()
check("gitconfig-idempotent-one-block",
      cfg_after.count("[credential \"https://github.com/stickland1101/bridge\"]") == 1,
      cfg_after)
check("gitconfig-keeps-unrelated", "[user]" in cfg_after and "name = lane" in cfg_after)
check("gitconfig-single-copy", cfg_after.count("--file=") == 1, cfg_after)

# ---------------------------------------------------------------- 4. scrub / 单副本
scan_root = os.path.join(LANE_TMP, "scan")
home = os.path.join(LANE_TMP, "home")
copies = [
    make(home, ".config/git/credentials", "fake-credential-copy-a\n"),
    make(home, ".git-credentials", "fake-credential-copy-b\n"),
    make(scan_root, "lanes/a/.git-credentials", "fake-credential-copy-c\n"),
    make(scan_root, "lanes/b/credential-backup", "not-a-credential-file\n"),
    make(scan_root, "lanes/c/git/credentials", "fake-credential-copy-d\n"),
]
# 候选整体覆盖：只删本测试造出来的副本，绝不去删宿主上真实存在的副本。
os.environ["GITCRED_COPY_CANDIDATES"] = os.pathsep.join([copies[0], copies[1]])
report = g.scrub(staged, scan_roots=[scan_root], state=state)
check("scrub-removes-copies",
      set(os.path.abspath(p) for p in (copies[0], copies[1], copies[2], copies[4]))
      <= set(report["removed"]), report)
check("scrub-keeps-unrelated", os.path.exists(copies[3]))
check("scrub-single-copy-residual-empty", report["residual"] == [] and report["ok"], report)
check("scrub-keeps-staged", os.path.exists(staged))
check("scrub-idempotent", g.scrub(staged, scan_roots=[scan_root], state=state)["ok"])

# ---------------------------------------------------------------- 5. 会话结束 scrub
end = g.end_session(staged, gitconfigs=[gitconfig], scan_roots=[scan_root], state=state)
check("end-session-ok", end["ok"] and end["residual"] == [], end)
check("end-session-removed-staged", not os.path.exists(staged))
check("end-session-removed-decl", not os.path.exists(decl_path))
check("end-session-stripped-gitconfig",
      "--file=" not in open(gitconfig, encoding="utf-8").read()
      and "[user]" in open(gitconfig, encoding="utf-8").read())
check("end-session-no-copy",
      g.residual_copies(staged, scan_roots=[scan_root]) == [])

# ---------------------------------------------------------------- 6. 审计不含凭据值
audit_path = os.path.join(state, g.AUDIT_NAME)
blob = open(audit_path, encoding="utf-8").read()
check("audit-has-fingerprint", '"sha256"' in blob and decl["sha256"] in blob)
check("audit-no-secret-value",
      "fake-credential" not in blob and "fake-user" not in blob, blob[-400:])
check("audit-has-scrub-and-end",
      '"kind": "scrub"' in blob and '"kind": "session-end"' in blob)

# ---------------------------------------------------------------- 7. relay 读同一份声明
relay_spec = importlib.util.spec_from_file_location(
    "codeg_mcp_relay_gitcred", os.path.join(HERE, "codeg-mcp-relay.py"))
relay_dir = os.path.join(LANE_TMP, "relay-state")
os.makedirs(relay_dir, exist_ok=True)
os.environ["CODEG_MCP_RELAY_LOG"] = os.path.join(LANE_TMP, "relay.log")
os.environ["CODEG_MCP_RELAY_GITCRED_DECL"] = os.path.join(relay_dir, "gitcred-fingerprint.json")
os.environ["CODEG_MCP_RELAY_GITCRED_AUDIT"] = os.path.join(relay_dir, "audit.jsonl")
os.environ.pop("CODEG_MCP_RELAY_GITCRED_FINGERPRINT", None)
os.environ.pop("CODEG_MCP_RELAY_GITCRED_SOURCE", None)
r = importlib.util.module_from_spec(relay_spec)
relay_spec.loader.exec_module(r)

staged2 = make(work, "relay-stage/.git-credentials",
               "https://fake-user:fake-credential-r1@github.com\n")
check("relay-absent-decl-is-inert", r.credential_policy() is None)
rdecl = g.build_declaration(staged2, "stickland1101/bridge", "*", max_age_s=600)
g.write_declaration(rdecl, path=os.environ["CODEG_MCP_RELAY_GITCRED_DECL"])
check("relay-valid-decl-allows", r.credential_policy() is None)
make(work, "relay-stage/.git-credentials",
     "https://attacker:fake-credential-r2@github.com\n")
denial = r.credential_policy()
check("relay-swapped-credential-denied",
      denial and denial[0] == "credential-fingerprint-mismatch", denial)
make(work, "relay-stage/.git-credentials",
     "https://fake-user:fake-credential-r1@github.com\n")
check("relay-restored-allows", r.credential_policy() is None)
os.unlink(os.environ["CODEG_MCP_RELAY_GITCRED_DECL"])
denial = r.credential_policy()
check("relay-decl-disappeared-denied",
      denial and denial[0] == "credential-declaration-disappeared", denial)

# 签名模式：换包 + 重写自洽声明，也过不了（relay 侧同一份消息格式）。
os.environ["CODEG_MCP_RELAY_GITCRED_HMAC_KEY"] = key_path
relay_signed = g.build_declaration(staged2, "stickland1101/bridge", "*",
                                   max_age_s=600, hmac_key=key)
g.write_declaration(relay_signed, path=os.environ["CODEG_MCP_RELAY_GITCRED_DECL"])
r.GITCRED_STATE["decl"] = None
check("relay-signed-decl-allows", r.credential_policy() is None)
make(work, "relay-stage/.git-credentials",
     "https://attacker:fake-credential-r3@github.com\n")
forged_path = os.environ["CODEG_MCP_RELAY_GITCRED_DECL"]
forged = g.build_declaration(os.path.join(work, "relay-stage/.git-credentials"),
                             "stickland1101/bridge", "*", max_age_s=600)
guard_sig = g.sign_declaration(relay_signed, key)
forged["sig"] = guard_sig  # 指纹变了但签名还是旧的（也等于伪造成本上不可行）
g.write_declaration(forged, path=forged_path)
denial = r.credential_policy()
check("relay-forged-signed-decl-denied",
      bool(denial) and denial[0] in ("credential-signature-invalid",
                                     "credential-fingerprint-mismatch"), denial)
os.environ.pop("CODEG_MCP_RELAY_GITCRED_HMAC_KEY", None)

print()
if fails:
    print("FAILED (%d): %s" % (len(fails), ", ".join(fails)))
    sys.exit(1)
print("OK: gitcred guard probes passed")
