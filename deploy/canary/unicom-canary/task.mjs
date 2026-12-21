#!/usr/bin/env node
// Targeted canary task: Gate0 -> isolated clone -> fix/ branch push ->
// lane_notify start/milestone -> bounded observation (<=30 min) with health,
// transcript growth and forbidden-pattern checks -> ls-remote head self-check
// -> lane_notify done. Never pushes main/beta; never fakes PASS.
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  parseArgs, boolArg, sanitize, logLine, run, describeRun, sleep,
} from './common.mjs';
import { runGate0 } from './gate0.mjs';

const FORBIDDEN = [
  { name: 'path-outside-allowed-roots', re: /path outside allowed roots/i },
  { name: '403-forbidden', re: /\b403\s+Forbidden\b/i },
  { name: 'fallback-decision', re: /\bdecision=fallback\b/i },
  { name: 'colab-backend-mention', re: /\bbackend=(colab|kaggle)\b/i },
  { name: 'err-unauthorized', re: /\bERR\s+(unauthorized|deregistered)\b/i },
  { name: 'cbt-token-leak', re: /\bcbt_[A-Za-z0-9_-]{16,}/ },
  { name: 'gh-token-leak', re: /\b(gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{20,})/ },
  { name: 'sk-key-leak', re: /\bsk-[A-Za-z0-9_-]{16,}/ },
];
const SCRIPT_DIR = path.dirname(fileURLToPath(import.meta.url));

function readTail(file, maxBytes = 65536) {
  const st = fs.statSync(file);
  const len = Math.min(st.size, maxBytes);
  const start = st.size - len;
  const buf = Buffer.allocUnsafe(len);
  const fd = fs.openSync(file, 'r');
  try {
    let off = 0;
    while (off < len) {
      const n = fs.readSync(fd, buf, off, len - off, start + off);
      if (n <= 0) break;
      off += n;
    }
    return buf.subarray(0, off).toString('utf8');
  } finally {
    fs.closeSync(fd);
  }
}

function readRange(file, start, len) {
  const buf = Buffer.allocUnsafe(len);
  const fd = fs.openSync(file, 'r');
  try {
    let off = 0;
    while (off < len) {
      const n = fs.readSync(fd, buf, off, len - off, start + off);
      if (n <= 0) break;
      off += n;
    }
    return buf.subarray(0, off).toString('utf8');
  } finally {
    fs.closeSync(fd);
  }
}

class Scanner {
  constructor(label, file) {
    this.label = label;
    this.file = file;
    this.offset = 0;
    this.size = 0;
    this.forbidden = [];
  }
  init() {
    const st = fs.statSync(this.file);
    if (!st.isFile()) throw new Error(`${this.label} not a regular file`);
    this.size = st.size;
    this.offset = st.size;
    this.scanText(readTail(this.file, 65536));
  }
  scanText(text) {
    for (const f of FORBIDDEN) {
      if (f.re.test(text)) this.forbidden.push(f.name);
    }
  }
  sample() {
    const st = fs.statSync(this.file);
    if (st.size < this.offset) throw new Error(`${this.label}_shrank`);
    const delta = st.size - this.offset;
    if (delta > 0) {
      const chunk = delta <= 1024 * 1024
        ? readRange(this.file, this.offset, delta)
        : readTail(this.file, 1024 * 1024);
      this.scanText(chunk);
      this.offset = st.size;
    }
    this.size = st.size;
    return delta;
  }
  assertClean() {
    if (this.forbidden.length) {
      throw new Error(`forbidden_pattern:${[...new Set(this.forbidden)].join(',')}:${this.label}`);
    }
  }
}

async function healthCheck(url) {
  try {
    const res = await fetch(url, { signal: AbortSignal.timeout(5000), redirect: 'manual' });
    const text = await res.text();
    if (!res.ok) return { ok: false, detail: `http_status=${res.status}` };
    let body = null;
    try { body = JSON.parse(text); } catch { return { ok: false, detail: 'health_json_invalid' }; }
    if (!body || typeof body !== 'object') return { ok: false, detail: 'health_body_invalid' };
    if (body.ok === false) return { ok: false, detail: 'health_ok_false' };
    if (typeof body.os === 'string' && body.os.toLowerCase() !== 'windows') {
      return { ok: false, detail: `health_os=${sanitize(body.os).slice(0, 30)}` };
    }
    return {
      ok: true,
      detail: `http_status=${res.status} os=${typeof body.os === 'string' ? sanitize(body.os) : 'unspecified'}`,
    };
  } catch (e) {
    return { ok: false, detail: `health_error=${sanitize(e.message).slice(0, 120)}` };
  }
}

