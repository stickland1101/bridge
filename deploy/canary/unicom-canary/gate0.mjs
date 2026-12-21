#!/usr/bin/env node
// Gate0 for the unicom canary package. Positive checks only; read-only until
// all preliminary checks pass. If the target checkout is missing it checks
// the GitHub->broker insteadOf rewrite (adding it only if missing), then
// clones in isolation and verifies the result. No anonymous direct github.
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  parseArgs, boolArg, sanitize, logLine, run, describeRun, redactUrl,
} from './common.mjs';

export const FORBIDDEN_HOST = 'hcss-ecs-47d5';

function git(args, opts = {}) {
  return run('git', args, { ...opts, timeoutMs: opts.timeoutMs ?? 120000 });
}

function parseInsteadOf(text) {
  const pairs = [];
  for (const line of String(text || '').split(/\r?\n/)) {
    if (!line.trim()) continue;
    const m = line.match(/^url\.(.*)\.insteadof\s+(.+)$/i);
    if (m) pairs.push({ base: m[1], value: m[2].trim() });
  }
  return pairs;
}

function hasGithubRewrite(pairs, brokerGitPrefix) {
  const baseOk = (b) => {
    const x = b.endsWith('/') ? b.slice(0, -1) : b;
    const y = brokerGitPrefix.endsWith('/') ? brokerGitPrefix.slice(0, -1) : brokerGitPrefix;
    return x === y || b.startsWith(brokerGitPrefix);
  };
  const https = pairs.some((p) => p.value === 'https://github.com/' && baseOk(p.base));
  const ssh = pairs.some((p) => p.value === 'git@github.com:' && baseOk(p.base));
  return { https, ssh, ok: https && ssh };
}

function diskFreeGiB(dir) {
  const s = fs.statfsSync(dir);
  const avail = Number(s.bavail) * Number(s.bsize);
  return Math.round((avail / (1024 ** 3)) * 10) / 10;
}

function rmIfExists(p) {
  try { fs.rmSync(p, { recursive: true, force: true }); } catch { /* best effort */ }
}

