// New download: the question an artist link asks before it queues an
// artist's releases. include says which ones: all of them (the default for
// a pasted link), albums only or singles and EPs only.

import { html } from '../ui/preact.js';
import { ConfirmDialog } from '../ui/dialogs.js';

// What a confirm's include says it queues: its title, the line under it and
// the question it puts.
const SCOPES = {
  all: {
    title: (names) => (names.length === 1 ? `Download everything by ${names[0]}?` : `Download everything by ${names.length} artists?`),
    note: "An artist link queues the artist's whole discography as one job: every album, often hundreds of tracks or more.",
  },
  albums: {
    title: (names) => (names.length === 1 ? `Download every album by ${names[0]}?` : `Download every album by ${names.length} artists?`),
    note: 'Albums only: the full-length releases, leaving singles and EPs out.',
  },
  singles: {
    title: (names) => (names.length === 1 ? `Download every single and EP by ${names[0]}?` : `Download every single and EP by ${names.length} artists?`),
    note: 'Singles and EPs only: the releases Apple titles as singles or EPs, leaving full-length albums out.',
  },
};

/** Props: confirm ({names, label, include, run}), onClose(). */
export function ArtistConfirm({ confirm, onClose }) {
  const scope = SCOPES[confirm.include] || SCOPES.all;
  return html`<${ConfirmDialog}
    title=${scope.title(confirm.names)}
    confirmLabel=${confirm.label}
    onConfirm=${() => {
      onClose();
      confirm.run();
    }}
    onCancel=${onClose}
  >
    <p>${scope.note}</p>
    ${confirm.names.length > 1 ? html`<p dir="auto">${confirm.names.join(', ')}</p>` : null}
  </${ConfirmDialog}>`;
}
