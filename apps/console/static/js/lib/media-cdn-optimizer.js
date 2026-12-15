// One open drawer owns one timer. Serializing polls keeps a slow GET from
// overwriting a newer run, and a late response cannot apply after close.
export function createMediaCDNOptimizer({ read, start, cancel, input, apply, publish }) {
  let open = false;
  let visible = true;
  let retried = false;
  let snap = null;
  let timer;
  let serial = 0;

  function show(next, error = '') {
    snap = next;
    publish({ open, snap, error });
  }

  function offline(s) {
    return s?.state === 'stale' && s.note === 'offline';
  }

  function schedule() {
    if (!open || !visible) return;
    const delay = snap?.state === 'running' ? 250 : snap?.state === 'completed' ? 15000 : offline(snap) ? 3000 : 0;
    if (delay) timer = setTimeout(() => request('poll'), delay);
  }

  async function request(action, value) {
    clearTimeout(timer);
    const id = ++serial;
    const before = input();
    const stamp = snap?.measured_at;
    if (action === 'start') show({ state: 'running', phase: 'discovering', starting: true, restarting: retried });
    if (action === 'reopen') show({ state: 'checking' });
    try {
      const next = await (action === 'start' ? start(before) : read());
      if (!open || id !== serial) return;
      if (next.state === 'stale' && next.note === 'network_changed' && visible && !retried) {
        retried = true;
        return request('start');
      }
      if (action === 'reopen' && !offline(next) && next.state !== 'running' &&
          (next.state !== 'completed' || (next.current_value || '') !== before.trim())) {
        if (visible && before === input()) return request('start');
      }
      show(next);
      if (action === 'apply' && visible && before === input() && next.state === 'completed' && stamp && stamp === next.measured_at) {
        apply(value);
      }
    } catch (e) {
      if (!open || id !== serial) return;
      if (action !== 'poll' || (snap?.state !== 'running' && !offline(snap))) show(null, e?.message || 'Edge benchmark failed.');
    }
    schedule();
  }

  function dispose() {
    open = false;
    serial++;
    clearTimeout(timer);
  }

  return {
    async toggle() {
      if (open) {
        dispose();
        const running = snap?.state === 'running';
        show(running ? null : snap);
        if (running) {
          const id = serial;
          try {
            await cancel();
          } catch (e) {
            if (id === serial) show(null, e?.message || 'Could not cancel the edge benchmark.');
          }
        }
        return;
      }
      open = true;
      retried = false;
      return request(snap?.state === 'completed' || offline(snap) ? 'reopen' : 'start');
    },
    test() {
      retried = false;
      return request('start');
    },
    choose(value) {
      if (open && snap?.state === 'completed') return request('apply', value);
    },
    setVisible(next) {
      if (visible === next) return;
      visible = next;
      clearTimeout(timer);
      if (open && visible && !snap?.starting && ['running', 'completed', 'stale'].includes(snap?.state)) return request('poll');
    },
    dispose,
  };
}