export function runGate0(opts = {}, log = logLine) {
  const workRoot = path.resolve(opts.workRoot || '/work');
  const targetRepo = path.resolve(opts.targetRepo || path.join(workRoot, 'bridge'));
  const repoUrl = opts.repoUrl || 'https://github.com/stickland1101/bridge.git';
  const brokerBase = (opts.brokerBase || 'https://code.stickland.top').replace(/\/+$/, '');
  const brokerGitPrefix = opts.brokerGitPrefix
    || `${brokerBase}/v1/cred/v1/git/git/github/`;
  const minFreeGB = Number(opts.minFreeGB || 20);
  const fixture = boolArg(opts.fixture);
  const hostname = opts.hostnameOverride || os.hostname();
  const hostSource = opts.hostnameOverride ? 'override' : 'syscall';

  const blocked = (reason, detail = '') => {
    log(`GATE0-BLOCKED reason=${reason}${detail ? ` detail=${sanitize(detail)}` : ''}`);
    return { ok: false, reason, detail, writes: false, fixture };
  };

  log(`GATE0-CHECK host=${hostname} source=${hostSource} forbidden=${FORBIDDEN_HOST}`);
  if (String(hostname).toLowerCase() === FORBIDDEN_HOST) {
    return blocked('forbidden-host', `host=${hostname}`);
  }
  if (/^[0-9a-f]{12}$/i.test(hostname)) {
    log('GATE0-HINT 12-hex hostname is a hint only, never proof of a sandbox');
  }

  let workStat = null;
  try { workStat = fs.statSync(workRoot); } catch { /* missing */ }
  if (!workStat || !workStat.isDirectory()) {
    return blocked('work-root-missing', workRoot);
  }
  log(`GATE0-CHECK work_root=${workRoot} exists=yes`);

  let freeGB;
  try {
    freeGB = diskFreeGiB(workRoot);
  } catch (e) {
    return blocked('disk-check-failed', e.message);
  }
  log(`GATE0-CHECK disk=${workRoot} avail=${freeGB}GiB need>=${minFreeGB}GiB`);
  if (!(freeGB >= minFreeGB)) {
    return blocked('disk-low', `avail=${freeGB}GiB need=${minFreeGB}GiB`);
  }

  const repoExists = fs.existsSync(targetRepo);
  let rawOrigin = '';
  let effectiveOrigin = '';
  let rewriteAdded = false;
  let cloned = false;

  if (repoExists) {
    const inside = git(['-C', targetRepo, 'rev-parse', '--is-inside-work-tree']);
    if (!inside.ok || inside.stdout.trim() !== 'true') {
      return blocked('target-not-git-repo', describeRun(inside));
    }
    const raw = git(['-C', targetRepo, 'remote', 'get-url', 'origin']);
    if (!raw.ok || !raw.stdout.trim()) {
      return blocked('origin-missing', describeRun(raw));
    }
    rawOrigin = raw.stdout.trim();
    const eff = git(['-C', targetRepo, 'ls-remote', '--get-url', 'origin']);
    if (!eff.ok || !eff.stdout.trim()) {
      return blocked('effective-url-failed', describeRun(eff));
    }
    effectiveOrigin = eff.stdout.trim();
    log(`GATE0-CHECK repo=${targetRepo} real_git=yes raw=${redactUrl(rawOrigin)} effective=${redactUrl(effectiveOrigin)}`);
  } else {
    log(`GATE0-CHECK repo=${targetRepo} exists=no (isolated clone path)`);
  }

  // Read global/local insteadOf settings (read-only).
  const cfg = git(['config', '--get-regexp', '^url\\..*\\.insteadof$']);
  const pairs = parseInsteadOf(cfg.stdout);
  let rewrite = hasGithubRewrite(pairs, brokerGitPrefix);
  log(`GATE0-CHECK insteadOf github_https=${rewrite.https ? 'yes' : 'no'} github_ssh=${rewrite.ssh ? 'yes' : 'no'} broker_prefix=${redactUrl(brokerGitPrefix)}`);

  if (!repoExists) {
    // Preliminary positive checks passed; we may add the missing rewrite and
    // clone into isolation. Nothing is written to targetRepo unless the clone
    // + verification both succeed.
    if (!rewrite.ok) {
      const a1 = git(['config', '--global', '--add', `url.${brokerGitPrefix}.insteadOf`, 'https://github.com/']);
      const a2 = git(['config', '--global', '--add', `url.${brokerGitPrefix}.insteadOf`, 'git@github.com:']);
      if (!a1.ok || !a2.ok) {
        return blocked('rewrite-add-failed', `${describeRun(a1)}; ${describeRun(a2)}`);
      }
      rewriteAdded = true;
      log(`GATE0-WRITE rewrite_added=yes target=global broker_prefix=${redactUrl(brokerGitPrefix)}`);
      const cfg2 = git(['config', '--get-regexp', '^url\\..*\\.insteadof$']);
      rewrite = hasGithubRewrite(parseInsteadOf(cfg2.stdout), brokerGitPrefix);
      if (!rewrite.ok) return blocked('rewrite-verify-failed', 'github rewrite missing after add');
    }
    const eff = git(['ls-remote', '--get-url', repoUrl]);
    if (!eff.ok || !eff.stdout.trim()) {
      return blocked('effective-url-failed', describeRun(eff));
    }
    rawOrigin = repoUrl;
    effectiveOrigin = eff.stdout.trim();
    log(`GATE0-CHECK clone_url_raw=${redactUrl(rawOrigin)} effective=${redactUrl(effectiveOrigin)}`);
    if (!effectiveOrigin.startsWith(brokerGitPrefix)) {
      if (/^https:\/\/github\.com\//i.test(effectiveOrigin)
          || /^git@github\.com:/i.test(effectiveOrigin)) {
        return blocked('direct-github-forbidden', redactUrl(effectiveOrigin));
      }
      return blocked('origin-not-broker', redactUrl(effectiveOrigin));
    }

    const parent = path.dirname(targetRepo);
    const parentExisted = fs.existsSync(parent);
    const partial = `${targetRepo}.clone-partial-${process.pid}`;
    rmIfExists(partial);
    try {
      fs.mkdirSync(parent, { recursive: true });
    } catch (e) {
      return blocked('clone-parent-failed', e.message);
    }
    const clone = git(['clone', '--filter=tree:0', '--no-tags', '--single-branch',
      '--branch', 'main', repoUrl, partial], { timeoutMs: 600000 });
    if (!clone.ok) {
      rmIfExists(partial);
      if (!parentExisted) { try { fs.rmdirSync(parent); } catch { /* ignore */ } }
      return blocked('clone-failed', describeRun(clone));
    }
    const head = git(['-C', partial, 'rev-parse', 'HEAD']);
    const originEff = git(['-C', partial, 'ls-remote', '--get-url', 'origin']);
    const originRaw = git(['-C', partial, 'remote', 'get-url', 'origin']);
    if (!head.ok || !/^[0-9a-f]{40}$/i.test(head.stdout.trim())
        || !originEff.ok || !originEff.stdout.trim().startsWith(brokerGitPrefix)
        || !originRaw.ok) {
      rmIfExists(partial);
      if (!parentExisted) { try { fs.rmdirSync(parent); } catch { /* ignore */ } }
      return blocked('clone-verify-failed',
        `head=${describeRun(head)} effective=${redactUrl(originEff.stdout.trim())}`);
    }
    try {
      fs.renameSync(partial, targetRepo);
    } catch (e) {
      rmIfExists(partial);
      if (!parentExisted) { try { fs.rmdirSync(parent); } catch { /* ignore */ } }
      return blocked('clone-promote-failed', e.message);
    }
    cloned = true;
    log(`GATE0-CHECK cloned=yes head=${head.stdout.trim()} => ${targetRepo}`);
  } else {
    if (!effectiveOrigin.startsWith(brokerGitPrefix)) {
      if (/^https:\/\/github\.com\//i.test(effectiveOrigin)
          || /^git@github\.com:/i.test(effectiveOrigin)) {
        return blocked('direct-github-forbidden', redactUrl(effectiveOrigin));
      }
      return blocked('origin-not-broker', redactUrl(effectiveOrigin));
    }
    if (!rewrite.ok) {
      return blocked('insteadOf-rewrite-missing', 'github->broker insteadOf entries not configured');
    }
  }

  if (!rewrite.ok) {
    return blocked('insteadOf-rewrite-missing', 'github->broker insteadOf entries not configured');
  }

  log(`GATE0-OK host=${hostname} work=yes git=yes origin_raw=${redactUrl(rawOrigin)} ` +
      `origin_effective=${redactUrl(effectiveOrigin)} df_avail=${freeGB}GiB ` +
      `rewrite_added=${rewriteAdded ? 'yes' : 'no'} cloned=${cloned ? 'yes' : 'no'} fixture=${fixture ? 1 : 0}`);
  return {
    ok: true, hostname, workRoot, targetRepo, rawOrigin, effectiveOrigin,
    freeGB, rewriteAdded, cloned, fixture,
  };
}

function main() {
  const args = parseArgs(process.argv.slice(2), new Set(['fixture']));
  const r = runGate0({
    workRoot: args['work-root'],
    targetRepo: args['target-repo'],
    repoUrl: args['repo-url'],
    brokerBase: args['broker-base'],
    brokerGitPrefix: args['broker-git-prefix'],
    minFreeGB: args['min-free-gb'],
    hostnameOverride: args['hostname-override'],
    fixture: args.fixture,
  });
  process.exit(r.ok ? 0 : 2);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main();
}
