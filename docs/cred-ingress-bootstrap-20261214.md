# Credential ingress + lease bootstrap deploy unit (2026-12-14)

Branch: `fix/cred-broker-ingress-bootstrap-20261214`
Marker: `CRED-INGRESS-BOOTSTRAP-DONE`

This closes the two remaining production gaps from the 4882 audit:

- **G2** — there was no in-repo data-plane route from a lane to the broker
  (`127.0.0.1:18996`). The Cloudflare `build_ingress` change is external
  (`colab-lab/harness/deploy_cf.py`); this branch adds the nginx route that the
  control plane already knows how to install, and the broker accepts either
  prefixed or stripped paths.
- **G3** — no deploy unit ran `cred-lease bootstrap/watch`, and the
  `BRIDGE_CRED_DISPATCH*` switches had no production template. This branch adds
  the default-off compose service and the host `acp-remote.env` template.

Everything here is **default off**. Applying the files alone changes no running
process. The enable sequence is at the end.

## 1. Data-plane ingress

### Shape

```
lane ──https──> code.stickland.top/v1/cred/...        (nginx :443/:1443)
                     │  path forwarded unchanged
                     ▼
              127.0.0.1:18996  cred-broker DataHandler
                     │  strips /v1/cred (DataPathPrefix), audits
                     ▼
              /healthz, /v1/git/..., /v1/ai/..., /v1/api/...
```

- The admin plane is a `0600` unix socket. It is **not** on 18996 and has no
  nginx location. `/v1/cred/v1/capability`, `/v1/cred/v1/capability/*`,
  `/v1/cred/v1/lease/*`, `/v1/cred/admin/*` are broker 404s and produce a
  `route-not-found` audit row.
- The lane header is passed through untouched. A missing/expired/revoked token
  keeps the broker's `401` shape (and `403` for scope); the ingress never adds
  a credential.
- `limit_req` / `limit_conn` are per source address, burst 60 / 20 connections,
  and answer `429` (nginx defaults to `503`). Git clone/fetch/push fit inside
  the burst; a runaway lane is throttled before it reaches git.
- The broker logs every allowed/denied git request with entry, repo, ref,
  decision, code and lane/lease. The audit never contains the token, upstream
  secret or Basic value.

### Why the path is not stripped in nginx

Git names the broker entry as one path segment: `/v1/git/git%2Fgithub/owner/repo.git`.
`%2F` is the entry separator. An nginx `proxy_pass .../` rewriting form may
normalize/decode it. The canonical file therefore uses `proxy_pass
http://127.0.0.1:18996;` (no URI part) and the broker's `DataPathPrefix`
strips `/v1/cred` itself. A path-stripping Cloudflare route also works because
the broker also serves the bare routes.

### Repo file

`deploy/watchdog/canonical/code.stickland.top` now has, in **both** the `:80`
and `listen 127.0.0.1:1443 ssl proxy_protocol` server blocks:

```nginx
location = /v1/cred {
    return 308 /v1/cred/;
}
location /v1/cred/ {
    limit_req zone=cred_data burst=60 nodelay;
    limit_conn cred_conn 20;
    limit_req_status 429;
    limit_conn_status 429;
    proxy_pass http://127.0.0.1:18996;   # no URI part: broker owns /v1/cred
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_request_buffering off;
    proxy_buffering off;
    proxy_read_timeout 3600s;
    proxy_send_timeout 3600s;
}
```

and the http-context zones:

```nginx
limit_req_zone $binary_remote_addr zone=cred_data:10m rate=20r/s;
limit_conn_zone $binary_remote_addr zone=cred_conn:10m;
```

### External Cloudflare entry (still external)

The canonical file carries the exact snippet as a comment. `build_ingress` in
`colab-lab/harness/deploy_cf.py` must add a path rule on the existing host,
preserving the path:

```yaml
ingress:
  - hostname: colab.uglycat.cc
    path: ^/v1/cred(?:/.*)?$
    service: http://127.0.0.1:18996
```

Do **not** put Cloudflare Access on this path: lanes use `Authorization:
Bearer cbt_...` and must get the broker's `401/403`, not an HTML login page.
Do **not** add `/v1/cred/admin`: the admin plane is unix-only. Until
`build_ingress` is changed, the nginx route on `code.stickland.top` is the
in-repo data plane; CF direct-to-18996 remains the external follow-up.

### Install / verify / rollback

Order matters: the drift guard restores from `/opt/canonical`, so update the
golden copy first.

