#!/usr/bin/env node
// Read-only preflight before removing the codeg `-backend colab` pin from
// pi-remote. This script NEVER flips the pin or writes any config.
//
// It requires ALL of:
//   - recorded TRUE-CANARY-PASS evidence (fixture=1 evidence is rejected)
//   - explicit approval reference (--approval or --approval-file)
//   - production backends.json PREFLIGHT-OK (top-level allowed_roots) and
//     sched.json routing.order free of unicom/aliases
//   - token file stat safe (regular, 0600, 1..8192 bytes; never read)
//   - local pi-remote spec readable 0600 with exactly one `-backend colab`
//   - codeg API spec runtime matches the local spec (args + binary sha256)
//   - codeg agent row enabled; installed_version non-empty, OR the documented
//     nginx UI preflight patch is converged on the site file (remote custom
//     agents normally report installed_version=null).
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  parseArgs, boolArg, sanitize, logLine, sha256FileSync, isSha256, UNICOM_NAMES,
} from './common.mjs';
import { expandHome } from './codeg-api.mjs';
import {
  loadCodegToken, listCodegCustomAgents, listCodegAgents, findAgentRow,
  extractSpecArgs, checkNginxInstalledVersionPatch, argValues, flagCounts,
} from './codeg-api.mjs';
import { validateBackendsConfig, validateSchedRouting } from './backends-validate.mjs';

function readText(file, maxBytes = 256 * 1024) {
  const st = fs.statSync(file);
  if (!st.isFile()) throw new Error('not-a-regular-file');
  if (st.size > maxBytes) throw new Error(`file-too-large=${st.size}`);
  return fs.readFileSync(file, 'utf8');
}

function argsFingerprint(args) {
  return crypto.createHash('sha256').update(JSON.stringify(args)).digest('hex');
}

function asAgentArray(data) {
  if (Array.isArray(data)) return data;
  if (Array.isArray(data?.agents)) return data.agents;
  if (Array.isArray(data?.data)) return data.data;
  return [];
}

