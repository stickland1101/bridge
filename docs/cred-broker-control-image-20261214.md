# CRED-BROKER-CONTROL-IMAGE: control image + capability-only enablement runbook

Date: 2026-12-14
Branch: `fix/cred-broker-control-image-20261214`
Marker: `CRED-BROKER-CONTROL-IMAGE-DONE`
Baseline: `beta` = `dc18bb8743e6239580f00ecc7113a2ea6f8feaab`

This runbook is the production entry point for the staged-credential migration
and the capability-only broker. It deliberately contains **no real credential
values**. Every command below was rehearsed with a synthetic PAT
(`ghp_FAKE...`) against a disposable upstream; the same commands are used for
the production canary.

## 0. What this change does

The control image now contains three credential-plane binaries:

| binary | role | why it is on the control plane |
|---|---|---|
| `cred-key` | encrypted keystore CLI: `init-key`, `migrate-staged`, `list`, `show`, `rotate`, `delete`, `rotate-master` | the only host allowed to read the master key and the staged PAT |
| `cred-broker` | loopback data plane (`127.0.0.1:18996`) + 0600 admin unix socket | injects the upstream credential; the lane never sees it |
| `cred-lease` | lease bootstrap client (`bootstrap`/`watch`/`renew`/`end`) | it must talk to the admin socket, so it runs on the control plane, not on a lease |

`cred-git-helper` remains lane-only. The control image does **not** contain it.

Everything is default-off:

- `compose.control.yml` puts `cred-broker` behind profile `cred-broker`; a plain
  `docker compose up -d` does not start it.
- The image bakes no `BRIDGE_CRED_*`, no `git config`, no keystore, no master
  key and no broker config.
- Broker config defaults `bundle_push`, `lease_bootstrap`, `capability_only`
  and `keystore` to false. A config with none of them behaves exactly like the
  pre-change relay.

`capability_only: true` is refused unless `lease_bootstrap: true`; there is no
half-enabled mode.

## 1. Preconditions

Run all control-plane commands on the control host (`hcss-ecs-47d5`), as a user
that can use Docker and owns the state/config trees. Do not run `cred-key` on a
lease host.

```bash
export CONTROL_IMAGE=bridge-control:local
export STATE=/home/collin/.local/state/bridge/cred-broker
export CONFIG=/home/collin/.config/bridge/cred-broker.json
export HOST_STATE_MOUNT=/home/collin/.local/state/bridge:/home/bridge/.local/state/bridge
export CONTAINER_STATE=/home/bridge/.local/state/bridge/cred-broker
```

Requirements:

- `id -u collin` is `1000` (the compose anchor and the `docker run` examples use
  `1000:1000`). If it is not, replace `1000:1000` with the host uid/gid.
- The broker's `data_addr` must stay loopback. A remote lane reaches it through a
  reverse tunnel or the existing CF tunnel, never by binding the broker to
  `0.0.0.0`. Confirm the tunnel from the lane *before* the canary:
  ```bash
  # on the lane; $BROKER_BASE is the base that maps to the broker root
  curl -fsS "$BROKER_BASE/healthz"
  # expected: {"status":"ok"} (or the broker's health body), HTTP 200
  ```
  If the lane must use `127.0.0.1:18996`, the control-side executor-link (or an
  SSH `-R 127.0.0.1:18996:127.0.0.1:18996`) must provide that reverse forward.
  Do not silently point a remote lane at its own loopback.
- `df -h /` has at least 20 GiB free (Gate0).
- The host has a 0600 regular (not symlink) staged file. The canonical control
  copy is `/home/collin/newapi/.secrets/git-credentials`; the old
  `/home/collin/.git-credentials` and `/home/collin/.config/git/credentials`
  copies must be treated as part of the same secret. Set `STAGED` to the path
  you actually audited:
  ```bash
  export STAGED=/home/collin/newapi/.secrets/git-credentials
  stat -c '%n mode=%a size=%s type=%F' "$STAGED"
  ```
- The lease-side copy `/work/gitcred-stage/.git-credentials` is scrubbed in
  phase 5. It is never mounted into the control containers.

## 2. Build and verify the image (no credential)

```bash
cd /work/bridge   # or the deployment checkout
python3 deploy/test_dockerfile_control_cred_image.py
sudo docker build -f deploy/docker/Dockerfile --target control -t "$CONTROL_IMAGE" .
CONTROL_IMAGE="$CONTROL_IMAGE" bash deploy/docker/smoke-test-control-cred.sh
```

