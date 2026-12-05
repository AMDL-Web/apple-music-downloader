import test from 'node:test';
import assert from 'node:assert/strict';
import { parseLink, artistIdFromUrl, extractLinks, scanLinks, removeLink, duplicateCount, pasteStorefront, mergeLinks, openingText, pastedLinks, isStandaloneISRC, standaloneISRC, LINK_KINDS } from '../static/js/lib/links.js';

const IGOR = 'https://music.apple.com/us/album/igor/1463409338';
const MIDNIGHTS = 'https://music.apple.com/us/album/midnights/1650841512';
const FOLKLORE = 'https://music.apple.com/us/album/folklore/1524801260';

test('parseLink reads each kind the backend accepts', () => {
  assert.deepEqual(parseLink(IGOR), {
    url: IGOR,
    kind: 'album',
    storefront: 'us',
    id: '1463409338',
    trackId: null,
    private: false,
    noStorefront: false,
  });
  assert.equal(parseLink('https://music.apple.com/jp/song/one-last-kiss/1542953970').kind, 'song');
  assert.equal(parseLink('https://music.apple.com/us/artist/tyler-the-creator/420368335').id, '420368335');
  assert.equal(parseLink('https://music.apple.com/us/music-video/earfquake/1468318460').kind, 'music-video');
  const playlist = parseLink('https://music.apple.com/us/playlist/todays-hits/pl.f4d106fed2bd41149aaacabb233eb5eb');
  assert.equal(playlist.kind, 'playlist');
  assert.equal(playlist.private, false);
  assert.deepEqual(LINK_KINDS, ['album', 'song', 'playlist', 'artist', 'station', 'music-video']);
});

test('an album link with ?i= keeps kind album and carries the track id', () => {
  const p = parseLink('https://music.apple.com/cn/album/example/123456789?i=987654321&l=en');
  assert.equal(p.kind, 'album');
  assert.equal(p.id, '123456789');
  assert.equal(p.trackId, '987654321');
  assert.equal(p.url, 'https://music.apple.com/cn/album/example/123456789?i=987654321', 'only ?i= survives normalization');
  assert.equal(parseLink('https://music.apple.com/us/song/x/1?i=2').trackId, null, '?i= means a track only on album links');
});

test('private playlists and stations', () => {
  const priv = parseLink('https://music.apple.com/us/playlist/my-mix/pl.u-abcDEF123');
  assert.equal(priv.private, true);
  const station = parseLink('https://music.apple.com/us/station/my-station/ra.u-1234');
  assert.equal(station.kind, 'station');
  assert.equal(station.private, false);
});

test('normalization: scheme, host case, storefront case, fragment, trailing slash', () => {
  assert.equal(parseLink('music.apple.com/US/album/igor/1463409338/').url, IGOR);
  assert.equal(parseLink('http://MUSIC.apple.com/us/album/igor/1463409338#tracks').url, IGOR);
  assert.equal(parseLink(`${IGOR}?ls=1&app=music`).url, IGOR);
  assert.equal(parseLink('https://geo.music.apple.com/us/album/igor/1463409338').url, IGOR, 'geo. reads as music.apple.com');
  assert.equal(parseLink('https://beta.music.apple.com/us/album/igor/1463409338').url, 'https://beta.music.apple.com/us/album/igor/1463409338');
  assert.equal(parseLink('https://classical.music.apple.com/us/album/x/1').kind, 'album');
});

test('links the backend would refuse are kind unknown', () => {
  assert.equal(parseLink('https://music.apple.com/us/browse').kind, 'unknown', 'too short');
  assert.equal(parseLink('https://music.apple.com/usa/album/x/1').kind, 'unknown', 'storefront must be two letters');
  assert.equal(parseLink('https://music.apple.com/us/curator/apple-music/976439548').kind, 'unknown', 'unsupported type');
  assert.equal(parseLink('https://classical.music.apple.com/us/station/x/ra.1').kind, 'unknown', 'Classical has no stations');
  assert.equal(parseLink('https://music.apple.com/library/albums/l.abc').storefront, '');
});

