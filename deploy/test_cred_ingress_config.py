#!/usr/bin/python3
"""Static contract for the credential data-plane ingress and its deploy wiring.

Run:  python3 deploy/test_cred_ingress_config.py

Checks (no nginx/docker daemon needed):

  1. the repo-canonical ``code.stickland.top`` file has both a ``/v1/cred/``
     and a ``/v1/git/`` location in BOTH the :80 and the :1443 server blocks,
     each proxying to the loopback broker ``127.0.0.1:18996`` and rate-limiting
     with 429 (not nginx's default 503);
  2. the paths are forwarded unchanged (``proxy_pass http://127.0.0.1:18996;``,
     no URI part) because the broker owns ``/v1/cred`` and ``/v1/git``. A
     stripping proxy would also work, but the unchanged form keeps git's
     ``%2F`` entry separator;
  3. no admin listener, admin path, token, or ``Authorization`` header rewrite
     exists in the file: the broker answers admin/unknown paths with 404+audit;
  4. the 1443 listener keeps ``ssl proxy_protocol`` and both blocks stay paired;
  5. ``deploy/acp-remote.env.example`` is default-off, and the production lease
     keys are present but commented; no ``cbt_`` value is in the template;
  6. ``deploy/cred-lease.spec.example.json`` parses, names exactly one repo
     (never a wildcard), respects the lease bounds (ttl 1m..1h, max_ttl <= 8h,
     renew in [30s,ttl)), keeps ref_allow inside the
     fix/feat/beta/crawl subset with an explicit integration target,
     and includes the fix/feat lane prefixes.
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


def _locations(block):
    """Return {path: raw location block} for the exact-prefix locations."""
    out = {}
    for m in re.finditer(r"(?m)^    location (?:= )?(\S+) \{", block):
        start = block.index("{", m.start())
        depth = 0
        for i in range(start, len(block)):
            if block[i] == "{":
                depth += 1
            elif block[i] == "}":
                depth -= 1
                if depth == 0:
                    out[m.group(1)] = block[m.start():i + 1]
                    break
    return out


def _code_lines(text):
    """Drop comments so a comment that names a forbidden marker is not a hit."""
    return "\n".join(ln for ln in text.splitlines() if not ln.lstrip().startswith("#"))


def _canonical_errors(text):
    errors = []
    code = _code_lines(text)
    for zone in ("cred_data", "cred_conn", "git_data", "git_conn"):
        if "zone=%s:" % zone not in code:
            errors.append("no %s limit zone" % zone)
    blocks = _server_blocks(code)
    if len(blocks) != 2:
        return errors + ["expected 2 server blocks, got %d" % len(blocks)]
    plain, tls = blocks
    if "listen 80;" not in plain:
        errors.append("first block is not the :80 listener")
    if "listen 127.0.0.1:1443 ssl proxy_protocol;" not in tls:
        errors.append("1443 block lost 'ssl proxy_protocol' (config-guard drift)")
    for label, block in ((":80", plain), (":1443", tls)):
        locations = _locations(block)
        for path, zone, conn in (
            ("/v1/cred/", "cred_data", "cred_conn"),
            ("/v1/git/", "git_data", "git_conn"),
        ):
            loc = locations.get(path)
            if loc is None:
                errors.append("%s block has no %s location" % (label, path))
                continue
            if "proxy_pass http://%s;" % _BROKER not in loc:
                errors.append("%s %s must proxy unchanged to %s" % (label, path, _BROKER))
            for needle, why in (
                ("limit_req zone=%s" % zone, "%s missing per-IP request limit" % path),
                ("limit_conn %s" % conn, "%s missing per-IP connection limit" % path),
                ("limit_req_status 429;", "%s rate limit must answer 429" % path),
                ("limit_conn_status 429;", "%s connection limit must answer 429" % path),
                ("proxy_request_buffering off;", "%s large pushes must stream" % path),
            ):
                if needle not in loc:
                    errors.append("%s: %s" % (label, why))
            if "Authorization" in loc:
                errors.append("%s %s: must not rewrite the lane Authorization header" % (label, path))
    for path in ("/v1/cred", "/v1/git"):
        if code.count("location = %s {" % path) != 2:
            errors.append("missing the %s -> %s/ redirect in both blocks" % (path, path))
    for label, block in ((":80", plain), (":1443", tls)):
        loc = _locations(block).get("/healthz")
        if loc is None:
            errors.append("%s block has no /healthz broker liveness location" % label)
        elif "proxy_pass http://%s;" % _BROKER not in loc:
            errors.append("%s /healthz must proxy unchanged to %s" % (label, _BROKER))
    if code.count(_BROKER) != 6:
        errors.append("broker must appear exactly in the data-plane + healthz locations")
    for bad in ("admin.sock", "cbt_", "master.key", "/v1/lease/bootstrap", "location /admin"):
        if bad in code:
            errors.append("canonical file mentions admin/secret marker %r" % bad)
    if "path: ^/v1/(?:cred|git)(?:/.*)?$" not in text or "service: http://%s" % _BROKER not in text:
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
    lane_refs = {
        "refs/heads/fix/*",
        "refs/heads/feat/*",
    }
    topics = ("fix", "feat", "crawl")
    merge_targets = {"refs/heads/beta", "refs/heads/crawl/full-20261126"}
    for grant in spec["grants"]:
        refs = grant.get("ref_allow", [])
        if not lane_refs.issubset(set(refs)):
            errors.append(
                "grant %r ref_allow must include fix/feat lane prefixes, got %r"
                % (grant.get("entry"), refs)
            )
        targets = {grant["merge_ref"]} if grant.get("merge_ref") else set()
        if grant.get("allow_integration"):
            targets.update(merge_targets.intersection(refs))
        if targets and (len(targets) != 1 or not targets.issubset(merge_targets)):
            errors.append("merge grant must name one supported integration target")
        if grant.get("allow_integration") and not targets:
            errors.append("allow_integration requires an exact integration target")
        for ref in refs:
            if ref in merge_targets:
                if ref not in targets:
                    errors.append("ref_allow requires an explicit merge binding: %r" % ref)
                continue
            if not any(ref.startswith("refs/heads/" + topic + "/") for topic in topics):
                errors.append("ref_allow outside fix/feat/beta/crawl subset: %r" % ref)
                continue
            if "*" in ref.rstrip("*") or ref.count("*") > 1 or "?" in ref:
                errors.append("ref_allow wildcard must be a single trailing star: %r" % ref)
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
            ("missing git route", "    location /v1/git/ {", "    location /v1/gitt/ {"),
            ("git no rate limit", "        limit_req zone=git_data burst=120 nodelay;", ""),
            ("git auth rewrite", "    location /v1/git/ {",
             "    location /v1/git/ {\n        proxy_set_header Authorization \"Bearer fixed\";"),
            ("503 not 429", "        limit_req_status 429;", ""),
            ("strip prefix", "proxy_pass http://127.0.0.1:18996;",
             "proxy_pass http://127.0.0.1:18996/;"),
            ("missing root healthz", "    location = /healthz {",
             "    location = /healthz-old {"),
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
            ("out of subset ref", '"refs/heads/crawl/*"', '"refs/heads/release/*"'),
            ("investigate outside policy", '"refs/heads/crawl/*"', '"refs/heads/investigate/*"'),
            ("missing feat lane prefix", '"refs/heads/feat/*"', '"refs/heads/fix/*"'),
            ("beta without allow_integration", '"allow_integration": true', '"allow_integration": false'),
            ("main merge grant", '"allow_integration": true', '"merge_ref": "refs/heads/main"'),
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