The static test is the no-Docker gate (5 checks, mutation-validated). The smoke
script additionally proves at runtime:

- `cred-key`, `cred-broker`, `cred-lease` are present and `--help` runs;
- `cred-git-helper` is absent from the control image;
- `cred-key init-key` writes a 32-byte 0600 key;
- no `BRIDGE_CRED_*`, `.git-credentials`, `master.key`, `cred-broker.json` or
  credential helper is baked in.

## 3. Create and custody the master key

The master key is the only thing that can decrypt `keys.json`. Losing it makes
every migrated credential unrecoverable.

```bash
sudo -u collin install -d -m 0700 "$STATE"
sudo docker run --rm --user 1000:1000 \
  -v "$HOST_STATE_MOUNT" \
  --entrypoint /usr/local/bin/cred-key \
  "$CONTROL_IMAGE" init-key \
  -key-file "$CONTAINER_STATE/master.key"
```

Expected: `master key written: ... (mode 0600, 32 bytes; back it up offline ...)`.

Back it up **offline**, not next to `keys.json`:

```bash
sudo install -m 0600 "$STATE/master.key" /media/offline/cred-broker-master.key
sudo sha256sum "$STATE/master.key" /media/offline/cred-broker-master.key
```

Keep a second copy in a different offline location. Record only the sha256 and
the custody location; never paste the key into a chat, ticket, shell history or
this repository. Test the backup by restoring it to a temporary directory and
running `cred-key list` against a copy of `keys.json`; delete the temporary
directory afterwards.

## 4. Report-only migration (no deletion)

First pass is read-only: `-search-roots` scans, `-delete-roots` is omitted, so
nothing is removed. The report lists every matching copy and every non-matching
copy with its path, mode, size and fingerprint.

```bash
sudo docker run --rm --user 1000:1000 \
  -v /home/collin:/home/collin:ro \
  -v "$HOST_STATE_MOUNT" \
  --entrypoint /usr/local/bin/cred-key \
  "$CONTROL_IMAGE" migrate-staged \
    -store "$CONTAINER_STATE" \
    -key-file "$CONTAINER_STATE/master.key" \
    -staged "$STAGED" \
    -name git/github \
    -search-roots /home/collin \
    -upstream https://github.com \
    -expires 90d \
    -rotate-days 30 \
  | sudo tee /home/collin/.local/state/bridge/cred-broker/migrate-report-only.json
```

Review the report:

- `usable: true`, `entry: "git/github"`, `version: 1`;
- `deleted: []` and `warnings` containing `no delete roots: nothing was removed`;
- every copy under `/home/collin` is listed; a copy with
  `matches_entry: false` is a **different** credential, not the one just
  imported. Do not let the tool delete it; handle it as a separate secret.

The report-only pass **already imports** the entry as v1 (that is how it
verifies usability). The delete pass below therefore uses `-replace`; without
it the same `-name` would fail with `entry already exists`. The delete pass
writes v2 with the same secret and then unlinks the matching copies.

If `$STAGED` is not the file that is actually used by the old writer, stop and
fix the path first. The migration only imports one credential set.

Confirm the entry is usable without printing the value:

```bash
sudo docker run --rm --user 1000:1000 \
  -v "$HOST_STATE_MOUNT" \
  --entrypoint /usr/local/bin/cred-key \
  "$CONTROL_IMAGE" list \
    -store "$CONTAINER_STATE" -key-file "$CONTAINER_STATE/master.key"
```

Expected one line for `git/github`, `v1`, `active`, `exp=2027-...`.

## 5. Delete the matching copies

Only after the report has been reviewed. This step mounts `/home/collin` read-
write because `migrate-staged` unlinks matching copies under the named roots.
The decoy/non-matching copies are not removed.

```bash
sudo docker run --rm --user 1000:1000 \
  -v /home/collin:/home/collin:rw \
  -v "$HOST_STATE_MOUNT" \
  --entrypoint /usr/local/bin/cred-key \
  "$CONTROL_IMAGE" migrate-staged \
    -store "$CONTAINER_STATE" \
    -key-file "$CONTAINER_STATE/master.key" \
    -staged "$STAGED" \
    -name git/github \
    -search-roots /home/collin \
    -delete-roots /home/collin \
    -replace \
    -upstream https://github.com \
    -expires 90d \
    -rotate-days 30 \
  | sudo tee /home/collin/.local/state/bridge/cred-broker/migrate-delete.json
```

