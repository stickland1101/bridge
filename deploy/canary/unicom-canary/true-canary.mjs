#!/usr/bin/env node
// True unicom canary: one minimal codeg lane over the unicom relay.
//
// PASS requires ALL of:
//   - Gate0 positive checks (not the control plane host, /work, broker rewrite, disk)
//   - relay health reachable and os=windows
//   - exactly one canary backend entry for unicom/unicom-win/agent, loopback + resident
//   - codeg CLI present; agent spec + acp-binaries installed-cache readable
//   - a real `codeg-cli run` dispatch (not a unit test / not a dry run)
//   - transcript growth > 0 with a structured turn_end
//   - hostname + toolchain evidence in the transcript
//   - serve.log growth > 0 with no forbidden pattern (403/path/fallback/colab/token)
//
// UNKNOWN is never PASS. This script never changes the production pin; it prints
// the flip/rollback plan with --print-flip-plan.
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import {
  parseArgs, boolArg, sanitize, logLine, run, describeRun,
  sleep, Scanner, healthCheck, forbiddenHits, UNICOM_NAMES,
} from './common.mjs';
import { runGate0 } from './gate0.mjs';
import { validateBackendsConfig } from './backends-validate.mjs';
import {
  loadCodegToken, listCodegAgents, findAgentRow, agentIdOf,
  extractSpecArgs, inspectInstalledCache, checkNginxInstalledVersionPatch,
  argValues, flagCounts,
} from './codeg-api.mjs';
const DEFAULT_PROMPT = [
  'Minimal unicom canary lane. On the machine where you run:',
  '1) run `hostname`',
  '2) run `node --version`',
  '3) run `git --version`',
  '4) run `pi --version` (if pi is missing, print `pi=missing`)',
  'Do not modify any file. Then reply exactly: UNICOM_TRUE_CANARY_OK',
].join('\n');

const FLIP_PLAN = `UNICOM UNPIN PLAN (hard-coded; codeg spec pin, no bridge code change)
Preconditions: TRUE-CANARY-PASS evidence + backends PREFLIGHT-OK + explicit approval;
run deploy/canary/unicom-canary/preflight-unpin.mjs and require UNPIN-PREFLIGHT-OK.
1. Read/backup the spec (no secret values):
   SPEC=$HOME/.local/state/bridge/custom-agent-pi-remote.json
   stat -c '%a %s %n' "$SPEC"; sha256sum "$SPEC"
   BK="$SPEC.bak-unpin-$(date -u +%Y%m%dT%H%M%SZ)"
   cp -p "$SPEC" "$BK"; sha256sum "$SPEC" "$BK" > "$BK.sha256"
2. Flip ONLY the -backend value colab -> auto in args (keep -fallback and every
   other arg byte-identical); require exactly one -backend colab before writing:
   python3 - "$SPEC" "$SPEC.flip.json" <<'PY'
import json,sys
src,out=sys.argv[1],sys.argv[2]
d=json.load(open(src)); row=d.get("data",d)
row=row["agents"][0] if isinstance(row,dict) and "agents" in row else row
b=next(iter(row["spec"]["binary"].values())); a=b["args"]
i=a.index("-backend"); assert a[i+1]=="colab", a[i+1]; a[i+1]="auto"
json.dump({"params":row},open(out,"w"),ensure_ascii=False)
PY
3. Save through the API (never write the codeg DB):
   curl -fsS -X POST "$API/acp_save_custom_agent" -H "Authorization: Bearer $TOKEN" \\
     -H 'Content-Type: application/json' --data-binary @"$SPEC.flip.json"
4. Verify: acp_list_custom_agents shows pi-remote args -backend auto; binary
   sha256 unchanged. Then shadow-compare, then one real lane; watch turn_end,
   slots, hostname. Any anomaly -> rollback immediately.
ROLLBACK (exact):
   cp -p "$BK" "$SPEC"; sha256sum -c "$BK.sha256"
   POST acp_save_custom_agent with the original spec body (or restore in UI)
   acp_list_custom_agents must show -backend colab again; compare args sha256
   stop the canary session; if unicom was added to backends.json restore its
   backup and reload; NEVER edit sched.json routing.order as part of rollback.
   If the API is down: restore the file and use the UI/API; do not write the DB;
   restart only as last resort after the file is restored.
Full runbook: docs/unicom-true-canary-20261222.md`;

