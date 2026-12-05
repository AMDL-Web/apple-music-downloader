// Queue toolbar Clear menu and confirmation dialog.
// Wraps POST /api/v1/downloads/clear-queue and POST /api/v1/downloads/clear;
// never deletes audio files on disk.

import { html } from '../ui/preact.js';
import { count } from '../lib/format.js';
import { clearMenuItems, clearConfirmCopy } from '../lib/queue-clear.js';
import { MenuButton } from '../ui/menu.js';
import { ConfirmDialog } from '../ui/dialogs.js';

/** Clear dropdown button in .queue-tools; hidden when nothing can be cleared. */
export function ClearMenu({ counts, disabled = false, onChoose }) {
  const items = clearMenuItems(counts);
  if (items.length === 0) return null;
  return html`<${MenuButton}
    className="queue-clear"
    text="Clear"
    icon="trash"
    caret=${true}
    label="Clear queue or history"
    heading="Clear"
    items=${items}
    disabled=${disabled}
    onChoose=${onChoose}
  />`;
}

/** Confirmation dialog for a bulk Clear action (queue or history scope). */
export function ClearConfirm({ kind, targetCount, running, includeRunning, onToggleRunning, busy, onConfirm, onCancel }) {
  const copy = clearConfirmCopy(kind, targetCount);
  const showRunningToggle = kind === 'queue' && running > 0;
  return html`<${ConfirmDialog}
    title=${copy.title}
    confirmLabel=${copy.confirmLabel}
    busyLabel=${copy.busyLabel}
    danger=${true}
    busy=${busy}
    onConfirm=${onConfirm}
    onCancel=${onCancel}
  >
    <p>${copy.body}</p>
    ${showRunningToggle
      ? html`<label class="clear-opt">
          <input type="checkbox" checked=${includeRunning} disabled=${busy} onChange=${(e) => onToggleRunning(e.currentTarget.checked)} />
          <span>Also stop ${count(running)} currently downloading</span>
        </label>`
      : null}
  </${ConfirmDialog}>`;
}