function validateBranch(branch) {
  if (/^(main|beta|master)$/i.test(branch)) return false;
  return /^fix\/[A-Za-z0-9._-]+(?:\/[A-Za-z0-9._-]+)*$/.test(branch);
}

function git(args, opts = {}) {
  return run('git', args, { ...opts, timeoutMs: opts.timeoutMs ?? 180000 });
}

function notifyFactory(args) {
  const wrapper = path.resolve(args['notify-wrapper']
    || path.join(SCRIPT_DIR, 'lane-notify-cli.py'));
  const trace = args.trace || process.env.BRIDGE_TRACE_ID || '';
  return (kind, extra = {}) => {
    const av = ['-u', wrapper,
      '--kind', kind, '--lane-id', args['lane-id'],
      '--external-id', args['external-id'] || args['lane-id']];
    if (trace) av.push('--trace', trace);
    if (extra.summary) av.push('--summary', extra.summary.slice(0, 400));
    for (const k of ['branch', 'commit', 'marker', 'seq']) {
      if (extra[k] !== undefined && extra[k] !== null && extra[k] !== '') {
        av.push(`--${k}`, String(extra[k]));
      }
    }
    const r = run('python3', av, { timeoutMs: 30000, env: { PYTHONDONTWRITEBYTECODE: '1' } });
    const text = sanitize((r.stdout || r.stderr || '').trim());
    let parsed = null;
    try { parsed = JSON.parse((r.stdout || '').trim()); } catch { /* not json */ }
    const ok = r.ok && parsed && parsed.ok === true;
    logLine(`LANE_NOTIFY kind=${kind} rc=${r.status === null ? 'null' : r.status} ` +
      `ok=${ok ? 'yes' : 'no'} seq=${parsed?.seq ?? '?'} path=${parsed?.path ?? '?'}`);
    if (!ok) logLine(`LANE_NOTIFY_ERROR detail=${text.slice(0, 400)}`);
    return { ok, result: parsed, text };
  };
}