Requirements before running:

- the master key is backed up and the backup was tested;
- the report-only pass listed exactly the copies you expect;
- the broker config below is in place, so the entry can be used immediately.

The tool verifies the entry again after deleting; if verification fails it
returns an error instead of leaving a silent gap. The delete-pass report must
show `usable: true`, `version: 2` and exactly the expected paths in `deleted`
(the report-only v1 is superseded; `cred-key list` will show `v2`). Deletion is `unlink`, not a
secure erase: on SSD/CoW storage assume the old blocks may persist. The durable
remediation is to rotate the PAT after the cutover; do not rely on `shred`.

Then scrub the lease-side copy. This does **not** use `cred-key` (the lease
must never get the admin socket or master key). Paths only, no file contents:

```bash
export LEASE_HOST=<lease-host>
ssh -t "$LEASE_HOST" 'sudo sh -lc "find /work /root /tmp -xdev -type f \
  \( -name .git-credentials -o -name .git-credentials.\* -o -name git-credentials \) -print"'
```

For each path printed, remove only that path:

```bash
ssh -t "$LEASE_HOST" 'sudo rm -f -- /work/gitcred-stage/.git-credentials'
ssh -t "$LEASE_HOST" 'sudo rmdir /work/gitcred-stage 2>/dev/null || true'
```

Remove the old helper pointers from the lease's git configs (path output only):

```bash
ssh -t "$LEASE_HOST" 'sudo sed -i "/credential.helper/d" /root/.gitconfig /tmp/.gitconfig 2>/dev/null || true'
```

Verify the paths are gone:

```bash
ssh -t "$LEASE_HOST" 'sudo sh -lc "find /work /root /tmp -xdev -type f \
  \( -name .git-credentials -o -name .git-credentials.\* -o -name git-credentials \) -print"'
# expected: no output
```

Stop the old writer first: the external `colab-lab` `executor_lease.py`
(`GIT_CREDENTIALS_SRC/DST`) is the process that recreates
`/work/gitcred-stage/.git-credentials`. If it is still running, the file comes
back on the next lease.

## 6. Broker config and start

Write the config as 0600. It contains paths and entry names, never a credential
value. `key_ref` is the keystore name (`git/github`), not a file path.

```bash
sudo -u collin install -d -m 0700 /home/collin/.config/bridge
sudo -u collin install -m 0600 /dev/null "$CONFIG"
sudo -u collin "${EDITOR:-vi}" "$CONFIG"
```

```json
{
  "data_addr": "127.0.0.1:18996",
  "admin_socket": "/home/bridge/.local/state/bridge/cred-broker/admin.sock",
  "state_dir": "/home/bridge/.local/state/bridge/cred-broker",
  "keystore": true,
  "key_file": "/home/bridge/.local/state/bridge/cred-broker/master.key",
  "lease_bootstrap": true,
  "capability_only": true,
  "bundle_push": false,
  "bundle_max_bytes": 33554432,
  "entries": [
    {
      "name": "git/github",
      "kind": "git",
      "upstream": "https://github.com",
      "username": "x-access-token",
      "key_ref": "git/github"
    }
  ]
}
```

`state_dir` and `admin_socket` are **container** paths. The host sees the same
files under `/home/collin/.local/state/bridge/cred-broker/` because the compose
service bind-mounts the state volume. The admin socket is 0600 and must never be
mounted into a lease.

Start the broker (profile is explicit; it is not part of default `up -d`):

```bash
sudo docker compose -f deploy/docker/compose.control.yml \
  --profile cred-broker up -d cred-broker
sudo docker compose -f deploy/docker/compose.control.yml \
  --profile cred-broker ps cred-broker
sudo docker logs --tail=50 bridge-cred-broker
```

Expected log lines (no secrets):

```text
cred-broker: lease-bootstrap issuance enabled (admin socket only)
cred-broker: capability-only mode: unbound capability issue refused
cred-broker: encrypted keystore enabled (keys.json, 1 entries)
cred-broker: data plane on 127.0.0.1:18996 (entries=1)
cred-broker: admin plane on unix:/home/bridge/.local/state/bridge/cred-broker/admin.sock (0600)
```

