// Turns "src/app.tsx" or "database migration" into the key a claim is
// stored under. Files are keyed by repository + path inside it, so every
// worktree of one repository points at the same key.
import fs from 'node:fs';
import path from 'node:path';

const CASE_INSENSITIVE = process.platform === 'win32' || process.platform === 'darwin';

function norm(p) {
  const s = p.replace(/\\/g, '/');
  return CASE_INSENSITIVE ? s.toLowerCase() : s;
}

function isDir(p) {
  try {
    return fs.statSync(p).isDirectory();
  } catch {
    return false;
  }
}

// root: the checkout that holds the path; main: the repository's main folder
// (the same as root unless root is a git worktree).
export function findRepo(start) {
  let dir = isDir(start) ? start : path.dirname(start);
  for (;;) {
    const dotgit = path.join(dir, '.git');
    let st = null;
    try {
      st = fs.statSync(dotgit);
    } catch {}
    if (st?.isDirectory()) return { root: dir, main: dir };
    if (st?.isFile()) {
      const m = /^gitdir:\s*(.+?)\s*$/m.exec(fs.readFileSync(dotgit, 'utf8'));
      if (!m) return { root: dir, main: dir };
      const gitdir = path.resolve(dir, m[1]);
      let common = gitdir;
      try {
        common = path.resolve(gitdir, fs.readFileSync(path.join(gitdir, 'commondir'), 'utf8').trim());
      } catch {}
      return { root: dir, main: path.basename(common).toLowerCase() === '.git' ? path.dirname(common) : dir };
    }
    const up = path.dirname(dir);
    if (up === dir) return null;
    dir = up;
  }
}

// Git Bash style "/c/Users/..." to "C:/Users/..." on Windows.
function fromShellPath(p) {
  if (process.platform === 'win32') {
    const m = /^\/([a-z])(\/.*)?$/i.exec(p);
    if (m) return `${m[1].toUpperCase()}:${m[2] || '/'}`;
  }
  return p;
}

export function pathResource(input, cwd) {
  const raw = fromShellPath(String(input ?? '').trim());
  if (!raw) throw new Error('empty path');
  const abs = path.resolve(cwd, raw);
  const dir = /[\\/]$/.test(raw) || isDir(abs);
  const repo = findRepo(abs);
  let key;
  let shown;
  if (repo) {
    // The same file in any worktree gets the key of its copy in the main folder.
    const rel = path.relative(repo.root, abs);
    key = `path:${norm(path.join(repo.main, rel))}`;
    shown = [path.basename(repo.main), rel.replace(/\\/g, '/')].filter(Boolean).join('/');
  } else {
    key = `path:${norm(abs)}`;
    shown = abs.replace(/\\/g, '/');
  }
  if (dir) {
    if (!key.endsWith('/')) key += '/';
    if (!shown.endsWith('/')) shown += '/';
  }
  return { resource: key, label: shown, kind: dir ? 'folder' : 'file' };
}

export function taskResource(text) {
  const t = String(text ?? '').trim().replace(/\s+/g, ' ');
  if (!t) throw new Error('empty task');
  return { resource: `task:${t.toLowerCase().replace(/[\\/]+$/, '')}`, label: t, kind: 'task' };
}