test('artistIdFromUrl extracts only numeric catalog artist ids', () => {
  assert.equal(artistIdFromUrl('https://music.apple.com/cn/artist/mygo/1653702916'), '1653702916');
  assert.equal(artistIdFromUrl('https://music.apple.com/us/artist/lisa/573943518?l=en-US'), '573943518');
  assert.equal(artistIdFromUrl('https://itunes.apple.com/us/artist/lisa/id573943518'), '573943518');
  assert.equal(artistIdFromUrl('https://music.apple.com/WebObjects/MZStore.woa/wa/viewCollaboration?cc=us&ids=1352449404-2715720'), '');
  assert.equal(artistIdFromUrl(IGOR), '');
  assert.equal(artistIdFromUrl('https://music.apple.com/us/artist/foo/not-digits'), '');
  assert.equal(artistIdFromUrl(''), '');
});

test('parseLink returns null for anything that is not an Apple Music link', () => {
  for (const s of ['', '   ', 'hello', 'https://example.com/us/album/x/1', 'https://amp-api.music.apple.com/v1/catalog/us/albums/1', 'https://notmusic.apple.com/us/album/x/1', null, 42]) {
    assert.equal(parseLink(s), null, String(s));
  }
});

test('extractLinks finds links in lists, prose, Markdown and HTML', () => {
  assert.deepEqual(extractLinks(`${IGOR}\n${MIDNIGHTS}\r\n  ${FOLKLORE}  `), [IGOR, MIDNIGHTS, FOLKLORE]);
  assert.deepEqual(extractLinks(`${IGOR}, ${MIDNIGHTS},${FOLKLORE}`), [IGOR, MIDNIGHTS, FOLKLORE]);
  assert.deepEqual(extractLinks(`Try <${IGOR}> and [Midnights](${MIDNIGHTS}).`), [IGOR, MIDNIGHTS]);
  assert.deepEqual(extractLinks(`Listen: ${FOLKLORE}. Also **${IGOR}**!`), [FOLKLORE, IGOR]);
  assert.deepEqual(extractLinks(`<a href="${IGOR}?at=1">IGOR</a>`), [IGOR]);
  assert.deepEqual(extractLinks(`(${IGOR})`), [IGOR]);
});

test('extractLinks deduplicates normalized links and keeps the first order', () => {
  assert.deepEqual(extractLinks(`${MIDNIGHTS} ${IGOR}?l=en ${IGOR} music.apple.com/us/album/midnights/1650841512`), [MIDNIGHTS, IGOR]);
  const track = 'https://music.apple.com/us/album/igor/1463409338?i=1463409342';
  assert.deepEqual(extractLinks(`${IGOR} ${track}`), [IGOR, track], 'a track of an album is a different link');
});

test('extractLinks ignores other hosts and look-alikes', () => {
  assert.deepEqual(extractLinks(''), []);
  assert.deepEqual(extractLinks(null), []);
  assert.deepEqual(extractLinks('https://example.com/us/album/x/1 and https://open.spotify.com/album/1'), []);
  assert.deepEqual(extractLinks('https://notmusic.apple.com/us/album/x/1 user@music.apple.com/us/album/x/1'), []);
  assert.deepEqual(extractLinks('see https://music.apple.com/'), [], 'a bare host is not a link');
});

test('extractLinks keeps links the backend would refuse, for the page to explain', () => {
  assert.deepEqual(extractLinks('https://music.apple.com/us/browse'), ['https://music.apple.com/us/browse']);
});

test('percent-encoded and non-ASCII slugs survive', () => {
  const encoded = 'https://music.apple.com/jp/album/%E3%82%A2/1';
  assert.equal(parseLink(encoded).url, encoded);
  assert.deepEqual(extractLinks(`https://music.apple.com/jp/album/ア/1`), [encoded]);
});

test('two links pasted without a separator are two links', () => {
  const lover = 'https://music.apple.com/us/album/lover/1468058165';
  assert.deepEqual(extractLinks(`${IGOR}${lover}`), [IGOR, lover]);
  assert.deepEqual(scanLinks(`see ${IGOR}https://example.com/x`).map((e) => e.url), [IGOR, 'https://example.com/x']);
});

test('legacy iTunes links read as Apple Music links without the id prefix', () => {
  const p = parseLink('https://itunes.apple.com/us/album/igor/id1463409338?uo=4');
  assert.equal(p.url, IGOR);
  assert.equal(p.kind, 'album');
  assert.equal(p.id, '1463409338');
  assert.equal(parseLink('https://itunes.apple.com/us/album/igor/id1463409338?i=1463409342').trackId, '1463409342');
  assert.deepEqual(extractLinks(`old: itunes.apple.com/us/album/igor/id1463409338 and ${IGOR}`), [IGOR]);
  assert.equal(parseLink('https://itunes.apple.com/us/app/some-app/id123').kind, 'unknown');
});

