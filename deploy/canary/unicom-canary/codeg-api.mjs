// Read-only codeg API/cache/spec helpers for the unicom canary and unpin
// preflight. Credentials are read from env or a 0600-style env file and are
// never logged, echoed, or included in returned error text.
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { sanitize } from './common.mjs';

export function expandHome(p) {
  if (!p) return p;
  if (p === '~') return os.homedir();
  if (String(p).startsWith('~/')) return path.join(os.homedir(), String(p).slice(2));
  return String(p);
}

export function loadCodegToken(opts = {}) {
  if (opts.tokenFile) {
    const p = path.resolve(expandHome(opts.tokenFile));
    try {
      const v = fs.readFileSync(p, 'utf8').trim();
      if (v) return { ok: true, token: v, source: `file:${p}` };
      return { ok: false, error: `token_file_empty:${p}` };
    } catch (e) {
      return { ok: false, error: `token_file_unreadable:${p}` };
    }
  }
  if (process.env.CODEG_TOKEN && process.env.CODEG_TOKEN.trim()) {
    return { ok: true, token: process.env.CODEG_TOKEN.trim(), source: 'env:CODEG_TOKEN' };
  }
  const home = opts.home || process.env.HOME || os.homedir();
  const candidates = [
    path.join(home, 'codeg', '.env'),
    '/home/collin/codeg/.env',
    path.join(home, '.config', 'codeg', '.env'),
  ];
  for (const p of candidates) {
    let raw;
    try { raw = fs.readFileSync(p, 'utf8'); } catch { continue; }
    for (const line of raw.split(/\r?\n/)) {
      const s = line.trim();
      if (!s.startsWith('CODEG_TOKEN=')) continue;
      const v = s.slice('CODEG_TOKEN='.length).trim().replace(/^["']|["']$/g, '');
      if (v) return { ok: true, token: v, source: `file:${p}` };
    }
  }
  return { ok: false, error: 'CODEG_TOKEN missing (env CODEG_TOKEN or ~/codeg/.env)' };
}

export async function codegPost(baseUrl, token, endpoint, body = {}, timeoutMs = 8000) {
  const base = String(baseUrl || 'http://127.0.0.1:3080').replace(/\/+$/, '');
  const url = `${base}/api/${String(endpoint).replace(/^\/+/, '')}`;
  try {
    const res = await fetch(url, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        'Authorization': `Bearer ${token}`,
      },
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(timeoutMs),
      redirect: 'manual',
    });
    const text = await res.text();
    if (!res.ok) {
      return { ok: false, error: `http_status=${res.status}`, status: res.status,
        body: sanitize(text).slice(0, 200) };
    }
    try {
      return { ok: true, status: res.status, data: JSON.parse(text) };
    } catch {
      return { ok: false, error: 'response_json_invalid', status: res.status,
        body: sanitize(text).slice(0, 200) };
    }
  } catch (e) {
    return { ok: false, error: `fetch_error=${sanitize(e.message || e).slice(0, 160)}` };
  }
}

export async function listCodegAgents(baseUrl, token, timeoutMs = 8000) {
  return codegPost(baseUrl, token, 'acp_list_agents', {}, timeoutMs);
}

export async function listCodegCustomAgents(baseUrl, token, timeoutMs = 8000) {
  return codegPost(baseUrl, token, 'acp_list_custom_agents', {}, timeoutMs);
}

export function agentIdOf(agent) {
  return String(agent || '').replace(/^custom:/, '');
}

export function findAgentRow(rows, agent) {
  if (!Array.isArray(rows)) return null;
  const id = agentIdOf(agent);
  const want = String(agent || '');
  return rows.find((r) => r && (r.agent_type === want || r.agentType === want
    || r.registry_id === id || r.registryId === id)) || null;
}

