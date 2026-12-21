# Dash mobile F1 CSS fix 20261206

- Status: DONE (seg3 closure — this commit)
- Branch: fix/dash-mobile-f1-20261206 (branch-only; no main write, no deploy, no local packaging)
- Remote (explicit): https://github.com/stickland1101/bridge.git
- Base main: f0f697a16d4da83d03f7e14d63e65c1c700774bb
- Defect basis: conv 3542 mobile merge re-verify PARTIAL F1 — log page `#logSource`
  intrinsic width 393px overflows a 390px viewport. Not introduced by the merge
  (d18049c fixed `.src-add` but missed `.log-tools` / `#logSource`).
- Scope: `.log-tools/#logSource` responsive containment (390px no horizontal
  overflow, touch targets >=44px, no desktop regression).

## Gate0

- Credential staging checked by byte count and mode only (397 bytes, mode 600);
  credential values were not printed or copied into any file/report/prompt.
- `mkdir -p ~/.config/git`, copied staging credentials to the git credential
  store location, `chmod 600`, `git config --global credential.helper store`.
- `timeout 60 git ls-remote https://github.com/stickland1101/bridge.git HEAD`
  -> rc=0, HEAD=f0f697a16d4da83d03f7e14d63e65c1c700774bb (matches stated main).
- Clone: exclusive directory, `--filter=tree:0 --sparse --no-checkout`
  (no `blob:none`, no full/raw clone or fetch).

## Segments

- seg0 `9c439362441b8be8f84be0d197f5717236ed2105`: this report skeleton.
  Pushed; `ls-remote` read-back of the branch matched local HEAD.
- seg1 `4e00ef1bdf55ddd5cf184df5ccc1b4242e3296f6`: CSS fix in
  `internal/dash/page.go` (+ targeted regression test). Pushed; `ls-remote`
  read-back matched.
- seg2 `559c11392d5c9aaac1142800f3e3082571b8d210`: agent-browser local-preview
  verification (390px + desktop, screenshots, console/network), targeted +
  bilateral test reconciliation, Drive evidence. Pushed; `ls-remote`
  read-back matched, and main was re-read at f0f697a (unchanged).
- seg3: final closure (this commit): status/marker flip only, no code change.

## Defect analysis

- `internal/dash/page.go`: `#logSource` is a `select.input` inside a `label`
  inside `.log-tools` (flex-wrap). Options are rendered as
  `name + ' · ' + size + ' · ' + age [+ ' [自动]']`, so the select's intrinsic
  (min-content) width can exceed the card content width at 390px; neither the
  label nor the select had `min-width:0` / `max-width:100%` containment.
- d18049c-era mobile rules give `.input` min-height 44px at <=640px, but do not
  constrain `.log-tools` labels/selects horizontally (`.src-add .input` got
  `min-width:0;width:100%`, `.log-tools` did not).

## Fix (seg1)

Only `internal/dash/page.go` CSS, in the trailing `@media (max-width:640px)`
block (i.e. after the base `.log-tools`/`.input`/`.src-add` rules, so the
cascade wins at <=640px and desktop is untouched):

```css
.log-tools{min-width:0;max-width:100%}
.log-tools label{min-width:0;max-width:100%}
.log-tools label:has(> .input){flex:1 1 120px}
#logs .log-tools label:has(> #logSource){flex:2 1 180px}
.log-tools .input{min-width:0;max-width:100%;flex:1 1 auto}
#logSource{min-width:0;max-width:100%;flex:1 1 auto}
```

Touch height is unchanged and comes from the pre-existing rules in the same
block (`.input{min-height:44px...}`, `.log-tools .chk{min-height:44px...}`).
New regression test `internal/dash/dash_mobile_f1_test.go` pins the six
containment rules, the 44px input rule they rely on, the `#logSource` element,
and the cascade order vs the base rules.

## Browser verification (seg2)

Setup (per task): `npm i -g agent-browser && agent-browser install`
(agent-browser 0.45.0, Chrome 158 already present, rc=0), headless
(no `--headed`), `--session dash-mobile-f1` on every command, and
`skills get core` fetched before `skills get dogfood` (both rc=0, read first).

Local preview: `go build ./cmd/bridge` to a /tmp binary (preview only — no
dist/bundle/docker packaging), `bridge dash` on `127.0.0.1:18765` (loopback
no-auth preview mode, empty backends config, preview HOME with planted `*.log`
sources including a long auto-discovered name so the longest option text
reproduces the ~393px intrinsic width). The same planted data was served by a
main binary (f0f697a) and the fix binary (4e00ef1); each run verified the
served document actually contained (fix) or omitted (main) the new rule,
because a same-URL `open` can reuse the previous document — `reload` was used.
The logs section was reached through the real UI path (`#logs` hash, scrolling
`#content` to the logs section so the scroll spy loads sources/log; log lines
and meta populated in both mobile runs).

Mobile emulation: `set device "iPhone 12"` -> 390x844 CSS px, DPR 3,
`data-device=mobile`. Desktop: fresh session state, `set viewport 1280 900 1`
-> `data-device=desktop`.

### Results (all widths CSS px)

| Run | Viewport | doc/body scrollWidth | #logSource w x h (right) | label w | #logs overflowers |
|-----|----------|----------------------|--------------------------|---------|-------------------|
| main (baseline) | 390x844 | 390 / 390 | 383 x 44 (434) | 401 | 5 (tools/label/select/meta/logView all right=434) |
| fix | 390x844 | 390 / 390 | 170 x 44 (221) | 188 | 0 |
| main | 1280x900 | 1280 / 1280 | 331 x 32 (646) | 361 | 0 |
| fix | 1280x900 | 1280 / 1280 | 331 x 32 (646) | 361 | 0 |