```bash
# repo -> golden copy (0644, no secrets)
sudo install -m 0644 deploy/watchdog/canonical/code.stickland.top \
  /opt/canonical/code.stickland.top

# golden copy -> live site (keep the previous file for rollback)
sudo cp -a /etc/nginx/sites-available/code.stickland.top \
  /tmp/code.stickland.top.bak-$(date +%Y%m%d-%H%M%S)
sudo install -m 0644 /opt/canonical/code.stickland.top \
  /etc/nginx/sites-available/code.stickland.top
sudo nginx -t && sudo systemctl reload nginx

# 401 without a token, 200 health; admin path is 404
curl -sS -o /dev/null -w '%{http_code}\n' https://code.stickland.top/v1/cred/healthz
curl -sS -o /dev/null -w '%{http_code}\n' \
  https://code.stickland.top/v1/cred/v1/git/git%2Fgithub/owner/repo.git/info/refs?service=git-upload-pack
curl -sS -o /dev/null -w '%{http_code}\n' https://code.stickland.top/v1/cred/v1/capability
```

Expected: `200`, `401`, `404`. Rollback is the inverse: restore the backup,
`nginx -t`, reload. Do not leave a modified golden copy behind.

## 2. `cred-lease watch` deploy unit

`deploy/docker/compose.control.yml` has a new `cred-lease` service behind
profile `cred-lease`. It is **not** in the default `up -d`.

- `entrypoint: /usr/local/bin/cred-lease`, `command: ["watch"]`.
- Paths come from env, not argv: `BRIDGE_CRED_LEASE_SPEC`,
  `BRIDGE_CRED_LEASE_ENV_FILE`, `BRIDGE_CRED_LEASE_TOKEN_FILE`,
  `BRIDGE_CRED_ADMIN_SOCKET`, `BRIDGE_CRED_URL`.
- Writes `lane.env` (seven `BRIDGE_CRED_*` values) and `lease.token` (exactly
  one token) with `0600` via temp file + atomic rename, in the broker state
  volume (`/home/collin/.local/state/bridge/cred-broker/`).
- Renewal uses the declaration's `renew_interval_s`. On renewal refusal the
  helper now calls `/v1/lease/end` (`lease-renew-failed`) before exiting; on
  SIGTERM `KeepAlive` ends the lease; in both cases the local `lane.env` and
  `lease.token` are unlinked. There is no fallback to a static PAT.
- `watch` also unlinks both files **before** it tries to bootstrap, so a failed
  start (missing socket/spec, broker down) cannot leave a previous run's token
  looking healthy to the compose healthcheck or to `acp-remote`.
- If `BRIDGE_CRED_LEASE_BOOTSTRAP` is off while
  `BRIDGE_CRED_CAPABILITY_ONLY=on`, `cred-lease` exits `2` with "refusing to
  continue on a static PAT".

### Install the declaration (0600, outside git)

Start from `deploy/cred-lease.spec.example.json`. `entry` must name the broker
keystore entry (for GitHub that is the `key_ref` entry, not an env/file
fallback). Bounds: `ttl_s` 60..3600, `max_ttl_s` <= 28800 (8h),
`renew_interval_s` in `[30, ttl)`, `max_renews` <= 48.

`repo` is a **single exact repository** (`owner/repo`, optional `.git`), never a
wildcard. `cred-lease bootstrap` and `watch` now fail locally with
`repo binding "owner/*.git" uses a wildcard; exact repo binding required: exact single repo binding "owner/repo" (optional ".git" suffix)`
before calling the broker; the same rule is enforced on lease derive and on
`acp-remote` declarations. The production ref_allow subset is
`refs/heads/fix/*`, `refs/heads/feat/*`, `refs/heads/crawl/*`; `refs/heads/beta`
is allowed only together with `"allow_integration": true`.

A lane only gets the prefixes that its installed declaration (and every parent
lease) actually names: an entry policy containing `feat/*` is a ceiling, not an
automatic widening of a lease that narrowed itself to `fix/*`. Live keystore
entry policies and installed declarations must therefore name each needed
prefix explicitly; deployments that still need `investigate/*` must name it
explicitly, and live keystore entry policies must stay a superset of the
installed declaration (see `reports/cred-investigate-refallow-20261216.md` and
`reports/broker-ref-policy-20261216.md`).

```bash
sudo -u collin install -d -m 0700 /home/collin/.config/bridge
sudo -u collin install -m 0600 deploy/cred-lease.spec.example.json \
  /home/collin/.config/bridge/cred-lease.json
# edit trace/lane/backend/lease/repo/entry before starting
sudo -u collin install -d -m 0700 \
  /home/collin/.local/state/bridge/cred-broker
```

Broker config must already have `lease_bootstrap: true` (and
`capability_only: true` for the fail-closed path) plus the keystore and GitHub
`key_ref` entry; see `docs/cred-broker-control-image-20261214.md` §6. The
host-side admin socket is
`/home/collin/.local/state/bridge/cred-broker/admin.sock`.

### Start / verify / stop

