// Shared helpers for the unicom canary package.
// No credential values are ever copied into reports; child output is scrubbed.
import crypto from 'node:crypto';
import fs from 'node:fs';
import { spawnSync } from 'node:child_process';

// Canonical unicom identity + legacy aliases (mirrors internal/backendname).
export const UNICOM_NAMES = new Set(['unicom', 'unicom-win', 'agent']);

export function parseArgs(argv = process.argv.slice(2), booleanFlags = new Set()) {
  const out = { _: [] };
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    if (!a.startsWith('--') || a === '--') {
      out._.push(a);
      continue;
    }
    const eq = a.indexOf('=');
    if (eq > 0) {
      out[a.slice(2, eq)] = a.slice(eq + 1);
      continue;
    }
    const key = a.slice(2);
    if (booleanFlags.has(key)) {
      out[key] = true;
      continue;
    }
    if (i + 1 < argv.length && (!argv[i + 1].startsWith('--') || argv[i + 1] === '--')) {
      out[key] = argv[++i];
    } else {
      out[key] = true;
    }
  }
  return out;
}

export function boolArg(v) {
  return v === true || v === '1' || v === 'true' || v === 'yes';
}

export function sanitize(text) {
  let s = String(text ?? '');
  // Scrub the values of known secret environment variables if they ever leak
  // into child output. Never print the values in the first place.
  const names = [
    'BRIDGE_CRED_TOKEN', 'CODEG_TOKEN', 'GITHUB_TOKEN', 'GH_TOKEN',
    'GIT_TOKEN', 'GITLAB_TOKEN', 'CNB_TOKEN', 'GHCR_PAT',
  ];
  for (const name of names) {
    const value = process.env[name];
    if (value && value.length >= 6) s = s.split(value).join(`<redacted:${name}>`);
  }
  s = s.replace(/([a-zA-Z][a-zA-Z0-9+.-]*:\/\/)[^/@\s]+@/g, '$1<redacted>@');
  s = s.replace(/\bcbt_[A-Za-z0-9_-]{8,}/g, '<redacted:cbt>');
  s = s.replace(/\bgh[pousr]_[A-Za-z0-9]{8,}/g, '<redacted:gh>');
  s = s.replace(/\bgithub_pat_[A-Za-z0-9_]{10,}/g, '<redacted:gh>');
  s = s.replace(/\bsk-[A-Za-z0-9_-]{8,}/g, '<redacted:key>');
  s = s.replace(/(Bearer\s+)[A-Za-z0-9._~+/=-]{8,}/gi, '$1<redacted>');
  s = s.replace(/(--token(?:=|\s+))[^\s"']+/g, '$1<redacted>');
  s = s.replace(/((?:token|secret|password|api[_-]?key)\s*[:=]\s*)[^\s"',;}]+/gi,
    '$1<redacted>');
  return s;
}

export function logLine(line) {
  process.stdout.write(sanitize(line) + '\n');
}

export function run(cmd, args = [], opts = {}) {
  const timeout = opts.timeoutMs ?? 120000;
  const r = spawnSync(cmd, args, {
    cwd: opts.cwd,
    env: opts.env ? { ...process.env, ...opts.env } : process.env,
    input: opts.input,
    encoding: 'utf8',
    timeout,
    maxBuffer: 8 * 1024 * 1024,
    shell: false,
  });
  return {
    cmd,
    args,
    status: r.status,
    signal: r.signal,
    error: r.error,
    stdout: r.stdout || '',
    stderr: r.stderr || '',
    ok: r.status === 0 && !r.error,
  };
}

export function describeRun(r) {
  const out = sanitize(r.stdout).trim();
  const err = sanitize(r.stderr).trim();
  const bits = [`rc=${r.status === null ? 'null' : r.status}`];
  if (r.error) bits.push(`error=${r.error.code || r.error.message}`);
  if (out) bits.push(`stdout=${out.slice(0, 400)}`);
  if (err) bits.push(`stderr=${err.slice(0, 400)}`);
  return bits.join(' ');
}

export function sha256FileSync(path) {
  const fd = fs.openSync(path, 'r');
  try {
    const hash = crypto.createHash('sha256');
    const buf = Buffer.allocUnsafe(1024 * 1024);
    let n;
    while ((n = fs.readSync(fd, buf, 0, buf.length, null)) > 0) {
      hash.update(buf.subarray(0, n));
    }
    return hash.digest('hex');
  } finally {
    fs.closeSync(fd);
  }
}

export function isSha256(s) {
  return /^[0-9a-fA-F]{64}$/.test(String(s || ''));
}

export function redactUrl(u) {
  try {
    const url = new URL(u);
    url.username = '';
    url.password = '';
    return url.toString();
  } catch {
    return sanitize(u);
  }
}

export function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

// Forbidden patterns for relay/serve log evidence. Shared by the targeted task
// and the true-canary so both classify a leak the same way.
export const FORBIDDEN_PATTERNS = [
  { name: 'path-outside-allowed-roots', re: /path outside allowed roots/i },
  { name: '403-forbidden', re: /\b403\s+Forbidden\b/i },
  { name: 'fallback-decision', re: /\bdecision=fallback\b/i },
  { name: 'colab-backend-mention', re: /\bbackend=(colab|kaggle)\b/i },
  { name: 'err-unauthorized', re: /\bERR\s+(unauthorized|deregistered)\b/i },
  { name: 'cbt-token-leak', re: /\bcbt_[A-Za-z0-9_-]{16,}/ },
  { name: 'gh-token-leak', re: /\b(gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{20,})/ },
  { name: 'sk-key-leak', re: /\bsk-[A-Za-z0-9_-]{16,}/ },
];

export function forbiddenHits(text) {
  const hits = [];
  for (const f of FORBIDDEN_PATTERNS) {
    if (f.re.test(String(text ?? ''))) hits.push(f.name);
  }
  return hits;
}

export function readTail(file, maxBytes = 65536) {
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

export function readRange(file, start, len) {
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

// Incremental tail scanner: never re-reads the whole file, never goes backwards.
export class Scanner {
  constructor(label, file) {
    this.label = label;
    this.file = file;
    this.offset = 0;
    this.size = 0;
    this.forbidden = [];
  }
  init(fromStart = false) {
    const st = fs.statSync(this.file);
    if (!st.isFile()) throw new Error(`${this.label} not a regular file`);
    this.size = st.size;
    this.offset = fromStart ? 0 : st.size;
    this.scanText(readTail(this.file, 65536));
  }
  scanText(text) {
    this.forbidden.push(...forbiddenHits(text));
  }
  sample() {
    const st = fs.statSync(this.file);
    if (st.size < this.offset) throw new Error(`${this.label}_shrank`);
    const delta = st.size - this.offset;
    this.lastTextValue = '';
    if (delta > 0) {
      const chunk = delta <= 1024 * 1024
        ? readRange(this.file, this.offset, delta)
        : readTail(this.file, 1024 * 1024);
      this.scanText(chunk);
      this.offset = st.size;
      this.lastTextValue = chunk;
    }
    this.size = st.size;
    return delta;
  }
  text() {
    return this.lastTextValue || '';
  }
  assertClean() {
    if (this.forbidden.length) {
      throw new Error(`forbidden_pattern:${[...new Set(this.forbidden)].join(',')}:${this.label}`);
    }
  }
}

export async function healthCheck(url) {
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
      body,
    };
  } catch (e) {
    return { ok: false, detail: `health_error=${sanitize(e.message).slice(0, 120)}` };
  }
}
