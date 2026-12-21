# cred-broker Stage3 — generic header-injection proxy (20261214)

Lane branch: `fix/cred-broker-stage3-20261214`
Baseline: `origin/beta` @ `662fe44b0ca9b64899ede0440f8909e46c8476e4` (the Stage2 merge; `cef6eb1` is
an ancestor of `origin/beta`, so the branch is cut from beta — see the settlement report).

Stage3 turns the broker from "one relay per protocol" into a generic **capability → judged
request → upstream credential injection** plane. The lane never holds an upstream credential
and never learns one; it holds only an opaque `cba_` capability that is bound to a lane, an
entry, a set of HTTP methods, one or more host+path-prefix whitelists and an expiry.

Stage1/2 (`docs/cred-broker-internal-20261214.md`, `docs/cred-broker-stage2-20261214.md`)
are unchanged: git and AI planes keep their own fixed header shapes, and the Stage2
default-allow pre-authorization model still holds. Stage3 adds a third plane, it does not
replace the existing ones.

---

## 1. What was added

| Piece | File | Summary |
| --- | --- | --- |
| Capability kind + grant scope | `internal/credbroker/capability.go` | `KindAPI`, `cba_` prefix, `Grant.Hosts`, closed method set, `AuthorizeAPI` |
| Issue / verify / revoke | `internal/credbroker/store.go` | kind dispatch, `validateAPIGrant`, `Store.AuthorizeAPI`, opaque id |
| Injection spec | `internal/credbroker/config.go` | `Entry.Kind = "api"`, `Entry.Headers []HeaderSpec`, reserved-header and `{secret}` rules, upstream host check |
| Generic data plane | `internal/credbroker/apirelay.go` | `/v1/api/<entry>/<path>` reverse proxy with header injection, redirect policy, dial guard |
| Wiring | `internal/credbroker/server.go` | `APIRelay` mounted on the data plane; admin plane unchanged |
| Mock upstream | `cmd/cred-api-mock/main.go` | test-only Stripe-like upstream that only accepts the injected placeholders and reports what it saw |
| Config example | `deploy/cred-broker.example.json` | `api/mock` entry |
| Backtest | `internal/credbroker/apirelay_test.go` + `/tmp/lane-cred-broker-stage3/run-demo.sh` | unit and end-to-end evidence |

No existing lane credential, model path or relay behaviour was modified. The change is
additive: with no `kind=api` entries the broker behaves exactly as it did in Stage2.

## 2. Capability model

A Stage3 capability is the same object as a Stage1/2 capability with `kind: "api"`:

```json
{
  "kind": "api",
  "lane": "lane-stage3",
  "trace": "trace-stage3-demo",
  "ttl_s": 120,
  "grants": [
    {
      "entry": "api/mock",
      "ops": ["GET", "POST"],
      "hosts": ["127.0.0.1:18898/v1"]
    }
  ]
}
```

* `entry` must name a configured entry whose `kind` is `api`.
* `ops` is the method whitelist. It is a **closed set**: `GET HEAD POST PUT PATCH DELETE
  OPTIONS`. `CONNECT`/`TRACE` and anything unknown are refused at issue time.
* `hosts` is the upstream host whitelist, `host[:port][/path-prefix]`. `host` alone allows
  every path on that host; adding a path prefix narrows it. Rules:
  * the host is compared case-insensitively against the **entry's configured upstream host**,
    never against anything the lane supplies in the request URL;
  * the comparison is exact including the port, so `api.example` and `api.example:8443` are
    different hosts;
  * the path prefix matches on a **segment boundary**: `/v1/charges` allows `/v1/charges` and
    `/v1/charges/123`, but not `/v1/chargesx` or `/v2/charges`;
  * schemes, `..`, `?`, `#`, `@` and whitespace are rejected when the capability is issued, so
    a whitelist entry can never be tricked into a different host by URL syntax.
* `lane` is mandatory for `api` capabilities (and for `ai`); a mismatch between the capability
  and the `X-Bridge-Lane` header is a denial, not a warning.
* Stage1 git-only fields (`repo`, `ref`, `force`, `delete`) and Stage2 AI-only fields
  (`models`, `quota_*`) are refused on an `api` grant, and `hosts` is refused on a non-`api`
  grant: a scope that silently means nothing is a bug, so it fails closed.

Issue/verify/revoke go through the existing store and the existing admin plane
(`0600` unix socket only): `POST /v1/capability`, `POST /v1/capability/renew`,
`POST /v1/capability/revoke`, `GET /v1/capability/list`. Capability ids for `api` are random,
not a token fingerprint — the same rule Stage2 introduced for AI virtual keys.

Token presentation is accepted in three shapes, all of which require the `cba_` prefix:

```
Authorization: Bearer cba_…
Authorization: Basic base64("<anything>:cba_…")   # password half
X-Api-Key: cba_…
```

