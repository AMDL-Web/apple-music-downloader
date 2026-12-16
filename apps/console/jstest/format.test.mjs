import test from 'node:test';
import assert from 'node:assert/strict';
import {
  artworkUrl,
  artworkSrcset,
  isArtworkTemplate,
  darkArtColor,
  errorSummary,
  codecLabel,
  safeHttpUrl,
  contrastRatio,
  parseHex,
  artTextColor,
  artPalette,
  paletteStyle,
} from '../static/js/lib/format.js';

const TEMPLATE = 'https://is1-ssl.mzstatic.com/image/thumb/Music/ab/cd/source/{w}x{h}bb.{f}';
const PRESIGNED = 'https://example-bucket.s3.amazonaws.com/cover.jpg?X-Amz-Signature=abc';

test('artworkUrl fills {w}, {h} and {f}', () => {
  assert.equal(artworkUrl(TEMPLATE, 300), 'https://is1-ssl.mzstatic.com/image/thumb/Music/ab/cd/source/300x300bb.webp');
  assert.equal(artworkUrl(TEMPLATE, 600, 'jpg'), 'https://is1-ssl.mzstatic.com/image/thumb/Music/ab/cd/source/600x600bb.jpg');
});

test('artworkUrl treats the .jpg of an Apple template as the format', () => {
  // The shape the catalog sends (artwork.url): no {f}, a fixed .jpg.
  const apple = 'https://is1-ssl.mzstatic.com/image/thumb/Music221/v4/b4/1c/0d/x/4547366802955.jpg/{w}x{h}bb.jpg';
  assert.equal(artworkUrl(apple, 224), 'https://is1-ssl.mzstatic.com/image/thumb/Music221/v4/b4/1c/0d/x/4547366802955.jpg/224x224bb.webp');
  assert.equal(artworkUrl(apple, 224, 'jpg'), 'https://is1-ssl.mzstatic.com/image/thumb/Music221/v4/b4/1c/0d/x/4547366802955.jpg/224x224bb.jpg');
  const odd = 'https://example.com/cover/{w}x{h}.png';
  assert.equal(artworkUrl(odd, 100), 'https://example.com/cover/100x100.png', 'only a .jpg tail is a format slot');
});

test('artworkUrl leaves a pre-signed URL without placeholders untouched', () => {
  assert.equal(isArtworkTemplate(PRESIGNED), false);
  assert.equal(artworkUrl(PRESIGNED, 300), PRESIGNED);
  assert.equal(artworkSrcset(PRESIGNED, [300, 600]), '');
  assert.equal(artworkUrl('', 300), '');
  assert.equal(artworkUrl(undefined, 300), '');
});

test('artworkSrcset lists width descriptors', () => {
  assert.equal(
    artworkSrcset(TEMPLATE, [300, 600]),
    'https://is1-ssl.mzstatic.com/image/thumb/Music/ab/cd/source/300x300bb.webp 300w, https://is1-ssl.mzstatic.com/image/thumb/Music/ab/cd/source/600x600bb.webp 600w',
  );
});

test('safeHttpUrl rejects non-http schemes', () => {
  assert.equal(safeHttpUrl('https://music.apple.com/us/album/1'), 'https://music.apple.com/us/album/1');
  assert.equal(safeHttpUrl('javascript:alert(1)'), '');
  assert.equal(safeHttpUrl(undefined), '');
});

test('contrastRatio matches published WCAG values', () => {
  assert.equal(Number(contrastRatio('ffffff', '000000').toFixed(2)), 21);
  // #767676 is the lightest gray that passes 4.5:1 on white; #777777 fails.
  assert.equal(Number(contrastRatio('767676', 'ffffff').toFixed(2)), 4.54);
  assert.equal(Number(contrastRatio('777777', 'ffffff').toFixed(2)), 4.48);
  assert.equal(contrastRatio('xyz', 'ffffff'), null);
});

test('artTextColor keeps Apple colors that pass 4.5:1 and falls back otherwise', () => {
  assert.equal(artTextColor('1a1a1a', 'f0f0f0'), '#f0f0f0');
  assert.equal(artTextColor('000000', '333333'), 'var(--on-art-light)');
  assert.equal(artTextColor('ffffff', '777777'), 'var(--on-art-dark)');
  assert.equal(artTextColor('ffffff', undefined), 'var(--on-art-dark)');
});