async function main() {
  const args = parseArgs(process.argv.slice(2), new Set(['fixture']));
  const fixture = boolArg(args.fixture);
  const home = process.env.HOME || '';
  const backendsPath = path.resolve(expandHome(args.backends || '~/.config/bridge/backends.json'));
  const schedPath = path.resolve(expandHome(args.sched || '~/.config/bridge/sched.json'));
  const tokenPath = path.resolve(expandHome(args['token-file'] || '~/.config/bridge/unicom.token'));
  const backendName = String(args['backend-name'] || 'unicom');
  const expectedTokenRef = String(args['expected-token-ref'] || '~/.config/bridge/unicom.token');
  const specPath = path.resolve(expandHome(args.spec || '~/.local/state/bridge/custom-agent-pi-remote.json'));
  const registryId = String(args['registry-id'] || 'pi-remote');
  const apiUrl = String(args['codeg-api-url'] || 'http://127.0.0.1:3080');
  const nginxSite = String(args['nginx-site'] || '/etc/nginx/sites-enabled/code.stickland.top');
  const evidencePath = args.evidence && args.evidence !== true ? path.resolve(expandHome(String(args.evidence))) : '';
  const approvalFile = args['approval-file'] && args['approval-file'] !== true
    ? path.resolve(expandHome(String(args['approval-file']))) : '';
  let approval = args.approval && args.approval !== true ? String(args.approval).trim() : '';
  if (!approval && approvalFile) {
    try { approval = readText(approvalFile).trim().slice(0, 200); } catch { approval = ''; }
  }

  const reasons = [];
  let installedVersion = null;
  let installedVersionSource = 'unknown';
  let nginxPatchOk = false;
  let specArgs = [];
  let specInfo = null;
  let evidenceOk = false;
  let approvalOk = false;

  // 1) Recorded real canary PASS evidence (never fixture evidence).
  if (!evidencePath) {
    reasons.push('evidence-missing');
  } else {
    try {
      const ev = readText(evidencePath);
      if (!ev.includes('TRUE-CANARY-PASS')) reasons.push('evidence-not-true-canary-pass');
      else if (ev.includes('TRUE-CANARY-BLOCKED')) reasons.push('evidence-blocked');
      else if (/fixture=1\b/.test(ev) || /fixture=true\b/.test(ev)) reasons.push('evidence-is-fixture');
      else if (/\bTRUE-CANARY-READY\b/.test(ev)) reasons.push('evidence-is-preflight-only');
      else evidenceOk = true;
    } catch (e) {
      reasons.push(`evidence-unreadable=${sanitize(e.message).slice(0, 80)}`);
    }
  }

  // 2) Explicit approval reference.
  if (!approval) reasons.push('approval-missing');
  else approvalOk = true;

  // 3) backends.json (top-level allowed_roots) + sched.json routing clean.
  let backends = null;
  try {
    backends = JSON.parse(fs.readFileSync(backendsPath, 'utf8'));
  } catch (e) {
    reasons.push('backends-unreadable');
  }
  let backendValidation = null;
  if (backends) {
    const allowedNames = UNICOM_NAMES.has(backendName.toLowerCase())
      ? Array.from(UNICOM_NAMES) : [backendName];
    backendValidation = validateBackendsConfig(backends, { allowedNames, expectedTokenRef });
    reasons.push(...backendValidation.reasons);
    if (backendValidation.rows.length === 1
        && String(backendValidation.entry.name || '').toLowerCase() !== backendName.toLowerCase()) {
      reasons.push(`backend-name-mismatch=${backendValidation.entry.name}`);
    }
  }
  let sched = null;
  try {
    sched = JSON.parse(fs.readFileSync(schedPath, 'utf8'));
  } catch {
    reasons.push('sched-unreadable');
  }
  if (sched) {
    reasons.push(...validateSchedRouting(sched, [backendName, ...Array.from(UNICOM_NAMES)]));
  }

  // 4) Token file stat only (never read contents).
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

  // 5) Local pi-remote spec: 0600 regular file, exactly one `-backend colab`.
  let specSha = '';
  let argsSha = '';
  let binarySha = '';
  let fallbackPresent = false;
  try {
    const st = fs.lstatSync(specPath);
    if (!st.isFile() || st.isSymbolicLink()) {
      reasons.push('spec-not-regular');
    } else {
      const mode = (st.mode & 0o777).toString(8).padStart(3, '0');
      if ((st.mode & 0o077) !== 0) reasons.push(`spec-mode=${mode}`);
      const raw = JSON.parse(fs.readFileSync(specPath, 'utf8'));
      specSha = sha256FileSync(specPath);
      specInfo = extractSpecArgs(raw);
      if (!specInfo.ok) {
        reasons.push(`spec-json-invalid=${specInfo.error}`);
      } else {
        specArgs = specInfo.args;
        argsSha = argsFingerprint(specArgs);
        binarySha = specInfo.sha256 || '';
        if (!isSha256(binarySha)) reasons.push('spec-binary-sha256-missing');
        const counts = flagCounts(specArgs);
        const backendVals = argValues(specArgs, '-backend');
        const inlineBackend = specArgs.filter((a) => String(a).startsWith('-backend='));
        if (inlineBackend.length) reasons.push('backend-flag-inline-unsupported');
        if ((counts['-backend'] || 0) !== 1) {
          reasons.push(`backend-flag-count=${counts['-backend'] || 0}`);
        } else if (backendVals.length !== 1 || backendVals[0] !== 'colab') {
          reasons.push(`backend-pin=${backendVals[0] || 'empty'}`);
        }
        fallbackPresent = (counts['-fallback'] || 0) > 0;
      }
    }
  } catch (e) {
    reasons.push(`spec-unreadable=${sanitize(e.message).slice(0, 80)}`);
  }

  // 6) codeg API: local spec == registered spec; agent enabled; installed_version
  //    present or nginx UI preflight patch converged.
  const tokenInfo = loadCodegToken({ tokenFile: args['codeg-token-file'] });
  if (!tokenInfo.ok) {
    reasons.push('codeg-token-missing');
  } else {
    const ca = await listCodegCustomAgents(apiUrl, tokenInfo.token);
    if (!ca.ok) {
      reasons.push(`codeg-custom-agents-api=${ca.error}`);
    } else {
      const customRows = asAgentArray(ca.data);
      const row = customRows.find((r) => r && (r.registryId === registryId
        || r.registry_id === registryId || r.agentType === `custom:${registryId}`));
      if (!row) {
        reasons.push('codeg-custom-agent-not-registered');
      } else if (specInfo && specInfo.ok) {
        const apiSpec = extractSpecArgs(row.spec ?? row);
        if (!apiSpec.ok) {
          reasons.push(`codeg-spec-unreadable=${apiSpec.error}`);
        } else {
          const sameArgs = apiSpec.args.length === specArgs.length
            && apiSpec.args.every((v, i) => v === specArgs[i]);
          const sameSha = !apiSpec.sha256 || !binarySha || apiSpec.sha256 === binarySha;
          if (!sameArgs || !sameSha) reasons.push('spec-api-mismatch');
        }
      }
    }
    const la = await listCodegAgents(apiUrl, tokenInfo.token);
    if (!la.ok) {
      reasons.push(`codeg-agents-api=${la.error}`);
    } else {
      const rows = asAgentArray(la.data);
      const row = findAgentRow(rows, `custom:${registryId}`);
      if (!row) {
        reasons.push('codeg-agent-row-missing');
      } else {
        if (row.enabled !== true) reasons.push('codeg-agent-not-enabled');
        const iv = row.installed_version ?? row.installedVersion ?? null;
        installedVersion = iv;
        if (typeof iv === 'string' && iv.trim()) {
          installedVersionSource = 'api';
        } else {
          const patch = checkNginxInstalledVersionPatch(nginxSite);
          nginxPatchOk = patch.ok;
          if (patch.ok) {
            installedVersionSource = 'nginx-patch';
          } else {
            installedVersionSource = 'missing';
            reasons.push('installed-version-missing');
          }
        }
      }
    }
  }

  const ivLog = installedVersion === null || installedVersion === undefined
    ? 'null' : sanitize(String(installedVersion));
  const commonTail = `backend=${backendName} spec=${specPath} registry=${registryId} ` +
    `evidence=${evidencePath || 'missing'} approval=${approvalOk ? 'provided' : 'missing'} ` +
    `installed_version=${ivLog} installed_version_source=${installedVersionSource} ` +
    `nginx_patch=${nginxPatchOk ? 'ok' : (installedVersionSource === 'api' ? 'not-needed' : 'no')} ` +
    `fixture=${fixture ? 1 : 0}`;
  if (reasons.length) {
    logLine(`UNPIN-PREFLIGHT-BLOCKED reasons=${reasons.join(',')} ${commonTail}`);
    process.exit(2);
  }
  logLine(`UNPIN-PREFLIGHT-OK ${commonTail} ` +
    `spec_sha256=${specSha} args_sha256=${argsSha} binary_sha256=${binarySha} ` +
    `fallback_present=${fallbackPresent ? 'yes' : 'no'} ` +
    `backends=${backendsPath} sched=${schedPath} token_file=${tokenPath} ` +
    `token_mode=${tokenMode} token_size=${tokenSize} routing_clean=yes ` +
    `allowed_roots=${backendValidation?.roots?.length ?? 0} allowed_roots_scope=top-level ` +
    `evidence_ok=${evidenceOk ? 'yes' : 'no'} approval_ok=${approvalOk ? 'yes' : 'no'}`);
  process.exit(0);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main().catch((e) => {
    logLine(`UNPIN-PREFLIGHT-FATAL error=${sanitize(e.message || e)}`);
    process.exit(2);
  });
}