```bash
sudo docker compose -f deploy/docker/compose.control.yml \
  --profile cred-broker --profile cred-lease up -d cred-broker cred-lease

sudo docker compose -f deploy/docker/compose.control.yml \
  --profile cred-broker --profile cred-lease ps
curl -fsS http://127.0.0.1:18996/healthz
stat -c '%a %n' /home/collin/.local/state/bridge/cred-broker/lease.token
# => 600 .../lease.token

# seven keys, exactly one token line
grep -c '^BRIDGE_CRED_' /home/collin/.local/state/bridge/cred-broker/lane.env   # 7
grep -c '^BRIDGE_CRED_TOKEN=' /home/collin/.local/state/bridge/cred-broker/lane.env # 1
```

Logs must contain `renew_count` but never `cbt_` or a token value:

```bash
sudo docker compose -f deploy/docker/compose.control.yml logs -f cred-lease
```

Stop is graceful (`stop_grace_period: 20s`), so SIGTERM reaches `KeepAlive`,
which calls `/v1/lease/end` and removes the local files. Verify:

```bash
sudo docker compose -f deploy/docker/compose.control.yml \
  --profile cred-broker --profile cred-lease stop cred-lease
test ! -e /home/collin/.local/state/bridge/cred-broker/lease.token && echo scrubbed
```

Rollback: stop `cred-lease`, then `docker compose ... rm -f cred-lease` (it is
profiled, so the default `up -d` never starts it). Removing only the container
leaves no running capability; the broker can be left up.

## 3. `acp-remote` production wiring (default off)

Template: `deploy/acp-remote.env.example` -> host
`~/.config/bridge/acp-remote.env` (0600). It is default-off: the only active
line is `BRIDGE_CRED_DISPATCH=off`. The production block is commented:

```dotenv
BRIDGE_CRED_DISPATCH=on
BRIDGE_CRED_DISPATCH_MODE=lease
BRIDGE_CRED_CAPABILITY_ONLY=on
BRIDGE_CRED_ADMIN_SOCKET=/home/collin/.local/state/bridge/cred-broker/admin.sock
BRIDGE_CRED_URL=https://code.stickland.top/v1/cred
BRIDGE_CRED_DECLARATION_FILE=/home/collin/.config/bridge/lease-dispatch.json
BRIDGE_CRED_LEASE_TOKEN_FILE=/home/collin/.local/state/bridge/cred-broker/lease.token
BRIDGE_CRED_LEASE_END=on
```

`BRIDGE_CRED_DECLARATION_FILE` is the dispatch declaration (grants may be
empty in lease mode; it inherits the lease). It is separate from the
bootstrap `cred-lease.json`. `BRIDGE_CRED_URL` is the lane-reachable base with
the `/v1/cred` prefix; acp-remote injects only:

```
BRIDGE_CRED_URL BRIDGE_CRED_TOKEN BRIDGE_CRED_EXPIRES BRIDGE_CRED_MAX_EXPIRES
BRIDGE_CRED_ID BRIDGE_CRED_LANE BRIDGE_CRED_LEASE
```

No admin socket, master key, `keys.json`, declaration body or upstream PAT is
in the lane env. `lease.token` is re-read on every dispatch, so renewal needs
no runner restart.

Changing the env file requires restarting `acp-remote` (it reads the file at
startup via `-env-from`). Keep `BRIDGE_CRED_DISPATCH=off` until the broker
canary and the nginx `/v1/cred` check pass.

## 4. `colab-lab` staged-writer interface contract

This repo lane does **not** edit `colab-lab`; it defines the contract the
separate `colab-lab` lane implements. Once capability-only is enabled, the
lease no longer needs the `/work/gitcred-stage` detection signal.

**Writer must stop doing:**

- copying `/work/gitcred-stage/.git-credentials` (or any PAT) into `/root`,
  `/tmp`, the image, or a notebook cell;
- writing `credential.helper=store --file=...` into global/system git config;
- treating `/work/gitcred-stage` existence as the "credentials ready" signal;
- exporting the PAT as `GITHUB_TOKEN`/`GH_TOKEN` for lane commands.

**Writer/lane must do instead:**

- accept the seven `BRIDGE_CRED_*` values from the runner env; do not persist
  them into a shell profile, log, or notebook output;
- configure the helper **locally** in the checkout (never global):

  ```bash
  git config --local credential.helper '!cred-git-helper'
  # or: git -c credential.helper='!cred-git-helper' clone ...
  ```

- let `cred-git-helper` read `BRIDGE_CRED_TOKEN` and emit
  `username=x-access-token` / `password=$BRIDGE_CRED_TOKEN`; it must not fall
  back to `~/.git-credentials`, `GITHUB_TOKEN`, or a prompt;
- treat a missing/expired/revoked capability as a hard failure (401/403), not
  as a reason to re-stage a PAT;
- use the broker base from `BRIDGE_CRED_URL` (with `/v1/cred`) for clone/fetch/
  push. The lane does not need to know whether nginx or Cloudflare terminates
  the route.