function expandHome(p) {
  if (!p) return p;
  if (p === '~') return os.homedir();
  if (p.startsWith('~/')) return path.join(os.homedir(), p.slice(2));
  return p;
}

function readJson(file) {
  try {
    return { ok: true, value: JSON.parse(fs.readFileSync(file, 'utf8')) };
  } catch (e) {
    return { ok: false, error: e.message };
  }
}

function isFile(p) {
  try { return fs.statSync(p).isFile(); } catch { return false; }
}

function isDir(p) {
  try { return fs.statSync(p).isDirectory(); } catch { return false; }
}

function parseTurnEnd(text) {
  let found = false;
  for (const line of String(text).split(/\r?\n/)) {
    const s = line.trim();
    if (!s) continue;
    try {
      const o = JSON.parse(s);
      if (o && (o.type === 'turn_end' || o.k === 'turn_end')) found = true;
    } catch {
      if (/"?(type|k)"?\s*:\s*"?turn_end"?/.test(s)) found = true;
    }
  }
  return found;
}

function defaultExpects() {
  return [
    { name: 'canary-marker', re: /UNICOM_TRUE_CANARY_OK/ },
    { name: 'hostname-evidence', re: /\bhostname\b/i },
    { name: 'node-evidence', re: /\bnode\b/i },
    { name: 'version-evidence', re: /\bv?\d+\.\d+\.\d+\b/ },
    { name: 'git-evidence', re: /\bgit version\s+\d+\.\d+\.\d+/i },
    { name: 'pi-evidence', re: /\bpi\b[^\n]{0,60}(\d+\.\d+\.\d+|missing)/i },
  ];
}

function repeatedArg(argv, name) {
  const out = [];
  for (let i = 0; i < argv.length; i++) {
    if (argv[i] === `--${name}` && i + 1 < argv.length) out.push(argv[++i]);
    else if (argv[i].startsWith(`--${name}=`)) out.push(argv[i].slice(name.length + 3));
  }
  return out;
}

function parseExpects(argv) {
  const list = repeatedArg(argv, 'expect');
  if (!list.length) return defaultExpects();
  return list.map((s, i) => ({ name: `expect-${i + 1}`, re: new RegExp(String(s)) }));
}

