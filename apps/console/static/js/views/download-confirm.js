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
      return "Albums only: full-length releases from Apple Music's Albums shelf.";
    case 'singles':
      return "Singles and EPs only: releases from Apple Music's Singles & EPs shelf.";
    case 'live':
      return "Live only: concert recordings from Apple Music's Live shelf.";
    case 'compilations':
      return "Compilations only: releases from Apple Music's Compilations shelf.";
    case 'appears_on':
      return "Appears On only: guest releases from Apple Music's Appears On shelf.";
    default:
      return hasAppearsOn
        ? "Queues all releases across the artist's primary shelves (Albums, Singles & EPs, Live, and Compilations), leaving Appears On out."
        : "Queues all releases across the artist's primary Apple Music shelves.";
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
