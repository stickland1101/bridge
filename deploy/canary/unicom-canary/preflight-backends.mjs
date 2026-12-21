#!/usr/bin/env node
// Read-only preflight for restoring the unicom backend entry in backends.json.
// Never prints token contents; checks token file mode/size only.
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { parseArgs, sanitize, logLine } from './common.mjs';

function expandHome(p) {
  if (!p) return p;
  if (p === '~') return process.env.HOME || p;
  if (p.startsWith('~/')) return path.join(process.env.HOME || '', p.slice(2));
  return p;
}

function secretishKey(k) {
  if (k === 'token_file') return false;
  return /pass(word|wd)?|secret|token|api[_-]?key|cookie|authorization|credential/i.test(k);
}

function scanSecretFields(obj, prefix, hits) {
  if (!obj || typeof obj !== 'object') return;
  if (Array.isArray(obj)) {
    obj.forEach((v, i) => scanSecretFields(v, `${prefix}[${i}]`, hits));
    return;
  }
  for (const [k, v] of Object.entries(obj)) {
    const field = prefix ? `${prefix}.${k}` : k;
    if (secretishKey(k)) hits.push(field);
    scanSecretFields(v, field, hits);
  }
}

function main() {
  const args = parseArgs(process.argv.slice(2), new Set(['fixture']));
  const home = process.env.HOME || '';
  const backendsPath = path.resolve(expandHome(args.backends || '~/.config/bridge/backends.json'));
  const schedPath = path.resolve(expandHome(args.sched || '~/.config/bridge/sched.json'));
  const tokenPath = path.resolve(expandHome(args['token-file'] || '~/.config/bridge/unicom.token'));
  const backendName = args['backend-name'] || 'unicom';
  const expectedTokenRef = args['expected-token-ref'] || '~/.config/bridge/unicom.token';
  const reasons = [];

  let backends;
  try {
    backends = JSON.parse(fs.readFileSync(backendsPath, 'utf8'));
  } catch (e) {
    logLine(`PREFLIGHT-BLOCKED reasons=backends-unreadable detail=${sanitize(e.message)}`);
    process.exit(2);
  }
  const list = Array.isArray(backends.backends) ? backends.backends : [];
  const matches = list.filter((b) => b && b.name === backendName);
  if (matches.length !== 1) {
    reasons.push(`backend-entry-count=${matches.length}`);
  }
  const entry = matches[0] || {};
  if (matches.length === 1) {
    if (typeof entry.url !== 'string' || !/^http:\/\/127\.0\.0\.1:\d+$/.test(entry.url)) {
      reasons.push('url-not-loopback-http');
    }
    if (entry.kind !== 'resident') reasons.push('kind-not-resident');
    if (entry.priority !== 200) reasons.push(`priority=${entry.priority}`);
    if (entry.session !== true) reasons.push('session-not-true');
    if (entry.exec !== true) reasons.push('exec-not-true');
    if (entry.max_concurrent !== 4) reasons.push(`max_concurrent=${entry.max_concurrent}`);
    if (entry.token_file !== expectedTokenRef) reasons.push('token-file-ref-mismatch');
    const roots = Array.isArray(entry.allowed_roots) ? entry.allowed_roots : [];
    if (roots.length !== 2 || !roots.includes('C:\\work')
        || !roots.includes('C:\\Windows\\Temp')) {
      reasons.push('allowed-roots-mismatch');
    }
    if (roots.some((r) => typeof r !== 'string' || /^\/(work|tmp|home)\b/.test(r))) {
      reasons.push('allowed-roots-not-windows');
    }
    const secretFields = [];
    scanSecretFields(entry, `backends[${backendName}]`, secretFields);
    if (secretFields.length) reasons.push(`plaintext-secret-field=${secretFields.join(',')}`);
  }

  let sched;
  try {
    sched = JSON.parse(fs.readFileSync(schedPath, 'utf8'));
  } catch (e) {
    reasons.push('sched-unreadable');
  }
  if (sched !== undefined) {
    const order = sched?.routing?.order;
    if (Array.isArray(order) && order.includes(backendName)) {
      reasons.push('sched-routing-order-contains-unicom');
    }
  }

  let tokenMode = null;
  let tokenSize = null;
  try {
    const st = fs.lstatSync(tokenPath);
    if (!st.isFile() || st.isSymbolicLink()) {
      reasons.push('token-file-not-regular');
    } else {
      tokenMode = (st.mode & 0o777).toString(8).padStart(3, '0');
      tokenSize = st.size;
      if ((st.mode & 0o077) !== 0) reasons.push(`token-file-mode=${tokenMode}`);
      if (st.size <= 0 || st.size > 8192) reasons.push(`token-file-size=${st.size}`);
    }
  } catch {
    reasons.push('token-file-missing');
  }

  if (reasons.length) {
    logLine(`PREFLIGHT-BLOCKED reasons=${reasons.join(',')} ` +
      `backends=${backendsPath} sched=${schedPath} token_file=${tokenPath}`);
    process.exit(2);
  }
  logLine(`PREFLIGHT-OK backend=${backendName} backends=${backendsPath} sched=${schedPath} ` +
    `token_file=${tokenPath} token_mode=${tokenMode} token_size=${tokenSize} ` +
    `routing_clean=yes allowed_roots=2 priority=${entry.priority} ` +
    `max_concurrent=${entry.max_concurrent} fixture=${args.fixture ? 1 : 0}`);
  process.exit(0);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main();
}
