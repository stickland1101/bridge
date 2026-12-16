#!/usr/bin/python3
"""Static contract for the credential data-plane ingress and its deploy wiring.

Run:  python3 deploy/test_cred_ingress_config.py

Checks (no nginx/docker daemon needed):

  1. the repo-canonical ``code.stickland.top`` file has a ``/v1/cred/`` location
     in BOTH the :80 and the :1443 server blocks, each proxying to the loopback
     broker ``127.0.0.1:18996`` and rate-limiting with 429 (not nginx's default
     503);
  2. the path is forwarded unchanged (``proxy_pass http://127.0.0.1:18996;``,
     no URI part) because the broker owns ``/v1/cred``. A stripping proxy would
     also work, but the unchanged form keeps git's ``%2F`` entry separator;
  3. no admin listener, admin path, token, or ``Authorization`` header rewrite
     exists in the file: the broker answers admin/unknown paths with 404+audit;
  4. the 1443 listener keeps ``ssl proxy_protocol`` and both blocks stay paired;
  5. ``deploy/acp-remote.env.example`` is default-off, and the production lease
     keys are present but commented; no ``cbt_`` value is in the template;
  6. ``deploy/cred-lease.spec.example.json`` parses, names exactly one repo
     (never a wildcard), respects the lease bounds (ttl 1m..1h, max_ttl <= 8h,
     renew in [30s,ttl)), and keeps ref_allow inside the fix/feat/beta/crawl
     subset (beta requires allow_integration).
"""
import json
import re
import unittest
from pathlib import Path

_HERE = Path(__file__).resolve().parent
_CANONICAL = _HERE / "watchdog" / "canonical" / "code.stickland.top"
_ACP_ENV = _HERE / "acp-remote.env.example"
_SPEC = _HERE / "cred-lease.spec.example.json"
_BROKER = "127.0.0.1:18996"


def _server_blocks(text):
    """Return the two server blocks (80 and 1443) as raw strings."""
    starts = [m.start() for m in re.finditer(r"(?m)^server \{", text)]
    blocks = []
    for start in starts:
        depth = 0
        for i in range(start, len(text)):
            if text[i] == "{":
                depth += 1
            elif text[i] == "}":
                depth -= 1
                if depth == 0:
                    blocks.append(text[start:i + 1])
                    break
    return blocks


def _code_lines(text):
    """Drop comments so a comment that names a forbidden marker is not a hit."""
    return "\n".join(ln for ln in text.splitlines() if not ln.lstrip().startswith("#"))


def _canonical_errors(text):
    errors = []
    code = _code_lines(text)
    if "limit_req_zone $binary_remote_addr zone=cred_data:" not in code:
        errors.append("no cred_data limit_req_zone")
    if "limit_conn_zone $binary_remote_addr zone=cred_conn:" not in code:
        errors.append("no cred_conn limit_conn_zone")
    blocks = _server_blocks(code)
    if len(blocks) != 2:
        return errors + ["expected 2 server blocks, got %d" % len(blocks)]
    plain, tls = blocks
    if "listen 80;" not in plain:
        errors.append("first block is not the :80 listener")
    if "listen 127.0.0.1:1443 ssl proxy_protocol;" not in tls:
        errors.append("1443 block lost 'ssl proxy_protocol' (config-guard drift)")
    for label, block in ((":80", plain), (":1443", tls)):
        if "location /v1/cred/ {" not in block:
            errors.append("%s block has no /v1/cred/ location" % label)
            continue
        if "proxy_pass http://%s;" % _BROKER not in block:
            errors.append("%s /v1/cred must proxy unchanged to %s" % (label, _BROKER))
        for needle, why in (
            ("limit_req zone=cred_data", "missing per-IP request limit"),
            ("limit_conn cred_conn", "missing per-IP connection limit"),
            ("limit_req_status 429;", "rate limit must answer 429"),
            ("limit_conn_status 429;", "connection limit must answer 429"),
            ("proxy_request_buffering off;", "large pushes must stream"),
        ):
            if needle not in block:
                errors.append("%s: %s" % (label, why))
        if "Authorization" in block:
            errors.append("%s: must not rewrite the lane Authorization header" % label)
    if code.count("location = /v1/cred {") != 2:
        errors.append("missing the /v1/cred -> /v1/cred/ redirect in both blocks")
    if code.count(_BROKER) != 2:
        errors.append("broker must appear exactly in the two data-plane locations")
    for bad in ("admin.sock", "cbt_", "master.key", "/v1/lease/bootstrap", "location /admin"):
        if bad in code:
            errors.append("canonical file mentions admin/secret marker %r" % bad)
    if "path: ^/v1/cred(?:/.*)?$" not in text or "service: http://%s" % _BROKER not in text:
        errors.append("missing the exact external Cloudflare ingress snippet")
    return errors


def _env_errors(text):
    errors = []
    active = [ln.strip() for ln in text.splitlines()
              if ln.strip() and not ln.lstrip().startswith("#")]
    if active != ["BRIDGE_CRED_DISPATCH=off"]:
        errors.append("env template must be default-off only, got %r" % active)
    for key in (
        "BRIDGE_CRED_DISPATCH=on",
        "BRIDGE_CRED_DISPATCH_MODE=lease",
        "BRIDGE_CRED_CAPABILITY_ONLY=on",
        "BRIDGE_CRED_ADMIN_SOCKET=",
        "BRIDGE_CRED_URL=",
        "BRIDGE_CRED_DECLARATION_FILE=",
        "BRIDGE_CRED_LEASE_TOKEN_FILE=",
        "BRIDGE_CRED_LEASE_END=on",
    ):
        if ("# " + key) not in text:
            errors.append("missing commented production key %r" % key)
    active_text = "\n".join(active)
    if "cbt_" in active_text or "replace-with" in active_text.lower():
        errors.append("env template must not contain a token/credential")
    return errors


