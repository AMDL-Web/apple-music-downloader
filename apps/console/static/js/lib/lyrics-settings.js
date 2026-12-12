// The two file switches share a list in the API. Project each switch separately
// so undoing one change preserves the other, including the saved list order.
export function lyricsFileSwitch(format, saved, current) {
  const base = Array.isArray(saved) ? saved : [];
  const files = Array.isArray(current) ? current : [];
  const value = files.includes(format);
  const original = base.includes(format);
  const update = (enabled) => {
    const next = files.filter((f) => f !== format);
    if (enabled) next.push(format);
    return next.length === base.length && base.every((f) => next.includes(f)) ? base : next;
  };
  return { value, changed: value !== original, update, undo: () => update(original) };
}

// The embedded extra lines are an unordered list. The file override uses
// a single enum with one additional choice for inheritance.
export function lyricsExtrasMode(extras) {
  const translation = Array.isArray(extras) && extras.includes('translation');
  const romanization = Array.isArray(extras) && extras.includes('pronunciation');
  if (translation && romanization) return 'both';
  if (translation) return 'translation';
  return romanization ? 'pronunciation' : 'none';
}

export function lyricsExtrasList(mode, saved) {
  if (Array.isArray(saved) && mode === lyricsExtrasMode(saved)) return saved;
  if (mode === 'both') return ['translation', 'pronunciation'];
  return mode === 'none' ? [] : [mode];
}