- remove the `/work/gitcred-stage` probe only after the runner's
  `BRIDGE_CRED_DISPATCH=on` + `BRIDGE_CRED_DISPATCH_MODE=lease` +
  `BRIDGE_CRED_CAPABILITY_ONLY=on` are live for that lane; before that, the
  probe is still the only signal for legacy lanes.

Ordering: `cred-lease watch` healthy -> nginx `/v1/cred/healthz` 200 from the
lane -> one canary clone/fetch/fix-push with the capability -> then delete the
staged copy/PAT. Do not delete the staged copy first.

## 5. Backtest

### Mock full chain (real git, mock broker, no real credentials)

```bash
go test ./internal/credbroker/ -count=1 -run \
  'TestDataPlaneIngressPrefix|TestCapabilityOnlyLeaseE2E|TestKeepAliveRevokesWhenRenewalStops' -v
```

`TestCapabilityOnlyLeaseE2E` walks the **public `/v1/cred` prefix**:
bootstrap -> env has exactly seven `BRIDGE_CRED_*` values -> clone -> advance
upstream -> lazy fetch -> push `fix/stage8` -> force push denied
(`non-fast-forward`) -> delete denied (`delete-denied`) -> unknown entry denied
-> missing token `401`/`token-missing` -> protected `beta` denied -> expired
(`token-expired`) -> revoked (`token-revoked`) -> audit has no upstream secret
and no `cbt_` token. `TestDataPlaneIngressPrefix` additionally checks
`/healthz` with and without the prefix, bare-route compatibility, admin/lease
paths 404, and `token-missing`/`route-not-found` audit rows.

`TestKeepAliveRevokesWhenRenewalStops` proves a refused renewal calls
`/v1/lease/end` before returning.

`cmd/cred-lease` tests cover `bootstrap` with env-only defaults, the 0600
single-token file, no token on stdout, and refusal of a multi-line token.

Static config contract:

```bash
python3 deploy/test_cred_ingress_config.py
python3 deploy/test_dockerfile_control_cred_image.py
```

### Baseline vs branch

Run the same command on `4a01bff` (baseline) and on this branch, isolated:

```bash
go test ./... -count=1 2>&1 | tee /tmp/lane-cred-ingress-bootstrap-20261214/go-test-<rev>.log
```

Recorded on this lane (2026-12-14, `TMPDIR=/tmp/ci-cred` so unix socket paths
stay below the 108-byte limit):

| rev | command | failing tests |
| --- | --- | --- |
| `4a01bff` (baseline) | `go test ./... -count=1` | **0** |
| branch head | `go test ./... -count=1` | **0** |

New failures = **0**. Full logs:
`/tmp/lane-cred-ingress-bootstrap-20261214/logs/go-test-{baseline,branch}.log`.
The first baseline attempt used a long `TMPDIR` and failed 7 unrelated tests
with `bind: invalid argument`; rerunning with `/tmp/ci-cred` was clean. This is
an environment limit, not a code regression.

Default-off regression: with every new switch unset, `cred-lease` prints
`disabled` and exits 0 without touching the socket, `cred-broker` has no
`/v1/cred` route unless its config enables the capability plane, and
`acp-remote` has no dispatch client (existing `*DefaultOff` tests).

## 6. Enable sequence (exact)

1. **Broker config**: `lease_bootstrap: true`, `capability_only: true`,
   `keystore: true`, GitHub entry with `key_ref`; start
   `--profile cred-broker`; `curl 127.0.0.1:18996/healthz`.
2. **Ingress**: install canonical -> `/opt/canonical` -> live site ->
   `nginx -t` -> reload; verify `200/401/404` as in §1.
3. **Lease**: install `cred-lease.json` 0600; start
   `--profile cred-broker --profile cred-lease`; verify `lease.token` 0600 and
   `lane.env` has seven keys; watch logs for a renew.
4. **Canary**: from a lane, `curl $BRIDGE_CRED_URL/healthz` -> 200, clone,
   fetch, push one `fix/*` branch; confirm audit rows and no plaintext.
5. **acp-remote**: copy `deploy/acp-remote.env.example` to
   `~/.config/bridge/acp-remote.env` 0600; uncomment the block; delete the
   `BRIDGE_CRED_DISPATCH=off` line; restart the runner; verify a dispatched
   session receives exactly the seven values.
6. **Only then** let the `colab-lab` lane remove `/work/gitcred-stage` and the
   staged PAT writer, and rotate/revoke the PAT after all lanes report
   capability-only.

Rollback at any step: set `BRIDGE_CRED_DISPATCH=off`, stop `cred-lease`,
restore the previous nginx file, and stop `cred-broker`. The old PAT path is
still present until step 6, which is why that step is last.

CRED-INGRESS-BOOTSTRAP-DONE