test('a link without a storefront borrows one from the paste, else stays unknown', () => {
  const bare = 'https://music.apple.com/album/igor/1463409338';
  const alone = parseLink(bare);
  assert.equal(alone.kind, 'unknown');
  assert.equal(alone.noStorefront, true);
  const filled = parseLink(bare, { storefront: 'jp' });
  assert.equal(filled.url, 'https://music.apple.com/jp/album/igor/1463409338');
  assert.equal(filled.kind, 'album');
  assert.equal(filled.noStorefront, true);
  const text = `${bare}\n${MIDNIGHTS}`;
  assert.equal(pasteStorefront(text), 'us');
  assert.deepEqual(scanLinks(text).map((e) => e.url), [IGOR, MIDNIGHTS]);
  // Removed under the storefront it was listed with, even once the link that lent it is gone.
  assert.equal(removeLink(removeLink(text, MIDNIGHTS), IGOR), '');
});

test('a link without a storefront falls back to the server default, after the paste', () => {
  const bare = 'https://music.apple.com/album/igor/1463409338';
  const jp = 'https://music.apple.com/jp/album/igor/1463409338';
  // No link in the text has a storefront: the server default fills it.
  assert.equal(pasteStorefront(bare, 'jp'), 'jp');
  assert.deepEqual(scanLinks(bare, 'jp').map((e) => e.url), [jp]);
  assert.equal(scanLinks(bare, 'jp')[0].link.kind, 'album');
  assert.deepEqual(extractLinks(bare, 'jp'), [jp]);
  assert.equal(mergeLinks('', [bare], 'jp'), jp);
  assert.equal(duplicateCount(`${bare}\n${jp}`, 'jp'), 1);
  assert.equal(removeLink(bare, jp), '');
  // A link in the paste that has one is the first choice.
  const text = `${bare}\n${MIDNIGHTS}`;
  assert.equal(pasteStorefront(text, 'jp'), 'us');
  assert.deepEqual(scanLinks(text, 'jp').map((e) => e.url), [IGOR, MIDNIGHTS]);
  // No default (not loaded yet, or not a storefront): the link stays unknown.
  for (const none of [undefined, '', 'jpn', 'J1', null]) {
    assert.equal(pasteStorefront(bare, none), '');
    assert.equal(scanLinks(bare, none)[0].link.kind, 'unknown');
    assert.equal(scanLinks(bare, none)[0].link.noStorefront, true);
  }
});

test('duplicateCount counts repeats that scanLinks merges', () => {
  assert.equal(duplicateCount(`${IGOR}\n${MIDNIGHTS}\n${IGOR}?l=en\n${IGOR}`), 2);
  assert.equal(duplicateCount(`${IGOR} ${FOLKLORE}`), 0);
  assert.equal(duplicateCount(''), 0);
});

test('mergeLinks appends new links once, normalized', () => {
  assert.equal(mergeLinks('', [IGOR]), IGOR);
  assert.equal(mergeLinks(`${IGOR}\n`, [`${IGOR}?l=en`, MIDNIGHTS]), `${IGOR}\n${MIDNIGHTS}`);
  assert.equal(mergeLinks('notes', []), 'notes');
});

test('pastedLinks keeps other sites beside an Apple Music link, and nothing without one', () => {
  assert.deepEqual(pastedLinks(`${IGOR}\nhttps://example.com/a\n${MIDNIGHTS}`), [IGOR, 'https://example.com/a', MIDNIGHTS]);
  assert.deepEqual(pastedLinks('see https://example.com/a'), [], 'a plain web link is not a download');
  assert.deepEqual(pastedLinks('just words'), []);
  assert.deepEqual(pastedLinks('see https://music.apple.com/'), [], 'a bare host is not a link');
});

