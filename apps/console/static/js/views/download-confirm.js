// New download: the question an artist link asks before it queues an
// artist's releases. include says which Apple Music shelf: all (the four
// primary shelves excluding appears_on), albums, singles, live, compilations
// or appears_on.

import { html } from '../ui/preact.js';
import { ConfirmDialog } from '../ui/dialogs.js';

const plural = (n, one, many) => `${n} ${n === 1 ? one : many}`;

function scopeTitle(include, names, count) {
  if (names.length > 1) {
    const what = {
      albums: 'every album',
      singles: 'every single and EP',
      live: 'every live album',
      compilations: 'every compilation',
      appears_on: 'every appearance',
    }[include];
    return what ? `Download ${what} by ${names.length} artists?` : `Download everything by ${names.length} artists?`;
  }
  const who = names[0];
  if (count > 0) {
    const counted = {
      all: `all ${plural(count, 'release', 'releases')}`,
      albums: plural(count, 'album', 'albums'),
      singles: count === 1 ? '1 single or EP' : `${count} singles & EPs`,
      live: plural(count, 'live album', 'live albums'),
      compilations: plural(count, 'compilation', 'compilations'),
      appears_on: plural(count, 'appearance', 'appearances'),
    }[include];
    if (counted) return `Download ${counted} by ${who}?`;
  }
  const fallback = {
    albums: 'every album',
    singles: 'every single and EP',
    live: 'every live album',
    compilations: 'every compilation',
    appears_on: 'every appearance',
  }[include];
  return fallback ? `Download ${fallback} by ${who}?` : `Download everything by ${who}?`;
}

function scopeNote(include, hasAppearsOn) {
  switch (include) {
    case 'albums':
      return 'Only full-length releases from the Albums shelf.';
    case 'singles':
      return 'Only releases from the Singles & EPs shelf.';
    case 'live':
      return 'Only concert recordings from the Live shelf.';
    case 'compilations':
      return 'Only releases from the Compilations shelf.';
    case 'appears_on':
      return 'Only guest releases from the Appears On shelf.';
    default:
      return hasAppearsOn
        ? 'Queues all primary shelves, excluding Appears On.'
        : 'Queues all primary Apple Music shelves.';
  }
}

/** Props: confirm ({names, label, include, count?, hasAppearsOn?, run}), onClose(). */
export function ArtistConfirm({ confirm, onClose }) {
  const inc = confirm.include || 'all';
  return html`<${ConfirmDialog}
    title=${scopeTitle(inc, confirm.names, confirm.count || 0)}
    confirmLabel=${confirm.label}
    onConfirm=${() => {
      onClose();
      confirm.run();
    }}
    onCancel=${onClose}
  >
    <p>${scopeNote(inc, Boolean(confirm.hasAppearsOn))}</p>
    ${confirm.names.length > 1 ? html`<p dir="auto">${confirm.names.join(', ')}</p>` : null}
  </${ConfirmDialog}>`;
}
