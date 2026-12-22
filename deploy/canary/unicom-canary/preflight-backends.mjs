#!/usr/bin/env node
// Read-only preflight for restoring the unicom backend entry in backends.json.
// Never prints token contents; checks token file mode/size only.
//
// Schema note: bridge's router reads allowed_roots from the TOP LEVEL map,
// keyed by backend name. An entry-level allowed_roots array is ignored by the
// router and is rejected here as allowed-roots-misplaced-entry.
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { parseArgs, sanitize, logLine, UNICOM_NAMES } from './common.mjs';
import { expandHome } from './codeg-api.mjs';
import { validateBackendsConfig, validateSchedRouting } from './backends-validate.mjs';

function main() {
  const args = parseArgs(process.argv.slice(2), new Set(['fixture']));
  const backendsPath = path.resolve(expandHome(args.backends || '~/.config/bridge/backends.json'));
  const schedPath = path.resolve(expandHome(args.sched || '~/.config/bridge/sched.json'));
  const tokenPath = path.resolve(expandHome(args['token-file'] || '~/.config/bridge/unicom.token'));
  const backendName = String(args['backend-name'] || 'unicom');
  const expectedTokenRef = args['expected-token-ref'] || '~/.config/bridge/unicom.token';
  const reasons = [];

  let backends;
  try {
    backends = JSON.parse(fs.readFileSync(backendsPath, 'utf8'));
  } catch (e) {
    logLine(`PREFLIGHT-BLOCKED reasons=backends-unreadable detail=${sanitize(e.message)}`);
    process.exit(2);
  }

  const allowedNames = UNICOM_NAMES.has(backendName.toLowerCase())
    ? Array.from(UNICOM_NAMES) : [backendName];
  const validation = validateBackendsConfig(backends, {
    allowedNames,
    expectedTokenRef,
  });
  reasons.push(...validation.reasons);
  const entry = validation.entry || {};
  if (validation.rows.length === 1
      && String(entry.name || '').toLowerCase() !== backendName.toLowerCase()) {
    reasons.push(`backend-name-mismatch=${entry.name}`);
  }

  let sched;
  try {
    sched = JSON.parse(fs.readFileSync(schedPath, 'utf8'));
  } catch {
    reasons.push('sched-unreadable');
  }
  if (sched !== undefined) {
    reasons.push(...validateSchedRouting(sched, [backendName, 'unicom', 'unicom-win', 'agent']));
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
    `routing_clean=yes allowed_roots=${validation.roots.length} allowed_roots_scope=top-level ` +
    `priority=${entry.priority} max_concurrent=${entry.max_concurrent} fixture=${args.fixture ? 1 : 0}`);
  process.exit(0);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main();
}