Health:

```bash
curl -fsS http://127.0.0.1:18996/healthz
curl -fsS --unix-socket "$STATE/admin.sock" http://localhost/healthz
stat -c '%n mode=%a %F' "$STATE/admin.sock" "$STATE/keys.json" "$STATE/master.key"
# admin.sock 0600, keys.json 0600, master.key 0600
```

`capability_only` is verified immediately: a legacy unbound issue is refused
and audited. This is a read-only probe; it mints nothing:

```bash
curl -sS -o /tmp/unbound.json -w '%{http_code}\n' \
  --unix-socket "$STATE/admin.sock" \
  -H 'Content-Type: application/json' -X POST http://localhost/v1/capability \
  -d '{"trace":"tr-unbound","lane":"lane-unbound","backend":"codex","repo":"example/demo.git","ttl_s":600,"grants":[{"entry":"git/github","ops":["fetch"]}]}'
# expected: 403 and "capability-only: lease binding required"
```

## 7. Lease bootstrap and capability-only cutover

Create a lease declaration. The broker's `capability_only` requires a lease,
so the first capability must come from `cred-lease`, not from a bare
`/v1/capability` call.

```json
{
  "trace": "tr-cred-canary-20261214",
  "session": "sess-cred-canary",
  "lane": "lane-cred-canary",
  "backend": "codex",
  "lease": "lease-cred-canary-20261214",
  "repo": "stickland1101/bridge",
  "ttl_s": 900,
  "max_ttl_s": 3600,
  "renew_interval_s": 300,
  "max_renews": 8,
  "grants": [
    {
      "entry": "git/github",
      "ops": ["fetch", "push"],
      "ref_allow": ["refs/heads/fix/*", "refs/heads/feat/*", "refs/heads/investigate/*"]
    }
  ]
}
```

Save it as `0600` (it contains no secret, but it is the scope declaration):

```bash
sudo -u collin install -m 0600 /dev/null /home/collin/.config/bridge/lease-canary.json
sudo -u collin "${EDITOR:-vi}" /home/collin/.config/bridge/lease-canary.json
```

One-shot canary bootstrap (use `watch` under a supervisor for a real lease):

```bash
sudo docker run --rm --user 1000:1000 --network host \
  -v "$HOST_STATE_MOUNT" \
  -v /home/collin/.config/bridge:/home/bridge/.config/bridge:ro \
  -e BRIDGE_CRED_LEASE_BOOTSTRAP=on \
  -e BRIDGE_CRED_CAPABILITY_ONLY=on \
  -e BRIDGE_CRED_ADMIN_SOCKET=/home/bridge/.local/state/bridge/cred-broker/admin.sock \
  --entrypoint /usr/local/bin/cred-lease \
  "$CONTROL_IMAGE" bootstrap \
    -spec /home/bridge/.config/bridge/lease-canary.json \
    -broker-url http://127.0.0.1:18996 \
    -env-out /home/bridge/.local/state/bridge/cred-broker/lane.env
```

The summary printed on stdout contains only `id`, `lease`, `lane`, `repo`,
expiry and the env-file path; it never contains the token. The env file is 0600
and contains exactly the seven `BRIDGE_CRED_*` lane values.

For acp-remote lease mode, extract the parent capability into a single-token
0600 file (the env file has multiple `KEY=VALUE` lines and is not a token file):

```bash
install -m 0600 /dev/null "$STATE/lease.token"
sed -n 's/^BRIDGE_CRED_TOKEN=//p' "$STATE/lane.env" > "$STATE/lease.token"
chmod 0600 "$STATE/lease.token"
rm -f "$STATE/lane.env"
```

Do not put the token in argv, an environment variable of a long-lived shell, or
a log. `acp-remote` re-reads `lease.token` on every dispatch, so a renewed token
takes effect without restarting the runner.

Set the control-side runner/lease-bootstrap switches. Exact names and meanings:

| process | variable | value | effect |
|---|---|---|---|
| acp-remote | `BRIDGE_CRED_DISPATCH` | `on` | enables dispatch-time injection; absent/off is byte-identical to legacy |
| acp-remote | `BRIDGE_CRED_DISPATCH_MODE` | `lease` | derive a per-dispatch capability from `lease.token` instead of minting an unbound one |
| acp-remote | `BRIDGE_CRED_CAPABILITY_ONLY` | `on` | fail closed; never fall back to a static PAT |
| acp-remote | `BRIDGE_CRED_ADMIN_SOCKET` | `/home/collin/.local/state/bridge/cred-broker/admin.sock` | admin unix socket; host path (the runner is on the host) |
| acp-remote | `BRIDGE_CRED_URL` | lane-reachable broker base | broker data plane the lane will use; `http://127.0.0.1:18996` only when the lane is the control host or has the reverse tunnel |
| acp-remote | `BRIDGE_CRED_DECLARATION_FILE` | `/home/collin/.config/bridge/lease-dispatch.json` | dispatch declaration; grants may be empty in lease mode (inherits the lease) |
| acp-remote | `BRIDGE_CRED_LEASE_TOKEN_FILE` | `/home/collin/.local/state/bridge/cred-broker/lease.token` | 0600 parent capability |
| cred-lease | `BRIDGE_CRED_LEASE_BOOTSTRAP` | `on` | required for `bootstrap`/`watch`; with no value the helper is inert |
| cred-lease | `BRIDGE_CRED_LEASE_READY_TIMEOUT` | `30s` (unset default) | bounded wait for `admin.sock` to appear and become 0600 during container startup; `0`/`off` restores immediate failure, negative/malformed is a config error |
| cred-lease | `BRIDGE_CRED_CAPABILITY_ONLY` | `on` | if bootstrap is off, exit 2 with "refusing to continue on a static PAT" |

The lane must not receive the admin socket, master key, `keys.json` or the
staged PAT. It receives only the seven `BRIDGE_CRED_*` values injected by
acp-remote.

`cred-lease bootstrap -broker-url` must be the same lane-reachable base. For a
remote lane, the broker stays on `127.0.0.1:18996`; use the reverse tunnel/CF
base as `BROKER_BASE`, and verify `$BROKER_BASE/healthz` from the lane. With the
2026-12-14 ingress change the base may keep the `/v1/cred` prefix: the broker
strips `credbroker.DataPathPrefix` itself, so nginx/CF can forward the path
unchanged (and an ingress that strips it still works). `curl` the prefix +
`/healthz` and, after bootstrap, prefix + `/v1/git/...` (the 401/403 shape is
expected without a token). See `docs/cred-ingress-bootstrap-20261214.md`.

## 8. Real lane backtest (canary)

Use a disposable repository and a synthetic PAT for the dress rehearsal. Do not
run this matrix against the real PAT until the canary has passed.

On the lane, configure the local (not global) git credential helper and clone
through the broker:

```bash
git config --local credential.helper '!/usr/local/bin/cred-git-helper'
git clone "$BRIDGE_CRED_URL/v1/git/git%2Fgithub/stickland1101/bridge.git" /tmp/cred-canary
```

The broker strips the lane's `Authorization` and injects
`Basic base64(x-access-token:<entry secret>)` only on the upstream hop. The lane
never sees the PAT.

Matrix (each denial must leave the upstream ref unchanged and write a deny row):

```bash
cd /tmp/cred-canary
git checkout -b fix/cred-canary
echo canary >> CANARY.md && git add CANARY.md && git commit -m canary
git push origin HEAD:refs/heads/fix/cred-canary          # allow

# 1. protected ref
git push origin HEAD:refs/heads/beta                      # deny: protected-ref
# 2. outside ref_allow
git push origin HEAD:refs/heads/release/x                 # deny: scope-exceeded
# 3. force push
git push --force origin HEAD:refs/heads/fix/cred-canary   # deny: non-fast-forward
# 4. delete
git push origin --delete fix/cred-canary                  # deny: delete-denied
# 5. unknown entry
git ls-remote "$BRIDGE_CRED_URL/v1/git/git%2Fnope/stickland1101/bridge.git" 2>&1
# 6. missing token
env -u BRIDGE_CRED_TOKEN git fetch origin                  # deny: token-missing
```

Expiry and revocation:

```bash
# expiry: issue a 60s canary lease, wait, then fetch
# revocation: end the lease from the control plane, then fetch
sudo docker run --rm --user 1000:1000 --network host \
  -v "$HOST_STATE_MOUNT" \
  -e BRIDGE_CRED_LEASE_BOOTSTRAP=on \
  -e BRIDGE_CRED_ADMIN_SOCKET=/home/bridge/.local/state/bridge/cred-broker/admin.sock \
  --entrypoint /usr/local/bin/cred-lease \
  "$CONTROL_IMAGE" end \
    -lease lease-cred-canary-20261214 \
    -lane lane-cred-canary \
    -socket /home/bridge/.local/state/bridge/cred-broker/admin.sock \
    -reason canary-end
# next fetch must fail with token-revoked (or token-expired after the TTL)
```

Lane hygiene checks (paths/names only; never print values):

```bash
# no staged PAT or credential file on the lane
find / -xdev -type f \( -name .git-credentials -o -name git-credentials \) -print
# expected: no output

# the lane only has capability names, not an upstream credential
tr '\0' '\n' < /proc/self/environ | cut -d= -f1 | grep '^BRIDGE_CRED_'
# expected: URL, TOKEN, EXPIRES, MAX_EXPIRES, ID, LANE, LEASE (no PAT)

# the helper points at the capability binary, not a store file
git config --local --get credential.helper
```

Broker audit checks (control plane):

```bash
sudo test -s "$STATE/audit.jsonl"
# the audit must name the entry/decision and must not contain a credential:
if sudo grep -qE 'ghp_|github_pat_|BEGIN .*PRIVATE KEY' "$STATE/audit.jsonl"; then
  echo "AUDIT LEAK" >&2; exit 1
fi
sudo grep -E '"event":"(key\.migrate|key\.use|use\.git|cap\.bootstrap|cap\.end)"' "$STATE/audit.jsonl" | tail -20
```

Expected audit shape:

- `key.import`/`key.migrate`: version, copies, deleted count, fingerprint;
- `cap.bootstrap` / `cap.end`: lease, lane, token id, ttl;
- `use.git`: entry, op, repo, decision (`allow`/`deny`), denial code;
- `key.use`: entry, version, fingerprint, allow; never the value;
- an admin route called on the data plane is `404` and a deny row;
- no `ghp_`, `github_pat_`, `cbt_`, `Bearer <token>` or Basic value anywhere in
  the audit/keys/report files.

## 9. Rollback order

Rollback is ordered so a lease never silently falls back to a static PAT.

1. **Stop new dispatches**: remove `BRIDGE_CRED_CAPABILITY_ONLY` then
   `BRIDGE_CRED_DISPATCH` from acp-remote and restart it. (Removing only
   capability-only while dispatch is on keeps the new path; removing dispatch
   first while capability-only is on is a startup error by design.)
2. **End leases**: run `cred-lease end` for every canary/production lease, or
   send SIGTERM to `cred-lease watch` (it revokes on exit). Confirm the audit
   has `cap.end` rows.
3. **Stop the broker**: `docker compose -f deploy/docker/compose.control.yml
   --profile cred-broker stop cred-broker`. The profile means it was never part
   of the default stack.
4. **Keep state**: do not delete `$STATE` (master key, `keys.json`,
   `capabilities.json`, `audit.jsonl`). They are the audit trail and the only
   way to restore the keystore.
5. **Image rollback**: retag the previous image before deploying, or rebuild the
   previous commit. `docker compose down` does not remove bind-mounted state.
6. **Config rollback**: set `bundle_push`, `lease_bootstrap`, `capability_only`,
   `keystore` to false (or remove the `cred-broker` service), restart. Unset
   switches restore the legacy path exactly.
7. **Migration rollback**:
   - If you are still in the report-only phase, nothing was deleted; simply
     stop using the entry.
   - After deletion, do not expect the old PAT back. Issue a fresh PAT, import
     it with `cred-key import` (or `migrate-staged` from the new staged file),
     and rotate the old PAT at the provider.
   - To remove a bad entry: `cred-key delete -name <name> -store ... -key-file ...`.
8. **Master-key rollback**: keep the old master key and a backup of the
   pre-rotation `keys.json` offline. `rotate-master` rewrites `keys.json`; the
   old key alone cannot decrypt the new file. Verify with `cred-key list` before
   destroying either copy.

## 10. Exact production deploy sequence