async function main() {
  const args = parseArgs(process.argv.slice(2), new Set(['fixture']));
  const required = ['run-dir', 'branch', 'lane-id', 'marker', 'transcript', 'serve-log', 'health-url'];
  for (const k of required) {
    if (!args[k] || args[k] === true) {
      logLine(`TASK-CONFIG-ERROR missing=--${k}`);
      process.exit(2);
    }
  }
  const branch = String(args.branch);
  if (!validateBranch(branch)) {
    logLine(`TASK-CONFIG-ERROR invalid branch (must be fix/..., never main/beta): ${sanitize(branch)}`);
    process.exit(2);
  }
  const marker = String(args.marker);
  const runDir = path.resolve(args['run-dir']);
  const targetRepo = path.join(runDir, 'bridge');
  const laneId = String(args['lane-id']);
  const observeSeconds = Number(args['observe-seconds'] ?? 1800);
  const sampleSeconds = Number(args['sample-seconds'] ?? 60);
  if (!Number.isInteger(observeSeconds) || observeSeconds < 1 || observeSeconds > 1800) {
    logLine('TASK-CONFIG-ERROR observe-seconds must be an integer 1..1800 (30m checkpoint cap)');
    process.exit(2);
  }
  if (!Number.isFinite(sampleSeconds) || sampleSeconds <= 0) {
    logLine('TASK-CONFIG-ERROR sample-seconds must be > 0');
    process.exit(2);
  }
  const minGrowth = Number(args['min-growth-bytes'] ?? 1);
  const minServeGrowth = Number(args['min-serve-growth-bytes'] ?? 1);
  const transcriptPath = path.resolve(args.transcript);
  const serveLogPath = path.resolve(args['serve-log']);
  const healthUrl = String(args['health-url']);
  const notify = notifyFactory(args);

  let startSent = false;
  let blockedSent = false;
  const fail = (errorClass, detail, exitCode = 2) => {
    logLine(`TASK-BLOCKED error_class=${errorClass} detail=${sanitize(detail).slice(0, 400)}`);
    if (!blockedSent) {
      blockedSent = true;
      const n = notify('blocked', {
        summary: `${errorClass}: ${sanitize(detail).slice(0, 250)}`,
        branch,
      });
      if (!n.ok) logLine('TASK-BLOCKED notify_failed=yes');
    }
    process.exit(exitCode);
  };

  // 1) Gate0 (host, /work, git repo, broker rewrite, disk, isolated clone).
  const gate = runGate0({
    workRoot: args['work-root'] || '/work',
    targetRepo,
    repoUrl: args['repo-url'],
    brokerBase: args['broker-base'],
    brokerGitPrefix: args['broker-git-prefix'],
    minFreeGB: args['min-free-gb'],
    hostnameOverride: args['hostname-override'],
    fixture: args.fixture,
  });
  if (!gate.ok) {
    // Gate0 writes nothing for forbidden host/missing /work; notify blocked.
    return fail(`gate0:${gate.reason}`, gate.detail || '', 2);
  }

  // 2) lane_notify start.
  const startNotify = notify('start', {
    summary: `unicom canary start fixture=${boolArg(args.fixture) ? 1 : 0} branch=${branch}`,
  });
  if (!startNotify.ok) return fail('notify_start_failed', startNotify.text, 2);
  startSent = true;

  // 3) Create targeted branch + empty marker commit.
  const co = git(['-C', targetRepo, 'checkout', '-b', branch]);
  if (!co.ok) return fail('branch_create_failed', describeRun(co), 2);
  const commitMsg = `chore(canary): unicom task ${laneId} [${marker}]`;
  const ci = git(['-C', targetRepo, '-c', 'user.name=Canary Task',
    '-c', 'user.email=canary@local.invalid', 'commit', '--allow-empty', '-m', commitMsg]);
  if (!ci.ok) return fail('commit_failed', describeRun(ci), 2);
  const headR = git(['-C', targetRepo, 'rev-parse', 'HEAD']);
  const commit = headR.stdout.trim();
  if (!headR.ok || !/^[0-9a-f]{40}$/.test(commit)) {
    return fail('commit_sha_failed', describeRun(headR), 2);
  }
  logLine(`BRANCH_READY branch=${branch} commit=${commit} marker_len=${marker.length}`);

  // 4) Push only the fix/ branch (no force) and self-check remote head.
  const push = git(['-C', targetRepo, 'push', '--porcelain', 'origin',
    `HEAD:refs/heads/${branch}`], { timeoutMs: 180000 });
  if (!push.ok) return fail('push_failed', describeRun(push), 2);
  logLine(`PUSH_OK branch=${branch} commit=${commit} output=${sanitize(push.stdout).trim().slice(0, 200)}`);
  const ls1 = git(['-C', targetRepo, 'ls-remote', '--heads', 'origin',
    `refs/heads/${branch}`], { timeoutMs: 60000 });
  const remoteHead1 = ls1.ok && /^([0-9a-f]{40})\s+refs\/heads\//m.exec(ls1.stdout)?.[1];
  if (!ls1.ok || remoteHead1 !== commit) {
    return fail('push_verify_failed', `local=${commit} remote=${remoteHead1 || 'missing'} ${describeRun(ls1)}`, 2);
  }
  logLine(`LS_REMOTE_OK branch=${branch} head=${remoteHead1} match=yes`);

  // 5) milestone event after push verified.
  const milestone = notify('milestone', {
    summary: `pushed ${branch} head=${commit} ls-remote verified`,
    branch, commit,
  });
  if (!milestone.ok) return fail('notify_milestone_failed', milestone.text, 2);

  // 6) Observation window (real elapsed time, max 30 min).
  let transcriptScanner;
  let serveScanner;
  let baselineServeSize = 0;
  let baselineTranscriptSize = 0;
  try {
    transcriptScanner = new Scanner('transcript', transcriptPath);
    transcriptScanner.init();
    baselineTranscriptSize = transcriptScanner.size;
    serveScanner = new Scanner('serve_log', serveLogPath);
    serveScanner.init();
    baselineServeSize = serveScanner.size;
    transcriptScanner.assertClean();
    serveScanner.assertClean();
  } catch (e) {
    return fail('observe_init_failed', e.message, 2);
  }
  const h0 = await healthCheck(healthUrl);
  logLine(`OBSERVE-BASELINE transcript_bytes=${baselineTranscriptSize} ` +
    `serve_log_bytes=${baselineServeSize} health=${h0.ok ? 'ok' : 'fail'} ${sanitize(h0.detail)}`);
  if (!h0.ok) return fail('health_baseline_failed', h0.detail, 2);

  const startedAt = Date.now();
  const deadline = startedAt + observeSeconds * 1000;
  let samples = 0;
  let transcriptGrowthTotal = 0;
  let serveGrowthTotal = 0;
  let lastTranscriptSize = baselineTranscriptSize;
  let lastServeSize = baselineServeSize;

  while (true) {
    const now = Date.now();
    const remaining = deadline - now;
    if (remaining <= 0) break;
    const waitMs = Math.min(sampleSeconds * 1000, remaining);
    await sleep(Math.max(1, waitMs));
    let dt = 0;
    let ds = 0;
    try {
      dt = transcriptScanner.sample();
      ds = serveScanner.sample();
      transcriptScanner.assertClean();
      serveScanner.assertClean();
    } catch (e) {
      return fail('observe_sample_failed', e.message, 2);
    }
    transcriptGrowthTotal += dt;
    serveGrowthTotal += ds;
    lastTranscriptSize = transcriptScanner.size;
    lastServeSize = serveScanner.size;
    const hs = await healthCheck(healthUrl);
    samples++;
    const elapsed = ((Date.now() - startedAt) / 1000).toFixed(1);
    logLine(`OBSERVE-SAMPLE n=${samples} t=${elapsed}s transcript_bytes=${lastTranscriptSize} ` +
      `transcript_growth=${dt} serve_log_bytes=${lastServeSize} serve_log_growth=${ds} ` +
      `health=${hs.ok ? 'ok' : 'fail'} ${sanitize(hs.detail)}`);
    if (!hs.ok) return fail('health_sample_failed', `n=${samples} ${hs.detail}`, 2);
  }

  if (transcriptGrowthTotal < minGrowth) {
    return fail('transcript_no_growth',
      `growth=${transcriptGrowthTotal} need>=${minGrowth}`, 2);
  }
  if (serveGrowthTotal < minServeGrowth) {
    return fail('serve_log_no_growth',
      `growth=${serveGrowthTotal} need>=${minServeGrowth}`, 2);
  }
  const hEnd = await healthCheck(healthUrl);
  if (!hEnd.ok) return fail('health_final_failed', hEnd.detail, 2);

  // 7) Final remote head self-check, then done event (branch+commit+marker).
  const ls2 = git(['-C', targetRepo, 'ls-remote', '--heads', 'origin',
    `refs/heads/${branch}`], { timeoutMs: 60000 });
  const remoteHead2 = ls2.ok && /^([0-9a-f]{40})\s+refs\/heads\//m.exec(ls2.stdout)?.[1];
  if (!ls2.ok || remoteHead2 !== commit) {
    return fail('final_ls_remote_mismatch',
      `local=${commit} remote=${remoteHead2 || 'missing'} ${describeRun(ls2)}`, 2);
  }
  logLine(`FINAL_LS_REMOTE_OK branch=${branch} head=${remoteHead2} match=yes`);
  const elapsedSec = ((Date.now() - startedAt) / 1000).toFixed(1);
  const done = notify('done', {
    summary: `canary PASS observe=${elapsedSec}s samples=${samples} ` +
      `transcript_growth=${transcriptGrowthTotal} serve_log_growth=${serveGrowthTotal}`,
    branch, commit, marker,
  });
  if (!done.ok) return fail('notify_done_failed', done.text, 3);
  logLine(`OBSERVATION-OK duration=${elapsedSec}s samples=${samples} ` +
    `transcript_growth=${transcriptGrowthTotal} serve_log_growth=${serveGrowthTotal} ` +
    `health=ok head_match=yes`);
  logLine(`TASK-OK branch=${branch} commit=${commit} marker=${marker} lane_id=${laneId}`);
  process.exit(0);
}

main().catch((e) => {
  logLine(`TASK-FATAL error=${sanitize(e.message || e)}`);
  process.exit(2);
});
