#!/usr/bin/env node
// Safe Windows exe update/rollback canary script.
// Update flow: validate sha256 -> stop task -> backup old exe -> atomic replace
// -> start task -> version readback -> auto rollback on failure.
// Rollback flow: stop task -> restore backup -> start task -> verify sha256.
// Works on Windows with the built-in Scheduled Task; --task-command supplies a
// fixture hook on non-Windows so the same code path can be exercised locally.
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { Readable } from 'node:stream';
import { pipeline } from 'node:stream/promises';
import { fileURLToPath } from 'node:url';
import {
  parseArgs, boolArg, sanitize, logLine, run, describeRun,
  sha256FileSync, isSha256,
} from './common.mjs';

function cleanExit(code, cls, detail) {
  if (cls) logLine(`ERROR_CLASS=${cls}${detail ? ` detail=${sanitize(detail)}` : ''}`);
  process.exit(code);
}

function makeTaskControl(args) {
  const taskName = args['task-name'] || 'bridge-serve';
  if (args['task-command']) {
    const hook = path.resolve(args['task-command']);
    return (action, exePath) => run(hook, [action, taskName], {
      timeoutMs: 60000,
      env: { CANARY_EXE_PATH: exePath || '' },
    });
  }
  if (process.platform !== 'win32') {
    return () => ({
      ok: false, status: 2, stdout: '', stderr: 'no --task-command hook on non-Windows',
      error: new Error('task control unavailable'),
    });
  }
  return (action, exePath) => {
    const script = action === 'stop'
      ? [
          "$ErrorActionPreference='Stop'",
          "$t = Get-ScheduledTask -TaskName $env:CANARY_TASK_NAME -ErrorAction Stop",
          "if ($t.State -eq 'Running') { Stop-ScheduledTask -InputObject $t }",
          "Get-CimInstance Win32_Process -Filter \"Name='bridge.exe'\" -ErrorAction SilentlyContinue |",
          "  Where-Object { $_.ExecutablePath -and ($_.ExecutablePath -ieq $env:CANARY_EXE_PATH) } |",
          "  ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }",
          "Start-Sleep -Milliseconds 500",
        ].join('; ')
      : [
          "$ErrorActionPreference='Stop'",
          "Start-ScheduledTask -TaskName $env:CANARY_TASK_NAME -ErrorAction Stop",
        ].join('; ');
    return run('powershell.exe', [
      '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass', '-Command', script,
    ], {
      timeoutMs: 60000,
      env: { CANARY_TASK_NAME: taskName, CANARY_EXE_PATH: exePath || '' },
    });
  };
}

function fsyncFile(p) {
  const fd = fs.openSync(p, 'r+');
  try { fs.fsyncSync(fd); } finally { fs.closeSync(fd); }
}

function atomicReplace(tmp, dest) {
  let lastErr = null;
  for (let i = 0; i < 8; i++) {
    try {
      fs.renameSync(tmp, dest);
      return;
    } catch (e) {
      lastErr = e;
      if (!['EPERM', 'EBUSY', 'EACCES', 'ENOTEMPTY'].includes(e.code)) throw e;
      Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 250);
    }
  }
  throw lastErr;
}

function stageCopy(src, dest) {
  fs.copyFileSync(src, dest);
  const st = fs.statSync(src);
  fs.chmodSync(dest, st.mode & 0o777);
  fsyncFile(dest);
}

function versionReadback(exePath, expectVersion) {
  const r = run(exePath, ['--version'], { timeoutMs: 15000 });
  const text = sanitize(r.stdout.trim()).slice(0, 300);
  logLine(`VERSION_READBACK rc=${r.status === null ? 'null' : r.status} version="${text}"` +
    (r.error ? ` error=${r.error.code || r.error.message}` : ''));
  if (!r.ok || !text) {
    return { ok: false, detail: describeRun(r) };
  }
  if (expectVersion) {
    const norm = (s) => String(s).replace(/^v/i, '');
    const tokens = text.split(/\s+/);
    if (text !== expectVersion && norm(text) !== norm(expectVersion)
        && !tokens.some((t) => norm(t) === norm(expectVersion) || t.includes(expectVersion))) {
      return { ok: false, detail: `want=${expectVersion} got=${text}` };
    }
  }
  return { ok: true, version: text, rc: r.status };
}