```bash
# 1. static gate (no Docker)
cd /work/bridge
python3 deploy/test_dockerfile_control_cred_image.py

# 2. build + runtime smoke
sudo docker build -f deploy/docker/Dockerfile --target control -t bridge-control:local .
CONTROL_IMAGE=bridge-control:local bash deploy/docker/smoke-test-control-cred.sh

# 3. state + key (once)
export STATE=/home/collin/.local/state/bridge/cred-broker
sudo -u collin install -d -m 0700 "$STATE"
sudo docker run --rm --user 1000:1000 \
  -v /home/collin/.local/state/bridge:/home/bridge/.local/state/bridge \
  --entrypoint /usr/local/bin/cred-key bridge-control:local init-key \
  -key-file /home/bridge/.local/state/bridge/cred-broker/master.key
sudo install -m 0600 "$STATE/master.key" /media/offline/cred-broker-master.key

# 4. report-only migration, review, then delete matching copies
#    (commands in sections 4 and 5)

# 5. config + broker (profile explicit)
sudo -u collin install -m 0600 /dev/null /home/collin/.config/bridge/cred-broker.json
# write the section 6 JSON, then:
sudo docker compose -f deploy/docker/compose.control.yml \
  --profile cred-broker up -d cred-broker
curl -fsS http://127.0.0.1:18996/healthz

# 6. canary lease + lane backtest (sections 7 and 8), then scrub lease copies
#    (section 5) and confirm the audit has no plaintext

# 7. only after the canary passes: enable acp-remote
#    BRIDGE_CRED_DISPATCH=on
#    BRIDGE_CRED_DISPATCH_MODE=lease
#    BRIDGE_CRED_CAPABILITY_ONLY=on
#    BRIDGE_CRED_ADMIN_SOCKET=/home/collin/.local/state/bridge/cred-broker/admin.sock
#    BRIDGE_CRED_URL=<lane-reachable broker base, e.g. the reverse-tunnel/CF base>
#    BRIDGE_CRED_DECLARATION_FILE=/home/collin/.config/bridge/lease-dispatch.json
#    BRIDGE_CRED_LEASE_TOKEN_FILE=/home/collin/.local/state/bridge/cred-broker/lease.token
```

Do not merge, deploy or restart from this branch as part of the change review.
The branch only proves the image and the default-off contract; the production
cutover is the sequence above, executed separately with the real custody
holders.

## 11. What was rehearsed on this branch (synthetic PAT only)

Commands matching sections 3–7 were run against a disposable directory with
`ghp_FAKE...`:

- `cred-key init-key` → 32-byte 0600 key;
- `cred-key migrate-staged` with report-only then delete → entry `v1` usable,
  two matching copies unlinked, decoy untouched;
- `cred-broker` with `keystore+lease_bootstrap+capability_only`, 0600 admin
  socket;
- `cred-lease bootstrap` → seven-value 0600 env file; unbound
  `/v1/capability` → 403 `lease-required`;
- data-plane fetch → 200; upstream saw exactly the Basic header for the
  keystore value and never the lane token;
- missing token, unknown entry, admin route on data plane, and post-`end`
  fetch were all denied;
- audit contained `key.migrate`, `key.use`, `use.git`, `cap.bootstrap`,
  `cap.end`, `deny`; no synthetic PAT, lane token or Basic value in
  `keys.json`, `audit.jsonl`, the migration report or broker logs.

The `go test` matrix in section 12 covers real local git clone/fetch/push,
partial clone, the full deny matrix, expiry/revocation and the capability-only
lease E2E.

## 12. Verification commands

```bash
# control image static contract (5 tests, mutation-validated)
python3 deploy/test_dockerfile_control_cred_image.py

# lane image regression (4871)
python3 deploy/test_dockerfile_lane_image.py

# mock chain: migrate -> broker -> capability -> deny -> audit
go test ./internal/credbroker/ -count=1 -run \
  'TestMigrateStagedPATHappyPath|TestKeyStoreInjectionE2E|TestE2ECloneFetchPushPartial|TestE2EDenyMatrix|TestE2ETokenExpiredAndRevoked|TestCapabilityOnly' -v

# full suite (one pre-existing flake: TestOrphanScanMaxKillsTruncates;
# it passes with -count=5 and is unrelated to this change)
go build ./...
go vet ./...
go test ./... -count=1
```

Runtime smoke (needs Docker and the built image):

```bash
CONTROL_IMAGE=bridge-control:local bash deploy/docker/smoke-test-control-cred.sh
```
