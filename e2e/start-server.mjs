import { spawn, spawnSync } from 'node:child_process';
import { mkdtempSync, mkdirSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(here, '..');
const port = process.env.REQPAD_E2E_PORT || '18123';
const workDir = mkdtempSync(path.join(tmpdir(), 'reqpad-e2e-'));
const scenariosDir = path.join(workDir, 'scenarios');
const logsDir = path.join(workDir, 'logs');
const bin = path.join(workDir, 'reqpad');

mkdirSync(scenariosDir, { recursive: true });
mkdirSync(logsDir, { recursive: true });

const build = spawnSync('go', ['build', '-o', bin, './cmd/reqpad'], { cwd: repoRoot, stdio: 'inherit' });
if (build.status !== 0) {
  rmSync(workDir, { recursive: true, force: true });
  process.exit(build.status ?? 1);
}

const child = spawn(bin, ['-listen', `127.0.0.1:${port}`, '-scenarios', scenariosDir, '-logs', logsDir], {
  cwd: repoRoot,
  stdio: 'inherit',
});

let stopping = false;
function stop(code = 0) {
  if (stopping) return;
  stopping = true;
  if (!child.killed) child.kill('SIGTERM');
  rmSync(workDir, { recursive: true, force: true });
  process.exit(code);
}

process.on('SIGTERM', () => stop(0));
process.on('SIGINT', () => stop(0));
child.on('exit', (code) => stop(code ?? 0));
child.on('error', (err) => {
  console.error(err);
  stop(1);
});
