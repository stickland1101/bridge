# Shadow owner deployment (isolated laneq)

This directory is the host-side shadow-owner spec. It reuses the resident
owner wiring already shipped in `deploy/docker/` and `deploy/systemd/`, but
pins the shadow state to an isolated `state/laneq-shadow/` tree.

## Layout

With `BRIDGE_LANEQ_SHADOW_ROOT=/home/collin/.local/state`:

```
/home/collin/.local/state/laneq-shadow/
  lane-queue.db          # BRIDGE_LANE_QUEUE
  dispatches.jsonl       # BRIDGE_DISPATCH_LEDGER
  laneq-sink.jsonl       # BRIDGE_LANE_SINK_LEDGER
  bridge.db              # optional BRIDGE_DB, only if unified writes are enabled
  seed.log               # ready-ticket seed cron output
```

The path is `.../state/laneq-shadow`, never the shared production prefix
`/home/collin/.local/state/bridge`. The fail-closed guards in
`cmd/bridge/laneq.go` and `internal/lanequeue/shadow_isolation.go` reject
implicit or production queue/ledger/sink-ledger paths.

## Resident owner

Use the existing units (or the `laneq` Compose profile):

- `deploy/systemd/bridge-laneq-sink.service`
- `deploy/systemd/bridge-laneq-owner.service`
- `deploy/docker/compose.control.yml` service `laneq-owner`

They run:

- sink: `bridge laneq sink -sink-listen 127.0.0.1:8791 -sink-mode shadow`
- owner: `bridge laneq serve ... -dispatch-url http://127.0.0.1:8791/dispatch -health-listen 127.0.0.1:8790`
- health: loopback `/healthz` on both listeners, parsed by
  `deploy/docker/healthcheck-laneq.sh` (serve `ok/role/paused/degraded`,
  sink `mode=shadow/paused=false`)
- restart self-heal: systemd `Restart=always` + `RestartSec=3`, or Compose
  `restart: unless-stopped`; the owner entrypoint also tears down both
  children if either exits, so the supervisor restarts them as one unit.

Install the example env at `/etc/bridge/laneq.env` (mode 0600), then:

```
sudo systemctl daemon-reload
sudo systemctl enable --now bridge-laneq-sink.service bridge-laneq-owner.service
```

Do not set `BRIDGE_LANE_SINK_MODE=real`, `BRIDGE_LANE_ALLOW_REAL=1` or a
`CODEG_TOKEN` during the shadow stage.

## Ready-ticket seed

`cmd/laneq-shadow-seed` turns pending PLAN checkboxes and/or dispatch-ledger
rows into queued standby tickets. It only calls `store.Enqueue`; it never
starts serve/sink and never dispatches a ticket. Build it with
`go build -o /usr/local/bin/laneq-shadow-seed ./cmd/laneq-shadow-seed`.

```
laneq-shadow-seed \
  -root /home/collin/.local/state \
  -plan /home/collin/.config/bridge/PLAN.md \
  -ledger /home/collin/.local/state/laneq-shadow/candidates.jsonl \
  -min 6 -max 6 -workdir /work/bridge
```

`deploy/cron/bridge-laneq-shadow-seed.cron` is the periodic spec. It keeps at
least six dependency-ready standby tickets without producing a real dispatch.
Re-running is idempotent: candidate keys map to stable `shadow-seed-*`
dispatch IDs and existing tickets are deduped.

## Rollout

1. **Shadow**: sink `-sink-mode shadow`; owner dispatches only into the
   loopback shadow sink. Prove `laneq-sink.jsonl` has only
   `mode=shadow/outcome=shadow/http=200`, fake/real codeg hit count is zero,
   and `scripts/laneq-shadow-owner-smoke.sh` exits 0.
2. **Single project**: only after shadow evidence is GO, enable real dispatch
   for exactly one project with a reviewed drop-in, a real codeg token from the
   environment, and `BRIDGE_LANE_ALLOW_REAL=1`. Keep the isolated ledgers and
   roll back by removing the drop-in.
3. **Full**: only after the single-project canary has clean receipts, broaden
   the reviewed project list. Never flip all projects directly from shadow.

## Verification

```
bash scripts/laneq-shadow-owner-smoke.sh
go test ./internal/laneqshadow
bash scripts/laneq-shadow-cutover-acceptance.sh   # with the isolated env
```

LANEQ-SHADOW-WIRING-DONE