test('artPalette uses the motion asset palette only when asked', () => {
  const job = {
    artwork_bg_color: '598090',
    artwork_text_color1: '0a0a0a',
    artwork_text_color2: '1a1a1a', // 4.08:1 on 598090, below 4.5
    artwork_text_color3: '000000',
    motion_artwork_bg_color: '05104b',
    motion_artwork_text_color1: 'f5f5f5',
    motion_artwork_text_color2: 'e0e0e0',
    motion_artwork_text_color3: 'd0d0d0',
  };
  const light = artPalette(job);
  assert.deepEqual({ ...light, dark: undefined }, { bg: '#598090', text1: '#0a0a0a', text2: 'var(--on-art-dark)', text3: '#000000', dark: undefined });
  // Already dark: no dark-theme variant.
  assert.deepEqual(artPalette(job, true), { bg: '#05104b', text1: '#f5f5f5', text2: '#e0e0e0', text3: '#d0d0d0' });
  assert.equal(artPalette({}), null);
  assert.equal(artPalette({ artwork_bg_color: 'red' }), null);
  assert.deepEqual(paletteStyle({ bg: '#000000', text1: 'a', text2: 'b', text3: 'c' }), {
    '--art-bg': '#000000',
    '--art-t1': 'a',
    '--art-t2': 'b',
    '--art-t3': 'c',
  });
  assert.equal(paletteStyle(null), undefined);
});

test('a light album color gets a dark-theme variant with light text', () => {
  // Blonde: a light gray slab with dark text.
  const p = artPalette({ artwork_bg_color: 'e3e4e4', artwork_text_color1: '0a0a0a', artwork_text_color2: 'f5f5f5', artwork_text_color3: '2a2a2a' });
  assert.equal(p.bg, '#e3e4e4');
  const bg = p.dark.bg.slice(1);
  const c = parseHex(bg);
  const lightness = (Math.max(c.r, c.g, c.b) + Math.min(c.r, c.g, c.b)) / 2 / 255;
  assert.ok(lightness <= 0.3, `dark bg ${bg} lightness ${lightness}`);
  assert.equal(p.dark.text1, 'var(--on-art-light)');
  assert.equal(p.dark.text2, '#f5f5f5');
  assert.ok(contrastRatio(bg, 'ffffff') >= 4.5);
  // Hue survives: a light pink stays reddish, no more vivid than it was.
  const pink = parseHex(darkArtColor('ffc0cb'));
  assert.ok(pink.r > pink.g && pink.r > pink.b, JSON.stringify(pink));
  // A light yellow is pushed darker until white text reaches 4.5:1.
  assert.ok(contrastRatio(darkArtColor('ffff66'), 'ffffff') >= 4.5);
  assert.equal(darkArtColor('101010'), null);
  assert.deepEqual(paletteStyle(p), {
    '--art-bg': `light-dark(#e3e4e4, ${p.dark.bg})`,
    '--art-t1': `light-dark(${p.text1}, var(--on-art-light))`,
    '--art-t2': `light-dark(${p.text2}, #f5f5f5)`,
    '--art-t3': `light-dark(${p.text3}, var(--on-art-light))`,
  });
});

test('errorSummary keeps the first line, drops an embedded JSON body and reads a bare one', () => {
  assert.equal(errorSummary('first line\nsecond line'), 'first line');
  assert.equal(errorSummary('{"error":"x"}'), 'x');
  assert.equal(errorSummary('{"error":{"code":"upstream_error","message":"Apple answered 503 Service Unavailable"}}'), 'Apple answered 503 Service Unavailable');
  assert.equal(errorSummary('{"errors":[{"id":"Q","title":"Resource Not Found"}]}'), 'Resource Not Found');
  assert.equal(errorSummary('{"code":1}'), '{"code":1}');
  assert.equal(errorSummary('{not json'), '{not json');
  assert.equal(errorSummary(''), '');
  assert.equal(errorSummary(undefined), '');
  const long = errorSummary('x'.repeat(300));
  assert.equal(long.length, 140);
  assert.ok(long.endsWith('…'));
});

test('errorSummary translates common raw backend errors into plain words', () => {
  assert.match(
    errorSummary('path_taken: library\\MyGO!!!!!\\迷星叫 - Single\\01. 迷星叫.m4a is held by album 1768009408 song 1768009413 slot main'),
    /1768009408.*\{AlbumId\}/,
  );
  assert.match(
    errorSummary('request device m3u8: device slot limit reached: account a@b.com: account: device slot limit reached (3058)'),
    /a@b\.com.*3058/,
  );
  assert.match(
    errorSummary('select ec3 media: codec ec3 not found in manifest; amdl quality <url> lists the codecs a track has'),
    /Atmos is not offered/,
  );
  assert.match(
    errorSummary('select aac-classic media: codec aac-classic not found in manifest; amdl quality <url> lists the codecs a track has'),
    /AAC Classic is not offered/,
  );
  assert.equal(codecLabel({ codec: 'aac-classic' }), 'AAC Classic');
  assert.match(
    errorSummary('download attempt 1/3 failed: select alac media: Get "https://aod.itunes.apple.com/a/b/c.m3u8": EOF'),
    /Connection dropped/,
  );
  assert.match(errorSummary('finalize output file: write /music/01.m4a: no space left on device'), /Disk full/);
});
