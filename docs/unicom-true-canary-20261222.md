# unicom true canary + unpin runbook (2026-12-22)

Lane: `fix/unicom-true-canary-20261222`

Marker: `UNICOM-TRUE-CANARY-DONE`

Package: `deploy/canary/unicom-canary/true-canary.mjs` (reuses
`common.mjs` scanners/health and `gate0.mjs`; no copied dispatch logic).

This runbook only describes how to prove the real `unicom-win` lane and how to
flip the codeg `-backend colab` pin **after** that proof. It never writes the
production pin by itself. `UNKNOWN != PASS`.

## 1. Preconditions (all must exist on the control plane)

| Resource | Exact requirement |
| --- | --- |
| relay | `curl -fsS http://127.0.0.1:19024/v1/health` returns HTTP 200 JSON with `os=windows` and `ok != false` |
| canary backends | one entry named `unicom`, `unicom-win` or `agent`; `url=http://127.0.0.1:<port>`; `kind=resident`; no `-fallback` in the canary agent args |
| codeg CLI | `codeg-cli` on PATH |
| installed cache | `~/.local/share/codeg/acp-binaries` is a readable directory |
| agent spec | `~/.local/state/bridge/custom-agent-pi-unicom-probe.json` exists (0600) |
| serve log | a fresh `unicom-win` `serve.log` slice is copied to the control plane |
| transcript | the codeg transcript path for the canary external id |

Missing any row is a **BLOCKED**, not a reason to guess or force PASS.

## 2. Dispatch the minimal real lane

```bash
node deploy/canary/unicom-canary/true-canary.mjs --dispatch \
  --run-dir "/work/unicom-true-canary-$(date -u +%Y%m%dT%H%M%SZ)" \
  --lane-id "lane-unicom-true-canary-$(date -u +%Y%m%dT%H%M%SZ)" \
  --marker UNICOM-TRUE-CANARY-DONE \
  --relay-health-url http://127.0.0.1:19024/v1/health \
  --config "$HOME/.config/bridge/canary/backends-unicom-win.json" \
  --serve-log "/path/to/unicom-serve-slice.log" \
  --transcript "$HOME/.local/share/codeg/acp-transcripts/pi-unicom-probe/<external_id>.jsonl" \
  --codeg-cli codeg-cli \
  --agent custom:pi-unicom-probe \
  --workdir /home/collin/bridge \
  --target-repo /home/collin/bridge \
  --wait-seconds 300 --sample-seconds 5
```

The script really runs `codeg-cli run -a custom:pi-unicom-probe -w ... -q ...`.
The prompt asks the remote turn to run `hostname`, `node --version`,
`git --version`, `pi --version` and finish with `UNICOM_TRUE_CANARY_OK`.

`TRUE-CANARY-PASS` requires **all** of:

1. Gate0 OK (not `hcss-ecs-47d5`, `/work`, broker rewrite, disk).
2. Relay health 200 + `os=windows` at baseline and at the end.
3. Exactly one unicom backend entry, loopback HTTP, resident.
4. `codeg-cli --help` rc 0; installed cache and agent spec readable.
5. Real codeg dispatch rc 0.
6. Transcript grows by `>0` bytes and contains a structured `turn_end`
   (`{"type":"turn_end"}` or `{"k":"turn_end"}`).
7. Transcript contains hostname, node, git and pi evidence plus the canary
   marker (or every `--expect REGEX` supplied by the operator).
8. `serve.log` grows by `>0` and has no `403 Forbidden`,
   `path outside allowed roots`, `decision=fallback`, `backend=colab|kaggle`,
   `ERR unauthorized|deregistered`, or token-like literal.
9. No forbidden pattern in the transcript.

Any failure prints `TRUE-CANARY-BLOCKED reasons=...` and exits 2. `--check-only`
preflight is never PASS.

## 3. Unpin: flip `-backend colab` (codeg spec), not bridge code

The pin lives in the codeg custom-agent spec, not in this repository:

- spec file: `~/.local/state/bridge/custom-agent-pi-remote.json` (0600)
- API: `POST http://127.0.0.1:3080/api/acp_save_custom_agent`
  (`:44313` returns 404)
- token: the codeg service token (never print it)

### 3.1 Freeze and back up

```bash
SPEC="$HOME/.local/state/bridge/custom-agent-pi-remote.json"
BK="$SPEC.bak-unpin-$(date -u +%Y%m%dT%H%M%SZ)"
stat -c '%a %s %n' "$SPEC"
sha256sum "$SPEC" | tee "$BK.sha256.before"
cp -p "$SPEC" "$BK"
sha256sum "$BK" >> "$BK.sha256.before"
python3 - "$SPEC" <<'PY'
import json,sys
d=json.load(open(sys.argv[1])); r=d.get("data",d)
r=r["agents"][0] if isinstance(r,dict) and "agents" in r else r
b=next(iter(r["spec"]["binary"].values()))
print("registryId", r.get("registryId"), "args", [a for a in b["args"] if a in ("-backend","colab","auto","-fallback")])
PY
```

Require exactly one `-backend colab` and record every other arg unchanged.

### 3.2 Flip only that value

```bash
python3 - "$SPEC" "$SPEC.flip.json" <<'PY'
import json,sys
src,out=sys.argv[1],sys.argv[2]
d=json.load(open(src)); r=d.get("data",d)
r=r["agents"][0] if isinstance(r,dict) and "agents" in r else r
b=next(iter(r["spec"]["binary"].values())); a=b["args"]
i=a.index("-backend"); assert a[i+1]=="colab", a[i+1]
a[i+1]="auto"                      # resident > colab > kaggle
json.dump({"params":r}, open(out,"w"), ensure_ascii=False)
PY
curl -fsS -X POST "http://127.0.0.1:3080/api/acp_save_custom_agent" \
  -H "Authorization: Bearer $CODEG_TOKEN" -H 'Content-Type: application/json' \
  --data-binary @"$SPEC.flip.json" >/dev/null && echo SAVED
```

Then `acp_list_custom_agents` must show `-backend auto` and the same binary
sha256. Shadow-compare first, then one real lane. Watch `turn_end`, slots and the
remote hostname.

### 3.3 Rollback (hard-coded)

```bash
cp -p "$BK" "$SPEC"
sha256sum -c "$BK.sha256.before"
# re-save the ORIGINAL body through the same API (or restore in the UI)
curl -fsS -X POST "http://127.0.0.1:3080/api/acp_save_custom_agent" \
  -H "Authorization: Bearer $CODEG_TOKEN" -H 'Content-Type: application/json' \
  --data-binary @"$BK" >/dev/null && echo RESTORED
# verify: acp_list_custom_agents shows -backend colab again
```

Stop the canary session. If a unicom entry was added to `backends.json`, restore
its backup and reload. **Never** edit `sched.json` `routing.order` as part of the
flip or rollback. If the API is down, restore the file and use the UI/API; do not
write the codeg DB; restart only as a last resort after the file is restored.

Irreversible rule: no flip without a recorded `TRUE-CANARY-PASS`, no PASS from a
fixture, no `-fallback` hiding a failed unicom selection.