export function extractSpecArgs(raw) {
  let d = raw;
  if (d && typeof d === 'object' && d.params && typeof d.params === 'object') d = d.params;
  if (d && typeof d === 'object' && d.data && typeof d.data === 'object') d = d.data;
  if (d && typeof d === 'object' && Array.isArray(d.agents)) d = d.agents[0] || {};
  if (d && typeof d === 'object' && d.spec && typeof d.spec === 'object') d = d.spec;
  const binary = d && typeof d === 'object' && d.binary && typeof d.binary === 'object'
    ? d.binary : null;
  if (!binary) return { ok: false, error: 'spec.binary missing' };
  const keys = Object.keys(binary);
  if (!keys.length) return { ok: false, error: 'spec.binary empty' };
  const preferred = keys.includes('linux-x86_64') ? 'linux-x86_64' : keys[0];
  const b = binary[preferred] || {};
  if (!Array.isArray(b.args)) return { ok: false, error: `spec.binary.${preferred}.args missing` };
  return {
    ok: true,
    platform: preferred,
    args: b.args.map(String),
    sha256: typeof b.sha256 === 'string' ? b.sha256 : '',
    archive: typeof b.archive === 'string' ? b.archive : '',
    cmd: typeof b.cmd === 'string' ? b.cmd : '',
    env: b.env && typeof b.env === 'object' ? b.env : {},
  };
}

export function inspectInstalledCache(cacheRoot, agentId) {
  const root = path.join(cacheRoot, agentId);
  let entries;
  try {
    entries = fs.readdirSync(root, { withFileTypes: true });
  } catch (e) {
    return { ok: false, error: `cache_agent_dir_unreadable:${root}` };
  }
  const versions = entries.filter((e) => e.isDirectory()).map((e) => e.name)
    .sort((a, b) => b.localeCompare(a, undefined, { numeric: true }));
  if (!versions.length) return { ok: false, error: `cache_version_missing:${root}` };
  for (const version of versions) {
    const vdir = path.join(root, version);
    let children = [];
    try { children = fs.readdirSync(vdir, { withFileTypes: true }); } catch { continue; }
    const candidates = [];
    for (const c of children) {
      if (c.isFile()) candidates.push(path.join(vdir, c.name));
      if (c.isDirectory()) {
        for (const name of ['acp-remote', 'acp-remote.exe']) {
          const p = path.join(vdir, c.name, name);
          try { if (fs.statSync(p).isFile()) candidates.push(p); } catch { /* ignore */ }
        }
        // Some caches put the platform dir one level deeper.
        for (const sub of ['linux-x86_64', 'linux-amd64']) {
          const p = path.join(vdir, c.name, sub, 'acp-remote');
          try { if (fs.statSync(p).isFile()) candidates.push(p); } catch { /* ignore */ }
        }
      }
    }
    for (const p of candidates) {
      try {
        const st = fs.statSync(p);
        if (st.isFile() && st.size > 0) {
          return { ok: true, version, binaryPath: p, size: st.size };
        }
      } catch { /* ignore */ }
    }
  }
  return { ok: false, error: `cache_binary_missing:${root}`, versions };
}

export function checkNginxInstalledVersionPatch(sitePath) {
  const p = path.resolve(expandHome(sitePath));
  let text;
  try {
    text = fs.readFileSync(p, 'utf8');
  } catch {
    return { ok: false, error: `nginx_site_unreadable:${p}` };
  }
  const marker = '# codeg-ui-sdk-preflight-patch';
  const hasMarker = text.includes(marker);
  const hasCustomBypass = /sub_filter\s+'[^']*indexOf\(\s*["']custom:["']\s*\)/s.test(text)
    || /indexOf\(\s*["']custom:["']\s*\)/.test(text);
  if (hasMarker && hasCustomBypass) return { ok: true, path: p };
  return {
    ok: false,
    path: p,
    error: `nginx_patch_missing:${hasMarker ? 'marker-present-bypass-missing' : 'marker-absent'}`,
  };
}

export function parseSpecArgsFromFile(specPath) {
  let raw;
  try { raw = JSON.parse(fs.readFileSync(path.resolve(expandHome(specPath)), 'utf8')); } catch (e) {
    return { ok: false, error: `spec_unreadable:${sanitize(e.message).slice(0, 120)}` };
  }
  return extractSpecArgs(raw);
}

export function flagCounts(args) {
  const out = {};
  for (let i = 0; i < args.length; i++) {
    const a = String(args[i]);
    if (!a.startsWith('-')) continue;
    out[a] = (out[a] || 0) + 1;
  }
  return out;
}

export function argValues(args, flag) {
  const out = [];
  for (let i = 0; i < args.length; i++) {
    if (args[i] === flag && i + 1 < args.length) out.push(String(args[i + 1]));
  }
  return out;
}