test('openingText: links brought in replace the draft, a draft holding them stays', () => {
  const draft = `${IGOR}\nnotes`;
  assert.equal(openingText(draft, [MIDNIGHTS]), MIDNIGHTS, 'a bookmarklet link starts a new download');
  assert.equal(openingText(draft, [`${IGOR}?l=en`]), draft, 'a reload or Back keeps the notes');
  assert.equal(openingText(draft, []), draft);
  assert.equal(openingText('', [IGOR, MIDNIGHTS]), `${IGOR}\n${MIDNIGHTS}`);
});

test('isrc: inputs parse, normalize, extract, deduplicate and remove alongside Apple Music links', () => {
  assert.deepEqual(parseLink('ISRC:us-ug1-19-01472'), {
    url: 'isrc:USUG11901472',
    kind: 'song',
    storefront: '',
    id: 'USUG11901472',
    trackId: null,
    private: false,
    noStorefront: false,
  });
  assert.deepEqual(parseLink('isrc:JP:JPP302300157'), {
    url: 'isrc:jp:JPP302300157',
    kind: 'song',
    storefront: 'jp',
    id: 'JPP302300157',
    trackId: null,
    private: false,
    noStorefront: false,
  });
  assert.equal(parseLink('isrc:bad'), null);
  assert.equal(parseLink('isrc:usa:USUG11901472'), null);

  const mixed = `Check isrc:us-ug1-19-01472 and ${IGOR} then ISRC:USUG11901472 and isrc:jp:JPP302300157.`;
  assert.deepEqual(extractLinks(mixed), ['isrc:USUG11901472', IGOR, 'isrc:jp:JPP302300157']);
  assert.equal(duplicateCount(mixed), 1);
  assert.deepEqual(pastedLinks('isrc:USUG11901472\nhttps://example.com/a'), ['isrc:USUG11901472', 'https://example.com/a']);
  assert.equal(removeLink('isrc:us-ug1-19-01472\n' + IGOR, 'isrc:USUG11901472'), IGOR);
});

test('a single standalone isrc: stays out of link mode so the box searches all editions; batches stay in link mode', () => {
  assert.equal(isStandaloneISRC('isrc:USUM71703861'), true);
  assert.equal(isStandaloneISRC('  ISRC:jp:jp-p30-23-00157 \n'), true);
  assert.equal(standaloneISRC('  ISRC:jp:jp-p30-23-00157 \n'), 'isrc:jp:JPP302300157');
  assert.equal(isStandaloneISRC('isrc:USUM71703861\nisrc:TWK970300503'), false);
  assert.equal(isStandaloneISRC(`isrc:USUM71703861 ${IGOR}`), false);
  assert.equal(isStandaloneISRC('isrc:bad'), false);
  assert.equal(standaloneISRC('isrc:bad'), '');

  // Single standalone ISRC -> search mode (scanLinks & pastedLinks return []).
  assert.deepEqual(scanLinks('isrc:USUM71703861'), []);
  assert.deepEqual(scanLinks('  isrc:jp:JPP302300157  '), []);
  assert.deepEqual(pastedLinks('isrc:USUM71703861'), []);
  assert.deepEqual(pastedLinks('isrc:jp:JPP302300157'), []);

  // Two ISRCs or mixed with an Apple Music link -> batch link mode.
  assert.deepEqual(
    scanLinks('isrc:USUM71703861\nisrc:TWK970300503').map((e) => e.url),
    ['isrc:USUM71703861', 'isrc:TWK970300503'],
  );
  assert.deepEqual(
    scanLinks(`isrc:USUM71703861\n${IGOR}`).map((e) => e.url),
    ['isrc:USUM71703861', IGOR],
  );
  assert.deepEqual(pastedLinks('isrc:USUM71703861\nisrc:TWK970300503'), ['isrc:USUM71703861', 'isrc:TWK970300503']);
  assert.deepEqual(pastedLinks(`isrc:USUM71703861 ${IGOR}`), ['isrc:USUM71703861', IGOR]);

  // mergeLinks still normalizes and deduplicates single ISRCs when joining a batch.
  assert.equal(mergeLinks('isrc:USUM71703861', [IGOR]), `isrc:USUM71703861\n${IGOR}`);
  assert.equal(mergeLinks('isrc:us-um7-17-03861', ['isrc:USUM71703861']), 'isrc:us-um7-17-03861');
  assert.equal(mergeLinks('', ['isrc:us-um7-17-03861', 'isrc:TWK970300503']), 'isrc:USUM71703861\nisrc:TWK970300503');
});