function rollbackNoThrow({ installDir, exePath, backupPath, taskControl, expectVersion }) {
  if (!fs.existsSync(backupPath)) {
    logLine(`ROLLBACK-FAILED reason=backup-missing path=${backupPath}`);
    return { ok: false, detail: 'backup missing' };
  }
  const backupSha = sha256FileSync(backupPath);
  logLine(`ROLLBACK_BACKUP_SHA256=${backupSha}`);
  const stop = taskControl('stop', exePath);
  if (!stop.ok) {
    logLine(`ROLLBACK-FAILED reason=task-stop-failed ${describeRun(stop)}`);
    return { ok: false, detail: describeRun(stop) };
  }
  const tmp = path.join(installDir, `.${path.basename(exePath)}.rollback-${process.pid}`);
  try {
    stageCopy(backupPath, tmp);
    if (sha256FileSync(tmp) !== backupSha) {
      throw new Error('staged rollback sha mismatch');
    }
    atomicReplace(tmp, exePath);
  } catch (e) {
    try { fs.rmSync(tmp, { force: true }); } catch { /* ignore */ }
    logLine(`ROLLBACK-FAILED reason=restore-failed detail=${sanitize(e.message)}`);
    taskControl('start', exePath);
    return { ok: false, detail: e.message };
  }
  const restoredSha = sha256FileSync(exePath);
  if (restoredSha !== backupSha) {
    logLine(`ROLLBACK-FAILED reason=sha-mismatch got=${restoredSha} want=${backupSha}`);
    return { ok: false, detail: 'restored sha mismatch' };
  }
  const start = taskControl('start', exePath);
  if (!start.ok) {
    logLine(`ROLLBACK-FAILED reason=task-start-failed ${describeRun(start)}`);
    return { ok: false, detail: describeRun(start) };
  }
  // The old exe may not implement --version; record best-effort only unless
  // the caller explicitly asked for an expected rollback version.
  if (expectVersion) {
    const v = versionReadback(exePath, expectVersion);
    if (!v.ok) return { ok: false, detail: `rollback version readback failed: ${v.detail}` };
  } else {
    const r = run(exePath, ['--version'], { timeoutMs: 15000 });
    logLine(`ROLLBACK_VERSION_READBACK rc=${r.status === null ? 'null' : r.status} ` +
      `version="${sanitize(r.stdout.trim()).slice(0, 200)}"`);
  }
  logLine(`ROLLBACK-OK restored_sha256=${restoredSha}`);
  return { ok: true, restoredSha };
}

async function fetchToTemp(url, dest) {
  const res = await fetch(url, { redirect: 'follow', signal: AbortSignal.timeout(120000) });
  if (!res.ok || !res.body) throw new Error(`HTTP ${res.status}`);
  await pipeline(Readable.fromWeb(res.body), fs.createWriteStream(dest));
}

