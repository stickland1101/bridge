"""探针：relay 沙箱声明白名单 / 凭据指纹 / 单项收权（GUGU-ASK-SANDBOX）。"""
import importlib.util
import json
import os
import sys
import tempfile

LANE_TMP = os.environ.get("GUGU_LANE_TMP") or tempfile.mkdtemp(prefix="lane-relay-sandbox-")
os.makedirs(LANE_TMP, exist_ok=True)
work = tempfile.mkdtemp(prefix="relay-sandbox-", dir=LANE_TMP)
decl_path = os.path.join(work, "lane-declaration.json")
with open(decl_path, "w", encoding="utf-8") as fh:
    json.dump({"tools": ["read_file", "delegate_to_agent"],
               "domains": ["example.com", "*.allowed.test"]}, fh)

os.environ["CODEG_MCP_RELAY_LANE_DECLARATION"] = decl_path
os.environ["CODEG_MCP_RELAY_BLOCKED_TOOLS"] = ""  # 严格模式由声明决定，关闭 legacy 名单
os.environ.pop("CODEG_MCP_RELAY_TOOL_STATES", None)
os.environ.pop("CODEG_MCP_RELAY_GITCRED_FINGERPRINT", None)
os.environ.pop("CODEG_MCP_RELAY_GITCRED_SOURCE", None)

spec = importlib.util.spec_from_file_location(
    "relay_sandbox", os.path.join(os.path.dirname(os.path.abspath(__file__)), "codeg-mcp-relay.py"))
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)

fails = []


def check(name, cond, detail=""):
    print(("PASS " if cond else "FAIL ") + name + ("" if cond else " :: " + detail))
    if not cond:
        fails.append(name)


def call(name, args=None, mid=1):
    line = (json.dumps({"jsonrpc": "2.0", "id": mid, "method": "tools/call",
                        "params": {"name": name, "arguments": args or {}}}) + "\n").encode()
    return m.filter_client_line(line)


# 1. 未声明工具被拒，错误可定位到缺哪条声明。
fwd, reply = call("workspace_bash")
err = json.loads(reply)["error"]["message"] if reply else ""
check("undeclared-tool-denied", fwd is None and reply is not None, err)
check("undeclared-tool-locator",
      all(x in err for x in ("tool-not-declared", "tools[]", "workspace_bash", decl_path)), err)

# 2. 未声明域名被拒；声明的域名与工具放行。
fwd, reply = call("read_file", {"url": "https://evil.test/x"}, 2)
err = json.loads(reply)["error"]["message"] if reply else ""
check("undeclared-domain-denied",
      fwd is None and "domains[]" in err and "evil.test" in err, err)
fwd, reply = call("read_file", {"url": "https://sub.allowed.test/x"}, 3)
check("declared-tool-and-domain-pass", fwd is not None and reply is None)

# 3. 凭据换包后拒用（同意指纹 vs 装进去指纹对账）。
cred = os.path.join(work, ".git-credentials")
with open(cred, "w", encoding="utf-8") as fh:
    fh.write("staged-v1\n")
os.chmod(cred, 0o600)  # 门禁要求非 group/other 可读
fp = m.credential_fingerprint(cred)
os.environ["CODEG_MCP_RELAY_GITCRED_FINGERPRINT"] = fp["sha256"]
os.environ["CODEG_MCP_RELAY_GITCRED_SOURCE"] = cred
check("credential-before-swap", m.credential_policy() is None)
with open(cred, "w", encoding="utf-8") as fh:
    fh.write("swapped-v2\n")
mismatch = m.credential_policy()
check("credential-after-swap-rejected",
      bool(mismatch) and mismatch[0] == "credential-fingerprint-mismatch", str(mismatch))
fwd, reply = call("read_file", {}, 4)
err = json.loads(reply)["error"]["message"] if reply else ""
check("swapped-credential-denies-use", fwd is None and "credential-fingerprint-mismatch" in err, err)

# 恢复环境，单测单项收权。
os.environ["CODEG_MCP_RELAY_GITCRED_FINGERPRINT"] = ""
os.environ["CODEG_MCP_RELAY_GITCRED_SOURCE"] = ""
check("credential-policy-cleared", m.credential_policy() is None)

# 3b. 生产接线：声明文件（gitcred_guard.py issue 写的同一份 schema）。
#     relay 读到就按 指纹+单源+单仓+到期 对账；没签发时惰性；读到后再消失=撤销。
decl_file = os.path.join(work, "gitcred-fingerprint.json")
os.environ["CODEG_MCP_RELAY_GITCRED_DECL"] = decl_file
os.environ["CODEG_MCP_RELAY_GITCRED_AUDIT"] = os.path.join(work, "gitcred-audit.jsonl")
m.GITCRED_STATE["decl"] = None
check("gitcred-decl-absent-inert", m.credential_policy() is None)


def relay_decl(path, content, repo="stickland1101/bridge", branch="*",
               expires_at="2999-01-01T00:00:00Z"):
    with open(path, "w", encoding="utf-8") as fh:
        json.dump({"version": 1, "source": os.path.abspath(content),
                   "sha256": m.credential_fingerprint(content)["sha256"],
                   "repo": repo, "branch": branch, "expires_at": expires_at}, fh)


