// Editable token field (wrapper.token): masked by default with an inline eye
// button to toggle visibility.

import { html, useState } from '../ui/preact.js';
import { Button } from '../ui/components.js';

export function TokenControl({ id, value, invalid, described, onChange }) {
  const [shown, setShown] = useState(false);
  const cur = value === undefined ? '' : String(value);
  return html`<span class="field-secret">
    <input
      type=${shown ? 'text' : 'password'}
      class="field-input mono"
      id=${id}
      value=${cur}
      placeholder="Paste the token"
      autocomplete="off"
      autocapitalize="off"
      spellcheck=${false}
      aria-invalid=${invalid ? 'true' : undefined}
      aria-describedby=${described}
      onInput=${(e) => onChange(e.currentTarget.value)}
    />
    <${Button}
      variant="ghost"
      size="sm"
      icon=${shown ? 'eye-off' : 'eye'}
      className="field-secret-toggle"
      aria-label=${shown ? 'Hide token' : 'Show token'}
      aria-pressed=${String(shown)}
      aria-controls=${id}
      onClick=${() => setShown((v) => !v)}
    />
  </span>`;
}