- Mobile baseline reproduces F1: the select/label/tools/log-view boxes extend
  to right=434, past the 390 viewport (clipped at the card's right edge).
  Page-level `scrollWidth` stays 390 even on main because ancestors clip
  overflow — the defect is element-level, exactly as reported in conv 3542
  (~393px intrinsic; here 401px label because the planted longest option's
  age text `13m 前` is one character wider than at first measurement).
- Mobile fix: tools bar is 324 wide (x=33..357, inside the card), no element
  in `#logs` crosses the viewport (overflowers = []). Selected source text is
  truncated by the select at 390 (full names remain in the dropdown) — the
  same tradeoff as the existing `.src-add .input` containment.
- Touch targets on the logs toolbar (mobile fix): `#logSource` 170x44,
  `#logLines` 94x44, auto-refresh label 79x44, `#logReload` 54x44 — all >=44.
- Desktop: main and fix are item-for-item identical (331x32 select,
  65x32 lines select, 72x19.2 chk label, 56x36 button) — the fix lives only
  inside `max-width:640px`, so no desktop regression.

### Console / network (fix runs)

- Console: empty (0 bytes) and page errors: empty (0 bytes), mobile + desktop.
- Network: every captured request 200, plus favicon 204 — zero failures.
  (fix mobile: 37 requests = 36x200 + 1x204; fix desktop: 7 = 6x200 + 1x204.)

### Screenshots (Drive, sha256)

- `screenshots/main-mobile-390-logs.png` b838bc7cd7188da26d7b46cbdd58d111c8e33b1c66cfddbd0b45e6d1bb27d87b
- `screenshots/fix-mobile-390-logs.png` f58f95726b5f706c5d0a7232893f16a15859869da3f827eadda328c44444e5be
- `screenshots/main-desktop-1280-logs.png` 4402b6468d22479db01375c838090b7d2a128ed93e51de74e6b3dbac43197c17
- `screenshots/fix-desktop-1280-logs.png` 196eb32f691159e7147f70346f8687449c30f92cd0785017b1026ee4d9ddd8fa

## Tests (seg2)

Toolchain: Go 1.27.1 (`GOTOOLCHAIN=local`) downloaded to /tmp (no local Go on
this lease); caches under /tmp. No test artifacts enter git.

- New regression test on main (test file temporarily copied into a main
  worktree): RED as expected — the 6 containment markers + cascade anchor are
  missing on main; the 44px-input and element markers are present there.
- New regression test on fix: PASS.
- Targeted package `go test ./internal/dash/ -count=1`: fix ok, main ok
  (failure sets both empty).
- Full `go test ./... -count=1`, fix side: rc=0, 47 ok / 0 FAIL / 4 no-test-files.
- Full, main side first run: rc=1 — one timing flake,
  `TestV1ReferenceReallyStorms` (`internal/tunnel`, 447 frames in 400ms under
  full-suite load). Isolated reruns of that single test PASS on both sides,
  and the full `internal/tunnel` package PASSes on both sides. Main full
  rerun: rc=0, 47 ok / 0 FAIL / 4 no-test-files.
- Bilateral reconciliation (fix full vs main full rerun): ok-set symmetric
  difference = empty, failure-set symmetric difference = empty,
  no-test-files sets identical. The first main run's single flake is disclosed
  above, not hidden.

## Drive evidence (seg2)

- Before writing: `rclone about` on the Drive remote (config via
  `RCLONE_CONFIG=/work/rclone-stage/rclone.conf`; config values never printed)
  -> Total 15 GiB, Used 7.856 GiB, Free 7.144 GiB.
- Uploaded to `gdrive:bridge-dash-mobile-f1fix-20261206/`:
  `screenshots/` (4 PNGs above) + `metrics/` (browser summary + per-run
  metrics/console/errors/network + test logs), 31 objects, 868925 bytes.
  Read-back `lsf -R` + `size` verified after upload. Screenshots/metrics are
  Drive-only data products: none are committed to git.

## Compliance

- Branch-only: only `fix/dash-mobile-f1-20261206` was pushed (seg0, seg1,
  seg2, seg3). No write to main (re-read unchanged at f0f697a), no deploy, no
  dist/bundle/docker local packaging (the /tmp preview binary was
  build-for-preview only).
- No secret/token value was written to any file, prompt line, or this report;
  the preview ran loopback no-auth and needed no credentials. The git
  credential staging was handled by byte count/mode only (Gate0).

## Closure (seg3)

- Final branch diff vs main f0f697a: `internal/dash/page.go` (+13 CSS lines),
  `internal/dash/dash_mobile_f1_test.go` (new), and this report — nothing else.
- Local cleanup done after Drive upload verification: preview HOME/binaries,
  evidence working copies, the main-baseline worktree, and the /tmp Go
  toolchain/caches were removed. The Drive folder above is the sole retained
  copy of screenshots/metrics/test logs; nothing of it is in git.
- Acceptance: 390px logs page has no element overflow and all toolbar touch
  targets >=44px; desktop 1280 metrics identical main vs fix (no regression);
  console/errors empty and network zero-failure on fix runs; targeted and
  full bilateral failure sets symmetric-difference 0 (one disclosed tunnel
  timing flake on main's first full run, green on rerun on both sides).

DASH-MOBILE-F1FIX-DONE