def _spec_errors(text):
    errors = []
    try:
        spec = json.loads(text)
    except json.JSONDecodeError as exc:
        return ["spec is not JSON: %s" % exc]
    ttl = spec.get("ttl_s", 0)
    max_ttl = spec.get("max_ttl_s", 0)
    renew = spec.get("renew_interval_s", 0)
    if not 60 <= ttl <= 3600:
        errors.append("ttl_s must be in [60,3600], got %r" % ttl)
    if not ttl <= max_ttl <= 8 * 3600:
        errors.append("max_ttl_s must be <= 8h and >= ttl, got %r" % max_ttl)
    if not 30 <= renew < ttl:
        errors.append("renew_interval_s must be in [30,ttl), got %r" % renew)
    if not spec.get("grants"):
        errors.append("spec needs at least one grant")
    repo = spec.get("repo", "")
    parts = repo.split("/") if isinstance(repo, str) else []
    if (len(parts) != 2
            or not all(re.fullmatch(r"[A-Za-z0-9._-]+", part) for part in parts)
            or "*" in repo or "?" in repo):
        errors.append("repo must be an exact single-repo binding owner/repo: %r" % (repo,))
    topics = ("fix", "feat", "crawl")
    for grant in spec["grants"]:
        for ref in grant.get("ref_allow", []):
            if ref == "refs/heads/beta":
                if not grant.get("allow_integration"):
                    errors.append("beta ref_allow requires allow_integration: %r" % ref)
                continue
            if not any(ref == "refs/heads/" + topic or ref.startswith("refs/heads/" + topic + "/")
                       for topic in topics):
                errors.append("ref_allow outside fix/feat/beta/crawl subset: %r" % ref)
                continue
            pattern = ref[len("refs/heads/"):]
            if pattern.endswith("/*"):
                prefix = pattern[:-2]
                if not prefix or "/" in prefix or "*" in prefix or "?" in prefix:
                    errors.append("ref_allow must be exact ref or single-segment prefix wildcard: %r" % ref)
            elif "*" in pattern or "?" in pattern:
                errors.append("ref_allow wildcard must be a trailing /* prefix: %r" % ref)
    return errors


class CredIngressConfigTest(unittest.TestCase):
    def setUp(self):
        self.canonical = _CANONICAL.read_text(encoding="utf-8")

    def test_canonical_ingress_contract(self):
        self.assertEqual([], _canonical_errors(self.canonical))

    def test_acp_env_default_off(self):
        self.assertEqual([], _env_errors(_ACP_ENV.read_text(encoding="utf-8")))

    def test_lease_spec_bounds(self):
        self.assertEqual([], _spec_errors(_SPEC.read_text(encoding="utf-8")))

    def test_mutations_are_detected(self):
        mutations = (
            ("missing 1443 block", "    location /v1/cred/ {", "    location /v1/credit/ {"),
            ("admin exposed",
             "    location = /v1/cred {",
             "    location /admin { proxy_pass http://127.0.0.1:18996; }\n"
             "    location = /v1/cred {"),
            ("no rate limit", "        limit_req zone=cred_data burst=60 nodelay;", ""),
            ("503 not 429", "        limit_req_status 429;", ""),
            ("strip prefix", "proxy_pass http://127.0.0.1:18996;",
             "proxy_pass http://127.0.0.1:18996/;"),
        )
        for label, old, new in mutations:
            with self.subTest(mutation=label):
                self.assertIn(old, self.canonical)
                self.assertNotEqual([], _canonical_errors(self.canonical.replace(old, new, 1)),
                                    "static check missed mutation: %s" % label)

    def test_lease_spec_mutations_are_detected(self):
        text = _SPEC.read_text(encoding="utf-8")
        for label, old, new in (
            ("wildcard repo", '"owner/repo.git"', '"owner/*.git"'),
            ("out of subset ref", '"refs/heads/crawl/*"', '"refs/heads/investigate/*"'),
            ("beta without allow_integration", '"allow_integration": true', '"allow_integration": false'),
        ):
            with self.subTest(mutation=label):
                self.assertIn(old, text)
                self.assertNotEqual([], _spec_errors(text.replace(old, new, 1)),
                                    "static check missed lease spec mutation: %s" % label)

    def test_env_mutations_are_detected(self):
        text = _ACP_ENV.read_text(encoding="utf-8")
        for label, old, new in (
            ("dispatch on by default", "BRIDGE_CRED_DISPATCH=off", "BRIDGE_CRED_DISPATCH=on"),
            ("token in template", "# ---- 明确不要放进本文件的值 ----", "BRIDGE_CRED_TOKEN=cbt_x"),
        ):
            with self.subTest(mutation=label):
                self.assertIn(old, text)
                self.assertNotEqual([], _env_errors(text.replace(old, new, 1)),
                                    "static check missed env mutation: %s" % label)


if __name__ == "__main__":
    unittest.main(verbosity=2)
