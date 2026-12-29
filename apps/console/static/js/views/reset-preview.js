// A list row knows how many tracks are done, but not which files exist.
// Read the selected records before asking and keep those keys until submit.
import { useLayoutEffect, useRef } from '../ui/preact.js';
import { isDialogOpen } from '../ui/dialogs.js';
import { getRecord } from '../api.js';
import { BULK_LIMIT, runLimited } from '../lib/bulk.js';
import { replacementSlots } from '../lib/records.js';

// Different rows have their own menus, but only the last action in this
// tab may ask for confirmation. Unmounting a different row must not cancel it.
let active = null;
function cancel() {
  active?.abort();
  active = null;
}

export function useResetPreview(app, selection) {
  const pending = useRef(null);
  useLayoutEffect(() => () => {
    if (active === pending.current) cancel();
  }, [selection]);

  const preview = async (targets, ready) => {
    cancel();
    const controller = new AbortController();
    active = pending.current = controller;
    const { signal } = controller;
    const results = await runLimited(targets, BULK_LIMIT, async (target) => {
      if (signal.aborted) return;
      const record = await getRecord(target.kind, target.id, { signal });
      return replacementSlots(record, target);
    });
    if (signal.aborted) return;
    active = pending.current = null;
    const failed = results.find((r) => !r.ok);
    if (failed) {
      app.toast({ message: `Couldn't check downloaded files: ${failed.error.message}`, role: 'danger' });
      return;
    }
    if (!isDialogOpen()) ready(results.map((r) => r.value));
  };
  return { preview, cancel };
}