async function main() {
  const args = parseArgs(process.argv.slice(2), new Set(['dry-run', 'fixture']));
  const action = args._[0] || 'update';
  const dryRun = boolArg(args['dry-run']);
  const installDir = args['install-dir']
    || (process.platform === 'win32' ? 'C:\\ProgramData\\bridge' : '');
  if (!installDir) cleanExit(2, 'CONFIG', '--install-dir is required on non-Windows');
  const exePath = path.join(installDir, 'bridge.exe');
  const backupPath = path.resolve(args.backup || path.join(installDir, 'bridge.exe.bak-canary'));
  const taskName = args['task-name'] || 'bridge-serve';
  const taskControl = makeTaskControl(args);

  if (action === 'rollback') {
    if (!fs.existsSync(installDir) || !fs.statSync(installDir).isDirectory()) {
      cleanExit(2, 'ROLLBACK_BLOCKED', `install dir missing: ${installDir}`);
    }
    if (!fs.existsSync(backupPath) || !fs.statSync(backupPath).isFile()) {
      cleanExit(2, 'ROLLBACK_BLOCKED', `backup missing: ${backupPath}`);
    }
    const backupSha = sha256FileSync(backupPath);
    if (args.sha256 && backupSha.toLowerCase() !== String(args.sha256).toLowerCase()) {
      cleanExit(2, 'SHA256_MISMATCH', `backup=${backupSha} want=${args.sha256}`);
    }
    if (dryRun) {
      logLine(`ROLLBACK-DRY-RUN-OK install_dir=${installDir} task=${taskName} backup_sha256=${backupSha}`);
      process.exit(0);
    }
    const r = rollbackNoThrow({
      installDir, exePath, backupPath, taskControl, expectVersion: args['expect-version'],
    });
    if (!r.ok) cleanExit(3, 'ROLLBACK_FAILED', r.detail);
    process.exit(0);
  }

  if (action !== 'update') cleanExit(2, 'CONFIG', `unknown action: ${action}`);
  if (!isSha256(args.sha256)) {
    cleanExit(2, 'CONFIG', '--sha256 must be a 64-hex SHA-256');
  }
  const wantSha = String(args.sha256).toLowerCase();
  if (!fs.existsSync(installDir) || !fs.statSync(installDir).isDirectory()) {
    cleanExit(2, 'UPDATE_BLOCKED', `install dir missing: ${installDir}`);
  }
  if (!fs.existsSync(exePath) || !fs.statSync(exePath).isFile()) {
    cleanExit(2, 'UPDATE_BLOCKED', `old exe missing: ${exePath}`);
  }
  if (fs.existsSync(backupPath)) {
    cleanExit(2, 'UPDATE_BLOCKED', `backup already exists (protect rollback point): ${backupPath}`);
  }
  if (!args.file && !args.url) {
    cleanExit(2, 'CONFIG', 'one of --file or --url is required');
  }

  let sourceFile = args.file ? path.resolve(args.file) : '';
  let downloaded = '';
  const oldSha = sha256FileSync(exePath);

  if (dryRun) {
    if (!sourceFile || !fs.existsSync(sourceFile) || !fs.statSync(sourceFile).isFile()) {
      cleanExit(2, 'UPDATE_BLOCKED', 'dry-run requires an existing --file');
    }
    const got = sha256FileSync(sourceFile);
    if (got.toLowerCase() !== wantSha) {
      cleanExit(2, 'SHA256_MISMATCH', `file=${got} want=${wantSha}`);
    }
    logLine(`UPDATE-DRY-RUN-OK install_dir=${installDir} exe=${exePath} backup=${backupPath} ` +
      `task=${taskName} old_sha256=${oldSha} new_sha256=${got} version_args=--version`);
    process.exit(0);
  }

  if (!sourceFile) {
    downloaded = path.join(os.tmpdir(), `bridge-canary-download-${process.pid}.exe`);
    try {
      await fetchToTemp(args.url, downloaded);
      sourceFile = downloaded;
    } catch (e) {
      try { fs.rmSync(downloaded, { force: true }); } catch { /* ignore */ }
      cleanExit(2, 'DOWNLOAD_FAILED', sanitize(e.message));
    }
  }
  if (!fs.existsSync(sourceFile) || !fs.statSync(sourceFile).isFile()) {
    if (downloaded) try { fs.rmSync(downloaded, { force: true }); } catch { /* ignore */ }
    cleanExit(2, 'UPDATE_BLOCKED', `source file missing: ${sourceFile}`);
  }
  const gotSha = sha256FileSync(sourceFile);
  logLine(`SHA256 source=${gotSha} want=${wantSha} match=${gotSha.toLowerCase() === wantSha ? 'yes' : 'no'}`);
  if (gotSha.toLowerCase() !== wantSha) {
    if (downloaded) try { fs.rmSync(downloaded, { force: true }); } catch { /* ignore */ }
    cleanExit(2, 'SHA256_MISMATCH', `file=${gotSha} want=${wantSha}`);
  }

  const stop = taskControl('stop', exePath);
  if (!stop.ok) {
    if (downloaded) try { fs.rmSync(downloaded, { force: true }); } catch { /* ignore */ }
    cleanExit(2, 'TASK_STOP_FAILED', describeRun(stop));
  }
  logLine(`TASK_STOPPED task=${taskName}`);

  const backupTmp = path.join(installDir, `.${path.basename(backupPath)}.tmp-${process.pid}`);
  try {
    stageCopy(exePath, backupTmp);
    if (sha256FileSync(backupTmp) !== oldSha) throw new Error('backup sha mismatch');
    atomicReplace(backupTmp, backupPath);
  } catch (e) {
    try { fs.rmSync(backupTmp, { force: true }); } catch { /* ignore */ }
    const sr = taskControl('start', exePath);
    logLine(`TASK_RESTART_AFTER_BACKUP_FAIL rc=${sr.status}`);
    if (downloaded) try { fs.rmSync(downloaded, { force: true }); } catch { /* ignore */ }
    cleanExit(2, 'BACKUP_FAILED', e.message);
  }
  logLine(`BACKUP_OK path=${backupPath} old_sha256=${oldSha}`);

  const tmpNew = path.join(installDir, `.bridge.exe.new-${process.pid}`);
  try {
    stageCopy(sourceFile, tmpNew);
    if (sha256FileSync(tmpNew) !== wantSha) throw new Error('staged new exe sha mismatch');
    atomicReplace(tmpNew, exePath);
  } catch (e) {
    try { fs.rmSync(tmpNew, { force: true }); } catch { /* ignore */ }
    const installedSha = fs.existsSync(exePath) ? sha256FileSync(exePath) : 'missing';
    if (installedSha !== oldSha) {
      const rb = rollbackNoThrow({ installDir, exePath, backupPath, taskControl });
      if (downloaded) try { fs.rmSync(downloaded, { force: true }); } catch { /* ignore */ }
      cleanExit(3, rb.ok ? 'REPLACE_FAILED_ROLLED_BACK' : 'ROLLBACK_FAILED', e.message);
    }
    taskControl('start', exePath);
    if (downloaded) try { fs.rmSync(downloaded, { force: true }); } catch { /* ignore */ }
    cleanExit(2, 'REPLACE_FAILED', e.message);
  }
  if (downloaded) try { fs.rmSync(downloaded, { force: true }); } catch { /* ignore */ }
  logLine(`REPLACE_OK install_dir=${installDir} new_sha256=${wantSha}`);

  const installedSha = sha256FileSync(exePath);
  if (installedSha !== wantSha) {
    const rb = rollbackNoThrow({ installDir, exePath, backupPath, taskControl });
    cleanExit(3, rb.ok ? 'INSTALL_SHA_MISMATCH_ROLLED_BACK' : 'ROLLBACK_FAILED',
      `installed=${installedSha}`);
  }

  const start = taskControl('start', exePath);
  if (!start.ok) {
    const rb = rollbackNoThrow({ installDir, exePath, backupPath, taskControl });
    cleanExit(3, rb.ok ? 'TASK_START_FAILED_ROLLED_BACK' : 'ROLLBACK_FAILED', describeRun(start));
  }
  logLine(`TASK_STARTED task=${taskName}`);

  const v = versionReadback(exePath, args['expect-version']);
  if (!v.ok) {
    const rb = rollbackNoThrow({ installDir, exePath, backupPath, taskControl });
    if (!rb.ok) cleanExit(3, 'ROLLBACK_FAILED', `version readback failed; rollback failed: ${rb.detail}`);
    cleanExit(2, 'VERSION_READBACK_FAILED', v.detail);
  }
  logLine(`UPDATE-OK install_dir=${installDir} exe=${exePath} backup=${backupPath} ` +
    `old_sha256=${oldSha} new_sha256=${wantSha} version="${v.version}"`);
  process.exit(0);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main().catch((e) => cleanExit(2, 'UNEXPECTED_ERROR', e.stack || e.message));
}
