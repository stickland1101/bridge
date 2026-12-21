# pi provider credential reference — 2026-12-18

Branch: `fix/pi-provider-cred-ref-20261218`
Base: `beta` @ `873370f`
Status: **DONE** — marker `PI-PROVIDER-CRED-REF-DONE`.

Goal: pi provider credential reference (`cred://...`), startup injection without writing the secret to disk,
and a write-only dash entry. Real secret values are never printed or stored in this report.

## What changed

- `internal/piauth/credref.go`: `cred://<entry>` parser; deterministic env name
  `PI_CRED_KEY_<16 hex sha256(entry)>`; lazy keystore resolver using the single audited read path
  (`KeyStore.ResolveEntrySecret`, fail-closed on missing keystore/audit/expired/wrong kind);
  `rewriteCredRefs` rewrites `models.json` (`providers.*.apiKey|key`, `headers.*`) and
  `auth.json` (`key|apiKey|token`, `headers.*`) from `cred://entry` to `"$PI_CRED_KEY_*"`;
  transient env rendering with POSIX single-quote escaping and newline/NUL rejection.
- `internal/piauth/piauth.go`: `SyncWithLookup` / `SyncAllWithLookup` return resolved env pairs only;
  configs pushed to remote never contain plaintext or `cred://`; legacy `Sync`/`SyncAll` signatures kept.
- `cmd/acp-remote/{main.go,migrate.go}`: pi sessions resolve cred refs and merge env pairs;
  failure revokes credential dispatch and fails closed (`pi_cred_ref_failed`); resolved keys always
  go through the 0600 remote env file even when `-env-file=false`.
- `cmd/bridge/shim.go`: fail-closed `CRED-PI-REF-REFUSE/INJECT/FAIL`; remote sessions upload a 0600
  `.bridge-pi-cred-*.env`, explicitly `chmod 0600`, source then remove it in the remote shell;
  env values never enter argv.
- `internal/agents/config.go`: accepts `$VAR`, `{env:VAR}`, `cred://ENTRY`, `{cred:ENTRY}` for pi keys;
  rejects plaintext provider keys without echoing the value.
- `internal/credbroker/keystore.go`, `internal/credbroker/migrate_staged.go`, `internal/dash/{creds.go,page.go}`:
  value fingerprints removed from all outward JSON/views (`json:"-"`) and `fingerprint=` redacted
  from event/denial detail; dash credential view remains metadata-only and write-only for secrets.
- `deploy/acp-remote.env.example`: documented `BRIDGE_PI_CRED_STORE`, `BRIDGE_PI_CRED_KEY_FILE`,
  `BRIDGE_PI_CRED_AUDIT`, `BRIDGE_CRED_AUDIT_JSONL`, `BRIDGE_CRED_EVENTS_DB`.

## Smoke

All smoke values below are throwaway placeholders (`sk-SMOKE-fake-...` / `sk-DASH-fake-...`);
real host keys were never read or printed. Isolated checkout `/work/cred-ref2-iso-*`.

### 1) Injection path + real pi config consumer (`internal/piauth`, `cmd/acp-remote`, `cmd/bridge`, `internal/agents`)

Preconditions: temp keystore initialized via real `cred-key init-key` + `cred-key import -kind ai
-name ai/gptload -models '*'`, temp `$HOME/.pi/agent/{models.json,auth.json}` with
`"apiKey": "cred://ai/gptload"` and auth `"key": "cred://ai/gptload"`.

Exact command (temporary smoke harness invoked `piauth.SyncWithLookup` against a real HTTP
client/server, then inspected pushed remote files; harness removed after smoke):

```
go run ./cmd/credrefsmoke "$SM/home" "$SM/store" "$SM/master.key" "$SM/remote"
```

Redacted output (rc):

