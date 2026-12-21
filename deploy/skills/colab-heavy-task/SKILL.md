---
name: colab-heavy-task
description: Use when a task is expected to use more than about 100 MB of memory, or when local memory headroom is low. Examples: go test/build, npm/pnpm/yarn/pip installs, Node/Python data jobs, cargo/docker builds, heavy agent subruns. Prefer running it on the Colab backend through bridge, with a preflight and local/agent fallback.
---

# Colab heavy task

Run heavy work on the Colab backend (11GB RAM) so the local host and codeg
sessions stay unblocked. Prefer Colab, but never block or kill local sessions
just to use it.

## When to use

- Estimated peak RSS >= `COLAB_TASK_MEM_MB` (default 100), or
- `bridge sched status` local headroom < `COLAB_LOCAL_HEADROOM_MB` (default 200).
- Typical commands: `go test ./...`, `go build`, `npm/pnpm/yarn/pip install`,
  `node` build/test, `cargo build`, `docker build`, large data jobs.

## Preflight (always)

Run `scripts/preflight.sh` first. It checks:

- `bridge status`: the `colab` line must be `yes`, no 503, and session slots
  below the max (currently 2).
- `bridge sched colab`: the Colab lease must be `status=active` and
  `admit: true`, not stopped/expired.
- `bridge sched status`: local headroom/adapters.

If Colab is unavailable (for example lease stopped/expired or HTTP 503), fall
back to local (or the `agent` backend) and say why. Do not block the local
codeg or kill its sessions.

## Remote artifacts

Colab is ephemeral. Install/verify adapters and the workspace symlink with the
declarative manifest instead of manual curl/tar:

```bash
bridge artifacts ensure -backend colab -v   # idempotent, sha256 checked
bridge artifacts gc -backend colab -ttl 168h
```

`scripts/setup.sh` is now just a lease preflight plus `artifacts ensure`.
`acp-remote -ensure` (default) does the same check before a session starts.

## One-shot task

```bash
bash <this-skill-dir>/scripts/run.sh -- <command...>
```

`run.sh`:

- detects if it is already on the Colab (`/work/acp-bun` or `COLAB_RUNTIME=1`)
  and just runs the command there;
- runs locally when the estimate is below the threshold and local headroom is
  healthy;
- otherwise preflights, then runs
  `bridge exec -backend colab -cwd "$PWD" -timeout "$COLAB_TASK_TIMEOUT" -- <command>`;
- on preflight failure or a dial/503 transport error, reruns locally and logs
  the fallback;
- logs to `~/.local/state/bridge/colab-task.log`.

Environment knobs:

```text
COLAB_TASK_MEM_MB=100          # route threshold
COLAB_LOCAL_HEADROOM_MB=200    # route if local headroom is below this
COLAB_TASK_TIMEOUT=1800        # bridge exec timeout (seconds)
COLAB_FORCE=1                  # force Colab even for small tasks
BRIDGE_BIN=/home/collin/.local/bin/bridge
```

## Long-lived / interactive agents

Do not try to migrate the current ACP session. Use the codeg custom agents,
which run the adapter/CLI on Colab through a local 6-7MB bridge shim:

- `custom:claude-remote` - claude-agent-acp (Bun 0.109.1) on Colab
- `custom:pi-remote` - pi-acpinator + pi on Colab

Use `scripts/agent.sh claude|pi "<prompt>"` (wraps `codeg-cli run -a ...`) or
the codeg UI.

## Safety and limits

- No secrets in argv: acp-remote writes sensitive env to a remote 0600 file
  (`/tmp/.acp-env`) by default; bridge redacts its logs. `artifacts gc` removes
  stale env files left by abnormal exits.
- Colab session slots are backend/lease-reported; check `bridge status` (0/unknown means no self-imposed cap) and do not fill reported slots with trivial jobs.
- The Colab runtime is ephemeral. If the lease is stopped/expired, the user must
  start/renew it; the skill only uses an available runtime.
- Remote `codeg-mcp` is unavailable; ACP host fs/terminal still work.
- Clean remote temp and close sessions; leave the local reaper alone.

## Verify

- Report the chosen backend, output and exit code.
- Check `bridge status` / `bridge sched colab` after the task.
- Remote failures must be explicit; do not report a generic "only status
  updates / no reply".