relay_decl(decl_file, cred)
check("gitcred-decl-match-allows", m.credential_policy() is None)
with open(cred, "w", encoding="utf-8") as fh:
    fh.write("swapped-v3\n")
deny = m.credential_policy()
check("gitcred-decl-swap-denied",
      bool(deny) and deny[0] == "credential-fingerprint-mismatch", str(deny))
with open(cred, "w", encoding="utf-8") as fh:
    fh.write("swapped-v2\n")  # 恢复成上一步 3. 之后的内容，声明重新对上
check("gitcred-decl-restored-allows", m.credential_policy() is None)
relay_decl(decl_file, cred, expires_at="2020-01-01T00:00:00Z")
deny = m.credential_policy()
check("gitcred-decl-expired-denied",
      bool(deny) and deny[0] == "credential-expired", str(deny))
relay_decl(decl_file, cred, repo="")
deny = m.credential_policy()
check("gitcred-decl-missing-scope-denied",
      bool(deny) and deny[0] == "credential-scope-missing", str(deny))
audit_log = os.path.join(work, "gitcred-audit.jsonl")
audit_text = open(audit_log, encoding="utf-8").read() if os.path.exists(audit_log) else ""
check("gitcred-audit-records-fingerprint",
      '"sha256"' in audit_text and '"ok": false' in audit_text)
check("gitcred-audit-no-secret",
      "swapped-v3" not in audit_text and "staged-v1" not in audit_text)
# 3c. 签名模式：声明带 sig 才放行；伪造/篡改声明一律拒。
key_file = os.path.join(work, "gitcred-signing.key")
with open(key_file, "wb") as fh:
    fh.write(b"relay-test-hmac-key\n")
os.chmod(key_file, 0o600)
os.environ["CODEG_MCP_RELAY_GITCRED_HMAC_KEY"] = key_file
m.GITCRED_STATE["decl"] = None


def signed_decl(path, content, **over):
    import hashlib as _h
    import hmac as _hm
    msg = "|".join(["gitcred-decl-v1", os.path.abspath(content),
                    m.credential_fingerprint(content)["sha256"],
                    over.get("repo", "stickland1101/bridge"),
                    over.get("branch", "*"),
                    over.get("expires_at", "2999-01-01T00:00:00Z")])
    doc = {"version": 1, "source": os.path.abspath(content),
           "sha256": m.credential_fingerprint(content)["sha256"],
           "repo": over.get("repo", "stickland1101/bridge"),
           "branch": over.get("branch", "*"),
           "expires_at": over.get("expires_at", "2999-01-01T00:00:00Z"),
           "sig": _hm.new(open(key_file, "rb").read().strip(), msg.encode(),
                          _h.sha256).hexdigest()}
    with open(path, "w", encoding="utf-8") as fh:
        json.dump(doc, fh)
    return doc


signed_decl(decl_file, cred)
check("gitcred-signed-decl-allows", m.credential_policy() is None)
doc = signed_decl(decl_file, cred)
doc["sig"] = "0" * 64  # 篡改签名
with open(decl_file, "w", encoding="utf-8") as fh:
    json.dump(doc, fh)
deny = m.credential_policy()
check("gitcred-bad-signature-denied",
      bool(deny) and deny[0] == "credential-signature-invalid", str(deny))
doc = signed_decl(decl_file, cred)
doc.pop("sig")  # 换凭据后补不出签名
with open(decl_file, "w", encoding="utf-8") as fh:
    json.dump(doc, fh)
deny = m.credential_policy()
check("gitcred-missing-signature-denied",
      bool(deny) and deny[0] == "credential-signature-missing", str(deny))
os.environ.pop("CODEG_MCP_RELAY_GITCRED_HMAC_KEY", None)

os.environ["CODEG_MCP_RELAY_GITCRED_DECL"] = ""
os.environ["CODEG_MCP_RELAY_GITCRED_AUDIT"] = ""


# 4. 单项收权：其他工具不受影响；在飞 lane 原地 BLOCKED + 原因，会话记录保留。
m.LANES.open("lane-py-1", "session-py-A", "read_file")
m.LANES.open("lane-py-2", "session-py-B", "delegate_to_agent")
downgraded = m.revoke_tool("read_file", "permission withdrawn by lane-c")
check("single-revoke-downgrade",
      len(downgraded) == 1 and downgraded[0]["status"] == "BLOCKED", str(downgraded))
check("downgrade-reason",
      "permission withdrawn by lane-c" in (downgraded[0]["reason"] if downgraded else ""),
      str(downgraded))
kept = m.LANES.get("lane-py-2")
check("other-lane-untouched", bool(kept) and kept["status"] == "ACTIVE", str(kept))
down1 = m.LANES.get("lane-py-1")
check("session-record-preserved",
      bool(down1) and down1["session_id"] == "session-py-A" and down1["record_preserved"], str(down1))
check("other-tool-still-allowed", m.tool_policy("delegate_to_agent")[0])
check("revoked-tool-denied", not m.tool_policy("read_file")[0])
m.restore_tool("read_file")
check("single-restore", m.tool_policy("read_file")[0] and m.tool_policy("delegate_to_agent")[0])

print("FAILS:", fails)
sys.exit(1 if fails else 0)