A `cbt_`/`cbk_` token presented on this plane is rejected (`entry-not-authorized`), and a
`cba_` token presented on the git or AI plane is rejected there.

## 3. Data plane

```
GET /v1/api/<entry>/<path>[?query]
```

The entry may be escaped (`api%2Fmock`) or span several segments; the longest configured
prefix wins, the same rule the git and AI planes use. Requests for an entry whose kind is not
`api` are refused, so a git or AI credential can never be injected into a lane-chosen path.

Order of decisions (all fail-closed):

1. route → entry, fixed upstream host, cleaned upstream path (entry base path + lane path).
2. token extraction → `Store.AuthorizeAPI`.
3. `use.api` audit row is written **before** the upstream call. If the audit log cannot be
   written the request is refused (`502 audit-unavailable`); a credentialed use that cannot
   be accounted for does not happen.
4. the request body is buffered (8 MiB cap) before anything is sent.
5. the upstream request is built (below), sent, and the response is buffered (32 MiB cap).

### What the upstream receives

Only these lane headers are copied: `Content-Type`, `Accept`, `Accept-Language`,
`Idempotency-Key`, `X-Request-Id`. Everything that identifies or authorizes the *lane* is
dropped: `Authorization`, `Cookie`, every `X-Bridge-*` header (including `X-Bridge-Lane` and
`X-Bridge-Trace`), `Host` (the upstream host is the entry's), and hop-by-hop headers.

The upstream's own credential is then set from the entry's `headers` spec. Injected headers
are set **last**, so a copied header can never shadow an injected one, and a redirect can
never re-derive the value from lane input.

```json
{
  "name": "api/mock",
  "kind": "api",
  "upstream": "http://127.0.0.1:18898",
  "headers": [
    {"name": "Authorization", "format": "Bearer {secret}", "token_env": "STAGE3_AUTH"},
    {"name": "X-Api-Key",     "format": "{secret}",        "token_env": "STAGE3_KEY"},
    {"name": "Cookie",        "format": "session={secret}","token_env": "STAGE3_COOKIE"}
  ]
}
```

Rules enforced at config-load time (a bad entry stops the broker from starting):

* `name` is an RFC 7230 token and must not be framing/hop-by-hop (`Host`, `Content-Length`,
  `Transfer-Encoding`, `Connection`, `Upgrade`, `TE`, `Trailer`, `Proxy-*`, `Expect`).
* `format` must contain **exactly one** `{secret}` and must be a single line. Everything else
  is a literal prefix.
* each header resolves a secret from `token_env` / `token_file` (falling back to the entry's
  reference); `api` entries must have at least one header and must not use the git/AI
  `token_env`/`token_file` shape directly.
* `upstream` must be a URL with a host, no userinfo, and must not point at a link-local or
  `metadata`/`metadata.google.internal` destination. Loopback/private upstreams are allowed —
  the POC upstream is internal — but the dial path separately refuses link-local/metadata IPs
  after DNS resolution, so a hostile DNS answer cannot reach the instance metadata service.

### What the lane receives

The upstream status and body, minus `Set-Cookie`, `WWW-Authenticate`, `Proxy-Authenticate`,
`Cookie`, `Authorization`, `X-Api-Key`/`Api-Key`/`X-Auth-Token` and the transport-control
headers. `Content-Length` is recomputed from the buffered body. The upstream's session and
challenge material stays inside the broker.

### Redirects

The client follows at most 2 redirects, and only when the target stays inside the **same
grant** (`hostPathAllowed` for the capability's grant). Anything else is not followed: the 3xx
is returned to the lane unchanged with its `Location`. This is the anti-SSRF/anti-exfiltration
rule — an injected credential never travels to a host the capability did not authorize, and
the broker never walks the lane into a new host on the upstream's word.

### Deny codes

| Situation | HTTP | `code` |
| --- | --- | --- |
| no capability presented | 401 | `token-missing` |
| unknown / forged / tampered capability | 401 | `token-invalid` |
| expired | 401 | `token-expired` |
| revoked | 401 | `token-revoked` |
| capability bound to another lane, or lane header missing | 403 | `lane-mismatch` |
| capability is not bound to this entry / wrong plane | 403 | `entry-not-authorized` |
| method not in the grant, or not in the closed set | 403 | `method-not-allowed` |
| host outside the grant | 403 | `host-not-allowed` |
| path outside the grant prefix (incl. cleaned `..`) | 403 | `path-not-allowed` |
| unknown entry / non-api entry / malformed path | 400 | `bad-request` |
| audit log unwritable | 502 | `audit-unavailable` |
| upstream unreachable / oversized response | 502 | `upstream-error` |

## 4. Audit contract

One JSONL row per decision in `state_dir/audit.jsonl` (`0600`).

* allow: `event=use.api`, `kind=api`, `entry`, `lane`, `op=<method>`, `scope=<upstream path>`,
  `decision=allow`, `result=ok`, `detail=host=… path=…`.
* deny: `event=deny`, `kind=api`, `code`, `entry`, `op=<method>`, `scope=<judged path>`,
  `decision=deny`, `result=denied`, `detail=method=… path=…`.

Never recorded: header values, the capability token, any token-derived fingerprint, the query
string (it can carry lane data), request/response bodies, cookie material. Every resolved
upstream secret is additionally registered with the audit log's redactor as a belt-and-braces
measure, so even an accidental `%v` of an entry would be scrubbed at write time. The
`cba_` prefix was added to that redactor alongside `cbt_`/`cbk_`.

## 5. Lane integration

```bash
# 1. the lane asks for a capability (through whatever authenticated channel your
#    deployment uses; in the POC this is the admin unix socket)
curl -s --unix-socket "$STATE/admin.sock" -X POST http://local/v1/capability \
  -d '{"kind":"api","lane":"lane-stage3","trace":"'$TRACE'","ttl_s":120,
       "grants":[{"entry":"api/mock","ops":["GET","POST"],
                  "hosts":["127.0.0.1:18898/v1"]}]}'
# -> {"token":"cba_…","id":"…","expires_at":"…"}

# 2. use it: the lane's own Authorization is the capability; the broker replaces it
curl -s -H "Authorization: Bearer $TOKEN" -H "X-Bridge-Lane: lane-stage3" \
  "http://broker:port/v1/api/api%2Fmock/v1/charges"
```

Notes for lane authors:

* the capability is the *only* credential the lane needs; do not put an upstream key in the
  lane's environment — it will not be forwarded and would defeat the point;
* a `403` is a scope problem (ask for a wider grant, do not retry with a different header
  shape); a `401` is a capability problem (renew);
* a `3xx` returned by the broker means the upstream redirected somewhere the grant does not
  cover — that is a deliberate refusal, not a transient error.

## 6. Backtest evidence

Automated (`go test ./internal/credbroker/`):

* `TestAPIInjectionHappyPath` — upstream sees `Authorization: Bearer <placeholder>`,
  `X-Api-Key`, `Cookie: session=<placeholder>`; the capability never appears in any forwarded
  header; the lane `Cookie`/`X-Bridge-*` are not forwarded; `Set-Cookie`/`WWW-Authenticate` are
  stripped from the response.
* `TestAPIPostBodyForwarded`, `TestAPIXApiKeyHeaderAuth` — body/method and the `X-Api-Key`
  capability shape.
* `TestAPIDenyMatrix` — missing/forged/expired/revoked/lane-mismatch/method/path/traversal/
  host/wrong-plane/unknown-entry, each asserting the upstream was **not** contacted.
* `TestAPIRedirectForeignHostNotFollowed` / `…WithinGrantFollowed` — off-whitelist 3xx handed
  back with the foreign host receiving zero requests; in-grant redirect followed.
* `TestAPIAuditIsScalarAndClean` — `0600`, coordinates only, no capability/placeholder/fingerprint.
* `TestAPIIssueValidation`, `TestAPIConfigValidation`, `TestAPIGrantHostPathMatching`,
  `TestAPICrossPlaneIsolation`, `TestAPIRelayUsesDialGuard`.

End-to-end (`/tmp/lane-cred-broker-stage3/run-demo.sh`, real `cred-broker` + `cmd/cred-api-mock`):
normal GET/POST injection, all nine deny classes (including a real 65 s TTL expiry and a live
revocation), a 302 to a foreign host returned un-followed with `hits=0`, audit `0600` with no
secret material, and the lane-side directory containing no credential file.

Reproduce:

```bash
. /tmp/lane-cred-broker-stage3/goenv.sh
cd <repo> && go test ./... && go test -race ./internal/credbroker/
/tmp/lane-cred-broker-stage3/run-demo.sh   # writes evidence/ under its demo dir
```

## 7. What is explicitly NOT done

* **No production deployment.** Nothing was applied to a control plane, no service was
  restarted, no relay/PAT environment variable was read or changed.
* **No real entries.** Every upstream is a loopback mock (`cmd/cred-api-mock`) and every
  credential value is a test placeholder. There is no real Stripe/GitHub/website entry in the
  config, and the example config contains only placeholder references.
* **Website account entry is out of scope.** The `site` plane sketched in the design doc is not
  implemented; website/account credentials remain the user's own credential operations. Stage3
  covers machine-token header injection only, not browser-session or form-login flows.
* **No merge, no promotion.** The branch is pushed for review only; beta/main are untouched.
* **Not implemented:** per-request human approval (the pre-authorized default-allow model is
  unchanged), per-entry rate limiting or quota on the generic plane (Stage2 quota stayed
  AI-only), mTLS between lane and broker, a `cba_` renewal cache, WebSocket/streaming through
  the generic plane, and non-HTTP protocols (the body/response buffering is deliberate).
* **No secret rotation workflow.** Rotating an upstream credential means updating the env/file
  the entry references and restarting; there is no hot reload.
