import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { createHash, generateKeyPairSync, sign } from 'node:crypto';
import { mkdtempSync, mkdirSync, rmSync, readFileSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

const action = fileURLToPath(new URL('../actions/desktop-darwin-linux/', import.meta.url));
const options = { skip: process.platform !== 'linux' };

test('stale native inputs fail before download or signing', options, (t) => {
  const cwd = mkdtempSync(join(tmpdir(), 'darwin-stale-'));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  mkdirSync(join(cwd, 'apps/desktop/macos/share-extension'), { recursive: true });
  mkdirSync(join(cwd, 'apps/desktop/AppIcon.icon'));
  writeFileSync(join(cwd, 'apps/desktop/icon.png'), 'updated');
  const result = spawnSync('bash', [join(action, 'prepare.sh')], {
    cwd, encoding: 'utf8', env: { PATH: process.env.PATH, ARCH: 'arm64' },
  });
  assert.equal(result.status, 1);
  assert.match(result.stderr, /Share extension or icons changed/);
});

test('reject updates for a different CPU or with a different stapled ticket', options, (t) => {
  const cwd = mkdtempSync(join(tmpdir(), 'darwin-update-'));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  mkdirSync(join(cwd, 'AMDL.app/Contents'), { recursive: true });
  const ticket = join(cwd, 'AMDL.app/Contents/CodeResources');
  writeFileSync(ticket, 'first ticket');
  const archive = join(cwd, 'test.tar.gz');
  const tar = spawnSync('tar', ['czf', archive, 'AMDL.app'], { cwd });
  assert.equal(tar.status, 0, tar.stderr.toString());
  const { privateKey, publicKey } = generateKeyPairSync('ed25519');
  const key = publicKey.export({ type: 'spki', format: 'der' }).subarray(-32);
  writeFileSync(join(cwd, 'public'), key);
  const bytes = readFileSync(archive);
  const digest = createHash('sha256').update(bytes).digest();
  const statement = [
    'mygo-update-file-2', 'app me.lyjw.amdl', 'kind archive', 'target darwin-arm64',
    'version 2.8.1-rc.1', 'from ', 'sha256 ' + digest.toString('hex'), '',
  ].join('\n');
  writeFileSync(join(cwd, 'update.json'), JSON.stringify({
    version: '2.8.1-rc.1', size: bytes.length,
    url: 'https://github.com/AMDL-Web/apple-music-downloader/releases/download/v2.8.1-rc.1/test.tar.gz',
    signature: sign(null, digest, privateKey).toString('base64'),
    signature2: sign(null, Buffer.from(statement), privateKey).toString('base64'),
  }));
  const check = (target) => spawnSync('python3', ['-B', '-c', `
from verify import check_update
from pathlib import Path
import sys
check_update(Path.cwd(), Path('AMDL.app'), Path('test.tar.gz'), Path('update.json'),
             Path('public').read_bytes(), sys.argv[1], '2.8.1-rc.1')
`, target], { cwd, encoding: 'utf8', env: { PATH: process.env.PATH, PYTHONPATH: action } });
  const valid = check('darwin-arm64');
  assert.equal(valid.status, 0, valid.stderr);
  assert.notEqual(check('darwin-amd64').status, 0);
  writeFileSync(ticket, 'replacement ticket');
  assert.match(check('darwin-arm64').stderr, /Update differs from stapled app/);
});

test('unsigned mkdmg image keeps its volume, raw and sparse runs, CRCs and final offset in ULMO', options, (t) => {
  const cwd = mkdtempSync(join(tmpdir(), 'darwin-ulmo-'));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  const result = spawnSync('python3', ['-B', '-c', `
import lzma, plistlib, struct, zlib
from pathlib import Path
from ulmo import convert_to_ulmo

source, target = Path('unsigned.dmg'), Path('output.dmg')
first, last = b'A' * 1048576, bytes(range(256)) * 2
volume = first + bytes(512) + last
compressed = zlib.compress(first)
data = compressed + last
table = bytearray(204)
struct.pack_into('>4sIQQ', table, 0, b'mish', 1, 0, 2050)
struct.pack_into('>III', table, 64, 2, 32, zlib.crc32(volume))
struct.pack_into('>I', table, 200, 4)
for run in [(0x80000005, 0, 2048, 0, len(compressed)), (0, 2048, 1, len(compressed), 0),
            (1, 2049, 1, len(compressed), 512), (0xffffffff, 2050, 0, len(data), 0)]:
    table.extend(struct.pack('>I4xQQQQ', *run))
xml = plistlib.dumps({'resource-fork': {'blkx': [{'Data': bytes(table)}]}})
tail = bytearray(512)
struct.pack_into('>4sII', tail, 0, b'koly', 4, 512)
struct.pack_into('>Q', tail, 32, len(data))
struct.pack_into('>III', tail, 80, 2, 32, zlib.crc32(data))
struct.pack_into('>QQ', tail, 216, len(data), len(xml))
struct.pack_into('>III', tail, 352, 2, 32, zlib.crc32(table[72:76]))
struct.pack_into('>Q', tail, 492, 2050)
source.write_bytes(data + xml + tail)
convert_to_ulmo(source, target)

image = target.read_bytes()
end = image[-512:]
pos, length = struct.unpack_from('>QQ', end, 216)
assert pos + length == len(image) - 512 and pos < len(data)
assert struct.unpack_from('>Q', end, 32) == (pos,)
assert struct.unpack_from('>I', end, 88) == (zlib.crc32(image[:pos]),)
assert end[352:] == tail[352:]
out = plistlib.loads(image[pos:-512])['resource-fork']['blkx'][0]['Data']
assert out[:204] == table[:204]
runs = list(struct.iter_unpack('>I4xQQQQ', out[204:]))
assert runs == [(0x80000008, 0, 2048, 0, pos-512), (0, 2048, 1, pos-512, 0),
                (1, 2049, 1, pos-512, 512), (0xffffffff, 2050, 0, pos, 0)]
assert lzma.decompress(image[:pos-512]) + bytes(512) + image[pos-512:pos] == volume

for index in (0, -512 + 296):
    broken = bytearray(data + xml + tail)
    broken[index] ^= 1
    source.write_bytes(broken)
    try:
        convert_to_ulmo(source, target)
    except ValueError:
        assert target.read_bytes() == image
    else:
        raise AssertionError('accepted corrupt or already signed image')
`], { cwd, encoding: 'utf8', env: { PATH: process.env.PATH, PYTHONPATH: action } });
  assert.equal(result.status, 0, result.stderr);
});

test('package.py merges mygo_nowebview into GOFLAGS without clobbering existing tags', options, () => {
  const result = spawnSync('python3', ['-B', '-c', `
from package import with_build_tag
assert with_build_tag("", "mygo_nowebview") == "-tags=mygo_nowebview"
assert with_build_tag("-tags=e2e", "mygo_nowebview") == "-tags=e2e,mygo_nowebview"
assert with_build_tag("-trimpath -tags=e2e,foo -mod=readonly", "mygo_nowebview") == "-trimpath -mod=readonly -tags=e2e,foo,mygo_nowebview"
assert with_build_tag("--tags=mygo_nowebview", "mygo_nowebview") == "-tags=mygo_nowebview"
`], { encoding: 'utf8', env: { PATH: process.env.PATH, PYTHONPATH: action } });
  assert.equal(result.status, 0, result.stderr);
});
