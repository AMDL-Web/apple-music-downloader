// Serialized, coalescing queue for PUT /api/v1/drm/credentials/order so rapid
// drag-and-drop or toggle interactions never issue overlapping reorder calls or
// allow a slow stale response to overwrite a newer user-chosen order.

export function createDRMReorderQueue({ reorder, onSnapshot, onError, onReload }) {
  let inFlight = false;
  let hasPending = false;
  let pendingIds = null;
  let closed = false;

  const flush = async () => {
    if (closed || inFlight || !hasPending) return;
    inFlight = true;
    try {
      while (!closed && hasPending) {
        const ids = pendingIds.slice();
        hasPending = false;
        pendingIds = null;
        try {
          const saved = await reorder(ids);
          if (closed) return;
          if (!hasPending && onSnapshot) {
            onSnapshot(saved);
          }
        } catch (err) {
          if (closed) return;
          if (!hasPending) {
            if (onError) onError(err);
            if (onReload) await onReload();
          }
        }
      }
    } finally {
      inFlight = false;
    }
  };

  return {
    enqueue(ids) {
      if (closed) return Promise.resolve();
      pendingIds = Array.isArray(ids) ? ids.slice() : [];
      hasPending = true;
      return flush();
    },
    isBusy() {
      return inFlight || hasPending;
    },
    dispose() {
      closed = true;
      hasPending = false;
      pendingIds = null;
    },
  };
}
