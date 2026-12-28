import { execFileSync } from 'node:child_process';
import { existsSync } from 'node:fs';
import path from 'node:path';

// Windows scripts pass native paths to Go, Python and the desktop binary.
// The first bash.exe on PATH can launch WSL, which cannot use those paths.
export function resolveBashEnv(env = process.env, { platform = process.platform } = {}) {
  if (platform !== 'win32') return { bashPath: 'bash', env };

  const dirs = [];
  try {
    const execPath = execFileSync('git', ['--exec-path'], {
      env, encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'],
    }).trim();
    // Git for Windows: <git-root>/mingw64/libexec/git-core
    if (execPath) dirs.push(path.resolve(execPath, '..', '..', '..', 'usr', 'bin'));
  } catch {
    // Portable installations can still be found on PATH.
  }
  for (const root of [env.ProgramFiles || 'C:\\Program Files', env['ProgramFiles(x86)'] || 'C:\\Program Files (x86)']) {
    dirs.push(path.join(root, 'Git', 'usr', 'bin'));
  }

  const pathKey = Object.keys(env).find(k => k.toLowerCase() === 'path') || 'PATH';
  const searchPath = env[pathKey] || '';
  for (const dir of searchPath.split(';')) {
    if (!dir || /[/\\](?:system32|syswow64)[/\\]?$/i.test(dir)) continue;
    dirs.push(dir);
    if (path.basename(dir).toLowerCase() === 'bin') dirs.push(path.join(dir, '..', 'usr', 'bin'));
  }
  for (const dir of dirs) {
    const bashPath = path.join(dir, 'bash.exe');
    // Git Bash / MSYS supply cygpath for native paths. Put their utilities
    // ahead of Windows namesakes (notably find.exe) only in the shell child.
    if (existsSync(bashPath) && existsSync(path.join(dir, 'cygpath.exe'))) {
      return { bashPath, env: { ...env, [pathKey]: [dir, searchPath].filter(Boolean).join(';') } };
    }
  }
  throw new Error('Git Bash required on Windows: install Git for Windows or add its usr\\bin directory to PATH');
}