async function main() {
  const args = parseArgs(process.argv.slice(2),
    new Set(['dispatch', 'check-only', 'print-flip-plan', 'fixture', 'notify-blocked']));

  if (boolArg(args['print-flip-plan'])) {
    logLine(FLIP_PLAN);
    process.exit(0);
  }

  const required = ['run-dir', 'lane-id', 'marker', 'relay-health-url', 'config', 'serve-log'];
  if (boolArg(args.dispatch)) required.push('transcript');
  for (const k of required) {
    if (!args[k] || args[k] === true) {
      logLine(`TRUE-CANARY-CONFIG-ERROR missing=--${k}`);
      process.exit(2);
    }
  }

  const runDir = path.resolve(String(args['run-dir']));
  const laneId = String(args['lane-id']);
  const marker = String(args.marker);
  const healthUrl = String(args['relay-health-url']);
  const configPath = path.resolve(expandHome(String(args.config)));
  const serveLog = path.resolve(expandHome(String(args['serve-log'])));
  const transcript = args.transcript ? path.resolve(expandHome(String(args.transcript))) : '';
  const codegCli = String(args['codeg-cli'] || 'codeg-cli');
  const agent = String(args.agent || 'custom:pi-unicom-probe');
  const workdir = String(args.workdir || '/work');
  const prompt = String(args.prompt || DEFAULT_PROMPT);
  const expect = parseExpects(process.argv.slice(2));
  const waitSeconds = Number(args['wait-seconds'] ?? 300);
  const sampleSeconds = Number(args['sample-seconds'] ?? 5);
  const dispatchTimeout = Number(args['dispatch-timeout-seconds'] ?? 900) * 1000;
  const fixture = boolArg(args.fixture);
  const blockers = [];
  const checks = [];
  const check = (name, ok, detail = '') => {
    checks.push({ name, ok });
    logLine(`TRUE-CANARY-CHECK ${name}=${ok ? 'ok' : 'FAIL'}${detail ? ` detail=${sanitize(detail)}` : ''}`);
    if (!ok) blockers.push(`${name}${detail ? `:${sanitize(detail).slice(0, 160)}` : ''}`);
  };

  // 1) Gate0: host, /work, real git checkout, broker rewrite, disk.
  const targetRepo = path.resolve(String(args['target-repo'] || path.join(runDir, 'bridge')));
  const gate = runGate0({
    workRoot: args['work-root'] || '/work',
    targetRepo,
    repoUrl: args['repo-url'],
    brokerBase: args['broker-base'],
    brokerGitPrefix: args['broker-git-prefix'],
    minFreeGB: args['min-free-gb'],
    hostnameOverride: args['hostname-override'],
    fixture,
  });
  check('gate0', gate.ok, gate.ok ? '' : `${gate.reason} ${gate.detail || ''}`.trim());
  if (!gate.ok) {
    logLine(`TRUE-CANARY-BLOCKED reasons=${blockers.join(',')}`);
    process.exit(2);
  }

  // 2) Relay health: real HTTP call, must be this unicom relay on Windows.
  const health = await healthCheck(healthUrl);
  check('relay-health', health.ok, health.detail);
  if (health.ok && !/\bos=windows\b/.test(health.detail)) {
    check('relay-os-windows', false, health.detail);
  } else if (health.ok) {
    check('relay-os-windows', true, health.detail);
  }

  // 3) Canary backend entry: exactly one unicom identity, loopback resident,
  //    and allowed_roots in the real TOP-LEVEL map keyed by entry name.
  const expectedTokenRef = String(args['expected-token-ref'] || '~/.config/bridge/unicom.token');
  const cfg = readJson(configPath);
  if (!cfg.ok) {
    check('backends-config', false, `${configPath}: ${cfg.error}`);
  } else {
    const v = validateBackendsConfig(cfg.value, {
      allowedNames: Array.from(UNICOM_NAMES),
      expectedTokenRef,
    });
    check('backends-schema', v.ok, v.reasons.join(','));
    const rows = v.rows;
    check('backends-entry-count', rows.length === 1, `count=${rows.length} file=${configPath}`);
    const b = rows[0] || {};
    if (rows.length === 1) {
      check('backend-loopback-http', /^http:\/\/127\.0\.0\.1:\d+$/.test(String(b.url || '')), String(b.url || ''));
      check('backend-kind-resident', b.kind === 'resident', String(b.kind || ''));
      check('backend-entry-fields',
        b.priority === 200 && b.session === true && b.exec === true
          && b.max_concurrent === 4 && b.token_file === expectedTokenRef,
        `priority=${b.priority} session=${b.session} exec=${b.exec} max_concurrent=${b.max_concurrent} token_file_ref=${b.token_file === expectedTokenRef ? 'ok' : 'mismatch'}`);
      const misplaced = Object.prototype.hasOwnProperty.call(b, 'allowed_roots');
      const top = cfg.value?.allowed_roots;
      const exactRoots = top && typeof top === 'object' && !Array.isArray(top) ? top[b.name] : undefined;
      check('backend-allowed-roots-top-level',
        !misplaced && Array.isArray(exactRoots),
        `misplaced_entry=${misplaced ? 'yes' : 'no'} top_level_key=${Array.isArray(exactRoots) ? 'ok' : 'missing'}`);
      const roots = Array.isArray(exactRoots) ? exactRoots : [];
      check('backend-allowed-roots-windows',
        roots.length === 2 && roots.includes('C:\\work') && roots.includes('C:\\Windows\\Temp')
          && !roots.some((r) => typeof r !== 'string' || /^\/(work|tmp|home)\b/.test(r)),
        roots.join(','));
    }
  }

  // 4) codeg CLI + installed cache (with version/platform binary) + spec args.
  const cli = run(codegCli, ['--help'], { timeoutMs: 15000 });
  check('codeg-cli', cli.ok, describeRun(cli));
  const cacheRoot = path.join(os.homedir(), '.local', 'share', 'codeg', 'acp-binaries');
  const cacheRootOk = isDir(cacheRoot);
  check('installed-cache', cacheRootOk, cacheRoot);
  let cacheInfo = { ok: false, error: 'cache-root-missing' };
  if (cacheRootOk) {
    cacheInfo = inspectInstalledCache(cacheRoot, agentIdOf(agent));
    check('installed-cache-version', cacheInfo.ok,
      cacheInfo.ok ? `version=${cacheInfo.version} binary=${cacheInfo.binaryPath}` : cacheInfo.error);
  }
  const specPath = path.join(os.homedir(), '.local', 'state', 'bridge',
    `custom-agent-${agentIdOf(agent)}.json`);
  let specInfo = { ok: false };
  if (!isFile(specPath)) {
    check('agent-spec', false, specPath);
  } else {
    check('agent-spec', true, specPath);
    const specRaw = readJson(specPath);
    if (!specRaw.ok) {
      check('agent-spec-json', false, specRaw.error);
    } else {
      specInfo = extractSpecArgs(specRaw.value);
      if (!specInfo.ok) {
        check('agent-spec-json', false, specInfo.error);
      } else {
        check('agent-spec-json', true, `platform=${specInfo.platform} args=${specInfo.args.length}`);
        const counts = flagCounts(specInfo.args);
        const backendVals = argValues(specInfo.args, '-backend');
        check('agent-spec-backend',
          counts['-backend'] === 1 && backendVals.length === 1
            && UNICOM_NAMES.has(backendVals[0].toLowerCase()),
          `count=${counts['-backend'] || 0} values=${backendVals.join(',')}`);
        check('agent-spec-no-fallback',
          !(counts['-fallback'] > 0),
          `fallback_count=${counts['-fallback'] || 0}`);
      }
    }
  }

  // 4b) codeg API: agent row enabled + installed_version (or nginx UI patch).
  //     codeg keeps installed_version in memory; remote custom agents may
  //     report null, in which case the documented nginx sub_filter patch must
  //     be present before the UI can start sessions.
  let installedVersion = null;
  let installedVersionSource = 'unknown';
  const tokenInfo = loadCodegToken({ tokenFile: args['codeg-token-file'] });
  if (!tokenInfo.ok) {
    check('codeg-api-token', false, tokenInfo.error);
    check('codeg-api', false, 'token-missing');
  } else {
    const apiRes = await listCodegAgents(
      String(args['codeg-api-url'] || 'http://127.0.0.1:3080'), tokenInfo.token);
    if (!apiRes.ok) {
      check('codeg-api', false, apiRes.error);
    } else {
      const rawAgents = apiRes.data;
      const agents = Array.isArray(rawAgents) ? rawAgents
        : (Array.isArray(rawAgents?.agents) ? rawAgents.agents
          : (Array.isArray(rawAgents?.data) ? rawAgents.data : []));
      check('codeg-api', true, `agents=${agents.length} token_source=${tokenInfo.source}`);
      const row = findAgentRow(agents, agent);
      check('codeg-agent-row', !!row, row ? 'found' : 'not-found');
      if (row) {
        check('codeg-agent-enabled', row.enabled === true, `enabled=${row.enabled}`);
        const iv = row.installed_version ?? row.installedVersion ?? null;
        installedVersion = iv;
        if (typeof iv === 'string' && iv.trim()) {
          installedVersionSource = 'api';
          check('installed-version', true,
            `installed_version=${sanitize(iv)} source=api`);
        } else {
          const patch = checkNginxInstalledVersionPatch(
            String(args['nginx-site'] || '/etc/nginx/sites-enabled/code.stickland.top'));
          if (patch.ok) {
            installedVersionSource = 'nginx-patch';
            check('installed-version', true,
              `installed_version=null source=nginx-patch site=${patch.path}`);
          } else {
            installedVersionSource = 'missing';
            check('installed-version', false,
              `installed_version=null ${patch.error || 'nginx-patch-missing'}`);
          }
        }
      }
    }
  }

  // 5) Baseline serve log: clean tail, then bounded incremental scan.
  let serveScanner = null;
  try {
    serveScanner = new Scanner('serve_log', serveLog);
    serveScanner.init();
    serveScanner.assertClean();
    check('serve-log-baseline', true, `bytes=${serveScanner.size}`);
  } catch (e) {
    check('serve-log-baseline', false, e.message);
  }

  let transcriptScanner = null;
  let transcriptGrowth = 0;
  let serveGrowth = 0;
  let evidenceText = '';
  let turnEnd = false;

  if (boolArg(args.dispatch)) {
    // Baseline the transcript BEFORE dispatch so a fast writer is not lost.
    try {
      if (isFile(transcript)) {
        transcriptScanner = new Scanner('transcript', transcript);
        transcriptScanner.init();
        transcriptScanner.assertClean();
      }
    } catch (e) {
      check('transcript-baseline', false, e.message);
    }
    // 6) Dispatch one real codeg lane over the unicom relay.
    const av = ['run', '-a', agent, '-w', workdir, '-q', prompt];
    logLine(`CODEG-DISPATCH cmd=${sanitize([codegCli, ...av].join(' ')).slice(0, 500)}`);
    const dr = run(codegCli, av, { timeoutMs: dispatchTimeout, cwd: runDir });
    logLine(`CODEG-DISPATCH-RC rc=${dr.status === null ? 'null' : dr.status}`);
    if (!dr.ok) check('codeg-dispatch', false, describeRun(dr));
    else check('codeg-dispatch', true, `rc=${dr.status}`);

    // 7) Observe transcript + serve log until turn_end and all evidence appear.
    const deadline = Date.now() + Math.max(1, waitSeconds) * 1000;
    while (Date.now() < deadline) {
      await sleep(Math.max(1, sampleSeconds) * 1000);
      if (!transcriptScanner && isFile(transcript)) {
        transcriptScanner = new Scanner('transcript', transcript);
        transcriptScanner.init(true);
      }
      if (transcriptScanner) {
        try {
          transcriptGrowth += transcriptScanner.sample();
          const chunk = transcriptScanner.text();
          evidenceText += chunk;
          if (parseTurnEnd(evidenceText)) turnEnd = true;
        } catch (e) {
          check('transcript-sample', false, e.message);
          break;
        }
      }
      if (serveScanner) {
        try { serveGrowth += serveScanner.sample(); } catch (e) {
          check('serve-log-sample', false, e.message);
          break;
        }
      }
      const missing = expect.filter((e) => !e.re.test(evidenceText));
      if (turnEnd && missing.length === 0) break;
    }

    check('transcript-growth', transcriptGrowth > 0, `bytes=${transcriptGrowth}`);
    check('turn-end', turnEnd, turnEnd ? 'structured turn_end seen' : 'no turn_end');
    for (const e of expect) {
      check(`evidence-${e.name}`, e.re.test(evidenceText), e.re.source.slice(0, 80));
    }
    try {
      if (serveScanner) {
        serveScanner.assertClean();
        check('serve-log-growth', serveGrowth > 0, `bytes=${serveGrowth}`);
      }
    } catch (e) {
      check('serve-log-clean', false, e.message);
    }
    const hits = forbiddenHits(evidenceText);
    check('transcript-forbidden', hits.length === 0, hits.join(','));
    const hEnd = await healthCheck(healthUrl);
    check('relay-health-final', hEnd.ok && /\bos=windows\b/.test(hEnd.detail), hEnd.detail);
  } else {
    logLine('TRUE-CANARY-NOTE dispatch=no: preflight only, this is never PASS');
  }

  if (blockers.length) {
    logLine(`TRUE-CANARY-BLOCKED lane=${laneId} marker=${marker} reasons=${blockers.join(',')}`);
    process.exit(2);
  }
  if (!boolArg(args.dispatch)) {
    logLine(`TRUE-CANARY-READY lane=${laneId} preflight=ok real_machine=PASS-not-proven`);
    process.exit(0);
  }
  const installedVersionLog = installedVersion === null || installedVersion === undefined
    ? 'null' : sanitize(String(installedVersion));
  logLine(`TRUE-CANARY-PASS lane=${laneId} marker=${marker} transcript_growth=${transcriptGrowth} ` +
    `serve_growth=${serveGrowth} turn_end=yes evidence=${expect.map((e) => e.name).join(',')} ` +
    `installed_version=${installedVersionLog} installed_version_source=${installedVersionSource} ` +
    `cache_version=${cacheInfo.ok ? cacheInfo.version : 'unknown'} fixture=${fixture ? 1 : 0}`);
  process.exit(0);
}

main().catch((e) => {
  logLine(`TRUE-CANARY-FATAL error=${sanitize(e.message || e)}`);
  process.exit(2);
});
