// Shared, read-only backends.json / sched.json validation for the unicom
// canary and restore/unpin preflight. The real bridge schema stores
// allowed_roots at the TOP LEVEL, keyed by the backend entry name; a nested
// entry.allowed_roots is ignored by router.CwdFits and must fail closed.
import { UNICOM_NAMES } from './common.mjs';

export function scanSecretFields(obj, prefix, hits) {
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

export function secretishKey(k) {
  if (k === 'token_file') return false;
  return /pass(word|wd)?|secret|token|api[_-]?key|cookie|authorization|credential/i.test(k);
}

export function validateBackendsConfig(config, opts = {}) {
  const allowedNames = (opts.allowedNames || Array.from(UNICOM_NAMES))
    .map((n) => String(n).trim().toLowerCase()).filter(Boolean);
  const expectedTokenRef = opts.expectedTokenRef || '';
  const reasons = [];
  const detail = {};

  if (!config || typeof config !== 'object' || Array.isArray(config)) {
    return { ok: false, reasons: ['backends-config-invalid'], entry: {}, rows: [], roots: [], detail };
  }
  const list = Array.isArray(config.backends) ? config.backends : null;
  if (!list) reasons.push('backends-array-missing');
  const rows = (list || []).filter((b) => b && typeof b === 'object'
    && allowedNames.includes(String(b.name || '').trim().toLowerCase()));
  if (rows.length !== 1) reasons.push(`backend-entry-count=${rows.length}`);
  const entry = rows[0] || {};
  let roots = [];

  if (rows.length === 1) {
    if (typeof entry.url !== 'string' || !/^http:\/\/127\.0\.0\.1:\d+$/.test(entry.url)) {
      reasons.push('url-not-loopback-http');
    }
    if (entry.kind !== 'resident') reasons.push('kind-not-resident');
    if (entry.priority !== 200) reasons.push(`priority=${entry.priority}`);
    if (entry.session !== true) reasons.push('session-not-true');
    if (entry.exec !== true) reasons.push('exec-not-true');
    if (entry.max_concurrent !== 4) reasons.push(`max_concurrent=${entry.max_concurrent}`);
    if (expectedTokenRef && entry.token_file !== expectedTokenRef) {
      reasons.push('token-file-ref-mismatch');
    }

    // allowed_roots is top-level in bridge config; entry-level is ignored by
    // the router, so fail closed instead of silently accepting no roots.
    if (Object.prototype.hasOwnProperty.call(entry, 'allowed_roots')) {
      reasons.push('allowed-roots-misplaced-entry');
    }
    const rootMap = config.allowed_roots;
    if (!rootMap || typeof rootMap !== 'object' || Array.isArray(rootMap)) {
      reasons.push('allowed-roots-missing-top-level');
    } else {
      const keys = Object.keys(rootMap);
      const aliasKeys = keys.filter((k) => allowedNames.includes(String(k).trim().toLowerCase()));
      if (aliasKeys.length > 1) {
        reasons.push(`allowed-roots-key-conflict=${aliasKeys.join(',')}`);
      }
      const exact = rootMap[entry.name];
      if (!Array.isArray(exact)) {
        reasons.push('allowed-roots-key-mismatch');
      } else {
        roots = exact;
      }
      if (roots.length !== 2 || !roots.includes('C:\\work')
          || !roots.includes('C:\\Windows\\Temp')) {
        reasons.push('allowed-roots-mismatch');
      }
      if (roots.some((r) => typeof r !== 'string' || /^\/(work|tmp|home)\b/.test(r))) {
        reasons.push('allowed-roots-not-windows');
      }
    }

    const secretFields = [];
    scanSecretFields(entry, `backends[${entry.name || '?'}]`, secretFields);
    if (secretFields.length) {
      reasons.push(`plaintext-secret-field=${secretFields.join(',')}`);
    }
    detail.backendName = entry.name;
    detail.roots = roots;
    detail.tokenFileRef = entry.token_file;
  }

  return {
    ok: reasons.length === 0,
    reasons,
    entry,
    rows,
    roots,
    detail,
  };
}

export function validateSchedRouting(sched, allowedNames = Array.from(UNICOM_NAMES)) {
  const names = new Set(allowedNames.map((n) => String(n).trim().toLowerCase()));
  const reasons = [];
  const order = sched?.routing?.order;
  if (Array.isArray(order) && order.some((n) => names.has(String(n).trim().toLowerCase()))) {
    // Keep the historical reason token used by the prep acceptance fixture.
    reasons.push('sched-routing-order-contains-unicom');
  }
  return reasons;
}