```
smoke_sync_rc=0
{"auth.json_bytes":89,"auth.json_has_cred_ref":false,"auth.json_has_fake_secret":false,"auth.json_has_ref":true,"env_key":"PI_CRED_KEY_85F73AE7AC428A2E","env_value_len":40,"env_value_prefix_is_fake":true,"models.json_bytes":391,"models.json_has_cred_ref":false,"models.json_has_fake_secret":false,"models.json_has_ref":true,"settings.json_bytes":163,"settings.json_has_cred_ref":false,"settings.json_has_fake_secret":false,"settings.json_has_ref":false}
PIAUTH AUTH-PUSH-CRED-REF auth.json refs=1 已改写为 $PI_CRED_KEY_*（值只经进程环境下发，不写配置）
PIAUTH AUTH-PUSH-CRED-REF models.json refs=1 已改写为 $PI_CRED_KEY_*（值只经进程环境下发，不写配置）
PIAUTH AUTH-PUSH-SETTINGS-RETRY 补 retry 块（maxRetries=8 baseDelayMs=10000 maxAgentDelayMs=30000）
PIAUTH AUTH-PUSH auth.json bytes=89
PIAUTH AUTH-PUSH models.json bytes=391
PIAUTH AUTH-PUSH settings.json bytes=163
models.json has_secret=False has_cred_ref=False apiKey="$PI_CRED_KEY_85F73AE7AC428A2E"
auth.json  has_secret=False has_cred_ref=False key="$PI_CRED_KEY_85F73AE7AC428A2E"
```

Real config consumer (pi 1.8.0) loading the pushed agent dir with only the injected process env:

```
env -i PATH="$PATH" HOME="$SM/home" PI_CODING_AGENT_DIR="$SM/remote/.pi/agent" \
  PI_CRED_KEY_85F73AE7AC428A2E=<fake-secret> pi auth check --provider gptload --json
env -i PATH="$PATH" HOME="$SM/home" PI_CODING_AGENT_DIR="$SM/remote/.pi/agent" \
  PI_CRED_KEY_85F73AE7AC428A2E=<fake-secret> pi --list-models
env -i PATH="$PATH" HOME="$SM/home" PI_CODING_AGENT_DIR="$SM/remote/.pi/agent" \
  pi auth check --provider gptload --json
```

Redacted output (rc):

```
pi_auth_check_rc=0
json= {"status":"ready","provider":"gptload","authType":"api_key"}
has_secret= False
pi_list_models_rc=0
provider  model                context  max-out  thinking  images
gptload   deepseek-v4.1-flash  128K     16.4K    no        no
has_secret_in_models_output=0
pi_auth_check_noenv_rc=1
json= {"status":"not_ready","provider":"gptload","reason":"credentials_not_configured"}
```

### 2) Dash write-only entry real startup smoke (`internal/dash`, `cmd/bridge`)

Exact command (real `bridge dash -listen 127.0.0.1:18765 -auth-file ... -creds-store ... -creds-key-file ...`):

```
curl -sS -u admin:smokepw -X POST -H 'X-Bridge-Dash: 1' -H 'Content-Type: application/json' \
  --data-binary @$SM/dash-body.json http://127.0.0.1:18765/api/creds
curl -sS -u admin:smokepw http://127.0.0.1:18765/api/creds
```

`dash-body.json` imported `{"op":"import","name":"ai/smoke-dash","kind":"ai","upstream":"...",
"models":["*"],"secret":"<fake-placeholder>"}`.

Redacted output (rc):

```
POST_HTTP=200
GET_HTTP=200
post_ok= True post_entry_keys= ['expires_at', 'kind', 'name', 'needs_rotation', 'policy', 'status', 'updated_at', 'upstream', 'use_count', 'version'] post_has_secret= False post_has_fingerprint= False
get_ok= True get_names= ['ai/gptload', 'ai/smoke-dash'] get_has_secret= False get_has_fingerprint= False
{"ts":1797570797,"user":"admin","action":"creds.import","target":"ai/smoke-dash","ok":true,"reason":"import","remote":"127.0.0.1:44384"}
dash_smoke_rc=0
```

### 3) Regression tests

```
go test ./internal/piauth ./internal/agents ./internal/dash ./internal/credbroker ./cmd/bridge ./cmd/acp-remote
```

Result rc=0: all six packages `ok` (cmd/bridge 37.616s, cmd/acp-remote 82.534s; others ok/cached).

## New issues

None in this lane. (Operational note: pi config parsing fails closed with
`credentials_not_configured` when the injected `PI_CRED_KEY_*` env var is absent, as smoke 1 confirms.)

PI-PROVIDER-CRED-REF-DONE
