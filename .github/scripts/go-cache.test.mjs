import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

function keys(family, day, week = '2027-W01', hash = 'sum', save = true) {
  const script = fileURLToPath(new URL('../actions/go/build-keys.sh', import.meta.url));
  const [key, , ...prefixes] = execFileSync('bash', [script, 'go1', hash, day, week, String(save)], {
    encoding: 'utf8',
    env: { ...process.env, RUNNER_OS: 'Linux', RUNNER_ARCH: 'X64', BUILD_FAMILY: family, BUILD_SCOPE: family },
  }).trim().split(/\r?\n/);
  return {
    key: key.slice('build_key='.length),
    accepts: cached => prefixes.slice(0, -1).some(prefix => cached.startsWith(prefix)),
  };
}

test('a writer cannot carry old Go objects across daily generations; PRs stay warm and families stay disjoint', {
  skip: process.platform === 'win32',
}, () => {
  const dailyFamilies = ['plain', 'cover', 'race', 'raceui', 'dist', 'lint'];
  const allFamilies = [...dailyFamilies, 'desktop'];
  for (const family of dailyFamilies) {
    const previous = keys(family, '2026-12-27', '2026-W52').key;
    const writer = keys(family, '2026-12-28', '2026-W52');
    const reader = keys(family, '2026-12-28', '2026-W52', 'sum', false);
    assert.equal(writer.key, reader.key);
    assert.ok(!writer.accepts(previous), `${family}: writer must not inherit previous day cache`);
    assert.ok(reader.accepts(previous), `${family}: PR reader must stay warm across day rollover`);
    assert.ok(writer.accepts(keys(family, '2026-12-28', '2026-W52', 'other-sum').key));
  }
  for (const readerFamily of allFamilies) {
    const reader = keys(readerFamily, '2026-12-28', '2026-W52', 'sum', false);
    for (const writerFamily of allFamilies) {
      if (readerFamily === writerFamily) continue;
      const other = keys(writerFamily, '2026-12-28', '2026-W52').key;
      assert.ok(
        !reader.accepts(other),
        `${readerFamily} PR reader must never prefix-match ${writerFamily} cache (${other})`,
      );
    }
  }
  // Ensure same-year fallback (`...-race-2026-`) is tried before bare `$family`
  // so legacy `...-race-ui-2026-...` caches cannot shadow `race`.
  const script = fileURLToPath(new URL('../actions/go/build-keys.sh', import.meta.url));
  const raceOut = execFileSync('bash', [script, 'go1', 'sum', '2026-12-28', '2026-W52', 'false'], {
    encoding: 'utf8',
    env: { ...process.env, RUNNER_OS: 'Linux', RUNNER_ARCH: 'X64', BUILD_FAMILY: 'race', BUILD_SCOPE: 'race-1' },
  }).trim().split(/\r?\n/);
  const yearIdx = raceOut.indexOf('go-build-v2-Linux-X64-go1-race-2026-');
  const bareIdx = raceOut.indexOf('go-build-v2-Linux-X64-go1-race-');
  assert.ok(yearIdx > 0 && bareIdx > yearIdx, `expected year-scoped fallback before bare family: ${raceOut.join(', ')}`);
  for (const family of ['desktop']) {
    assert.equal(keys(family, '2026-12-28', '2026-W52').key, keys(family, '2026-12-28', '2027-W01').key);
  }
});
